//go:build scenario

package web

import (
	"bytes"
	"encoding/json"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneObject matches a stored attachment object under the home:
// blobs/<version>/file/<2 hex>/<digest>. Named links live under names/ and
// carry the digest as a directory, so they do not match.
var laneObject = regexp.MustCompile(`[\\/]file[\\/][0-9a-f]{2}[\\/]([0-9a-f]{64})$`)

// objects is every stored attachment object under the home, by digest, with
// the number of named links to it.
func (r *laneRun) objects(t *testing.T) (objects map[string]string, links map[string]int) {
	t.Helper()
	objects, links = map[string]string{}, map[string]int{}
	err := filepath.WalkDir(r.home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if m := laneObject.FindStringSubmatch(p); m != nil {
			objects[m[1]] = p
			return nil
		}
		if dir := filepath.Base(filepath.Dir(p)); len(dir) == 64 && filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(p)))) == "names" {
			links[dir]++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the home: %v", err)
	}
	return objects, links
}

// laneDropped is the text file the lane drops on the composer.
const laneDropped = "dropped by the lane\n"

// TestLaneDropAndPasteUpload is DH-S-40's browser half (TC-28, DH-D-UICORE-8):
// on the real dsh web's session page, an image pasted into the composer and a
// file dropped on it go through the host's session.upload route, the image
// through C88's admission; both show as pending attachments, and the host has
// stored each once: two new objects, each with one named link, the image an
// admitted PNG and the file its bytes verbatim, and the chips name exactly
// those objects.
func TestLaneDropAndPasteUpload(t *testing.T) {
	// The attachment store is optional (bundles/optional.yml); a layer mounts
	// it, as a release home that takes uploads does.
	r := startLaneWith(t, "    - id: attach\n      name: storage.attachments\n")
	r.open(t)
	before, _ := r.objects(t)
	r.waitFor(t, "the upload island", `!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload')?.wired)`)

	// Paste an image the page draws, as a screenshot pasted from the clipboard.
	if _, err := scenario.Eval[bool](r.b, `(() => {
  window.lanePasted = undefined;
  const c = document.createElement('canvas');
  c.width = 6; c.height = 4;
  const x = c.getContext('2d');
  x.fillStyle = '#c03'; x.fillRect(0, 0, 6, 4);
  c.toBlob((b) => {
    const d = new DataTransfer();
    d.items.add(new File([b], 'shot.png', { type: 'image/png' }));
    const e = new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true });
    window.lanePasted = !document.querySelector('#composer-text').dispatchEvent(e);
  }, 'image/png');
  return true;
})()`); err != nil {
		t.Fatalf("paste: %v", err)
	}
	r.waitFor(t, "the paste to be taken", `window.lanePasted === true`)
	chips := func(want string) string {
		return `(() => { const ul = document.querySelector('#composer-attachments'); return !!ul && !ul.hidden && [...ul.querySelectorAll('li[data-ref]')].map((li) => li.textContent.trim()).join(',') === '` + want + `' && !document.querySelector('#composer-send').disabled; })()`
	}
	r.waitFor(t, "the pasted image's chip", chips("shot.png"))

	// Drop a file on the composer.
	q, _ := json.Marshal(laneDropped)
	if ok, err := scenario.Eval[bool](r.b, `(() => {
  const d = new DataTransfer();
  d.items.add(new File([`+string(q)+`], 'notes.txt', { type: 'text/plain' }));
  return !document.querySelector('#composer').dispatchEvent(new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true }));
})()`); err != nil || !ok {
		t.Fatalf("the drop was not taken (%v)", err)
	}
	r.waitFor(t, "both chips", chips("shot.png,notes.txt"))

	var refs []string
	s, err := scenario.Eval[string](r.b, `JSON.stringify([...document.querySelectorAll('#composer-attachments li[data-ref]')].map((li) => li.dataset.ref))`)
	if err == nil {
		err = json.Unmarshal([]byte(s), &refs)
	}
	if err != nil {
		t.Fatalf("read the chips' refs: %v", err)
	}

	after, links := r.objects(t)
	var added []string
	for d := range after {
		if _, ok := before[d]; !ok {
			added = append(added, d)
		}
	}
	if len(added) != 2 {
		t.Fatalf("the uploads stored %d new objects %q, want 2", len(added), added)
	}
	var image, file string
	for _, d := range added {
		data, err := os.ReadFile(after[d])
		if err != nil {
			t.Fatal(err)
		}
		if links[d] != 1 {
			t.Errorf("object %s has %d named links, want 1", d, links[d])
		}
		if bytes.Equal(data, []byte(laneDropped)) {
			file = d
			continue
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width != 6 || cfg.Height != 4 {
			t.Errorf("object %s is neither the dropped file nor the admitted 6x4 PNG (%+v, %v)", d, cfg, err)
			continue
		}
		image = d
	}
	if image == "" || file == "" {
		t.Fatalf("stored image %q and file %q, want both", image, file)
	}
	want := []string{"file:" + image, "file:" + file}
	if !slices.Equal(refs, want) {
		t.Errorf("the chips name %q, want %q", refs, want)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
