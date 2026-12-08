//go:build scenario

package scenarios

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// Without the vendor key DH-E-CONNECT-8 writes one row "open (credential
// policy)" naming D-M5-3 -- not skipped, not dropped -- and sends nothing, even
// with every other input pointing at a live endpoint.
func TestConnect8WithoutKeyIsOpenAndSendsNothing(t *testing.T) {
	var hits atomic.Int32
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	t.Cleanup(vendor.Close)
	report := os.Getenv(scenario.ReportEnv)
	if report == "" {
		report = filepath.Join(t.TempDir(), "report.jsonl")
	}
	t.Setenv(scenario.ReportEnv, report)
	t.Setenv(scenario.RequireEnv, "")
	t.Setenv(connect8KeyEnv, "")
	in, _ := json.Marshal(map[string]any{"keyEnv": "K", "proxy": vendor.URL, "proxyLog": "p", "record": "r", "baseURL": vendor.URL})
	t.Setenv("DSH_SCENARIO_CONNECT8", string(in))
	t.Setenv("DSH_SCENARIO_CONNECT8_LAYER", "layer")

	var skipped bool
	t.Run("scenario", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		TestModelBackedSearchSourcedOrNot(t)
	})
	if !skipped || hits.Load() != 0 {
		t.Fatalf("ended skipped = %v, vendor requests = %d; want the body stopped before sending anything", skipped, hits.Load())
	}
	f, err := os.Open(report)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := scenario.ReadReport(f)
	if err != nil {
		t.Fatal(err)
	}
	var mine []scenario.Row
	for _, r := range rows {
		if r.ID == t.Name() {
			mine = append(mine, r)
		}
	}
	if len(mine) != 1 || mine[0].Result != scenario.OpenCredentialPolicy || !strings.Contains(mine[0].Reason, "D-M5-3") {
		t.Fatalf("rows %+v, want one open (credential policy) naming D-M5-3", mine)
	}
}

// connect8Answer is a Messages answer with the given web_search results and
// cited URLs; no URL at all and text gives an unsourced answer.
func connect8Answer(results, cited []string, text string) string {
	var rs []map[string]any
	for _, u := range results {
		rs = append(rs, map[string]any{"type": "web_search_result", "url": u, "title": u})
	}
	var cs []map[string]any
	for _, u := range cited {
		cs = append(cs, map[string]any{"type": "web_search_result_location", "url": u})
	}
	content := []map[string]any{{"type": "text", "text": text, "citations": cs}}
	if rs != nil {
		content = append([]map[string]any{{"type": "web_search_tool_result", "content": rs}}, content...)
	}
	b, _ := json.Marshal(map[string]any{"content": content})
	return string(b)
}

func connect8Line(query, answer string) string {
	req, _ := json.Marshal(map[string]any{"model": "m", "messages": []map[string]any{{"role": "user", "content": query}}})
	return `{"request":` + string(req) + `,"response":` + answer + "}\n"
}

// Each question's shown sources must be exactly those the endpoint sent for
// that question: an invented source, one borrowed from another question, a
// dropped one, a wrong unsourced label and a question missing from the log or
// sent twice are each refused; the matching answers pass.
func TestConnect8ProvenanceIsPerQuestion(t *testing.T) {
	log := "CONNECT api.deepseek.com:443\n" +
		connect8Line("q-sourced", connect8Answer([]string{"https://a.example/1", "https://a.example/2"}, []string{"https://a.example/1"}, "answer")) +
		connect8Line("q-cited", connect8Answer(nil, []string{"https://c.example/3"}, "cited answer")) +
		connect8Line("q-unsourced", connect8Answer(nil, nil, "an answer with no source naming https://text.example/x")) +
		connect8Line("q-twice", connect8Answer(nil, nil, "x")) + connect8Line("q-twice", connect8Answer(nil, nil, "x"))
	sent := connect8Exchanges([]byte(log))
	for _, tc := range []struct {
		name, question string
		shown          []string
		labelled       bool
		want           string
	}{
		{"sourced", "q-sourced", []string{"https://a.example/1", "https://a.example/2"}, false, ""},
		{"cited only", "q-cited", []string{"https://c.example/3"}, false, ""},
		{"unsourced", "q-unsourced", nil, true, ""},
		{"invented from text", "q-unsourced", []string{"https://text.example/x"}, true, "did not send for this question"},
		{"borrowed", "q-cited", []string{"https://c.example/3", "https://a.example/1"}, false, "https://a.example/1, which the endpoint did not send"},
		{"dropped", "q-sourced", []string{"https://a.example/1"}, false, "sent source https://a.example/2 for this question and it was not shown"},
		{"label on sourced", "q-sourced", []string{"https://a.example/1", "https://a.example/2"}, true, "labelled unsourced = true"},
		{"label missing", "q-unsourced", nil, false, "labelled unsourced = false"},
		{"not in log", "q-other", nil, true, "no exchange"},
		{"sent twice", "q-twice", nil, true, "2 exchanges"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(connect8Provenance(tc.question, tc.shown, tc.labelled, sent), "; ")
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("problems %q, want %q", got, tc.want)
			}
		})
	}
}
