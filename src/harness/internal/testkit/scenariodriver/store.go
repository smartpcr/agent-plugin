//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// StoreKind is the lease kind the driver's own store opens record.
const StoreKind = "scenario-driver"

// LargeEvents is the size of the session large writes (DH-E-STORE-6).
const LargeEvents = 10_000

// WorkerChunk is the delete worker's chunk: LargeEvents/WorkerChunk chunks, so
// an interrupted deletion leaves most of the session behind.
const WorkerChunk = 100

// The two seeded images are distinct one-pixel PNGs, so they are two objects.
var seedImages = [][]byte{pngPixel(0x00), pngPixel(0xff)}

func openStore(ctx context.Context, root string, opts ...sqlite.Option) (*sqlite.Store, error) {
	l := home.New(root)
	if err := home.Ensure(l); err != nil {
		return nil, err
	}
	return sqlite.OpenHome(ctx, l, append([]sqlite.Option{sqlite.WithKind(StoreKind)}, opts...)...)
}

// ownedRefusal turns the store's session/owned into a Refusal naming the holder.
func ownedRefusal(err error) error {
	if errors.Is(err, store.ErrOwned) {
		return Refusef(string(store.CodeOwned), "%v", err)
	}
	return err
}

// Seed adds the STORE-6 fixture to session id, which no host holds: two image
// attachments, each answered in its own tool result, and one spilled tool
// result. The images are stored by storage/attachments (named links under
// blobs/v1/names) and the spill file by storage/spill/local.
func Seed(ctx context.Context, root, id string) error {
	l := home.New(root)
	blobs, err := blob.New(l)
	if err != nil {
		return err
	}
	att, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		return err
	}
	sp, err := local.New(l, local.Config{})
	if err != nil {
		return err
	}
	var results []event.ToolResultPayload
	for i, png := range seedImages {
		fr, err := att.SaveFile(ctx, fmt.Sprintf("seed-%d.png", i+1), bytes.NewReader(png))
		if err != nil {
			return err
		}
		callID := fmt.Sprintf("call_seed_image_%d", i+1)
		msg, err := vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock(callID, false,
			vocab.ImagePart("image/png", fr.Ref.String()), vocab.TextPart(fmt.Sprintf("image %d attached", i+1))))
		if err != nil {
			return err
		}
		results = append(results, event.ToolResultPayload{Message: msg, CallID: callID})
	}
	spilled, err := spilledResult(ctx, sp, id, "call_seed_spill")
	if err != nil {
		return err
	}
	results = append(results, spilled)

	s, err := openStore(ctx, root)
	if err != nil {
		return err
	}
	defer s.Close(context.WithoutCancel(ctx))
	w, err := s.OpenWrite(ctx, id, store.OpenOptions{})
	if err != nil {
		return ownedRefusal(err)
	}
	sum, err := s.Stat(ctx, id)
	if err != nil {
		_ = w.Close(ctx)
		return err
	}
	var recs []event.Record
	for _, r := range results {
		pair, err := callAndResult(sum.NextSeq+event.Seq(len(recs)), r)
		if err != nil {
			_ = w.Close(ctx)
			return err
		}
		recs = append(recs, pair...)
	}
	if err := w.Append(ctx, store.Batch{First: sum.NextSeq, Records: recs}); err != nil {
		_ = w.Close(ctx)
		return err
	}
	return w.Close(ctx)
}

// spilledResult saves a tool output longer than its head through sp for owner
// and is the tool result citing it.
func spilledResult(ctx context.Context, sp spill.Store, owner, callID string) (event.ToolResultPayload, error) {
	text := []byte(strings.Repeat("spilled tool output line\n", 2048))
	head, ref, err := spill.Save(ctx, sp, owner, "out.txt", text, 64)
	if err != nil {
		return event.ToolResultPayload{}, err
	}
	msg, err := vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock(callID, false, vocab.TextPart(string(head))))
	if err != nil {
		return event.ToolResultPayload{}, err
	}
	return event.ToolResultPayload{Message: msg, CallID: callID, Spill: ref}, nil
}

// callAndResult is the tool/call and tool/result pair of r at seq and seq+1.
func callAndResult(seq event.Seq, r event.ToolResultPayload) ([]event.Record, error) {
	now := time.Now().UnixMilli()
	cd, err := event.ToolCall.Draft(event.ToolCallPayload{CallID: r.CallID, Name: "seed", Arguments: "{}"})
	if err != nil {
		return nil, err
	}
	rd, err := event.ToolResult.Draft(event.Append(), r)
	if err != nil {
		return nil, err
	}
	c, err := cd.Stamp(seq, now)
	if err != nil {
		return nil, err
	}
	res, err := rd.Stamp(seq+1, now)
	if err != nil {
		return nil, err
	}
	return []event.Record{c, res}, nil
}

// newSessionID is a store session id: "ses_" and 32 hex digits.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "ses_" + hex.EncodeToString(b[:])
}

// Fork forks id through its first image's tool result, so the fork shares the
// first image and not the second; it returns the fork's id.
func Fork(ctx context.Context, root, id string) (string, error) {
	recs, err := readLog(ctx, root, id)
	if err != nil {
		return "", err
	}
	through, found := event.Seq(0), false
	for _, r := range recs {
		if r.Type == event.ToolResult.Name() && len(imageRefs(r)) > 0 {
			through, found = r.Seq, true
			break
		}
	}
	if !found {
		if len(recs) == 0 {
			return "", Refusef("driver/empty", "session %s has no events to fork", id)
		}
		through = recs[len(recs)-1].Seq
	}
	s, err := openStore(ctx, root)
	if err != nil {
		return "", err
	}
	defer s.Close(context.WithoutCancel(ctx))
	fid := newSessionID()
	w, err := s.Create(ctx, store.Header{ID: fid, CreatedAt: time.Now().UTC()}, store.CreateOptions{ForkOf: &store.ForkOf{ID: id, Through: through}})
	if err != nil {
		return "", ownedRefusal(err)
	}
	return fid, w.Close(ctx)
}

func readLog(ctx context.Context, root, id string) ([]event.Record, error) {
	s, err := openStore(ctx, root)
	if err != nil {
		return nil, err
	}
	defer s.Close(context.WithoutCancel(ctx))
	r, err := s.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	defer r.Close(ctx)
	return r.Read(ctx, 0, 0, store.ReadOptions{})
}

// imageRefs are the image references of a record that carries a message: its
// image blocks (a prompt's attachments) and its tool results' image parts.
func imageRefs(r event.Record) []string {
	var p struct {
		Message *vocab.Message `json:"message"`
	}
	if json.Unmarshal([]byte(r.Payload), &p) != nil || p.Message == nil {
		return nil
	}
	var refs []string
	for _, b := range p.Message.Blocks() {
		if b.Image != nil {
			refs = append(refs, b.Image.Ref)
		}
		if b.ToolResult == nil {
			continue
		}
		for _, part := range b.ToolResult.Parts {
			if part.Image != nil {
				refs = append(refs, part.Image.Ref)
			}
		}
	}
	return refs
}

// Images are the absolute paths of the image objects session id references,
// each once, in log order.
func Images(ctx context.Context, root, id string) ([]string, error) {
	recs, err := readLog(ctx, root, id)
	if err != nil {
		return nil, err
	}
	blobs, err := blob.New(home.New(root))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, r := range recs {
		for _, ref := range imageRefs(r) {
			kind, digest, ok := strings.Cut(ref, ":")
			if !ok {
				continue
			}
			p, ok := blobs.Path(blob.Ref{Kind: blob.Kind(kind), Digest: digest})
			if ok && !seen[p] {
				seen[p] = true
				abs, _ := filepath.Abs(p)
				paths = append(paths, abs)
			}
		}
	}
	return paths, nil
}

// Large creates a session of LargeEvents events, tool call and result pairs, one
// result spilled; it returns its id.
func Large(ctx context.Context, root string) (string, error) {
	sp, err := local.New(home.New(root), local.Config{})
	if err != nil {
		return "", err
	}
	s, err := openStore(ctx, root)
	if err != nil {
		return "", err
	}
	defer s.Close(context.WithoutCancel(ctx))
	id := newSessionID()
	cwd, _ := os.Getwd()
	w, err := s.Create(ctx, store.Header{ID: id, CreatedAt: time.Now().UTC(), Cwd: cwd}, store.CreateOptions{})
	if err != nil {
		return "", err
	}
	const batch = 500
	var recs []event.Record
	for seq := event.Seq(0); seq < LargeEvents; seq += 2 {
		callID := fmt.Sprintf("call_large_%d", seq/2)
		var r event.ToolResultPayload
		if seq == 0 {
			r, err = spilledResult(ctx, sp, id, callID)
		} else {
			var msg vocab.Message
			msg, err = vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock(callID, false, vocab.TextPart("ok")))
			r = event.ToolResultPayload{Message: msg, CallID: callID}
		}
		if err != nil {
			_ = w.Close(ctx)
			return "", err
		}
		pair, err := callAndResult(seq, r)
		if err != nil {
			_ = w.Close(ctx)
			return "", err
		}
		recs = append(recs, pair...)
		if len(recs) >= batch || seq+2 >= LargeEvents {
			if err := w.Append(ctx, store.Batch{First: recs[0].Seq, Records: recs}); err != nil {
				_ = w.Close(ctx)
				return "", err
			}
			recs = nil
		}
	}
	return id, w.Close(ctx)
}

// Delete deletes session id of root; a held session is refused with session/owned.
func Delete(ctx context.Context, root, id string, opts ...sqlite.Option) error {
	s, err := openStore(ctx, root, opts...)
	if err != nil {
		return err
	}
	defer s.Close(context.WithoutCancel(ctx))
	return ownedRefusal(s.Delete(ctx, id, store.DeleteOptions{}))
}

// Progress is the file a delete worker writes once its first chunk committed:
// {home}.driver/delete-<session>.json.
type Progress struct {
	Session string `json:"session"`
	Pid     int    `json:"pid"`
	// PidStart is Pid's start identity (subprocess.PidStart), so Kill never ends
	// another process that reused the pid.
	PidStart string `json:"pidStart,omitempty"`
	Deleted  int64  `json:"deleted"`
}

func progressPath(root, id string) string {
	return filepath.Join(StateDir(root), "delete-"+id+".json")
}

// DeleteBegin starts a delete worker (this program's delete-worker verb,
// detached so it outlives this command) and returns once the worker reports its
// first committed chunk. The worker then keeps deleting, chunk by chunk, until
// kill ends it.
func DeleteBegin(ctx context.Context, root, id string) (Progress, error) {
	self, err := os.Executable()
	if err != nil {
		return Progress{}, err
	}
	if err := home.EnsurePrivateDir(StateDir(root)); err != nil {
		return Progress{}, err
	}
	_ = os.Remove(progressPath(root, id))
	logf, err := os.OpenFile(filepath.Join(StateDir(root), "delete-"+id+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return Progress{}, err
	}
	defer logf.Close()
	proc, err := subprocess.Start(ctx, subprocess.Spec{
		Argv:   []string{self, "delete-worker", "--home", root, "--session", id},
		Env:    subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
		Stdout: logf, Stderr: logf, Detach: true,
		Launch: sandbox.Trusted("scenario driver: its own delete worker on a scenario home"),
	})
	if err != nil {
		return Progress{}, err
	}
	var p Progress
	wait, cancel := context.WithTimeout(ctx, TurnWait)
	defer cancel()
	err = procwait.Poll(wait, func() bool {
		data, err := readRecord(progressPath(root, id))
		if err == nil && json.Unmarshal(data, &p) == nil {
			return true
		}
		select {
		case <-proc.Exited():
			return true
		default:
			return false
		}
	})
	if err != nil {
		// The worker is detached, so nothing else can stop it: a failed
		// delete-begin must not leave it deleting in the background.
		select {
		case <-proc.Exited():
		default:
			if _, kerr := subprocess.KillPid(proc.Pid(), ""); kerr != nil {
				err = errors.Join(err, kerr)
			}
			select {
			case <-proc.Exited():
			case <-time.After(TurnWait):
				err = errors.Join(err, fmt.Errorf("the delete worker (pid %d) did not exit after kill", proc.Pid()))
			}
		}
		_ = os.Remove(progressPath(root, id))
		return Progress{}, err
	}
	if p.Pid == 0 {
		log, _ := os.ReadFile(logf.Name())
		return Progress{}, fmt.Errorf("the delete worker exited before its first chunk: %s", strings.TrimSpace(string(log)))
	}
	return p, err
}

// ChunkPace is how long the delete worker waits after each committed chunk
// before it deletes the next: LargeEvents/WorkerChunk chunks take about
// 100 x ChunkPace, so a kill sent after delete-begin returns lands mid-delete.
const ChunkPace = 250 * time.Millisecond

// DeleteWorker deletes id in chunks of WorkerChunk and keeps deleting until it
// is killed or the deletion finishes. After every committed chunk it rewrites
// the progress file (delete-begin returns on the first) and waits ChunkPace. A
// progress write that fails ends the deletion with that error (written to the
// worker's log by its caller) rather than deleting on with the record stale.
func DeleteWorker(ctx context.Context, root, id string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var werr error
	restore := sqlite.E2ESetAfterDeleteChunk(func(sid string, deleted int64) {
		if sid != id || werr != nil {
			return
		}
		if werr = writeJSON(progressPath(root, id), Progress{Session: id, Pid: os.Getpid(), PidStart: subprocess.PidStart(os.Getpid()), Deleted: deleted}); werr != nil {
			werr = fmt.Errorf("delete worker progress after %d events: %w", deleted, werr)
			cancel()
			return
		}
		t := time.NewTimer(ChunkPace)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	})
	defer restore()
	err := Delete(ctx, root, id, sqlite.WithDeleteChunk(WorkerChunk))
	if werr != nil {
		return werr
	}
	if err == nil {
		// Finished before any kill: the record names a worker that is gone.
		return os.Remove(progressPath(root, id))
	}
	return err
}

// requestsDir is where serve --replay's llm.replay item writes the body of each
// model request proc's host sends, one NNN.json file a request, numbered in the
// order sent.
func requestsDir(root, proc string) string {
	return filepath.Join(StateDir(root), proc+".replay", "requests")
}

// Requests are the model requests proc's host actually sent, in the order
// sent, one compact JSON document each, read from the capture of proc's serve:
//   - serve --insert llm.testkit-claude-code: the ClaudeRequest records of the
//     recording proxy, every request since the first serve of proc (a restarted
//     serve appends). With session set, only the requests whose client session id
//     session's log records as one of its attempts, so another session's
//     requests are left out; an attempt the host died during, which the log
//     never records, is listed only without session.
//   - serve --replay: the bodies llm.replay wrote. They carry no session, so
//     session does not filter them: every session of proc shares that route.
//
// A proc with neither capture is refused as driver/no-capture rather than
// answered from the log.
func Requests(ctx context.Context, root, proc, session string) ([]string, error) {
	if lines, err := captures(claudeRequestsDir(root, proc)); !errors.Is(err, fs.ErrNotExist) {
		if err != nil || session == "" {
			return lines, err
		}
		sids, err := clientSessions(ctx, root, session)
		if err != nil {
			return nil, err
		}
		return slices.DeleteFunc(lines, func(l string) bool { return !sids[claudeSessionOf(l)] }), nil
	}
	lines, err := captures(requestsDir(root, proc))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Refusef("driver/no-capture", "proc %s records no model requests (serve it with --replay or --insert %s)", proc, ClaudeCodeItem)
	}
	return lines, err
}

// captures are the NNN.json documents of dir in numeric order, compacted.
func captures(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type capture struct {
		n    int
		name string
	}
	var caps []capture
	for _, e := range entries {
		num, ok := strings.CutSuffix(e.Name(), ".json")
		n, err := strconv.Atoi(num)
		if !ok || err != nil || !e.Type().IsRegular() {
			continue
		}
		caps = append(caps, capture{n, e.Name()})
	}
	slices.SortFunc(caps, func(a, b capture) int { return cmp.Compare(a.n, b.n) })
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		data, err := os.ReadFile(filepath.Join(dir, c.name))
		if err != nil {
			return nil, err
		}
		var line bytes.Buffer
		if err := json.Compact(&line, data); err != nil {
			return nil, fmt.Errorf("request capture %s: %w", c.name, err)
		}
		out = append(out, line.String())
	}
	return out, nil
}

// pngPixel is a 1x1 grey PNG of shade v.
func pngPixel(v byte) []byte {
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.Pix[0] = v
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
