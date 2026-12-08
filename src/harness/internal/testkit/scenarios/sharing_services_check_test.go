//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
