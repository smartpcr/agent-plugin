//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// Stage 10.4 (implementation-plan.md), image viewer and file drag (M5-TC-45,
// service:chromium, browser lane): session s1's log, in a modernc SQLite store,
// holds one user message carrying an image and a text file uploaded through
// the session's attachment store. host/routes/sessions' own routes serve it:
// session.open draws the page with the real transcript (its user node draws
// the gallery of ui/chat/fileactions) and session.attachment answers the
// bytes. The page is laid out by the real ui/shell with its island loader, the
// filedrag island and the kit's islands (k-dialog among them), and its scripts
// and styles are the host's served assets. Headless Chromium (DSH_BROWSER,
// else the machine's Chrome; browser.Require fails, never skips, without one)
// drives it.

var vapOuterT *testing.T

const (
	vapSession = "s1"
	// The image is wider and taller than the viewport, so fit must shrink it
	// and actual size must overflow the stage.
	vapImageW, vapImageH = 2400, 1600
	vapViewW, vapViewH   = 1000, 800
	vapWait              = 15 * time.Second
)

type vapOwner struct{}

func (vapOwner) ID() string                  { return "p1" }
func (vapOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (vapOwner) Context() context.Context    { return context.Background() }
func (vapOwner) FormToken() string           { return "form-p1" }

type vapState struct {
	srv        *httptest.Server
	b          *browser.Browser
	stop       func()
	image      sessions.Attachment
	file       sessions.Attachment
	fileBytes  []byte
	coldDialog bool
	drag       map[string]string
}

func vapPNG(w, h int) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x += 8 {
		img.Set(x, x*h/w, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	err := png.Encode(&b, img)
	return b.Bytes(), err
}

// transcriptWithImageAndFile builds the host and opens the browser.
func (s *vapState) transcriptWithImageAndFile() error {
	t := vapOuterT
	browser.Require(t)
	bg := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	dir := t.TempDir()
	st, err := sqlite.Open(bg, filepath.Join(dir, "dsh.db"))
	if err != nil {
		return err
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	h, err := session.NewService(root, st, session.Config{}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: vapSession, Cwd: t.TempDir()}})
	if err != nil {
		return err
	}
	t.Cleanup(func() { _ = h.Close(bg) })

	l := home.New(filepath.Join(dir, "home"))
	if err := home.Ensure(l); err != nil {
		return err
	}
	bl, err := blob.New(l)
	if err != nil {
		return err
	}
	as, err := attachments.New(bl, attachments.Config{MaxFileBytes: 16 << 20})
	if err != nil {
		return err
	}
	owners, err := sessions.OpenOwners(bg, st)
	if err != nil {
		return err
	}
	store := sessions.StoreAttachments(as, owners)
	pic, err := vapPNG(vapImageW, vapImageH)
	if err != nil {
		return err
	}
	if s.image, err = store.Save(bg, vapSession, "photo.png", bytes.NewReader(pic)); err != nil {
		return err
	}
	s.fileBytes = []byte("the plan, in plain text\n")
	if s.file, err = store.Save(bg, vapSession, "plan.txt", bytes.NewReader(s.fileBytes)); err != nil {
		return err
	}
	text := fmt.Sprintf("look at these [photo.png](dsh-attachment:%s) [plan.txt](dsh-attachment:%s)", s.image.Ref, s.file.Ref)
	m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	for _, d := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		},
	} {
		dr, err := d()
		if err == nil {
			_, err = h.Append(bg, dr)
		}
		if err != nil {
			return err
		}
	}

	q := query.New(st)
	var origin string
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Origin: func() string { return origin },
		Peer:   func(*http.Request) (listen.Peer, bool) { return vapOwner{}, true }})
	sh := shell.New(shell.WithRoutes(routes))
	d := sessions.Deps{
		Query:       func() (*query.Service, bool) { return q, true },
		Attachments: func() (sessions.Attachments, bool) { return store, true },
	}
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := routes.Scripts(ctx, shell.PageScripts()...); err != nil {
			return err
		}
		if err := sh.Declare(ctx, shell.Region{Name: shell.RegionHead, Kind: shell.List}); err != nil {
			return err
		}
		if err := sh.Contribute(ctx, shell.Contribution{Region: shell.RegionHead, ID: "theme.stylesheet", Order: theme.HeadOrder,
			Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				return theme.Head(rq)
			}}); err != nil {
			return err
		}
		for _, is := range append(menu.Islands(), shell.FiledragIsland()) {
			if err := sh.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, sessions.Routes(d)...)
		return err
	})
	if err != nil {
		return err
	}
	if err := f.Wait(); err != nil {
		return err
	}
	af, err := root.Use(hostassets.Component, cordis.None{})
	if err != nil {
		return err
	}
	if err := af.Wait(); err != nil {
		return err
	}
	routes.SetLayout(sh.Render)
	s.srv = httptest.NewServer(routes)
	t.Cleanup(s.srv.Close)
	origin = s.srv.URL

	bctx, cancel := context.WithCancel(context.Background())
	if s.b, err = browser.New(bctx, filepath.Join(dir, "profile")); err != nil {
		cancel()
		return err
	}
	s.stop = func() { _ = s.b.Close(); cancel() }
	t.Cleanup(s.stop)
	return s.b.SetViewport(vapViewW, vapViewH)
}

// until waits in the page, at most vapWait, for cond (a JavaScript boolean
// expression) to hold: the page re-checks it on every animation frame, so the
// wait ends on the frame that makes it hold, and the one awaited promise
// answers whether it did.
func (s *vapState) until(cond, what string) error {
	js := `new Promise((resolve) => {
		const test = () => { try { return !!(` + cond + `); } catch (e) { return false; } };
		const end = performance.now() + ` + fmt.Sprint(vapWait.Milliseconds()) + `;
		const check = () => {
			if (test()) { resolve(true); return; }
			if (performance.now() > end) { resolve(false); return; }
			requestAnimationFrame(check);
		};
		check();
	})`
	ok, err := browser.Eval[bool](s.b, js)
	if err != nil {
		return fmt.Errorf("%s: waiting on %s: %w", what, cond, err)
	}
	if !ok {
		return fmt.Errorf("%s: %s did not hold within %s", what, cond, vapWait)
	}
	return nil
}

func (s *vapState) opensPage() error {
	if err := s.b.Navigate(s.srv.URL + "/sessions/" + vapSession); err != nil {
		return err
	}
	if err := s.until(`customElements.get('dsh-filedrag') && document.querySelector('dsh-filedrag a[data-lightbox]')`, "the gallery's island"); err != nil {
		return err
	}
	cold, err := browser.Eval[bool](s.b, `!customElements.get('k-dialog') && !document.querySelector('#dialogs > *')`)
	if err != nil {
		return err
	}
	s.coldDialog = cold
	if !cold {
		return fmt.Errorf("the page loaded k-dialog or drew a dialog before the image was clicked; the scenario needs a cold page")
	}
	return nil
}

// clicksImage clicks the thumbnail once it is drawn: it loads lazily and moves
// the page as it takes its size, so an earlier click could land beside it.
func (s *vapState) clicksImage() error {
	const thumb = `document.querySelector('dsh-filedrag a[data-lightbox] .fa-thumb')`
	if err := s.until(thumb+`.complete && `+thumb+`.naturalWidth > 0`, "the thumbnail"); err != nil {
		return err
	}
	return s.b.Click(`dsh-filedrag a[data-lightbox]`)
}

const vapFull = `document.querySelector('#dialogs dialog.fa-lightbox .fa-full')`

func (s *vapState) lightboxModal() error {
	if err := s.until(`document.querySelector('#dialogs dialog.fa-lightbox[open]')`, "the lightbox"); err != nil {
		dbg, _ := browser.Eval[string](s.b, `location.href + " " + document.getElementById('dialogs').innerHTML.slice(0, 300)`)
		return fmt.Errorf("%w\n%s\nconsole: %v", err, dbg, s.b.Evidence().ConsoleErrors)
	}
	if err := s.until(`document.querySelector('#dialogs dialog.fa-lightbox').matches(':modal')`, "the lightbox is modal"); err != nil {
		return err
	}
	src, err := browser.Eval[string](s.b, vapFull+`.getAttribute('src')`)
	if err != nil {
		return err
	}
	if want := "/sessions/" + vapSession + "/attachments/" + s.image.Ref; src != want {
		return fmt.Errorf("the lightbox draws %q, want the byte route %q", src, want)
	}
	return s.until(vapFull+`.complete && `+vapFull+`.naturalWidth === `+fmt.Sprint(vapImageW), "the lightbox image loads")
}

type vapBox struct {
	W, H                 float64
	ScrollW, ClientW     float64
	ScrollH, ClientH     float64
	NaturalW, NaturalH   float64
	ViewportW, ViewportH float64
}

func (s *vapState) box() (vapBox, error) {
	return browser.Eval[vapBox](s.b, `(() => { const i = `+vapFull+`, st = i.closest('.fa-stage'), r = i.getBoundingClientRect();
		return {W: r.width, H: r.height, ScrollW: st.scrollWidth, ClientW: st.clientWidth, ScrollH: st.scrollHeight, ClientH: st.clientHeight,
			NaturalW: i.naturalWidth, NaturalH: i.naturalHeight, ViewportW: innerWidth, ViewportH: innerHeight}; })()`)
}

func (s *vapState) fitWithinViewport() error {
	b, err := s.box()
	if err != nil {
		return err
	}
	if b.W <= 0 || b.H <= 0 || b.W > b.ViewportW || b.H > b.ViewportH {
		return fmt.Errorf("fit draws the image %vx%v in a %vx%v viewport, want it within", b.W, b.H, b.ViewportW, b.ViewportH)
	}
	if r := b.W / b.H; r < 1.45 || r > 1.55 {
		return fmt.Errorf("fit draws the image %vx%v, not at its 3:2 aspect", b.W, b.H)
	}
	if b.ScrollW > b.ClientW || b.ScrollH > b.ClientH {
		return fmt.Errorf("the fit stage scrolls (%v>%v or %v>%v)", b.ScrollW, b.ClientW, b.ScrollH, b.ClientH)
	}
	return nil
}

func (s *vapState) switchesToActual() error {
	return s.b.Click(`#dialogs dialog.fa-lightbox button[data-view-set="actual"]`)
}

func (s *vapState) actualPixels() error {
	if err := s.until(`document.querySelector('#dialogs .fa-stage').dataset.view === 'actual'`, "the actual view"); err != nil {
		return err
	}
	b, err := s.box()
	if err != nil {
		return err
	}
	if b.W != b.NaturalW || b.H != b.NaturalH {
		return fmt.Errorf("actual size draws the image %vx%v, want its %vx%v pixels", b.W, b.H, b.NaturalW, b.NaturalH)
	}
	if b.ClientW > b.ViewportW || b.ScrollW <= b.ClientW || b.ScrollH <= b.ClientH {
		return fmt.Errorf("the actual stage is %vx%v of %vx%v in a %vx%v viewport, want it bounded and scrolling",
			b.ClientW, b.ClientH, b.ScrollW, b.ScrollH, b.ViewportW, b.ViewportH)
	}
	return nil
}

func (s *vapState) dragsFile() error {
	got, err := browser.Eval[map[string]string](s.b, `(() => {
		const el = document.querySelector('dsh-filedrag a.fa-name[data-drag]');
		const dt = new DataTransfer();
		el.dispatchEvent(new DragEvent('dragstart', {bubbles: true, cancelable: true, dataTransfer: dt}));
		return {download: dt.getData('DownloadURL'), uri: dt.getData('text/uri-list'), text: dt.getData('text/plain'),
			ref: dt.getData('application/x-dsh-attachment')};
	})()`)
	s.drag = got
	return err
}

func (s *vapState) dragCarriesByteRoute() error {
	want := s.srv.URL + "/sessions/" + vapSession + "/attachments/" + s.file.Ref
	if got := s.drag["download"]; got != "application/octet-stream:plan.txt:"+want {
		return fmt.Errorf("DownloadURL = %q, want application/octet-stream:plan.txt:%s", got, want)
	}
	if s.drag["uri"] != want || s.drag["text"] != want {
		return fmt.Errorf("drag data %v, want the byte route %s as uri-list and text", s.drag, want)
	}
	var ref struct{ Ref, Name string }
	if err := json.Unmarshal([]byte(s.drag["ref"]), &ref); err != nil || ref.Ref != s.file.Ref || ref.Name != "plan.txt" {
		return fmt.Errorf("the composer reference %q, want ref %s named plan.txt (%v)", s.drag["ref"], s.file.Ref, err)
	}
	return nil
}

// copiesImage presses the image's copy button with the page's clipboard
// writer recorded: the island hands it one ClipboardItem.
func (s *vapState) copiesImage() error {
	_, err := browser.Eval[bool](s.b, `(() => {
		window.__copied = new Promise((resolve) => {
			navigator.clipboard.write = (items) => { resolve(items); return Promise.resolve(); };
			navigator.clipboard.writeText = (text) => { resolve(text); return Promise.resolve(); };
		});
		document.querySelector('dsh-filedrag figure:has([data-lightbox]) button.fa-copy').click();
		return true;
	})()`)
	return err
}

// clipboardHoldsPNG reads what the copy wrote: one image/png item whose blob
// draws at the image's own pixels.
func (s *vapState) clipboardHoldsPNG() error {
	got, err := browser.Eval[map[string]any](s.b, `window.__copied.then(async (items) => {
		if (!Array.isArray(items) || items.length !== 1) { return {kind: typeof items, text: String(items)}; }
		const blob = await items[0].getType('image/png');
		const bmp = await createImageBitmap(blob);
		return {kind: 'item', types: items[0].types.join(','), type: blob.type, w: bmp.width, h: bmp.height};
	})`)
	if err != nil {
		return err
	}
	if got["kind"] != "item" || got["types"] != "image/png" || got["type"] != "image/png" ||
		got["w"] != float64(vapImageW) || got["h"] != float64(vapImageH) {
		return fmt.Errorf("the copy wrote %v, want one image/png item of %dx%d", got, vapImageW, vapImageH)
	}
	return s.copyFeedback()
}

// copyFeedback checks what the page says beside the button for each outcome of
// an image copy: the image, its link where the browser refuses the image, and
// neither.
func (s *vapState) copyFeedback() error {
	got, err := browser.Eval[[]string](s.b, `(async () => {
		const fig = document.querySelector('dsh-filedrag figure:has([data-lightbox])');
		const status = fig.querySelector('.fa-status');
		const press = (image, text) => new Promise((resolve) => {
			navigator.clipboard.write = image;
			navigator.clipboard.writeText = text;
			const seen = new MutationObserver(() => {
				if (status.textContent) { seen.disconnect(); resolve(status.textContent); }
			});
			seen.observe(status, {childList: true, characterData: true, subtree: true});
			fig.querySelector('button.fa-copy').click();
		});
		const yes = () => Promise.resolve();
		const no = () => Promise.reject(new Error('refused'));
		return [fig.querySelector('button.fa-copy').textContent, await press(yes, yes), await press(no, yes), await press(no, no)];
	})()`)
	if err != nil {
		return err
	}
	want := []string{"Copy image", "Image copied", "Could not copy the image; its link is copied", "Could not copy"}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the image's copy button and its feedback read %q, want %q", got, want)
	}
	return nil
}

func (s *vapState) byteRouteAnswers() error {
	res, err := http.Get(strings.SplitN(s.drag["uri"], "?", 2)[0])
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, s.fileBytes) {
		return fmt.Errorf("the dragged URL answered %d %q, want 200 with the file's bytes", res.StatusCode, body)
	}
	if fails := s.b.Evidence(); len(fails.Violations) != 0 {
		raw, _ := json.Marshal(fails.Violations)
		return fmt.Errorf("the page reported violations: %s", raw)
	}
	return nil
}

func InitializeScenario_viewer_and_preview(ctx *godog.ScenarioContext) {
	s := &vapState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = vapState{}
		return c, nil
	})
	ctx.Step(`^the browser lane and a transcript with one image and one file$`, s.transcriptWithImageAndFile)
	ctx.Step(`^the user opens the session page with no dialog loaded$`, s.opensPage)
	ctx.Step(`^the user clicks the image$`, s.clicksImage)
	ctx.Step(`^the lightbox shows the image modal$`, s.lightboxModal)
	ctx.Step(`^the fit view draws the image within the viewport$`, s.fitWithinViewport)
	ctx.Step(`^the user switches the lightbox to actual size$`, s.switchesToActual)
	ctx.Step(`^the image is drawn at its own pixels and the stage scrolls$`, s.actualPixels)
	ctx.Step(`^the user drags the file$`, s.dragsFile)
	ctx.Step(`^the drag carries the file's byte route URL$`, s.dragCarriesByteRoute)
	ctx.Step(`^the byte route answers the file's bytes$`, s.byteRouteAnswers)
	ctx.Step(`^the user copies the image$`, s.copiesImage)
	ctx.Step(`^the clipboard holds the image as PNG$`, s.clipboardHoldsPNG)
}

func TestE2E_viewer_and_preview(t *testing.T) {
	vapOuterT = t
	suite := godog.TestSuite{
		Name:                "viewer_and_preview",
		ScenarioInitializer: InitializeScenario_viewer_and_preview,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"viewer_and_preview.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
