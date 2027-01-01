package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

const refValues = "secret://dshtest/values-model"

var (
	toolRecord = regexp.MustCompile(`data-record="(tool:[^"]+)"`)
	valueBody  = regexp.MustCompile(`(?s)<pre class="traj-body">(.*?)</pre>`)
)

// Scenario "Typed values never durable" (DH-D-UIWORK-3): with room for two values
// of a session, the built host has evicted the first of three and shows the others;
// the host started again on the same home has none, and no value is in the home,
// where the log of the three calls is.
func TestTypedValuesAreNeverDurable(t *testing.T) {
	r := &uploadRun{t: t, home: procHome(t)}
	r.log = filepath.Join(r.home, "host.log")
	if err := home.Ensure(home.New(r.home)); err != nil {
		t.Fatal(err)
	}
	calls := make([]string, 3)
	for i := range calls {
		args := fmt.Sprintf(`{"pattern":"typed-step-%d*"}`, i)
		calls[i] = fmt.Sprintf(`{"index":%d,"id":"call_%d","type":"function","function":{"name":"glob","arguments":%q}}`, i, i, args)
	}
	first := model.SSE(`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[`+strings.Join(calls, ",")+`]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`, "[DONE]").Body
	last := model.ChatText("noted").Body
	var asked atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		_, _ = io.Copy(io.Discard, rq.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if asked.Add(1) == 1 {
			_, _ = io.WriteString(w, first)
			return
		}
		_, _ = io.WriteString(w, last)
	}))
	t.Cleanup(provider.Close)
	r.set(refValues, "values-key-of-this-test")
	log, err := json.Marshal(r.log)
	if err != nil {
		t.Fatal(err)
	}
	// The file tools return their content as a value the log does not repeat.
	temphome.UserLayer(t, r.home, fmt.Sprintf(`- insert:
    - id: files
      name: fs.tools
- id: logging
  merge: {destination: file, level: debug, path: %s}
- id: ui.trajectory.values
  merge: {maxResultsPerSession: 2}
%s`, log, model.TwoRouteLayer("sonnet", "local", "m-1", provider.URL+"/v1", refValues)))
	r.start(dshbin.Path(t))

	dir := filepath.Join(r.home, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range calls {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("typed-step-%d.txt", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var ws struct {
		ID string `json:"id"`
	}
	r.send(http.MethodPost, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	r.send(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "route": {"local"}, "model": {"m-1"}, "requestId": {"values"}}, &created)
	r.session = created.Session
	r.send(http.MethodPost, "/sessions/"+url.PathEscape(r.session)+"/prompt", url.Values{"text": {"Find three files."}, "requestId": {"turn-1"}}, nil)

	ctx, cancel := context.WithTimeout(t.Context(), uploadWithin)
	defer cancel()
	// The second request carries the three results, so every call has settled.
	if err := procwait.Poll(ctx, func() bool { return asked.Load() >= 2 }); err != nil {
		r.fatalf("the results did not go back to the model: %v\nhost log:\n%s", err, r.hostLog())
	}
	ids := r.toolRecords()
	before := r.typedValues(ids)
	if !strings.Contains(before[0], "Newer results took its place.") {
		r.errorf("the oldest value is not evicted:\n%s", before[0])
	}
	var values [][]byte
	for i, page := range before[1:] {
		m := valueBody.FindStringSubmatch(page)
		if m == nil {
			r.fatalf("value %d is not live:\n%s", i+1, page)
		}
		var v bytes.Buffer
		if err := json.Compact(&v, []byte(html.UnescapeString(m[1]))); err != nil {
			r.fatalf("value %d is no JSON: %v\n%s", i+1, err, m[1])
		}
		if !strings.Contains(v.String(), fmt.Sprintf("typed-step-%d", i+1)) {
			r.errorf("value %d is of another call: %s", i+1, v.String())
		}
		values = append(values, v.Bytes())
	}

	if err := r.host.end(); err != nil {
		t.Fatal(err)
	}
	r.gone()
	r.start(dshbin.Path(t))
	for i, page := range r.typedValues(r.toolRecords()) {
		if !strings.Contains(page, "Not kept: it lives only while the session runs.") || valueBody.MatchString(page) {
			r.errorf("value %d is kept over the restart:\n%s", i, page)
		}
	}
	if err := r.host.end(); err != nil {
		t.Fatal(err)
	}
	r.gone()

	logged := false
	if err := filepath.WalkDir(r.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		logged = logged || path == home.New(r.home).DB() && bytes.Contains(b, []byte("typed-step-2"))
		for i, v := range values {
			if bytes.Contains(b, v) {
				r.errorf("%s holds typed value %d", path, i+1)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !logged {
		t.Error("the store's file does not hold the third call: the search of the home proves nothing")
	}
}

// toolRecords are the ids of the three tool records of the session's trajectory, oldest first.
func (r *uploadRun) toolRecords() (ids []string) {
	r.t.Helper()
	code, page := r.host.get(r.host.origin + "/sessions/" + url.PathEscape(r.session) + "/trajectory")
	for _, m := range toolRecord.FindAllStringSubmatch(page, -1) {
		ids = append(ids, m[1])
	}
	if code != http.StatusOK || len(ids) != 3 {
		r.fatalf("the trajectory answered %d with the tool records %q, want three\n%s", code, ids, page)
	}
	return ids
}

// typedValues is what the inspector shows for the typed value of each record.
func (r *uploadRun) typedValues(ids []string) (pages []string) {
	r.t.Helper()
	for _, id := range ids {
		code, page := r.host.get(r.host.origin + "/sessions/" + url.PathEscape(r.session) + "/trajectory/records/" + url.PathEscape(id) + "?part=value")
		if code != http.StatusOK {
			r.fatalf("the value of %s answered %d: %s", id, code, page)
		}
		pages = append(pages, page)
	}
	return pages
}
