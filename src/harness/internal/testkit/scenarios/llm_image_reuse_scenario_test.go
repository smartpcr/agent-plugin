//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// llm6Route is the API-key route the scenario runs on; DH-ADR-41 withdrew the
// vendor-account route the scenario first named.
const llm6Route = "deepseek-official"

var llm6FileLine = regexp.MustCompile(`(?m)^file=(\S+)\s*$`)

// TestImageIsUploadedOnceOnTheKeyRoute is DH-E-LLM-6 (TC-21, batch 35.7) as
// re-scoped by DH-ADR-41 (step 35.9): images are uploaded once and reused on the
// key route. The account route, its sign-in and its sign-out steps are withdrawn.
// Guarded, on a scratch home and the vendor's real origin behind a recording
// proxy; ordinary package tests do not compile it.
//
// Given a vendor API key stored at run time in the scratch home's secret store,
// one attached image and a recording proxy in front of the vendor's origin, when
// (1) a turn with the image runs on route deepseek-official and (2) a second turn
// of the same session reuses the image, then (llm6Check): exactly one request
// uploads the image (POST .../v1/files), and the vendor answers it with a file
// id; every model request of both turns (POST .../v1/messages, the route's
// Anthropic Messages protocol) references that id and none sends the image
// inline; and every request the proxy records carries one x-api-key, the same on
// each (the route's key), no other credential header and no cookie. Cleanup
// deletes each file id the home's upload index lists, then the home; when a
// deletion fails, the id list is kept
// in a file outside the home and its path logged. Each step has the store
// scenarios' step timeout. The key is never logged: the evidence names its
// SHA-256 prefix only, and a step whose output holds it fails.
//
// Binding: a real vendor key is used here only once open questions
// m4-llm6-guarded-binding and m4-provider-credentials allow it (D-3); until then
// the batch supplies none of the inputs and the scenario fails closed at the
// first.
//
// Inputs are command templates over {home}: KEY stores the run-time key as the
// route's key (the template names where the operator's key comes from, never the
// key), TURN (also {proxy}, {image} and {turn}, 1 or 2) runs one turn on the
// route with the vendor's base URL set to {proxy}, UPLOADS prints file=<id> for
// each id of the home's upload index, and DELETE (also {proxy} and {id}) deletes
// one vendor file; and DSH_SCENARIO_LLM6_ORIGIN, the vendor origin the proxy
// forwards to.
//
//dsh:scenario DH-E-LLM-6
func TestImageIsUploadedOnceOnTheKeyRoute(t *testing.T) {
	root := scenario.Home(t)
	keyT := need(t, "DSH_SCENARIO_LLM6_KEY", "command storing the run-time vendor API key in {home}'s secret store as route "+llm6Route+"'s key (binding m4-llm6-guarded-binding)")
	originV := need(t, "DSH_SCENARIO_LLM6_ORIGIN", "the vendor API origin the recording proxy forwards to")
	turnT := need(t, "DSH_SCENARIO_LLM6_TURN", "command running turn {turn} of one session on {home}, route "+llm6Route+", base URL {proxy}, attaching {image}")
	uploadsT := need(t, "DSH_SCENARIO_LLM6_UPLOADS", "command printing file=<id> for each id in {home}'s upload index")
	deleteT := need(t, "DSH_SCENARIO_LLM6_DELETE", "command deleting vendor file {id} through {proxy} with {home}'s key")
	origin, err := url.Parse(originV)
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		t.Fatalf("DSH_SCENARIO_LLM6_ORIGIN=%q is not an absolute origin: %v", originV, err)
	}

	img := llm6Image(t)
	rec := &llm6Recorder{}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	director := proxy.Director
	proxy.Director = func(r *http.Request) { director(r); r.Host = origin.Host }
	proxy.ModifyResponse = rec.response
	srv := httptest.NewServer(rec.wrap(proxy))
	t.Cleanup(srv.Close)

	vars := map[string]string{"home": root, "proxy": srv.URL, "image": img.path}
	step := func(what, tmpl string, extra map[string]string) string {
		t.Helper()
		out, err := storeStep(t, what, expand(tmpl, withVars(vars, extra)))
		if key := rec.key(); key != "" && strings.Contains(out, key) {
			t.Fatalf("%s: the output holds the route's key", what)
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", what, err, out)
		}
		t.Logf("evidence: %s:\n%s", what, out)
		return out
	}

	t.Cleanup(func() {
		llm6Cleanup(t, root, expand(uploadsT, vars), func(id string) string { return expand(deleteT, withVars(vars, map[string]string{"id": id})) })
	})
	t.Logf("evidence: home before:\n%s", homeListing(t, root))
	step("store the run-time key", keyT, nil)
	step("turn 1 with the image", turnT, map[string]string{"turn": "1"})
	first := rec.count()
	step("turn 2 reusing the image", turnT, map[string]string{"turn": "2"})

	ex := rec.all()
	id, errs := llm6Check(ex, first, img.inline)
	for _, e := range errs {
		t.Error(e)
	}
	sum := sha256.Sum256([]byte(rec.key()))
	t.Logf("evidence: %d requests (%d in turn 1); file id %q; one x-api-key, sha256 %s", len(ex), first, id, hex.EncodeToString(sum[:])[:12])
}

// llm6Exchange is one request the proxy forwarded and what the vendor answered.
type llm6Exchange struct {
	// Key is the x-api-key header, the route's credential; Authorization is
	// any other credential header the request carried.
	Method, Path, Key, Authorization string
	Cookie                           bool
	Body                             []byte
	Status                           int
	Response                         []byte
}

// llm6Upload reports whether e uploads a file (POST .../v1/files).
func (e llm6Exchange) llm6Upload() bool {
	return e.Method == http.MethodPost && strings.HasSuffix(strings.TrimRight(e.Path, "/"), "/v1/files")
}

// llm6Model reports whether e is a model request of the route's Anthropic
// Messages protocol (POST .../v1/messages).
func (e llm6Exchange) llm6Model() bool {
	return e.Method == http.MethodPost && strings.HasSuffix(strings.TrimRight(e.Path, "/"), "/v1/messages")
}

// llm6Check is what is wrong with the recorded exchanges, the first of them in
// turn 1 and the rest in turn 2, given the image's base64 form; it returns the
// uploaded file's id. One upload answered with an id; each turn has a model
// request; every model request references the id and none carries the image
// inline; every request carries the same x-api-key, no other credential header
// and no cookie.
func llm6Check(ex []llm6Exchange, first int, inline string) (string, []string) {
	var errs []string
	var id string
	uploads := 0
	for _, e := range ex {
		if !e.llm6Upload() {
			continue
		}
		uploads++
		var ans struct {
			ID string `json:"id"`
		}
		if e.Status/100 != 2 || json.Unmarshal(e.Response, &ans) != nil || ans.ID == "" {
			errs = append(errs, fmt.Sprintf("upload %s answered %d with no file id", e.Path, e.Status))
		} else if id == "" {
			id = ans.ID
		}
	}
	if uploads != 1 {
		errs = append(errs, fmt.Sprintf("the image was uploaded %d times; want once", uploads))
	}
	for turn, span := range [][]llm6Exchange{ex[:min(first, len(ex))], ex[min(first, len(ex)):]} {
		models := 0
		for _, e := range span {
			if !e.llm6Model() {
				continue
			}
			models++
			if id == "" || !bytes.Contains(e.Body, []byte(id)) {
				errs = append(errs, fmt.Sprintf("turn %d: model request %s does not reference file id %q", turn+1, e.Path, id))
			}
			if inline != "" && bytes.Contains(e.Body, []byte(inline)) {
				errs = append(errs, fmt.Sprintf("turn %d: model request %s sends the image inline", turn+1, e.Path))
			}
		}
		if models == 0 {
			errs = append(errs, fmt.Sprintf("turn %d sent no model request", turn+1))
		}
	}
	var key string
	for _, e := range ex {
		switch {
		case e.Cookie:
			errs = append(errs, fmt.Sprintf("%s %s carries a cookie; the key route sends only its key", e.Method, e.Path))
		case e.Authorization != "":
			errs = append(errs, fmt.Sprintf("%s %s carries an Authorization header; the key route sends only its key", e.Method, e.Path))
		case e.Key == "":
			errs = append(errs, fmt.Sprintf("%s %s carries no x-api-key", e.Method, e.Path))
		case key == "":
			key = e.Key
		case e.Key != key:
			errs = append(errs, fmt.Sprintf("%s %s carries a different credential from the route's key", e.Method, e.Path))
		}
	}
	return id, errs
}

// llm6Recorder records each request the proxy forwards and its answer.
type llm6Recorder struct {
	mu sync.Mutex
	ex []llm6Exchange
}

type llm6Key struct{}

func (r *llm6Recorder) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		r.mu.Lock()
		r.ex = append(r.ex, llm6Exchange{Method: req.Method, Path: req.URL.Path, Key: req.Header.Get("x-api-key"), Authorization: req.Header.Get("Authorization"), Cookie: req.Header.Get("Cookie") != "", Body: body})
		i := len(r.ex) - 1
		r.mu.Unlock()
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), llm6Key{}, i)))
	})
}

func (r *llm6Recorder) response(resp *http.Response) error {
	i, ok := resp.Request.Context().Value(llm6Key{}).(int)
	if !ok {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	r.mu.Lock()
	r.ex[i].Status, r.ex[i].Response = resp.StatusCode, body
	r.mu.Unlock()
	return err
}

func (r *llm6Recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ex)
}

func (r *llm6Recorder) all() []llm6Exchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]llm6Exchange(nil), r.ex...)
}

// key is the first recorded x-api-key: the value a step's output must not hold.
func (r *llm6Recorder) key() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.ex {
		if e.Key != "" {
			return e.Key
		}
	}
	return ""
}

// llm6Image is a small PNG written outside the home, and its base64 form.
type llm6ImageFile struct{ path, inline string }

func llm6Image(t *testing.T) llm6ImageFile {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		m.Set(x, x, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "llm6.png")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return llm6ImageFile{path: p, inline: base64.StdEncoding.EncodeToString(b.Bytes())}
}

// llm6Cleanup deletes each file id the upload index lists. When the listing or
// a deletion fails, the ids are kept in a file outside the home, whose path is
// logged, so the files left at the vendor can still be deleted.
func llm6Cleanup(t *testing.T, root, uploads string, del func(id string) string) {
	out, err := shell(t, uploads)
	var ids []string
	for _, m := range llm6FileLine.FindAllStringSubmatch(out, -1) {
		ids = append(ids, m[1])
	}
	failed := err != nil
	if err != nil {
		t.Errorf("cleanup: listing the upload index: %v", err)
	}
	for _, id := range ids {
		if dout, derr := shell(t, del(id)); derr != nil {
			failed = true
			t.Errorf("cleanup: deleting vendor file %s: %v\n%s", id, derr, dout)
		}
	}
	t.Logf("evidence: cleanup: upload index lists %q", ids)
	if failed {
		f, ferr := os.CreateTemp("", "dsh-llm6-ids-*.txt")
		if ferr != nil {
			t.Errorf("cleanup: keeping the id list %q: %v", ids, ferr)
			return
		}
		_, ferr = f.WriteString(strings.Join(ids, "\n") + "\n")
		if ferr = errors.Join(ferr, f.Close()); ferr != nil {
			t.Errorf("cleanup: keeping the id list %q in %s: %v", ids, f.Name(), ferr)
		}
		t.Logf("evidence: cleanup: id list kept at %s", f.Name())
	}
	t.Logf("evidence: home after (removed at the test's end):\n%s", homeListing(t, root))
}
