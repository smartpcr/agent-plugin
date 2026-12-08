package product_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// updateChecker is a Checker over f running as 1.0.0, started from a temp
// program file, with the automatic check off.
func updateChecker(t *testing.T, f *updatefeed.Feed) (*update.Checker, string) {
	t.Helper()
	svc := egresstest.New(t, f.Origin()).Service()
	cl, err := svc.Client("update-check", permit.New(t, "update-check", f.Origin()), egress.Options{Label: "product update test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Release(cl) })
	src := update.Source{Base: f.URL(), Client: cl}
	exe := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(exe, []byte("release 1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	img, err := update.OpenImage(exe)
	if err != nil {
		t.Fatal(err)
	}
	return &update.Checker{
		Dial:     func(context.Context, bool) (update.Source, func(), error) { return src, func() {}, nil },
		Verifier: update.Verifier{Root: updatefeed.TrustRoot()}, Running: "1.0.0", Image: img,
		Automatic: func() bool { return false },
	}, exe
}

func withChecker(c *update.Checker) *product.Service {
	return product.New(product.Deps{Status: func() product.Status { return product.Status{Release: "1.0.0"} },
		Update: func() *update.Checker { return c }})
}

// DH-T-WEBAPP-15 / DH-D-WEBAPP-10: with the automatic check off, /about says
// so and offers "check now"; the owner's check fetches the manifest and its
// signature only, answers the section, and the verified result becomes a row
// in #product-status, which an open page redraws without a reload.
func TestCheckNowShowsTheVerifiedResult(t *testing.T) {
	f := updatefeed.New(t, updatefeed.Options{Version: "1.2.0"})
	c, _ := updateChecker(t, f)
	s := withChecker(c)
	srv := serve(t, own, s)
	_, about := get(t, srv, own, http.MethodGet, product.AboutPath, "", nil)
	for _, w := range []string{`id="about-update"`, `data-update-auto="off"`, `hx-post="` + product.UpdateCheckPath + `"`, `value="` + own.FormToken() + `"`, "Check now"} {
		if !strings.Contains(about, w) {
			t.Errorf("/about lacks %q: %s", w, about)
		}
	}
	if strings.Contains(about, `data-product-row="update`) || len(f.Requests()) != 0 {
		t.Fatalf("a row or a request before any check: %v %s", f.Requests(), about)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := watching{ctx: ctx, drawn: make(chan string, 4)}
	if err := s.Source().Open(w); err != nil {
		t.Fatal(err)
	}
	if first := <-w.drawn; strings.Contains(first, `data-product-row="update`) {
		t.Fatalf("first draw has an update row: %s", first)
	}

	code, b := get(t, srv, own, http.MethodPost, product.UpdateCheckPath, "", url.Values{})
	if code != http.StatusOK || !strings.Contains(b, `id="about-update"`) || strings.Contains(b, `data-update-result="failed"`) {
		t.Fatalf("check now = %d %s", code, b)
	}
	if got := f.Requests(); !slices.Equal(got, []string{update.ManifestFile, update.ManifestSigFile}) {
		t.Fatalf("check now requested %q, want the manifest and its signature only", got)
	}
	select {
	case d := <-w.drawn:
		if !strings.Contains(d, `data-product-row="update-available"`) || !strings.Contains(d, "dsh 1.2.0 is available") || !strings.Contains(d, "dsh update") {
			t.Fatalf("the redraw lacks the verified result: %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the open page was not redrawn after the check")
	}
	h, err := s.Notice(context.Background(), ui.Req{Lang: "zh"})
	if err != nil || !strings.Contains(h.String(), "dsh 1.2.0 已发布") {
		t.Errorf("zh notice = %s, %v", h, err)
	}
}

// A refused manifest is said in the section and never becomes a notice row.
func TestCheckNowRefusedIsNoNotice(t *testing.T) {
	for _, v := range []updatefeed.Variant{updatefeed.Tampered, updatefeed.ForeignKey} {
		t.Run(v.String(), func(t *testing.T) {
			c, _ := updateChecker(t, updatefeed.New(t, updatefeed.Options{Version: "1.2.0", Variant: v}))
			s := withChecker(c)
			_, b := get(t, serve(t, own, s), own, http.MethodPost, product.UpdateCheckPath, "", url.Values{})
			if !strings.Contains(b, `data-update-result="failed"`) {
				t.Errorf("a refused check is not said: %s", b)
			}
			if h, _ := s.Notice(context.Background(), ui.Req{Lang: "en"}); strings.Contains(h.String(), `data-product-row="update-available"`) {
				t.Errorf("a refused manifest is a notice: %s", h)
			}
		})
	}
}

// The restart-pending row follows the program file being replaced while the
// host runs, and an unreadable baseline is a row instead of silence.
func TestRestartPendingAndBaselineRows(t *testing.T) {
	c, exe := updateChecker(t, updatefeed.New(t, updatefeed.Options{Version: "1.0.0"}))
	s := withChecker(c)
	if h, _ := s.Notice(context.Background(), ui.Req{Lang: "en"}); strings.Contains(h.String(), "data-product-row") {
		t.Fatalf("rows before any change: %s", h)
	}
	if err := os.WriteFile(exe, []byte("release 1.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.Notice(context.Background(), ui.Req{Lang: "en"}); !strings.Contains(h.String(), `data-product-row="update-restart"`) {
		t.Errorf("no restart row after the program file was replaced: %s", h)
	}
	c.Baseline = os.ErrPermission
	h, _ := s.Notice(context.Background(), ui.Req{Lang: "en"})
	if !strings.Contains(h.String(), `data-product-row="update-baseline"`) || !strings.Contains(h.String(), "permission denied") {
		t.Errorf("no baseline row: %s", h)
	}
}

// "check now" is the owner's, and answers 404 without update.check.
func TestCheckNowIsTheOwnersAndNeedsTheChecker(t *testing.T) {
	f := updatefeed.New(t, updatefeed.Options{})
	c, _ := updateChecker(t, f)
	if code, _ := get(t, serve(t, guest, withChecker(c)), guest, http.MethodPost, product.UpdateCheckPath, "", url.Values{}); code != http.StatusForbidden {
		t.Errorf("guest check now = %d, want 403", code)
	}
	for name, d := range map[string]product.Deps{"no dep": {}, "not mounted": {Update: func() *update.Checker { return nil }}} {
		if code, _ := get(t, serve(t, own, product.New(d)), own, http.MethodPost, product.UpdateCheckPath, "", url.Values{}); code != http.StatusNotFound {
			t.Errorf("%s: check now = %d, want 404", name, code)
		}
	}
	if n := len(f.Requests()); n != 0 {
		t.Errorf("%d requests from refused checks", n)
	}
}

// The section a check-now answers with still says the automatic check is on:
// the result of a check carries what is read now, not only what was fetched.
func TestCheckNowKeepsTheAutomaticState(t *testing.T) {
	c, _ := updateChecker(t, updatefeed.New(t, updatefeed.Options{Version: "1.2.0"}))
	c.Automatic = func() bool { return true }
	_, b := get(t, serve(t, own, withChecker(c)), own, http.MethodPost, product.UpdateCheckPath, "", url.Values{})
	if !strings.Contains(b, `data-update-auto="on"`) || strings.Contains(b, `data-update-auto="off"`) {
		t.Fatalf("check now with the automatic check on: %s", b)
	}
}
