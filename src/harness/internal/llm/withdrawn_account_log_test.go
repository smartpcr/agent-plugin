package llm_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// accountLog is a session export written before DH-ADR-41 withdrew the
// vendor-account route: turn 1's version-3 request/header names the account
// credential (kind "account", ref secret://deepseek/account) the route then
// sent with, followed by a user message carrying an image.
const accountLog = "deepseek-account-log.export.jsonl"

// Stage 6.12 (step 35.8): a log whose version-3 request/header events name the
// withdrawn account credential still imports, opens and replays, the header
// keeps the credential it names, and the image request built from that log is
// sent on the API-key route deepseek-official exactly as before the removal:
// its listing and image frames equal llm/deepseek-image-backoff.
func TestOlderAccountLogLoadsAndTheKeyRouteIsUnchanged(t *testing.T) {
	file := must(os.ReadFile(filepath.Join("testdata", "session", accountLog)))
	if !bytes.Contains(file, []byte(`"type":"request/header","pv":3`)) || !bytes.Contains(file, []byte(`\"kind\":\"account\"`)) {
		t.Fatalf("%s holds no version-3 request/header naming the account credential", accountLog)
	}
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "sessions.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	hdr, err := st.Import(bg, bytes.NewReader(file), sqlite.ImportOptions{})
	if err != nil {
		t.Fatalf("the older log does not import: %v", err)
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	svc := session.NewService(root, st, session.Config{})
	id := session.ID(hdr.ID)

	rs, done, err := svc.OpenRead(bg, id)
	if err != nil {
		t.Fatalf("the older log does not replay: %v", err)
	}
	evs, err := rs.Read(bg, 0, 16)
	if err != nil {
		t.Fatal(err)
	}
	headers := 0
	for _, ev := range evs {
		if _, err := event.Default().DecodeAny(ev.Record()); err != nil {
			t.Errorf("%s v%d at seq %d does not decode: %v", ev.Type(), ev.Version(), ev.Seq(), err)
		}
		if ev.Type() == event.RequestHeader.Name() {
			headers++
		}
	}
	rh, ok := rs.RequestHeader()
	done()
	if headers == 0 || !ok || rh.Route != deepseek.RouteID || rh.Credential == nil || rh.Credential.Kind != "account" {
		t.Fatalf("the replayed header is %+v (%v) after %d request/header events; want route %s naming the account credential", rh, ok, headers, deepseek.RouteID)
	}

	h, _, err := svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatalf("the older log does not open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	ask := must(h.Append(bg, must(summaryAsk.Draft(askPayload{Hint: "x"}))))
	assertImageParity(t, must(h.RequestFrom(ask.Seq)), &recordingSink{h: h})
}
