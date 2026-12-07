package bench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// Seed writes the workload into a new session id in cwd on st, turn by turn
// as the agent loop journals it: its start, the prompt, the reply (a tool
// entry is the model's read_file call and its tool/result, drawn as a tool
// card) and its end. It fails unless the log holds the workload's counts.
// The session service runs on tree, the caller's component tree (testkit.Tree):
// only boot and config create one (DH-T-BOOT-22).
func Seed(ctx context.Context, tree *cordis.Context, st store.Store, id, cwd string) error {
	return SeedTurns(ctx, tree, st, id, cwd, Turns)
}

// SeedTurns is Seed with the workload of SessionOf(turns), checked against
// Counts(turns). The service folds the built-in views, so the session holds
// their stored rows (DH-D-VIEW-2) as corpussqlite's sessions do: an exact read
// catches up at most views.DefaultMaxCatchUpEvents events, which the log of a
// long session is far past.
func SeedTurns(ctx context.Context, tree *cordis.Context, st store.Store, id, cwd string, turns int) (err error) {
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		return err
	}
	h, err := session.NewService(tree, st, session.Config{Folder: reg}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: cwd}})
	if err != nil {
		return err
	}
	defer func() {
		if cerr := h.Close(ctx); err == nil {
			err = cerr
		}
	}()
	// put queues d, keeping the first failure; flush appends the queue as one
	// group, one storage transaction, every seedGroupTurns turns, as a run of
	// turns a resumed session replays would be. A transaction per record
	// made the 5,000-turn seed take minutes (longer under -race).
	var (
		failed  error
		pending []event.Draft
	)
	put := func(d event.Draft, err error) {
		if failed == nil && err != nil {
			failed = err
		}
		pending = append(pending, d)
	}
	flush := func() {
		if failed == nil && len(pending) > 0 {
			_, failed = h.AppendGroup(ctx, pending)
		}
		pending = pending[:0]
	}
	msg := func(id string, role vocab.Role, b vocab.Block) vocab.Message {
		m, err := vocab.RestoreMessage(id, role, nil, b)
		if err != nil {
			panic(err) // The workload's blocks are fixed and valid.
		}
		return m
	}
	sc := bufio.NewScanner(bytes.NewReader(SessionOf(turns)))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var tn Turn
		if err := json.Unmarshal(sc.Bytes(), &tn); err != nil {
			return err
		}
		put(event.TurnStartType.Draft(event.TurnStart{Turn: tn.N}))
		prompt := tn.Text
		if tn.Role != "user" {
			prompt = fmt.Sprintf("Turn %d.", tn.N)
		}
		put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(fmt.Sprintf("u%03d", tn.N), vocab.RoleUser, vocab.TextBlock(prompt))}))
		switch tn.Role {
		case "tool":
			call := Call(tn.N)
			args, _ := json.Marshal(map[string]string{"path": fmt.Sprintf("src/pkg%02d/file.go", tn.N/6)})
			put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(fmt.Sprintf("m%03d", tn.N), vocab.RoleAssistant, vocab.ToolUseBlock(call, "read_file", args))}))
			put(event.ToolCall.Draft(event.ToolCallPayload{CallID: call, Name: "read_file", Arguments: string(args)}))
			put(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: call,
				Message: msg(fmt.Sprintf("r%03d", tn.N), vocab.RoleTool, vocab.ToolResultBlock(call, false, vocab.TextPart(tn.Text)))}))
		case "assistant":
			put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(fmt.Sprintf("m%03d", tn.N), vocab.RoleAssistant, vocab.TextBlock(tn.Text))}))
		}
		put(event.TurnEndType.Draft(event.TurnEnd{Turn: tn.N, Reason: event.Reason{Kind: event.ReasonCompleted}}))
		if tn.N%seedGroupTurns == 0 {
			flush()
		}
		if failed != nil {
			return failed
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if flush(); failed != nil {
		return failed
	}
	evs, err := h.Read(ctx, 0, 0)
	if err != nil {
		return err
	}
	var started, results, fences int
	for _, ev := range evs {
		switch ev.Type() {
		case event.TurnStartType.Name():
			started++
		case event.ToolResult.Name():
			results++
		case event.AssistantMessage.Name():
			if strings.Contains(ev.Raw(), "```") {
				fences++
			}
		}
	}
	wantResults, wantFences := Counts(turns)
	if started != turns || results != wantResults || fences != wantFences {
		return fmt.Errorf("the seeded log holds %d turns, %d tool results and %d code fences; the workload is %d, %d and %d", started, results, fences, turns, wantResults, wantFences)
	}
	return nil
}

// seedGroupTurns is how many turns SeedTurns appends per group.
const seedGroupTurns = 20

// Call is the call id of the tool entry n.
func Call(n int) string { return fmt.Sprintf("call_%03d", n) }

// SeedHome runs Seed on tree against the sqlite store of the dsh home at dir,
// before a host starts on it.
func SeedHome(ctx context.Context, tree *cordis.Context, dir, id, cwd string) error {
	return SeedHomeTurns(ctx, tree, dir, id, cwd, Turns)
}

// SeedHomeTurns is SeedHome with the workload of SessionOf(turns).
func SeedHomeTurns(ctx context.Context, tree *cordis.Context, dir, id, cwd string, turns int) (err error) {
	st, err := sqlite.OpenHome(ctx, home.New(dir))
	if err != nil {
		return err
	}
	defer func() {
		if cerr := st.Close(ctx); err == nil {
			err = cerr
		}
	}()
	return SeedTurns(ctx, tree, st, id, cwd, turns)
}
