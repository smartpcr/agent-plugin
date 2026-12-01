package transcript

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// Scope is what a transcript shows of a session.
type Scope string

const (
	// Log is every committed event in order, the messages in full.
	Log Scope = "log"
	// Surface is the current model history only: what the next request sends.
	Surface Scope = "surface"
)

// Visible reports whether the caller may see session id. An export carries
// nothing of a session it does not see.
type Visible func(ctx context.Context, id string) (bool, error)

// ErrHidden refuses a transcript of a session the caller does not see.
var ErrHidden = errors.New("transcript: the session is not visible to the caller")

// TranscriptOptions are WriteTranscript's options.
type TranscriptOptions struct {
	// Scope is Log or Surface; "" is Log.
	Scope Scope
	// Visible is the caller's visibility; nil sees nothing.
	Visible Visible
	// Registry judges the events; nil is event.Default().
	Registry *event.Registry
	// Cut is the committed end of session id, read before its first event:
	// the export holds events below it only, so what is appended while it
	// runs is never in it and it always ends. Committed events below a cut
	// never change, so the paged reads see what one read transaction would.
	// Required; StatCut takes it from the store.
	Cut func(ctx context.Context, id string) (store.Seq, error)
}

// ErrMoved is a session whose events below its cut went away during the
// export (deleted or retired), so its transcript would not be whole.
var ErrMoved = errors.New("transcript: the session changed below its cut during the export")

// Statter is the store's summary of a session (store.Store.Stat).
type Statter interface {
	Stat(ctx context.Context, id string) (store.Summary, error)
}

// StatCut is the cut of a session as the store's committed next seq.
func StatCut(s Statter) func(ctx context.Context, id string) (store.Seq, error) {
	return func(ctx context.Context, id string) (store.Seq, error) {
		sum, err := s.Stat(ctx, id)
		return sum.NextSeq, err
	}
}

// page is the number of events a writer reads at a time.
const page = 256

// WriteTranscript writes sessions as Markdown to w: the first is the session,
// the rest the descendants the carrier chose to include. It reads committed
// events only, so the text of an attempt that has not settled is never in it;
// each session states its cut (the events it holds) and marks an open turn. A
// descendant the caller does not see is left out; the first must be visible.
func WriteTranscript(ctx context.Context, w io.Writer, sessions []store.Reader, o TranscriptOptions) error {
	if o.Scope == "" {
		o.Scope = Log
	}
	if o.Scope != Log && o.Scope != Surface {
		return fmt.Errorf("transcript: scope %q is neither log nor surface", o.Scope)
	}
	if o.Registry == nil {
		o.Registry = event.Default()
	}
	if o.Cut == nil {
		return errors.New("transcript: no cut source; a transcript is of a pinned cut")
	}
	bw := bufio.NewWriter(w)
	for i, r := range sessions {
		ok, err := sees(ctx, o.Visible, r.Header().ID)
		if err != nil {
			return err
		}
		if !ok {
			if i == 0 {
				return ErrHidden
			}
			continue
		}
		if err := writeSession(ctx, bw, r, o); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func sees(ctx context.Context, v Visible, id string) (bool, error) {
	if v == nil {
		return false, nil
	}
	return v(ctx, id)
}

// turn is the open turn, if any: its number and where it started.
type turn struct {
	n    int
	seq  store.Seq
	open bool
}

func writeSession(ctx context.Context, w *bufio.Writer, r store.Reader, o TranscriptOptions) error {
	h := r.Header()
	cut, err := o.Cut(ctx, h.ID)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "# Session %s\n\nScope: %s", h.ID, o.Scope)
	if h.Origin != "" {
		fmt.Fprintf(w, " · origin: %s", h.Origin)
	}
	w.WriteString("\n")
	var (
		st = surface.NewLeanState(ctx, o.Registry, func(ctx context.Context, seqs []event.Seq) ([]event.Record, error) {
			return r.ReadSeqs(ctx, seqs, store.ReadOptions{})
		})
		open turn
		n    store.Seq
	)
	for n < cut {
		recs, err := r.Read(ctx, n, int(min(cut-n, page)), store.ReadOptions{})
		if err != nil {
			return err
		}
		if len(recs) == 0 {
			return fmt.Errorf("%w: session %q ends at %d, its cut is %d", ErrMoved, h.ID, n, cut)
		}
		for _, rec := range recs {
			if rec.Seq != n {
				return fmt.Errorf("%w: session %q read seq %d at %d", ErrMoved, h.ID, rec.Seq, n)
			}
			open = track(open, rec)
			if o.Scope == Surface {
				if err := st.Fold(rec, true); err != nil {
					return fmt.Errorf("transcript: session %q seq %d: %w", h.ID, rec.Seq, err)
				}
			} else if err := logEvent(w, rec); err != nil {
				return fmt.Errorf("transcript: session %q seq %d: %w", h.ID, rec.Seq, err)
			}
			n = rec.Seq + 1
		}
	}
	if o.Scope == Surface {
		if err := writeSurface(ctx, w, r, h.ID, st.History()); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "\n---\n\nCut: %d committed events", n)
	if n > 0 {
		fmt.Fprintf(w, " (seq 0 to %d)", n-1)
	}
	w.WriteString(".\n")
	if open.open {
		fmt.Fprintf(w, "\n**Open turn %d** (from seq %d): it has not ended; text not yet committed is not shown.\n", open.n, open.seq)
	}
	w.WriteString("\n")
	return ctx.Err()
}

// writeSurface writes the surviving nodes of a lean fold a page at a time,
// reading each page's events back by seq: memory holds one page of messages,
// whatever the history's size (DH-T-VIEW-19).
func writeSurface(ctx context.Context, w *bufio.Writer, r store.Reader, id string, hist surface.History) error {
	for from := 0; from < hist.Len(); from += page {
		to := min(from+page, hist.Len())
		var seqs []store.Seq
		for i := from; i < to; i++ {
			if node := hist.At(i); !node.Rewritten() {
				seqs = append(seqs, node.Seq())
			}
		}
		recs, err := r.ReadSeqs(ctx, seqs, store.ReadOptions{})
		if err != nil {
			return err
		}
		if len(recs) != len(seqs) {
			return fmt.Errorf("%w: session %q read %d of its %d surface events", ErrMoved, id, len(recs), len(seqs))
		}
		for i := from; i < to; i++ {
			node := hist.At(i)
			var rec store.Record
			if !node.Rewritten() {
				rec, recs = recs[0], recs[1:]
			}
			m, err := node.MessageFrom(rec)
			if err != nil {
				return fmt.Errorf("transcript: session %q seq %d: %w", id, node.Seq(), err)
			}
			fmt.Fprintf(w, "\n### %s · seq %d\n\n", node.Role(), node.Seq())
			writeMessage(w, m)
		}
	}
	return nil
}

func track(t turn, rec store.Record) turn {
	switch rec.Type {
	case event.TurnStartType.Name():
		var p event.TurnStart
		if json.Unmarshal([]byte(rec.Payload), &p) == nil {
			return turn{n: p.Turn, seq: rec.Seq, open: true}
		}
	case event.TurnEndType.Name():
		return turn{}
	}
	return t
}

// logEvent writes one committed event in log scope.
func logEvent(w *bufio.Writer, rec store.Record) error {
	at := time.UnixMilli(rec.Time).UTC().Format(time.RFC3339)
	switch rec.Type {
	case event.TurnStartType.Name():
		var p event.TurnStart
		if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
			return err
		}
		fmt.Fprintf(w, "\n## Turn %d · seq %d · %s\n", p.Turn, rec.Seq, at)
	case event.TurnEndType.Name():
		var p event.TurnEnd
		if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
			return err
		}
		fmt.Fprintf(w, "\n_Turn %d ended (%s) · seq %d_\n", p.Turn, p.Reason.Kind, rec.Seq)
	case event.UserMessage.Name(), event.AssistantMessage.Name(), event.ToolResult.Name(),
		event.SystemMessage.Name(), event.DeveloperMessage.Name():
		var p struct {
			Message vocab.Message `json:"message"`
		}
		if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
			return err
		}
		fmt.Fprintf(w, "\n### %s · seq %d · %s\n\n", p.Message.Role(), rec.Seq, at)
		writeMessage(w, p.Message)
	case event.AssistantAttempt.Name():
		var p event.AssistantAttemptPayload
		if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
			return err
		}
		fmt.Fprintf(w, "\n### assistant attempt, not used · seq %d · %s\n\n", rec.Seq, at)
		if p.Message != nil {
			writeMessage(w, *p.Message)
		}
	case event.ToolCall.Name():
		var p event.ToolCallPayload
		if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
			return err
		}
		fmt.Fprintf(w, "\n_Tool call `%s` (%s) · seq %d_\n", p.Name, p.CallID, rec.Seq)
	default:
		fmt.Fprintf(w, "\n_%s · seq %d_\n", rec.Type, rec.Seq)
	}
	return nil
}

// writeMessage writes m's blocks: text as is, the rest fenced.
func writeMessage(w *bufio.Writer, m vocab.Message) {
	for _, b := range m.Blocks() {
		switch {
		case b.Text != nil:
			w.WriteString(b.Text.Text + "\n")
		case b.Reasoning != nil:
			if b.Reasoning.Redacted {
				w.WriteString("_reasoning (redacted)_\n")
			} else {
				fenced(w, "reasoning", b.Reasoning.Text)
			}
		case b.ToolUse != nil:
			fmt.Fprintf(w, "**Tool use** `%s` (%s)\n\n", b.ToolUse.Name, b.ToolUse.ID)
			fenced(w, "json", string(b.ToolUse.Args))
		case b.ToolResult != nil:
			label := "**Tool result**"
			if b.ToolResult.IsError {
				label = "**Tool error**"
			}
			fmt.Fprintf(w, "%s (%s)\n\n", label, b.ToolResult.CallID)
			var parts []string
			for _, p := range b.ToolResult.Parts {
				switch {
				case p.Text != nil:
					parts = append(parts, p.Text.Text)
				case p.Image != nil:
					parts = append(parts, fmt.Sprintf("[image %s %s]", p.Image.MediaType, p.Image.Ref))
				}
			}
			fenced(w, "", strings.Join(parts, "\n"))
		case b.Image != nil:
			fmt.Fprintf(w, "[image %s %s]\n", b.Image.MediaType, b.Image.Ref)
		}
	}
}

// fenced writes text in a backtick fence longer than any backtick run it holds.
func fenced(w *bufio.Writer, info, text string) {
	n, run := 3, 0
	for _, c := range text {
		if c == '`' {
			run++
			n = max(n, run+1)
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", n)
	fmt.Fprintf(w, "%s%s\n%s\n%s\n", f, info, strings.TrimSuffix(text, "\n"), f)
}
