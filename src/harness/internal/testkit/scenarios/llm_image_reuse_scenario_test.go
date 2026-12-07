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
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
// uploads (POST .../v1/files, multipart/form-data) one file part that is the
// attached image byte for byte, and the vendor answers it with a file
// id; every model request of both turns (POST .../v1/messages, the route's
// Anthropic Messages protocol) references that id and none sends the image
// inline; and every request the proxy records carries one x-api-key, the same on
// each (the route's key), no other credential header and no cookie; a model
// request references the id only through an image block whose source is that
// file (text naming the id does not count). Cleanup deletes each file id the
// home's upload index lists and each id the vendor answered an upload with, then
// the home; when the listing or a deletion fails, the id list is kept in a file
// outside the home and its path logged. Each step has the store scenarios' step
// timeout. The key is never logged: the evidence names its SHA-256 prefix only,
// the key command's output is withheld, other output is logged scrubbed of every
// recorded credential (withheld while none is recorded), and a turn whose output
// holds the key fails.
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
	// Rewrite, not the deprecated Director: the request goes to origin with
	// origin's Host header.
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(r *httputil.ProxyRequest) { r.SetURL(origin); r.Out.Host = origin.Host },
		ModifyResponse: rec.response,
	}
	srv := httptest.NewServer(rec.wrap(proxy))
	t.Cleanup(srv.Close)

	vars := map[string]string{"home": root, "proxy": srv.URL, "image": img.path}
	// step runs one input command. Its output is logged only scrubbed of every
	// credential the proxy recorded; the key command's output, written before any
	// request shows the key, is never logged.
	step := func(what, tmpl string, extra map[string]string, holdsKey bool) {
		t.Helper()
		out, err := storeStep(t, what, expand(tmpl, withVars(vars, extra)))
		secrets := rec.secrets()
		if holdsKey {
			out = llm6Withheld(out)
		} else if llm6Holds(out, secrets) {
			t.Fatalf("%s: the output holds the route's key", what)
		}
		if err != nil {
			t.Fatalf("%s: %s\n%s", what, llm6Scrub(err.Error(), secrets), llm6Scrub(out, secrets))
		}
		t.Logf("evidence: %s:\n%s", what, llm6Scrub(out, secrets))
	}

	t.Cleanup(func() {
		run := func(line string) (string, error) { return shell(t, line) }
		llm6Cleanup(t, root, rec,
			func() (string, error) { return run(expand(uploadsT, vars)) },
			func(id string) (string, error) {
				return run(expand(deleteT, withVars(vars, map[string]string{"id": id})))
			})
	})
	t.Logf("evidence: home before:\n%s", homeListing(t, root))
	step("store the run-time key", keyT, nil, true)
	step("turn 1 with the image", turnT, map[string]string{"turn": "1"}, false)
	first := rec.count()
	step("turn 2 reusing the image", turnT, map[string]string{"turn": "2"}, false)

	ex := rec.all()
	id, errs := llm6Check(ex, first, img.data)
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
	// ContentType is the request's Content-Type header (an upload's multipart
	// boundary).
	ContentType string
	Cookie      bool
	Body        []byte
	Status      int
	Response    []byte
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
// turn 1 and the rest in turn 2, given the attached image's bytes; it returns the
// uploaded file's id. One upload, whose multipart file part is the attached
// image byte for byte, answered with an id (an upload of any other content yields
// no id); each turn has a model request; every model request references the id
// and none carries the image inline; every request carries the same x-api-key,
// no other credential header and no cookie.
func llm6Check(ex []llm6Exchange, first int, img []byte) (string, []string) {
	var errs []string
	var id string
	inline := base64.StdEncoding.EncodeToString(img)
	uploads := 0
	for _, e := range ex {
		if !e.llm6Upload() {
			continue
		}
		uploads++
		var ans struct {
			ID string `json:"id"`
		}
		if err := llm6UploadHolds(e, img); err != nil {
			errs = append(errs, fmt.Sprintf("upload %s is not the attached image: %v", e.Path, err))
		} else if e.Status/100 != 2 || json.Unmarshal(e.Response, &ans) != nil || ans.ID == "" {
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
			refs, perr := llm6ImageRefs(e.Body, id)
			switch {
			case perr != nil:
				errs = append(errs, fmt.Sprintf("turn %d: model request %s is not a JSON body: %v", turn+1, e.Path, perr))
			case id == "" || refs.file == 0:
				errs = append(errs, fmt.Sprintf("turn %d: model request %s has no image block whose source is file id %q", turn+1, e.Path, id))
			}
			if refs.other > 0 {
				errs = append(errs, fmt.Sprintf("turn %d: model request %s has an image block naming a file other than %q", turn+1, e.Path, id))
			}
			if refs.inline > 0 || bytes.Contains(e.Body, []byte(inline)) {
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

// llm6UploadHolds is nil when e, an upload, is a multipart/form-data body with
// exactly one file part (a part with a filename) and that part is img byte for
// byte; otherwise it says what the upload carried instead, by size and SHA-256
// prefix.
func llm6UploadHolds(e llm6Exchange, img []byte) error {
	mt, params, err := mime.ParseMediaType(e.ContentType)
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		return fmt.Errorf("content type %q is not multipart/form-data with a boundary", e.ContentType)
	}
	r := multipart.NewReader(bytes.NewReader(e.Body), params["boundary"])
	var files [][]byte
	for {
		p, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading the multipart body: %v", err)
		}
		if p.FileName() == "" {
			continue
		}
		b, err := io.ReadAll(p)
		if err != nil {
			return fmt.Errorf("reading file part %q: %v", p.FileName(), err)
		}
		files = append(files, b)
	}
	if len(files) != 1 {
		return fmt.Errorf("%d file parts; want one", len(files))
	}
	if !bytes.Equal(files[0], img) {
		got, want := sha256.Sum256(files[0]), sha256.Sum256(img)
		return fmt.Errorf("its file part is %d bytes, sha256 %s; the attached image is %d bytes, sha256 %s",
			len(files[0]), hex.EncodeToString(got[:])[:12], len(img), hex.EncodeToString(want[:])[:12])
	}
	return nil
}

// llm6Refs counts the image blocks of a model request by their source: a file
// source naming the upload's id, a file source naming another id, and any
// other source (base64 or URL), which sends the image without the upload.
type llm6Refs struct{ file, other, inline int }

// llm6ImageRefs parses body, an Anthropic Messages request, and counts its image
// blocks ({"type":"image","source":{...}}) wherever they sit (messages, nested
// tool results, system). An id mentioned in text is not an image reference.
func llm6ImageRefs(body []byte, id string) (llm6Refs, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return llm6Refs{}, err
	}
	var r llm6Refs
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["type"] == "image" {
				src, _ := x["source"].(map[string]any)
				switch fid, _ := src["file_id"].(string); {
				case src["type"] == "file" && id != "" && fid == id:
					r.file++
				case src["type"] == "file":
					r.other++
				default:
					r.inline++
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(v)
	return r, nil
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
		r.ex = append(r.ex, llm6Exchange{Method: req.Method, Path: req.URL.Path, Key: req.Header.Get("x-api-key"), Authorization: req.Header.Get("Authorization"), ContentType: req.Header.Get("Content-Type"), Cookie: req.Header.Get("Cookie") != "", Body: body})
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

// secrets are every credential value the proxy saw (x-api-key and Authorization):
// the values no logged output may hold.
func (r *llm6Recorder) secrets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s []string
	for _, e := range r.ex {
		for _, v := range []string{e.Key, e.Authorization} {
			if v != "" && !slices.Contains(s, v) {
				s = append(s, v)
			}
		}
	}
	return s
}

// uploaded are the file ids the vendor answered successful uploads with, known
// whether or not the home's upload index can be listed later.
func (r *llm6Recorder) uploaded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for _, e := range r.ex {
		var ans struct {
			ID string `json:"id"`
		}
		if e.llm6Upload() && e.Status/100 == 2 && json.Unmarshal(e.Response, &ans) == nil && ans.ID != "" && !slices.Contains(ids, ans.ID) {
			ids = append(ids, ans.ID)
		}
	}
	return ids
}

// llm6Holds reports whether out holds any of secrets.
func llm6Holds(out string, secrets []string) bool {
	return slices.ContainsFunc(secrets, func(s string) bool { return strings.Contains(out, s) })
}

// llm6Scrub is out with every secret replaced by a marker. With no secret known
// to scrub against, a non-empty out is withheld whole: it may echo a key no
// request has shown yet.
func llm6Scrub(out string, secrets []string) string {
	if len(secrets) == 0 {
		return llm6Withheld(out)
	}
	for _, s := range secrets {
		out = strings.ReplaceAll(out, s, "[credential withheld]")
	}
	return out
}

// llm6Withheld stands in for output that is never logged.
func llm6Withheld(out string) string {
	if out == "" {
		return ""
	}
	return fmt.Sprintf("(%d bytes of output withheld: they may hold the key)", len(out))
}

// llm6Image is a small PNG written outside the home, and its bytes.
type llm6ImageFile struct {
	path string
	data []byte
}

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
	return llm6ImageFile{path: p, data: b.Bytes()}
}

// llm6Cleanup deletes each vendor file id known: those the upload index lists
// and those the vendor answered uploads with, so a failed listing loses none.
// When the listing or a deletion fails, the ids are kept in a file outside the
// home, whose path is logged, so the files left at the vendor can still be
// deleted. Command output is logged only scrubbed of the recorded credentials.
func llm6Cleanup(t *testing.T, root string, rec *llm6Recorder, list func() (string, error), del func(id string) (string, error)) {
	ids, errs := llm6Sweep(rec.uploaded(), rec.secrets(), list, del)
	for _, e := range errs {
		t.Error(e)
	}
	t.Logf("evidence: cleanup: vendor file ids %q", ids)
	if len(errs) > 0 {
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

// llm6Sweep deletes recorded and every id list prints (file=<id> lines), each
// once, and returns the ids and what failed, scrubbed of secrets.
func llm6Sweep(recorded, secrets []string, list func() (string, error), del func(id string) (string, error)) ([]string, []string) {
	ids := slices.Clone(recorded)
	var errs []string
	out, err := list()
	if err != nil {
		errs = append(errs, fmt.Sprintf("cleanup: listing the upload index: %s\n%s", llm6Scrub(err.Error(), secrets), llm6Scrub(out, secrets)))
	}
	for _, m := range llm6FileLine.FindAllStringSubmatch(out, -1) {
		if !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	for _, id := range ids {
		if dout, derr := del(id); derr != nil {
			errs = append(errs, fmt.Sprintf("cleanup: deleting vendor file %s: %s\n%s", id, llm6Scrub(derr.Error(), secrets), llm6Scrub(dout, secrets)))
		}
	}
	return ids, errs
}
