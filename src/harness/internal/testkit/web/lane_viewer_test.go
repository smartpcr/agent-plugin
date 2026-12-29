//go:build scenario

package web

import (
	"encoding/json"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneImageOpensAndFileDragsOut is M5-TC-45's browser half (C235,
// DH-D-UICHAT-9) on the real dsh web: an image and a file are staged on the
// composer and sent, and the live transcript draws both in the message's
// gallery. A click on the image opens it modal in the lightbox from its byte
// route; dragging the file carries its absolute byte route; and the image
// dragged onto the composer is staged by reference, storing no object again.
func TestLaneImageOpensAndFileDragsOut(t *testing.T) {
	r := startLaneWith(t, "    - id: attach\n      name: storage.attachments\n", laneText("m1", laneAnswer))
	r.open(t)
	r.waitFor(t, "the upload island", `!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload')?.wired)`)

	chips := func(want string) string {
		return `(() => { const ul = document.querySelector('#composer-attachments'); return !!ul && !ul.hidden && [...ul.querySelectorAll('li[data-ref]')].map((li) => li.textContent.trim()).join(',') === '` + want + `' && !document.querySelector('#composer-send').disabled; })()`
	}
	q, _ := json.Marshal(laneDropped)
	if _, err := scenario.Eval[bool](r.b, `new Promise((resolve) => {
  const c = document.createElement('canvas');
  c.width = 6; c.height = 4;
  c.getContext('2d').fillRect(0, 0, 6, 4);
  c.toBlob((b) => {
    const d = new DataTransfer();
    d.items.add(new File([b], 'shot.png', { type: 'image/png' }));
    d.items.add(new File([`+string(q)+`], 'notes.txt', { type: 'text/plain' }));
    resolve(!document.querySelector('#composer').dispatchEvent(new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true })));
  }, 'image/png');
})`); err != nil {
		t.Fatalf("drop the files: %v", err)
	}
	r.waitFor(t, "both chips", chips("shot.png,notes.txt"))
	r.send(t, "Look at these.")
	r.waitFor(t, "the answer on the live tail", shows(laneAnswer))
	r.waitFor(t, "the turn to end", idle)

	const gallery = `#transcript dsh-filedrag`
	// Scrolled to, as a person does: an island upgrades once it is on screen,
	// and the lazy thumbnail moves the page until it is drawn.
	const thumb = `document.querySelector('` + gallery + ` .fa-thumb')`
	r.waitFor(t, "the message's gallery, its island and its thumbnail", `(`+thumb+`.scrollIntoView({block: 'center'}), document.querySelector('`+gallery+`').wired && `+thumb+`.complete && `+thumb+`.naturalWidth > 0)`)
	ref := func(name string) string {
		t.Helper()
		s, err := scenario.Eval[string](r.b, `document.querySelector('`+gallery+` figure[data-name="`+name+`"]')?.dataset.ref || ''`)
		if err != nil || s == "" {
			t.Fatalf("the gallery draws no %s (%v)", name, err)
		}
		return s
	}
	image, file := ref("shot.png"), ref("notes.txt")
	route := "/sessions/" + laneSession + "/attachments/"

	if err := r.b.Click(gallery + ` a[data-lightbox]`); err != nil {
		t.Fatalf("click the image: %v", err)
	}
	const full = `document.querySelector('#dialogs dialog.fa-lightbox:modal .fa-full')`
	r.waitFor(t, "the image in a modal lightbox", full+`?.complete && `+full+`.naturalWidth === 6 && `+full+`.naturalHeight === 4`)
	src, err := scenario.Eval[string](r.b, `new URL(`+full+`.src).pathname`)
	if err != nil {
		t.Fatal(err)
	}
	if src != route+image {
		t.Errorf("the lightbox draws %q, want the byte route %q", src, route+image)
	}
	if err := r.b.Click(`#dialogs dialog.fa-lightbox form[method="dialog"] button`); err != nil {
		t.Fatalf("close the lightbox: %v", err)
	}
	r.waitFor(t, "the lightbox to close", `!document.querySelector('#dialogs dialog[open]')`)

	drag := func(sel, then string) map[string]string {
		t.Helper()
		got, err := scenario.Eval[map[string]string](r.b, `(() => {
  const d = new DataTransfer();
  document.querySelector('`+gallery+` `+sel+`').dispatchEvent(new DragEvent('dragstart', { dataTransfer: d, bubbles: true, cancelable: true }));
  `+then+`
  return { download: d.getData('DownloadURL'), uri: d.getData('text/uri-list') };
})()`)
		if err != nil {
			t.Fatalf("drag %s: %v", sel, err)
		}
		return got
	}
	want := r.proxy.URL() + route + file
	if got := drag(`a.fa-name[data-drag]`, ``); got["uri"] != want || got["download"] != "application/octet-stream:notes.txt:"+want {
		t.Errorf("the drag carries %q, want the byte route %q", got, want)
	}
	// A name with colons, which message text can choose, stays in the name's
	// field: the drag still carries this page's byte route.
	if _, err := scenario.Eval[string](r.b, `document.querySelector('`+gallery+` figure[data-name="notes.txt"]').dataset.name = 'a:https://x.invalid/b'`); err != nil {
		t.Fatal(err)
	}
	if got := drag(`a.fa-name[data-drag]`, ``); got["download"] != "application/octet-stream:a_https_//x.invalid/b:"+want {
		t.Errorf("a name with colons is dragged as %q, want the byte route %q", got["download"], want)
	}
	if body, err := scenario.Eval[string](r.b, `fetch('`+route+file+`').then((a) => a.text())`); err != nil || body != laneDropped {
		t.Errorf("the dragged byte route answers %q (%v), want %q", body, err, laneDropped)
	}

	before, _ := r.objects(t)
	drag(`a[data-lightbox]`, `document.querySelector('#composer').dispatchEvent(new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true }));`)
	r.waitFor(t, "the image staged by reference", chips("shot.png"))
	if staged, err := scenario.Eval[string](r.b, `document.querySelector('#composer-attachments li[data-ref]').dataset.ref`); err != nil || staged != image {
		t.Errorf("the staged chip names %q (%v), want the dragged image %q", staged, err, image)
	}
	if after, _ := r.objects(t); len(after) != len(before) {
		t.Errorf("staging by reference left %d stored objects, want the %d before it", len(after), len(before))
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
