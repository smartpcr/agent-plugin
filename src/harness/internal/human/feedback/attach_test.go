package feedback_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
)

const attachSecret = "sk-feedbackattachABCDEFGHIJKL"

// Scenario: feedback attaches only a confirmed upload (C182) -- Given a
// session whose feedback remark carries a credential and an upload sink on
// loopback, When the report is built before and after the user authorises the
// preview, Then before Authorise the sink got no record and the report has no
// attachment, the export is the preview's redacted records, and afterwards
// the report names exactly the authorised digest and the sink got exactly
// the previewed records, the credential masked.
func TestFeedbackAttachesOnlyAConfirmedUpload(t *testing.T) {
	r := newRig(t, feedback.Config{})
	for _, text := range []string{"the diff view wraps", "token " + attachSecret + " leaked"} {
		if _, err := applied(r.svc.Record(bg, r.id, alice, feedback.Remark{Text: text})); err != nil {
			t.Fatal(err)
		}
	}
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: sink.Endpoint(string(sharing.SessionUpload))},
	}}, nil)
	up, err := upload.New(upload.Options{Sessions: r.sessions, Folds: r.folds, Gate: gate,
		Exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service()), Redactors: upload.NewRegistry(nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(up.Close)

	if _, err := r.svc.Report(bg, r.id, true, nil); err == nil {
		t.Fatal("attaching without C176 was accepted")
	}
	p, err := r.svc.PreviewAttachment(bg, r.id, 1, up)
	if err != nil || p.Count != 2 || p.Masked[upload.BaselineID] != 1 {
		t.Fatalf("preview %+v: %v", p, err)
	}
	// The export pages one record at a time, so it crosses page boundaries.
	var export bytes.Buffer
	if err := r.svc.ExportAttachment(bg, p, onePerPage{up}, &export); err != nil {
		t.Fatal(err)
	}
	exported := decodeLines(t, export.Bytes())
	if strings.Contains(export.String(), attachSecret) || len(exported) != p.Count || upload.Digest(exported) != p.Digest {
		t.Fatalf("export is not the redacted preview (%d records, digest match %v):\n%s",
			len(exported), upload.Digest(exported) == p.Digest, export.String())
	}
	before, err := r.svc.Report(bg, r.id, true, up)
	if err != nil || before.Attachment != nil || len(before.Items) != 2 {
		t.Fatalf("report before Authorise: %+v, %v", before, err)
	}
	if n := sink.Count(); n != 0 {
		t.Fatalf("%d requests before Authorise", n)
	}

	att, err := r.svc.AttachUpload(bg, p, up)
	if err != nil || att.Digest != p.Digest || att.Through != 1 {
		t.Fatalf("attach %+v: %v", att, err)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool {
		st, err := up.Status(bg, r.id)
		return err == nil && !st.Active()
	})
	after, err := r.svc.Report(bg, r.id, true, up)
	if err != nil || after.Attachment == nil || after.Attachment.Digest != p.Digest {
		t.Fatalf("report after Authorise: %+v, %v", after, err)
	}
	if plain, _ := r.svc.Report(bg, r.id, false, up); plain.Attachment != nil {
		t.Fatal("a report without attach named the upload")
	}
	var sent []upload.Record
	for _, req := range sink.Of(string(sharing.SessionUpload)) {
		if strings.Contains(string(req.Body), attachSecret) {
			t.Fatal("the credential left the machine")
		}
		sent = append(sent, sentRecords(t, req.Body)...)
	}
	if len(sent) != p.Count || upload.Digest(sent) != after.Attachment.Digest {
		t.Fatalf("the sink got %d records (digest match %v), want exactly the %d authorised",
			len(sent), upload.Digest(sent) == after.Attachment.Digest, p.Count)
	}
}

// onePerPage reads its Uploads' records one per page.
type onePerPage struct{ feedback.Uploads }

func (o onePerPage) Records(ctx context.Context, p upload.Preview, pg upload.Page) ([]upload.Record, error) {
	pg.Limit = 1
	return o.Uploads.Records(ctx, p, pg)
}

// decodeLines reads an export: one record per line.
func decodeLines(t *testing.T, b []byte) []upload.Record {
	t.Helper()
	var out []upload.Record
	for _, line := range bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n")) {
		var rec upload.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("export line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// sentRecords reads the records of one OTLP log request the sink got.
func sentRecords(t *testing.T, body []byte) []upload.Record {
	t.Helper()
	var env struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					Body struct {
						StringValue string `json:"stringValue"`
					} `json:"body"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("request body: %v", err)
	}
	var out []upload.Record
	for _, rl := range env.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, lr := range sl.LogRecords {
				var rec upload.Record
				if err := json.Unmarshal([]byte(lr.Body.StringValue), &rec); err != nil {
					t.Fatalf("record body: %v", err)
				}
				out = append(out, rec)
			}
		}
	}
	return out
}
