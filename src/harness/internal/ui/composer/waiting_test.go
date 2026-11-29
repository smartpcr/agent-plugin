package composer_test

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

// The waiting message is the session's latest user message however many
// events the running turn has written after it: well past one 64-event page,
// across a page boundary, and none at all when the log holds no user message.
func TestWaitingMessageBeyondOnePage(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "dsh.db"))
	h, err := session.NewService(testkit.Tree(t), db, session.Config{}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: string(sid), Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	user := func(text string) {
		t.Helper()
		m, err := vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(text))
		if err != nil {
			t.Fatal(err)
		}
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		if err == nil {
			_, err = h.Append(bg, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	fill := func(n int) {
		t.Helper()
		for i := range n {
			d, err := event.PluginDraft("composertest", "step", json.RawMessage(`{"i":`+strconv.Itoa(i)+`}`))
			if err == nil {
				_, err = h.Append(bg, d)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	fill(70)
	if got := composer.WaitingText(bg, h); got != "" {
		t.Fatalf("no user message among %d events: waiting %q, want none", h.Len(), got)
	}
	user("an earlier question")
	user("the question the turn answers")
	fill(150)
	if got := composer.WaitingText(bg, h); got != "the question the turn answers" {
		t.Fatalf("with 150 later events: waiting %q, want the latest user message", got)
	}
	// The message lands exactly on the first event of the last full page.
	user("on the boundary")
	fill(63)
	if got := composer.WaitingText(bg, h); got != "on the boundary" {
		t.Fatalf("on the page boundary: waiting %q, want %q", got, "on the boundary")
	}
}
