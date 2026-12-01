package composer_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

// DH-D-STORAGE-9: an upload listed only on an unsent draft is a reference.
// Collection past the grace period keeps it while the durable draft (read by
// a second instance over storage.db) lists it, and removes it once detached.
func TestRetentionKeepsDraftedAttachments(t *testing.T) {
	l := temphome.New(t)
	db := openDB(t, l.DB())
	bs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	as, err := attachments.New(bs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	fr, err := as.SaveFile(bg, "plan.txt", strings.NewReader("unsent upload"))
	if err != nil {
		t.Fatal(err)
	}
	writer, err := composer.Open(bg, db)
	if err != nil {
		t.Fatal(err)
	}
	d, err := writer.Attach(bg, owner, sid, composer.Attachment{Ref: fr.Ref.String(), Name: "plan.txt"})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sqlite.Open(bg, l.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close(bg) })
	drafts, err := composer.Open(bg, reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(48 * time.Hour)
	c, err := retention.New(l, bs, retention.DefaultConfig(), []retention.Source{db, drafts}, retention.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	path, _ := bs.Path(fr.Ref)
	if rep, err := c.Run(bg); err != nil || rep.Objects != 0 {
		t.Fatalf("Run while drafted = %+v, %v; want nothing removed", rep, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the drafted upload was collected: %v", err)
	}
	if _, err := writer.Detach(bg, owner, sid, fr.Ref.String(), d.Rev); err != nil {
		t.Fatal(err)
	}
	if rep, err := c.Run(bg); err != nil || rep.Objects != 1 {
		t.Fatalf("Run after detach = %+v, %v; want the upload removed", rep, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the detached upload is still on disk: %v", err)
	}
}
