//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	// svcVendorKey is service:vendor-key (architecture.md TEC-3), which M5 does
	// not provide (D-M5-3).
	svcVendorKey = "vendor-key"

	// store4Field is the model request's contribution field
	// (session/logupload.Field), and store4Max the bound the scenario sets it.
	store4Field = "session_log"
	store4Max   = 4096
)

// TestTheVendorAcceptsAnOptedInSessionLogAndGetsNothingElse is DH-E-STORE-4
// (docs/harness/areas/session-store.md; Stage 3.8, batch 50.9; M5-TC-13;
// DH-D-STORE-9).
//
// Given dsh headless on an empty home with a real vendor key supplied at run
// time, every request through service:tls-proxy, and a file whose tool result
// is larger than maxBytes. When (1) a turn runs with default settings; (2) the
// contribution is turned on and two turns of one session run; (3) the off-switch
// is set and a turn runs. Then at (1) and (3) no request carries session_log; at
// (2) the vendor accepts it (an acceptance is in the log and no breaker opened),
// each event is sent once, a request starts after the seq accepted before it,
// and the oversized event travels as an elision record.
//
// No vendor key is supplied for M5 (D-M5-3): the runner records this row "open
// (credential policy)" and never starts it. Run by hand without a key it ends as
// "dropped (environment unavailable: vendor-key)", never as a skip.
//
// TEC-3 preflight: the tls-proxy checks of the M5 sender scenarios, and turn (1)
// itself, which shows that the key is accepted before anything is contributed.
//
// Cleanup: DSH_SCENARIO_STORE4_CLEANUP (over {keep}) deletes the proxy's
// capture, which contains session text; the home goes with the test.
//
// Inputs: the proxy inputs of DH-E-HOST-3, DSH_SCENARIO_STORE4_KEY (the vendor
// API key), DSH_SCENARIO_STORE4_KEY_ENV (the variable the layer's route reads it
// from), DSH_SCENARIO_STORE4_ENDPOINT (the vendor's API endpoint) and
// DSH_SCENARIO_STORE4_LAYER (a headless layer over {workspace}, {ca} and
// {endpoint} on the vendor's route; it mounts human.secrets for the key and gives
// preset.standard the fs.tools child, which the headless profile has not).
//
//dsh:scenario DH-E-STORE-4
func TestTheVendorAcceptsAnOptedInSessionLogAndGetsNothingElse(t *testing.T) {
	scenario.Run(t, "DH-E-STORE-4", scenario.Needs{Bin: true, Deadline: 45 * time.Minute}, func(s *scenario.S) {
		key := m5Input(t, svcVendorKey, "DSH_SCENARIO_STORE4_KEY", "a real vendor API key, supplied at run time only")
		m5Cleanup(t, s, "DSH_SCENARIO_STORE4_CLEANUP", "deletes the proxy's capture; {keep} is true when the capture is kept")
		proxy := preflightTLSProxy(t)
		endpoint := need(t, "DSH_SCENARIO_STORE4_ENDPOINT", "the vendor's API endpoint the route uses")
		hosts := hostsIn(endpoint)
		if len(hosts) != 1 {
			t.Fatalf("DSH_SCENARIO_STORE4_ENDPOINT %q is not an absolute URL", endpoint)
		}
		route := writeLayer(t, layerInput(t, "DSH_SCENARIO_STORE4_LAYER", "a headless layer on the vendor's route",
			map[string]string{"workspace": s.Workspace, "ca": proxy.ca, "endpoint": endpoint}))
		on := writeLayer(t, fmt.Sprintf(`- insert:
    - id: logupload
      name: session.logupload
      config: {enabled: true, maxBytes: %d}
- id: sharing
  merge:
    kinds:
      session-log-contribution: {enabled: true, endpoint: %q}
`, store4Max, endpoint))
		if err := os.WriteFile(filepath.Join(s.Workspace, "big.txt"), []byte(strings.Repeat("an oversized line of store4\n", 1000)), 0o600); err != nil {
			t.Fatal(err)
		}
		env := append(proxy.env(), need(t, "DSH_SCENARIO_STORE4_KEY_ENV", "the variable the layer's route reads the key from")+"="+key)
		turn := func(env []string, args ...string) (dshRun, []store4Batch) {
			t.Helper()
			mark := proxy.mark(t)
			r := dshIn(t, s, 10*time.Minute, env, args...)
			sent := proxy.since(t, mark)
			batches, requests, err := store4Sent(sent, hosts[0])
			if err != nil {
				t.Fatalf("reading the captured model requests: %v", err)
			}
			t.Logf("dsh %v: exit %d, %d vendor requests, %d with %s", args[:len(args)-1], r.code, requests, len(batches), store4Field)
			if r.code == 0 && requests == 0 {
				t.Fatalf("the turn completed and no request to %s was captured; the capture proves nothing", hosts[0])
			}
			return r, batches
		}
		completed := func(step string, r dshRun) string {
			t.Helper()
			if r.code != 0 {
				t.Fatalf("%s the turn exited %d:\n%s", step, r.code, r.stderr)
			}
			res := runResultLine(t, r.stdout)
			if res.Reason != "completed" {
				t.Fatalf("%s the turn ended %q, want completed", step, res.Reason)
			}
			return res.Session
		}

		// (1) Default settings contribute nothing.
		r, batches := turn(env, "--layer", route, "headless", "--json", "Say done.")
		completed("(1)", r)
		if len(batches) > 0 {
			t.Errorf("(1) %d requests carried %s with default settings", len(batches), store4Field)
		}

		// (2) Opted in: two turns of one session, the first with the big result.
		r, first := turn(env, "--layer", route, "--layer", on, "headless", "--json", "Read the whole of big.txt, then say done.")
		sid := completed("(2)", r)
		if len(first) == 0 {
			t.Fatalf("(2) no request of the first turn carried %s", store4Field)
		}
		seen := store4Accepted(t, s, sid)
		r, second := turn(env, "--layer", route, "--layer", on, "headless", "--json", "--session", sid, "Say done again.")
		completed("(2)", r)
		if len(second) == 0 {
			t.Fatalf("(2) no request of the second turn carried %s", store4Field)
		}
		if from := second[0].Lines[0].Seq; from <= seen.accepted {
			t.Errorf("(2) the second turn starts at seq %d, not after the accepted %d", from, seen.accepted)
		}
		last, elided := int64(-1), []int64{}
		for i, b := range append(first, second...) {
			if b.Session != sid {
				t.Errorf("(2) request %d contributes session %q, want %s", i+1, b.Session, sid)
			}
			for _, l := range b.Lines {
				if l.Seq <= last {
					t.Errorf("(2) request %d sends seq %d after seq %d: every event travels once, in order", i+1, l.Seq, last)
				}
				last = l.Seq
				if l.Omitted {
					elided = append(elided, l.Seq)
					if l.Size <= store4Max || l.SHA256 == "" {
						t.Errorf("(2) seq %d is elided with size %d and digest %q, want one over %d bytes with its digest", l.Seq, l.Size, l.SHA256, store4Max)
					}
				}
			}
		}
		if len(elided) == 0 {
			t.Error("(2) the oversized tool result did not travel as an elision record")
		}
		seen = store4Accepted(t, s, sid)
		if seen.accepted != last {
			t.Errorf("(2) the vendor accepted through seq %d, the last seq sent is %d", seen.accepted, last)
		}
		if !slices.Equal(seen.elided, elided) {
			t.Errorf("(2) the log records the elisions %v, the requests carried %v", seen.elided, elided)
		}

		// (3) The off-switch: whether or not the turn may run at all, nothing is
		// contributed.
		if _, batches = turn(append(env, sharingOffEnv+"=1"), "--layer", route, "--layer", on, "headless", "--json", "--session", sid, "Say done a third time."); len(batches) > 0 {
			t.Errorf("(3) %d requests carried %s with the off-switch set", len(batches), store4Field)
		}
	})
}

// store4Batch is one request's contribution field.
type store4Batch struct {
	Session string `json:"session"`
	Lines   []struct {
		Seq     int64  `json:"seq"`
		Omitted bool   `json:"omitted"`
		Size    int64  `json:"size"`
		SHA256  string `json:"sha256"`
	} `json:"lines"`
}

// store4Sent are the contributions of the requests in capture sent to host, in
// order, and the number of those requests. A body that names the field and does
// not parse is an error, never silence.
func store4Sent(capture, host string) (sent []store4Batch, requests int, err error) {
	for _, r := range capturedRequests(capture) {
		if r.u.Hostname() != host {
			continue
		}
		requests++
		body := strings.TrimSpace(r.body.String())
		if !strings.Contains(body, store4Field) {
			continue
		}
		var quoted string
		if json.Unmarshal([]byte(body), &quoted) == nil {
			body = quoted
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", r.u, err)
		}
		raw, ok := fields[store4Field]
		if !ok {
			continue // a message that only mentions the field's name
		}
		var b store4Batch
		if err := json.Unmarshal(raw, &b); err != nil || len(b.Lines) == 0 {
			return nil, 0, fmt.Errorf("%s: %s holds %d lines: %v", r.u, store4Field, len(b.Lines), err)
		}
		sent = append(sent, b)
	}
	return sent, requests, nil
}

// store4Log is what a session's log says of its contributions.
type store4Log struct {
	accepted int64
	elided   []int64
}

// store4Accepted reads session sid's contribution records. An open breaker is
// the vendor's rejection and fails the scenario; so does no acceptance.
func store4Accepted(t *testing.T, s *scenario.S, sid string) store4Log {
	t.Helper()
	r := dshIn(t, s, 5*time.Minute, nil, "session", "export", sid)
	if r.code != 0 {
		t.Fatalf("exporting %s exited %d:\n%s", sid, r.code, r.stderr)
	}
	log := store4Log{accepted: -1}
	for _, l := range exportLines(t, r.stdout) {
		kind, _ := l["type"].(string)
		if !strings.HasPrefix(kind, "logupload/") {
			continue
		}
		raw, _ := l["data"].(string)
		var d struct {
			Seq    int64
			Reason string
		}
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("%s record %q: %v", kind, raw, err)
		}
		switch kind {
		case "logupload/accepted":
			log.accepted = d.Seq
		case "logupload/elided":
			log.elided = append(log.elided, d.Seq)
		case "logupload/breaker-open":
			t.Fatalf("(2) the vendor rejected the contribution and the breaker opened: %s", d.Reason)
		}
	}
	if log.accepted < 0 {
		t.Fatalf("(2) %s's log holds no acceptance", sid)
	}
	return log
}
