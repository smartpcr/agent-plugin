//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// connect8KeyEnv holds the real vendor key of DH-E-CONNECT-8. D-M5-3 provides
// none, so the row is recorded "open (credential policy)" and never "dropped".
const connect8KeyEnv = "DSH_SCENARIO_CONNECT8_KEY"

// connect8Open is the reason of the row of a run without the vendor key, which
// reads "open (credential policy)" (D-M5-3).
const connect8Open = "no vendor key (D-M5-3)"

// connect8Unsourced is the label web_search puts on an answer without sources;
// a scenario may not import the tools package (DH-D-UTIL-8).
const connect8Unsourced = "Answer without sources"

// connect8DefaultBase is the vendor's Messages base URL the preflight probes.
const connect8DefaultBase = "https://api.deepseek.com/anthropic"

// connect8Source is a numbered source line of a rendered web_search result.
var connect8Source = regexp.MustCompile(`(?m)^\d+\. \[[^\]]*\]\((https?://[^)\s]+)\)`)

// TestModelBackedSearchSourcedOrNot is the DH-E-CONNECT-8 scenario (58.19).
//
// Given the built dsh, a real vendor key whose route offers the server-side
// search tool, the operator's recording TLS proxy and a fresh home whose layer
// selects the model-backed search provider (web.vendor.search),
// When the model searches twenty questions, ten about recent events and ten
// about stable facts, one per turn,
// Then every answer that carried structured source blocks reaches the model
// with exactly the sources the endpoint sent for that question; every answer
// that carried none reaches it flagged unsourced, labelled and told not to cite
// it, with no source line; the count of each is recorded; each search is
// logged as search/request before it is sent, twenty in all; no search request
// carries the user's prompt.
// Cleanup: the key leaves with the host's environment; the home goes with the
// test; the recorded answers stay in the record file, and a run where a
// question showed a source the endpoint did not send for it, or lost one it
// did, fails naming it.
//
// The model is the scripted endpoint, so its reply is fixed: what this run can
// check of "the reply does not cite an unsourced answer" is that the result
// the model receives tells it not to.
//
// Preflight (TEC-3), in order: the vendor key is present, else the row reads
// "open (credential policy)" (D-M5-3, scenario.CredentialPolicy) before any
// other input is read or anything is sent; then one request to the vendor
// endpoint with the search tool must answer 200, else the row fails
// "preflight: ...". The run is executed only in Stage 11.6.
//
// Inputs: DSH_SCENARIO_CONNECT8_KEY (never logged); DSH_SCENARIO_CONNECT8_LAYER
// (over {endpoint}; inserts web.service, web.vendor.search and tool.web, trusts
// the proxy's authority); DSH_SCENARIO_CONNECT_ROUTE and _MODEL;
// DSH_SCENARIO_CONNECT8, JSON {keyEnv (the variable dsh reads the key from),
// proxy, proxyLog (the proxy's log: one JSON line {"request": <body>,
// "response": <body>} per Messages call; other lines are ignored), record
// (the file the counts and answers are written to), baseURL (optional; default
// the vendor's), recent (ten questions), stable (ten questions)}.
//
//dsh:scenario DH-E-CONNECT-8
func TestModelBackedSearchSourcedOrNot(t *testing.T) {
	// Preflight 1: the credential. Its absence is the credential policy, never
	// an unavailable environment, and nothing is attempted.
	key := strings.TrimSpace(os.Getenv(connect8KeyEnv))
	if key == "" {
		scenario.CredentialPolicy(t, connect8Open)
	}
	scenario.Run(t, "DH-E-CONNECT-8", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 45 * time.Minute,
	}, func(s *scenario.S) {
		scenario.Need(t, "DSH_SCENARIO_CONNECT8_LAYER", "the layer selecting web.vendor.search")
		scenario.Need(t, "DSH_SCENARIO_CONNECT_ROUTE", "the scripted route")
		scenario.Need(t, "DSH_SCENARIO_CONNECT_MODEL", "the scripted model")
		var in struct {
			KeyEnv, Proxy, ProxyLog, Record, BaseURL string
			Recent, Stable                           []string
		}
		connectInput(t, "DSH_SCENARIO_CONNECT8", &in, func() bool {
			return in.KeyEnv != "" && in.Proxy != "" && in.ProxyLog != "" && in.Record != "" && len(in.Recent) == 10 && len(in.Stable) == 10
		})
		if in.BaseURL == "" {
			in.BaseURL = connect8DefaultBase
		}

		// Preflight 2: the endpoint answers a search-tool request with this key.
		if err := connect8Preflight(in.BaseURL, key); err != nil {
			reason := "preflight: vendor-search: " + strings.ReplaceAll(err.Error(), key, "[key]")
			scenario.Cause(t, reason)
			t.Fatal(reason)
		}

		proxied := []string{"HTTPS_PROXY=" + in.Proxy, "HTTP_PROXY=" + in.Proxy, connectNoProxy}
		e := startConnect(t, s, "DSH_SCENARIO_CONNECT8_LAYER", nil, connectKeyEnv(proxied, in.KeyEnv, key)...)
		marker := "connect8-" + strconv.FormatInt(time.Now().UnixNano(), 36)

		type answer struct {
			Kind, Question, Text string
			Sources              []string
			Unsourced            bool
		}
		var answers []answer
		sourced, unsourced := 0, 0
		questions := append(append([]string(nil), in.Recent...), in.Stable...)
		for i, q := range questions {
			kind := "recent"
			if i >= len(in.Recent) {
				kind = "stable"
			}
			res, _ := e.talk(fmt.Sprintf("%s-%02d please look this up", marker, i), nil,
				scriptedCall{Name: "web_search", Args: map[string]any{"queries": q}, Tag: "search"})
			r := res["search"]
			a := answer{Kind: kind, Question: q, Text: r.Text, Unsourced: strings.Contains(r.Text, connect8Unsourced)}
			for _, m := range connect8Source.FindAllStringSubmatch(r.Text, -1) {
				a.Sources = append(a.Sources, m[1])
			}
			answers = append(answers, a)
			switch {
			case r.Error:
				t.Errorf("question %d (%s) failed: %.400q", i, q, r.Text)
			case a.Unsourced:
				unsourced++
				if !strings.Contains(r.Text, "do not cite") || len(a.Sources) > 0 {
					t.Errorf("question %d: an unsourced answer reached the model without its label or with source lines: %.400q", i, r.Text)
				}
			case len(a.Sources) > 0:
				sourced++
			default:
				t.Errorf("question %d: the answer is neither sourced nor labelled unsourced: %.400q", i, r.Text)
			}
		}
		t.Logf("DH-E-CONNECT-8: %d sourced, %d unsourced of %d", sourced, unsourced, len(questions))

		// The record keeps the counts and every answer, whatever the outcome.
		rec, err := json.MarshalIndent(map[string]any{"sourced": sourced, "unsourced": unsourced, "answers": answers}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(in.Record, rec, 0o644); err != nil {
			t.Fatalf("write the record: %v", err)
		}

		// Each search was logged, and none carries the prompt.
		logged := ofType(storedHistory(t, e.s, e.s.Home, e.session), "search/request")
		if len(logged) != len(questions) {
			t.Errorf("the session log holds %d search/request records, want %d", len(logged), len(questions))
		}
		for _, ev := range logged {
			if strings.Contains(string(ev.Data), marker) || strings.Contains(string(ev.Data), key) {
				t.Errorf("a search/request carries the prompt or the key: %.300s", ev.Data)
			}
		}
		proxyLog, err := os.ReadFile(in.ProxyLog)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(proxyLog, []byte(marker)) {
			t.Error("the proxy log holds the user's prompt")
		}
		sent := connect8Exchanges(proxyLog)
		for _, a := range answers {
			for _, p := range connect8Provenance(a.Question, a.Sources, a.Unsourced, sent) {
				t.Errorf("question %q: %s (kept in %s)", a.Question, p, in.Record)
			}
		}
	})
}

// connect8Sent is what the endpoint answered one search query: the URLs of
// its structured sources (web_search results and citations) in order, whether
// it answered text with none, and how many times the query was sent.
type connect8Sent struct {
	Sources   []string
	Unsourced bool
	Times     int
}

// connect8Exchanges reads the proxy log's JSON lines {"request", "response"}
// of Messages calls into what the endpoint answered, by the query (the first
// message) of the request. Lines of another form are skipped.
func connect8Exchanges(log []byte) map[string]*connect8Sent {
	out := map[string]*connect8Sent{}
	for _, line := range bytes.Split(log, []byte("\n")) {
		var ex struct{ Request, Response json.RawMessage }
		if json.Unmarshal(bytes.TrimSpace(line), &ex) != nil || ex.Request == nil || ex.Response == nil {
			continue
		}
		var req struct {
			Messages []struct{ Content json.RawMessage }
		}
		var q string
		if json.Unmarshal(ex.Request, &req) != nil || len(req.Messages) == 0 || json.Unmarshal(req.Messages[0].Content, &q) != nil {
			continue
		}
		s := out[q]
		if s == nil {
			s = &connect8Sent{}
			out[q] = s
		}
		s.Times++
		s.Sources, s.Unsourced = connect8Structured(ex.Response)
	}
	return out
}

// connect8Structured is the structured sources of one Messages answer, read
// independently of the provider: web_search_result URLs and
// web_search_result_location citations, each once; unsourced is text with none.
func connect8Structured(resp json.RawMessage) (sources []string, unsourced bool) {
	var body struct {
		Content []struct {
			Type, Text string
			Content    json.RawMessage
			Citations  []struct{ Type, URL string }
		}
	}
	if json.Unmarshal(resp, &body) != nil {
		return nil, false
	}
	text := false
	add := func(u string) {
		if u != "" && !slices.Contains(sources, u) {
			sources = append(sources, u)
		}
	}
	for _, b := range body.Content {
		switch b.Type {
		case "web_search_tool_result":
			var rs []struct{ Type, URL string }
			if json.Unmarshal(b.Content, &rs) == nil {
				for _, r := range rs {
					if r.Type == "web_search_result" {
						add(r.URL)
					}
				}
			}
		case "text":
			text = text || strings.TrimSpace(b.Text) != ""
			for _, c := range b.Citations {
				if c.Type == "web_search_result_location" {
					add(c.URL)
				}
			}
		}
	}
	return sources, len(sources) == 0 && text
}

// connect8Provenance compares, both ways, what one question's result showed
// the model with what the endpoint sent for that question alone: a source it
// did not send for it (invented, or another question's) and a source it sent
// that was not shown are each a problem, as is an unsourced label that
// disagrees with the answer, or a question sent other than once.
func connect8Provenance(question string, shown []string, labelled bool, sent map[string]*connect8Sent) []string {
	s := sent[question]
	switch {
	case s == nil:
		return []string{"the proxy log holds no exchange for this question"}
	case s.Times != 1:
		return []string{fmt.Sprintf("the proxy log holds %d exchanges for this question, want 1", s.Times)}
	}
	var problems []string
	for _, u := range shown {
		if !slices.Contains(s.Sources, u) {
			problems = append(problems, "showed source "+u+", which the endpoint did not send for this question")
		}
	}
	for _, u := range s.Sources {
		if !slices.Contains(shown, u) {
			problems = append(problems, "the endpoint sent source "+u+" for this question and it was not shown")
		}
	}
	if labelled != s.Unsourced {
		problems = append(problems, fmt.Sprintf("labelled unsourced = %v, but the endpoint's answer was unsourced = %v", labelled, s.Unsourced))
	}
	return problems
}

// connect8Preflight sends one search-tool request to base with key and wants
// 200; the error names the status and the vendor's message, never the key.
func connect8Preflight(base, key string) error {
	body, _ := json.Marshal(map[string]any{
		"model": "deepseek-chat", "max_tokens": 64,
		"messages": []map[string]any{{"role": "user", "content": "preflight: what is the capital of France?"}},
		"tools":    []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": 1}},
	})
	req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(base, "/")+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, data)
	}
	return nil
}
