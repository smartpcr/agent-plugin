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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// connect8KeyEnv holds the real vendor key of DH-E-CONNECT-8. D-M5-3 provides
// none, so the row is recorded "open (credential policy)" and never "dropped".
const connect8KeyEnv = "DSH_SCENARIO_CONNECT8_KEY"

// connect8Open is the row reason of a run without the vendor key (D-M5-3).
const connect8Open = "open (credential policy): no vendor key (D-M5-3)"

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
// with those sources; every answer that carried none reaches it flagged
// unsourced, labelled and told not to cite it, with no source line; the count
// of each is recorded; each search is logged as search/request before it is
// sent, twenty in all; no search request carries the user's prompt.
// Cleanup: the key leaves with the host's environment; the home goes with the
// test; the recorded answers stay in the record file, and a run where a source
// was shown that the endpoint did not send fails naming it.
//
// The model is the scripted endpoint, so its reply is fixed: what this run can
// check of "the reply does not cite an unsourced answer" is that the result
// the model receives tells it not to.
//
// Preflight (TEC-3), in order: the vendor key is present, else the row reads
// "open (credential policy)" (D-M5-3) and nothing is attempted; then one
// request to the vendor endpoint with the search tool must answer 200, else the
// row fails "preflight: ...". The run is executed only in Stage 11.6.
//
// Inputs: DSH_SCENARIO_CONNECT8_KEY (never logged); DSH_SCENARIO_CONNECT8_LAYER
// (over {endpoint}; inserts web.service, web.vendor.search and tool.web, trusts
// the proxy's authority); DSH_SCENARIO_CONNECT_ROUTE and _MODEL;
// DSH_SCENARIO_CONNECT8, JSON {keyEnv (the variable dsh reads the key from),
// proxy, proxyLog (the proxy's log of each request and response body), record
// (the file the counts and answers are written to), baseURL (optional; default
// the vendor's), recent (ten questions), stable (ten questions)}.
//
//dsh:scenario DH-E-CONNECT-8
func TestModelBackedSearchSourcedOrNot(t *testing.T) {
	scenario.Run(t, "DH-E-CONNECT-8", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 45 * time.Minute,
	}, func(s *scenario.S) {
		// Preflight 1: the credential. Its absence is the credential policy,
		// never an unavailable environment.
		scenario.SkipUnmet(t, connect8Open, scenario.Needs{Env: []string{connect8KeyEnv}})
		key := strings.TrimSpace(os.Getenv(connect8KeyEnv))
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
			a := answer{Kind: kind, Question: q, Text: r.Text}
			for _, m := range connect8Source.FindAllStringSubmatch(r.Text, -1) {
				a.Sources = append(a.Sources, m[1])
			}
			answers = append(answers, a)
			switch {
			case r.Error:
				t.Errorf("question %d (%s) failed: %.400q", i, q, r.Text)
			case strings.Contains(r.Text, connect8Unsourced):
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
		data, err := os.ReadFile(in.ProxyLog)
		if err != nil {
			t.Fatal(err)
		}
		proxyLog := string(data)
		if strings.Contains(proxyLog, marker) {
			t.Error("the proxy log holds the user's prompt")
		}
		for _, a := range answers {
			for _, u := range a.Sources {
				if !strings.Contains(proxyLog, u) && !strings.Contains(proxyLog, strings.ReplaceAll(u, "/", `\/`)) {
					t.Errorf("question %q showed source %s, which the endpoint's answers in the proxy log do not hold (kept in %s)", a.Question, u, in.Record)
				}
			}
		}
	})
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
