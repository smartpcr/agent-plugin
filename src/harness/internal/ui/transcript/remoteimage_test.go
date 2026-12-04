package transcript_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
)

// A model message with remote images draws no <img> at all: the sanitizer
// leaves each image's alt text and a numbered marker, and a slot per image
// shows its full address and a load button (TC-30 gate half, golden). The
// click posts the message's seq and the image's number; the host reads the
// address from the committed event, fetches it once and answers the slot with
// an <img> on its own origin, whose bytes it then serves. A picture that is not
// raster, SVG among them, a failed fetch and a number or seq that names no
// remote image are refused, and none draws an <img>.
func TestRemoteImageWaitsForAClick(t *testing.T) {
	h := assemble(t, false)
	h.message(t, "See ![chart](https://img.example/c.png \"Chart\"), ![logo](http://img.example/l.svg) and ![gone](https://img.example/404.png).\n\n```\n![code](https://img.example/code.png)\n```")
	svc := h.tailSvc(new([]string))
	env := ui.Req{Lang: "en", FormToken: "form-p1"}
	p, err := svc.Page(ctxBG, env, "s1")
	if err != nil {
		t.Fatal(err)
	}
	page := p.Main.String()
	golden.Assert(t, "remoteimage", strings.ReplaceAll(page, "</figure>", "</figure>\n"))
	if strings.Contains(page, "<img") {
		t.Fatalf("the page draws an <img> before any click:\n%s", page)
	}
	for _, want := range []string{`<span class="image-ref">[1]</span>`, `<code class="ri-address">https://img.example/c.png</code>`, `<input type="hidden" name="n" value="3">`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	if strings.Contains(page, `value="4"`) || strings.Count(page, `class="ri-slot"`) != 3 {
		t.Errorf("want three slots, the image in code none:\n%s", page)
	}

	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 64)...)
	answers := map[string][]byte{"https://img.example/c.png": png, "http://img.example/l.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)}
	var asked []string
	fetch := func(_ context.Context, addr string, _ int64) (int, []byte, error) {
		asked = append(asked, addr)
		if b, ok := answers[addr]; ok {
			return http.StatusOK, b, nil
		}
		return http.StatusNotFound, nil, nil
	}
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return tailPeer{}, true },
		Resolver: access.Stores{Sessions: h.q}})
	var logged []string
	if _, err := routes.Handle(testkit.Tree(t), remoteimage.Routes(remoteimage.Deps{
		Message: func(ctx context.Context, sid session.ID, seq event.Seq) (string, error) {
			if seq == 50 {
				return "", errors.New("store unreadable")
			}
			return svc.AssistantText(ctx, sid, seq)
		},
		Fetch: func() (remoteimage.Fetch, bool) { return fetch, true },
		Log:   func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) },
	})...); err != nil {
		t.Fatal(err)
	}
	click := func(seq, n string) *httptest.ResponseRecorder {
		form := url.Values{web.TokenField: {"form-p1"}, "seq": {seq}, "n": {n}}
		req := httptest.NewRequest(http.MethodPost, "/sessions/s1/images", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	rec := click("3", "1")
	src := regexp.MustCompile(`<img src="(/sessions/s1/images/[0-9a-f]{32})" alt="https://img.example/c.png" referrerpolicy="no-referrer">`).FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || src == nil || !strings.HasPrefix(rec.Body.String(), `<figure id="ri-3-1" class="ri-slot ri-loaded">`) {
		t.Fatalf("click on image 1: %d %s", rec.Code, rec.Body)
	}
	if again := click("3", "1"); again.Code != http.StatusOK || !strings.Contains(again.Body.String(), src[1]) || len(asked) != 1 {
		t.Errorf("a second click fetched again or drew another image: %v %s", asked, again.Body)
	}
	get := httptest.NewRecorder()
	routes.ServeHTTP(get, httptest.NewRequest(http.MethodGet, src[1], nil))
	if get.Code != http.StatusOK || get.Header().Get("Content-Type") != "image/png" || get.Body.String() != string(png) {
		t.Errorf("GET %s: %d %q", src[1], get.Code, get.Header().Get("Content-Type"))
	}

	for _, c := range [][2]string{{"2", "Not a picture this page shows"}, {"3", "The image could not be loaded."}} {
		n, want := c[0], c[1]
		rec := click("3", n)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) || strings.Contains(rec.Body.String(), "<img") {
			t.Errorf("click on image %s: %d %s, want the slot with %q and no <img>", n, rec.Code, rec.Body, want)
		}
	}
	// No event (99) and a user message (2) name no image: 404, nothing logged.
	// A read that fails is the host's fault: logged, and a 500 that is not a 404.
	for _, c := range [][2]string{{"3", "4"}, {"2", "1"}, {"99", "1"}} {
		if rec := click(c[0], c[1]); rec.Code != http.StatusNotFound {
			t.Errorf("seq %s image %s: %d, want 404", c[0], c[1], rec.Code)
		}
	}
	n := len(logged)
	if rec := click("50", "1"); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), web.CodeInternal) {
		t.Errorf("a failed read: %d %s, want 500 %s", rec.Code, rec.Body, web.CodeInternal)
	}
	if len(logged) != n+1 || !strings.Contains(logged[n], "store unreadable") {
		t.Errorf("the failed read was not logged: %q", logged)
	}
	if want := []string{"https://img.example/c.png", "http://img.example/l.svg", "https://img.example/404.png"}; !slices.Equal(asked, want) {
		t.Errorf("fetched %q, want %q: only the event's own addresses, each once", asked, want)
	}
	miss := httptest.NewRecorder()
	routes.ServeHTTP(miss, httptest.NewRequest(http.MethodGet, "/sessions/s1/images/"+remoteimage.ID("s1", "https://img.example/404.png"), nil))
	if miss.Code != http.StatusNotFound {
		t.Errorf("an image never loaded is served: %d", miss.Code)
	}

	// A body over MaxBytes (the fetcher returns up to the limit it was given)
	// is refused and never enters the cache.
	answers["https://img.example/404.png"] = append(slices.Clone(png), make([]byte, remoteimage.MaxBytes)...)
	if rec := click("3", "3"); !strings.Contains(rec.Body.String(), "Not a picture this page shows") || strings.Contains(rec.Body.String(), "<img") {
		t.Errorf("an oversized image: %d %s", rec.Code, rec.Body)
	}
	big := httptest.NewRecorder()
	routes.ServeHTTP(big, httptest.NewRequest(http.MethodGet, "/sessions/s1/images/"+remoteimage.ID("s1", "https://img.example/404.png"), nil))
	if big.Code != http.StatusNotFound {
		t.Errorf("an oversized image was cached and served: %d", big.Code)
	}
}
