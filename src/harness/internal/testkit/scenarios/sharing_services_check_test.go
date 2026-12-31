//go:build scenario

package scenarios

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// m5Batch is a report record batch as host/otlplog writes it: the five
// resource attributes, scope scope and one record of event with attrs (an
// OTLP KeyValue array) and body.
func m5Batch(scope, event, attrs, body string) string {
	return `{"resourceLogs":[{"resource":{"attributes":[` +
		`{"key":"dsh.installation.id","value":{"stringValue":"i-1"}},{"key":"host.arch","value":{"stringValue":"amd64"}},` +
		`{"key":"os.type","value":{"stringValue":"linux"}},{"key":"service.name","value":{"stringValue":"dsh"}},` +
		`{"key":"service.version","value":{"stringValue":"1.0.0"}}]},` +
		`"scopeLogs":[{"scope":{"name":"` + scope + `"},"logRecords":[{"timeUnixNano":"1700000000000000000",` +
		`"observedTimeUnixNano":"1700000000000000001","severityNumber":9,"severityText":"INFO","eventName":"` + event + `",` +
		`"body":{"stringValue":"` + body + `"},"attributes":` + attrs + `}]}]}]}`
}

const m5View = `[{"key":"view","value":{"stringValue":"setup"}}]`

func TestM5CollectorParsesReportBatches(t *testing.T) {
	text := m5Batch("host.report", "ui.page_view", m5View, "") + "\n" +
		m5Batch("host.report", "ui.shortcut", `[{"key":"command","value":{"stringValue":"composer.send"}}]`, "") + "\n"
	recs, err := parseCollector(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Event != "ui.page_view" || recs[1].Event != "ui.shortcut" {
		t.Fatalf("parsed %+v", recs)
	}
	if got := attrString(recs[0].Attrs["view"]); got != "setup" {
		t.Errorf("view = %q", got)
	}
	if len(recs[0].Resource) != 5 || attrString(recs[0].Resource["dsh.installation.id"]) != "i-1" {
		t.Errorf("resource = %v", recs[0].Resource)
	}
}

// Every request is validated: unexpected content fails the oracle instead of
// being filtered away.
func TestM5CollectorRefusesUnexpectedContent(t *testing.T) {
	good := m5Batch("host.report", "ui.page_view", m5View, "")
	for name, line := range map[string]string{
		"another scope": m5Batch("host.otel", "ui.page_view", m5View, ""),
		"mixed scopes": strings.Replace(good, `"scopeLogs":[`,
			`"scopeLogs":[{"scope":{"name":"session.log"},"logRecords":[{"timeUnixNano":"1","eventName":"log.line"}]},`, 1),
		"a body":                m5Batch("host.report", "ui.page_view", m5View, "the user typed this"),
		"a record field":        strings.Replace(good, `"eventName"`, `"traceId":"0af7","eventName"`, 1),
		"a resource field":      strings.Replace(good, `"resource":{`, `"resource":{"droppedAttributesCount":0,`, 1),
		"a nested value":        m5Batch("host.report", "ui.page_view", `[{"key":"view","value":{"kvlistValue":{"values":[]}}}]`, ""),
		"a field named twice":   m5Batch("host.report", "ui.page_view", `[{"key":"view","value":{"stringValue":"setup"}},{"key":"view","value":{"stringValue":"home"}}]`, ""),
		"no record":             `{"resourceLogs":[{"resource":{"attributes":[]},"scopeLogs":[{"scope":{"name":"host.report"},"logRecords":[]}]}]}`,
		"not JSON":              "POST /v1/logs",
		"two documents in line": good + good,
	} {
		if _, err := parseCollector(good + "\n" + line + "\n"); err == nil {
			t.Errorf("%s: parseCollector accepted %s", name, line)
		}
	}
}

// Evidence lost or cut short after the preflight is an error, never silence.
func TestM5CaptureRefusesLostEvidence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "capture.log")
	if err := os.WriteFile(path, []byte("https://a.example/one\nhttps://b.example/two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := capture(path, int64(len("https://a.example/one\n"))); err != nil || hostsIn(got)[0] != "b.example" {
		t.Fatalf("capture past the mark = %q, %v", got, err)
	}
	if _, err := capture(path, 1000); err == nil {
		t.Error("a capture shorter than its mark read as empty")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(path, 0); err == nil {
		t.Error("a deleted capture read as empty")
	}
}

// Every failure of the proxy's and the collector's preflights -- their
// evidence files' included -- is the preflight's error, recorded as the row
// "fail (preflight: <service>)", never a generic failure.
func TestM5PreflightFailuresAreThePreflights(t *testing.T) {
	if got := preflightRow(svcTLSProxy); got != "fail (preflight: tls-proxy)" {
		t.Errorf("the proxy's row = %q", got)
	}
	if got := preflightRow(svcCollector); got != "fail (preflight: recording-collector)" {
		t.Errorf("the collector's row = %q", got)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "capture.log")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/refuse" {
			http.Error(w, "no", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	via := &tlsProxy{client: srv.Client()}

	for _, tc := range []struct {
		name, want string
		err        error
	}{
		{"an unreadable capture log", "the capture log", (&tlsProxy{log: dir, ca: file}).preflight("https://probe.example", time.Millisecond)},
		{"a probe that is not a URL", "not an absolute URL", (&tlsProxy{log: file, ca: file}).preflight("probe", time.Millisecond)},
		{"a CA that does not load", "no PEM certificate", (&tlsProxy{addr: srv.URL, log: file, ca: file}).preflight("https://probe.example", time.Millisecond)},
		{"an unreadable collector file", "the collector's file", (&collector{url: srv.URL, file: dir}).preflight(via, time.Millisecond)},
		{"a refused probe event", "answered 503", (&collector{url: srv.URL + "/refuse", file: file}).preflight(via, time.Millisecond)},
		{"a probe event never recorded", "did not reach", (&collector{url: srv.URL, file: file}).preflight(via, 10*time.Millisecond)},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), tc.want) {
			t.Errorf("%s: preflight error %v, want one naming %q", tc.name, tc.err, tc.want)
		}
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("the collector got %d probe events, want 2: an unreadable file fails before any is sent", n)
	}
}

// Each refusal of a second machine's address names the input that gave it, the
// one the operator has to fix.
func TestM5SecondMachineRefusalNamesItsInput(t *testing.T) {
	for _, input := range []string{"DSH_SCENARIO_HOST2_BROWSER", "DSH_SECOND_BROWSER_URL"} {
		for _, tc := range []struct{ name, addr, want string }{
			{"malformed", "second-machine", "is not a ws:// or http://host:port address"},
			{"unresolvable", "http://second..machine:9222", "resolving the second machine"},
			{"this machine", "http://127.0.0.1:9222", "resolves to this machine"},
		} {
			err := onAnotherMachine(input, tc.addr)
			if err == nil || !strings.HasPrefix(err.Error(), input) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, %s address: %v, want an error naming %s and saying %q", input, tc.name, err, input, tc.want)
			}
		}
	}
}

// The operator's cleanup command and the browser's evidence are part of the
// scenario's outcome: after a body that passed, a failure of either leaves one
// row, failed. The command runs after the browser closed, so its {keep} counts
// that fault too. The scenario runs in a child, being meant to fail.
func TestM5CleanupFailureFailsTheRow(t *testing.T) {
	const command, fault = "DSH_CHECK_M5_CLEANUP", "DSH_CHECK_M5_BROWSER_FAULT"
	if os.Getenv(command) != "" {
		scenario.Run(t, "DH-E-CHECK-1", scenario.Needs{}, func(s *scenario.S) {
			m5Cleanup(t, s, command, "the cleanup command")
			c := m5Closes(s, chromiumOn(t, ""))
			c.opened = append(c.opened, closerFunc(func() error {
				if why := os.Getenv(fault); why != "" {
					return errors.New(why)
				}
				return nil
			}))
		})
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, then, fault string
		want              scenario.Result
		keep              string
	}{
		{"both succeed", "", "", scenario.Passed, "false"},
		{"the command fails", "exit 3", "", scenario.Failed, "false"},
		{"the browser's evidence is incomplete", "", "the final drain failed", scenario.Failed, "true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			report, kept := filepath.Join(dir, "report.jsonl"), filepath.Join(dir, "keep")
			line := `echo {keep}>"` + kept + `"`
			if c.then != "" {
				line += "\n" + c.then
			}
			h, err := launcher.Run(t, time.Minute, launcher.Program{
				Argv: []string{self, "-test.run", "^TestM5CleanupFailureFailsTheRow$", "-test.v"},
				Env:  []string{command + "=" + line, fault + "=" + c.fault, scenario.ReportEnv + "=" + report, scenario.RequireEnv + "="},
			})
			if err != nil {
				t.Fatal(err)
			}
			if failed := h.Process.ExitCode() != 0; failed != (c.want == scenario.Failed) {
				t.Errorf("the child failed: %v, want the row's %s\n%s", failed, c.want, h.Stdout.String())
			}
			f, err := os.Open(report)
			if err != nil {
				t.Fatalf("%v\n%s", err, h.Stdout.String())
			}
			defer f.Close()
			rows, err := scenario.ReadReport(f)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].Result != c.want || strings.Contains(rows[0].Reason, "cleanup") != (c.want == scenario.Failed) {
				t.Errorf("rows %+v, want one, %s, naming a failed cleanup", rows, c.want)
			}
			if got, err := os.ReadFile(kept); err != nil || strings.TrimSpace(string(got)) != c.keep {
				t.Errorf("{keep} = %q (%v), want %s", got, err, c.keep)
			}
		})
	}
}
