//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

// UploadHoldItem is the testhook upload-hold item serve --insert knows
// (DH-E-STORAGE-2): it holds an armed upload between its object's publish and
// its record. Inserting it inserts storage.attachments too.
const UploadHoldItem = "storage.testkit-upload-hold"

// The upload-hold item's files (builtin.UploadHoldArm, builtin.UploadHoldHeld).
const (
	holdArm  = "arm"
	holdHeld = "held"
)

// holdDir is the upload-hold directory of proc's serve.
func holdDir(root, proc string) string { return filepath.Join(StateDir(root), proc+".hold") }

// writeHoldLayer writes {home}.driver/{proc}.hold.yml, inserting
// storage.attachments and the upload-hold item over holdDir.
func writeHoldLayer(root, proc string) (string, error) {
	dir := holdDir(root, proc)
	for _, d := range []string{StateDir(root), dir} {
		if err := home.EnsurePrivateDir(d); err != nil {
			return "", err
		}
	}
	text := "- insert:\n    - id: attach\n      name: storage.attachments\n" +
		"    - id: hold\n      name: " + UploadHoldItem + "\n      config:\n" +
		"        dir: " + strconv.Quote(dir) + "\n"
	path := filepath.Join(StateDir(root), proc+".hold.yml")
	if err := writeFile(path, []byte(text)); err != nil {
		return "", err
	}
	return path, nil
}

// ServeWait bounds --await-serve: a serve started just before the verb is
// given this long to connect to its dsh and write its state file.
const ServeWait = 30 * time.Second

// AwaitServe waits up to within for the state file of proc's serve, the last
// refusal (driver/no-serve) when it does not appear.
func AwaitServe(root, proc string, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		_, err := ReadState(root, proc)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// HoldWait bounds upload-begin's wait for the held object.
const HoldWait = 40 * time.Second

// uploadBegin arms the upload hold, starts a prompt carrying c.Image on
// c.Session that stays in flight (the host holds it once its object is
// published, until the host ends), and returns object=<path> of that object.
func (s *server) uploadBegin(ctx context.Context, c Call) ([]string, error) {
	dir := holdDir(s.state.Home, s.state.Proc)
	if _, err := os.Stat(dir); err != nil {
		return nil, Refusef("driver/no-hold", "proc %s was not served with --insert %s: %v", s.state.Proc, UploadHoldItem, err)
	}
	if c.Image == "" {
		return nil, Usagef("upload-begin needs --image or --gen-jpeg")
	}
	in, err := input(c)
	if err != nil {
		return nil, err
	}
	ses, err := s.session(ctx, c.Session)
	if err != nil {
		return nil, err
	}
	held := filepath.Join(dir, holdHeld)
	if err := os.Remove(held); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := writeFile(filepath.Join(dir, holdArm), nil); err != nil {
		return nil, err
	}
	failed := make(chan error, 1)
	go func() {
		// Not bound to this call: the prompt stays in flight after the verb returns.
		_, err := ses.Prompt(context.Background(), in)
		failed <- err
	}()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(HoldWait)
	for {
		if data, err := os.ReadFile(held); err == nil && len(data) > 0 {
			abs, err := filepath.Abs(string(data))
			if err != nil {
				return nil, err
			}
			return []string{"session=" + ses.ID, "object=" + abs}, nil
		}
		select {
		case err := <-failed:
			return nil, fmt.Errorf("the upload ended before its object was held: %v", err)
		case <-deadline:
			return nil, fmt.Errorf("no upload held within %s", HoldWait)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

// captureFiles are the model request captures of proc (the recording proxy's
// and llm.replay's), by path, so a verb can tell which requests it caused.
func captureFiles(root, proc string) map[string]string {
	out := map[string]string{}
	for _, dir := range []string{claudeRequestsDir(root, proc), requestsDir(root, proc)} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if p := filepath.Join(dir, e.Name()); e.Type().IsRegular() && filepath.Ext(p) == ".json" {
				if data, err := os.ReadFile(p); err == nil {
					out[p] = string(data)
				}
			}
		}
	}
	return out
}

// SentImage reports the image the last model request proc sent since before
// carried: "image_seen=true" and "image_sha256=<hex>" of the stored object's
// bytes, which are read and checked against the reference the request names;
// "image_seen=false" when no new request carried one.
func SentImage(root, proc string, before map[string]string) ([]string, error) {
	// A restarted serve numbers its captures from the start again, so the
	// requests this verb caused are the ones that changed; the last is the
	// highest numbered.
	now := captureFiles(root, proc)
	var last string
	for _, p := range slices.Sorted(maps.Keys(now)) {
		if before[p] == now[p] {
			continue
		}
		if ref := lastImageRef(now[p]); ref != "" {
			last = ref
		}
	}
	if last == "" {
		return []string{"image_seen=false"}, nil
	}
	ref, ok := attachments.ParseRef(last)
	if !ok {
		return nil, fmt.Errorf("the request names image %q, not a reference", last)
	}
	blobs, err := blob.New(home.New(root))
	if err != nil {
		return nil, err
	}
	path, _ := blobs.Path(ref)
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("the request's image %s: %w", last, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != ref.Digest {
		return nil, fmt.Errorf("the request's image %s holds bytes %s", last, sum)
	}
	return []string{"image_seen=true", "image_sha256=" + ref.Digest}, nil
}

// lastImageRef is the reference of the last image (an object with media_type
// and ref) in a captured request, "" when it carries none.
func lastImageRef(doc string) string {
	var v any
	if json.Unmarshal([]byte(doc), &v) != nil {
		return ""
	}
	var last string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if mt, _ := x["media_type"].(string); mt != "" {
				if ref, _ := x["ref"].(string); ref != "" {
					last = ref
				}
			}
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(x[k])
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return last
}

// Maintain runs one pass of the home's collector (storage/retention) over the
// reference sources the storage.retention item uses, the session store and the
// composer's drafts, with its clock advanced past the grace period, and
// returns once the pass has finished. It takes gc.lock as the host's pass does,
// so it is safe beside a running host.
func Maintain(ctx context.Context, root string) ([]string, error) {
	st, err := openStore(ctx, root)
	if err != nil {
		return nil, err
	}
	defer st.Close(context.WithoutCancel(ctx))
	drafts, err := composer.Open(ctx, st)
	if err != nil {
		return nil, err
	}
	layout := home.New(root)
	blobs, err := blob.New(layout)
	if err != nil {
		return nil, err
	}
	cfg := retention.DefaultConfig()
	at := time.Now().Add(cfg.UnreferencedGrace + time.Hour)
	c, err := retention.New(layout, blobs, cfg, []retention.Source{st, drafts}, retention.WithClock(func() time.Time { return at }))
	if err != nil {
		return nil, err
	}
	r, err := c.Run(ctx)
	if err != nil {
		return nil, err
	}
	return []string{fmt.Sprintf("collected=%d", r.Objects), fmt.Sprintf("advanced=%s", cfg.UnreferencedGrace+time.Hour)}, nil
}

// JPEG20MP is the size of the generated JPEG: 5472x3648, about 20 megapixels.
const (
	jpegWidth  = 5472
	jpegHeight = 3648
)

// GenJPEG writes {home}.driver/jpeg-<seed>.jpg once and returns its path: a
// 20 megapixel JPEG whose picture depends on seed, carrying an EXIF block with
// a GPS position (DH-E-STORAGE-2's camera photo).
func GenJPEG(root string, seed int) (string, error) {
	path := filepath.Join(StateDir(root), fmt.Sprintf("jpeg-%d.jpg", seed))
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	img := image.NewYCbCr(image.Rect(0, 0, jpegWidth, jpegHeight), image.YCbCrSubsampleRatio420)
	for y := range jpegHeight {
		for x := range jpegWidth {
			img.Y[y*img.YStride+x] = uint8((x/16 + y/16 + seed*37) % 256)
		}
	}
	for i := range img.Cb {
		img.Cb[i], img.Cr[i] = uint8(96+seed*11), uint8(160-seed*13)
	}
	var enc bytes.Buffer
	if err := jpeg.Encode(&enc, img, &jpeg.Options{Quality: 60}); err != nil {
		return "", err
	}
	data := enc.Bytes()
	out := append(append(append([]byte{}, data[:2]...), exifGPS()...), data[2:]...)
	if err := home.EnsurePrivateDir(StateDir(root)); err != nil {
		return "", err
	}
	if err := writeFile(path, out); err != nil {
		return "", err
	}
	return path, nil
}

// exifGPS is an APP1 EXIF segment whose IFD0 points at a GPS IFD holding
// latitude 47°36'N and longitude 122°19'E.
func exifGPS() []byte {
	le := binary.LittleEndian
	var t bytes.Buffer
	t.WriteString("II*\x00")
	_ = binary.Write(&t, le, uint32(8))
	entry := func(tag, typ uint16, count, value uint32) {
		_ = binary.Write(&t, le, tag)
		_ = binary.Write(&t, le, typ)
		_ = binary.Write(&t, le, count)
		_ = binary.Write(&t, le, value)
	}
	// IFD0 at 8: one entry, GPSInfo, then the next-IFD offset 0.
	const gps = 8 + 2 + 12 + 4
	_ = binary.Write(&t, le, uint16(1))
	entry(0x8825, 4, 1, gps)
	_ = binary.Write(&t, le, uint32(0))
	// The GPS IFD: four entries, then the rationals after it.
	const rationals = gps + 2 + 4*12 + 4
	_ = binary.Write(&t, le, uint16(4))
	entry(1, 2, 2, uint32('N'))
	entry(2, 5, 3, rationals)
	entry(3, 2, 2, uint32('E'))
	entry(4, 5, 3, rationals+24)
	_ = binary.Write(&t, le, uint32(0))
	for _, v := range []uint32{47, 1, 36, 1, 0, 1, 122, 1, 19, 1, 0, 1} {
		_ = binary.Write(&t, le, v)
	}
	body := append([]byte("Exif\x00\x00"), t.Bytes()...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(body)+2))
	return append(seg, body...)
}
