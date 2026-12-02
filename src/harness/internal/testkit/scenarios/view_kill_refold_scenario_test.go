//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// view2Events is the session size DH-E-VIEW-2 names; view2MaxTurns bounds the
// filling turns that reach it.
const (
	view2Events   = 500
	view2MaxTurns = 40
)

// TestViewsAfterKillEqualARefold is the DH-E-VIEW-2 scenario
// (docs/harness/areas/session-views.md; DH-D-VIEW-1, DH-D-VIEW-2, DH-D-VIEW-3;
// run in DH-S-27 step 27.8 on a scratch home and scratch repository): after the
// host is killed mid-turn, the list row is never ahead of the log, opening the
// session reads the same history, and a rebuild with its verify option finds no
// difference between stored and refolded rows.
//
// Given the built dsh, a scratch home, a workspace that is a scratch Git
// repository (scratchRepo, guardRepository), the signed-in claude-code route
// registered by a layer that enables the shell tool, and a session of at least
// 500 events built by real-model turns,
// When (1) a turn runs a long shell command (sleep 600) and, once its tool/call
// is durable, the host is killed with no grace (SIGKILL, TerminateProcess);
// (2) a new host on the same home lists sessions without opening this one;
// (3) the session is opened (session/resume); (4) the host is stopped and
// dsh store rebuild --session <id> --verify runs,
// Then (2) the history read back begins with the one read before the kill, and
// the list row says state current, or behind with an asOfSeq not above the
// stored head (DH-ADR-VIEW-2); (3) the resume closes the interrupted turn and
// the opened history begins with the stored one, byte for byte; (4) the verify
// run exits 0 and reports no difference.
// Cleanup: scenario.Run removes the home and workspace; before that the
// workspace's .git and README.md must be unchanged (guardRepository), and on
// failure the home's database files are kept (their path is logged).
//
// Until dsh has the store command (DH-D-STORE-6, app-cli.md sec. 4) and the
// list row carries its view state, steps (2) and (4) fail with the missing
// surface named: the scenario is the boundary those deliverables close.
//
// Inputs: DSH_SCENARIO_VIEW2_LAYER, a layer template over {route} and
// {workspace} that registers the client route, selects the SQLite store and
// enables the shell tool; DSH_SCENARIO_CLAUDE_CODE_MODEL.
//
//dsh:scenario DH-E-VIEW-2
func TestViewsAfterKillEqualARefold(t *testing.T) {
	r := claudeCodeRoute
	scenario.Run(t, "DH-E-VIEW-2", scenario.Needs{
		Bin: true, Deadline: 60 * time.Minute, Programs: []string{"git"},
		Env: []string{"DSH_SCENARIO_VIEW2_LAYER", "DSH_SCENARIO_" + r.Input + "_MODEL"},
	}, func(s *scenario.S) {
		view2Fixture(t, s)
		vars := map[string]string{"workspace": filepath.ToSlash(s.Workspace), "route": r.ID}
		layer := writeLayer(t, expand(need(t, "DSH_SCENARIO_VIEW2_LAYER", "a layer over {route} and {workspace} with the SQLite store and the shell tool"), vars))
		args := []string{"--home", s.Home, "--layer", layer}
		route := &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}

		h1 := startSDK(t, s.Bin, nil, args)
		var created protocol.SessionCreateResult
		h1.call(t, "session/create", protocol.SessionCreateParams{Cwd: s.Workspace, Model: route, PermissionMode: "workspace-write"}, &created)
		session := created.SessionID
		for turn := 1; len(h1.history(t, session)) < view2Events; turn++ {
			if turn > view2MaxTurns {
				t.Fatalf("the session holds %d events after %d turns, want %d", len(h1.history(t, session)), view2MaxTurns, view2Events)
			}
			text := fmt.Sprintf("Turn %d of a test: run `echo view2-%d` with the shell tool five times, one call each, then answer done.", turn, turn)
			h1.awaitRun(t, session, h1.prompt(t, session, text), 10*time.Minute)
		}

		// (1) Kill the host while the long command runs.
		h1.prompt(t, session, "Use the shell tool to run exactly this command and wait for it to finish: sleep 600")
		waitUntil(t, 5*time.Minute, "a durable tool/call running sleep 600", func() bool {
			return anyHolds(ofType(h1.history(t, session), "tool/call"), "sleep 600")
		})
		before := h1.history(t, session)
		keepEvents(t, "history before the kill", before)
		kill(t, h1)
		t.Logf("evidence: DH-E-VIEW-2 (1) killed the host mid-turn at %d events", len(before))

		// (2) A new host lists the session without opening it. The list runs
		// before any history read, so nothing on this host has loaded or folded
		// the session's views when the row is checked. The stored history is
		// read afterwards; with no host running a turn the log only grows on
		// resume, so its head bounds the row's asOfSeq.
		h2 := startSDK(t, s.Bin, nil, args)
		var page json.RawMessage
		h2.call(t, "session/list", protocol.SessionListParams{}, &page)
		stored := h2.history(t, session)
		samePrefix(t, "(2) the history read after the restart", before, stored)
		head := stored[len(stored)-1].Seq
		view2Row(t, page, session, head)

		// (3) Opening closes the interrupted turn over the same history.
		resume(t, h2, session, route, true)
		opened := h2.history(t, session)
		samePrefix(t, "(3) the opened history", stored, opened)
		var closed protocol.LastSeqResult
		h2.call(t, "session/close", protocol.SessionRef{SessionID: session}, &closed)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := h2.Process.StopTree(ctx, 10*time.Second); err != nil {
			t.Fatalf("stopping the second host: %v", err)
		}

		// (4) Stored rows equal refolded rows, in the SQLite store the layer
		// selected for both hosts.
		res := dshIn(t, s, 10*time.Minute, nil, "--layer", layer, "store", "rebuild", "--session", session, "--verify")
		out := strings.TrimSpace(res.stdout + "\n" + res.stderr)
		t.Logf("evidence: DH-E-VIEW-2 (4) dsh store rebuild --session %s --verify: exit %d %s", session, res.code, out)
		if res.code != 0 || !strings.Contains(strings.ToLower(out), "no difference") {
			t.Errorf("(4) dsh store rebuild --verify exited %d without reporting no difference (DH-D-STORE-6):\n%s", res.code, out)
		}
	})
}

// samePrefix fails unless got begins with want, event for event, byte for byte.
func samePrefix(t *testing.T, what string, want, got []protocol.Event) {
	t.Helper()
	if len(got) < len(want) {
		t.Fatalf("%s has %d events, fewer than the %d read before", what, len(got), len(want))
	}
	for i := range want {
		if a, b := mustJSON(t, want[i]), mustJSON(t, got[i]); !bytes.Equal(a, b) {
			t.Fatalf("%s: event %d changed:\nbefore: %s\nafter:  %s", what, i, a, b)
		}
	}
}

// view2Row checks session's row of a raw session/list page: its view state is
// current, or behind with an asOfSeq, and no stored seq is above head
// (DH-ADR-VIEW-2: every value carries its state and AsOfSeq).
func view2Row(t *testing.T, page json.RawMessage, session string, head int64) {
	t.Helper()
	var list struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(page, &list); err != nil {
		t.Fatalf("(2) session/list: %v\n%s", err, page)
	}
	for _, row := range list.Sessions {
		if row["sessionId"] != session {
			continue
		}
		t.Logf("evidence: DH-E-VIEW-2 (2) list row at head %d: %v", head, row)
		seq, hasSeq := row["asOfSeq"].(float64)
		if hasSeq && int64(seq) > head {
			t.Errorf("(2) the list row's asOfSeq %d is above the stored head %d", int64(seq), head)
		}
		switch row["state"] {
		case "current":
		case "behind":
			if !hasSeq {
				t.Errorf("(2) the list row is behind without its asOfSeq: %v", row)
			}
		default:
			t.Errorf("(2) the list row says state %v, want current, or behind with its asOfSeq (DH-ADR-VIEW-2): %v", row["state"], row)
		}
		return
	}
	t.Errorf("(2) session/list has no row for %s:\n%s", session, page)
}

// view2Fixture makes the workspace a scratch Git repository and registers the
// scenario's two cleanups in the order that keeps the failure evidence:
// keepDatabase first, so that it runs last, after guardRepository's assertions
// (scenario cleanups run last first) and before the home removal scenario.Run
// registered before the body. A guard that finds the repository changed thus
// still leaves the database kept.
func view2Fixture(t *testing.T, s *scenario.S) {
	t.Helper()
	scratchRepo(t, s.Workspace)
	keepDatabase(s, s.Home)
	guardRepository(t, s, "DH-E-VIEW-2", s.Workspace)
}

// keepDatabase copies the home's database files to a directory kept past the
// run when the scenario fails, and logs its path and files as evidence. It
// registers with s.Cleanup, whose functions run last first before the home's
// removal that scenario.Run registered first, so the files still exist when it
// copies them; a copy that fails, or a home with no database file, fails the
// scenario's cleanup instead of logging an empty directory as kept.
func keepDatabase(s *scenario.S, home string) {
	s.Helper()
	s.Cleanup(func() {
		if !s.Failed() {
			return
		}
		kept, files, err := copyDatabase(home)
		switch {
		case err != nil:
			s.Errorf("keeping the database files of %s: %v (copied so far to %q: %v)", home, err, kept, files)
		case len(files) == 0:
			s.Errorf("keeping the database files of %s: the home holds none", home)
		default:
			s.Logf("evidence: kept the database files of %s at %s: %s", home, kept, strings.Join(files, ", "))
		}
	})
}

// copyDatabase copies every *.db* and *.sqlite* file below home (WAL and journal
// files included) to a new temporary directory that outlives the scenario, and
// returns it with the copied paths relative to home. A missing home, or any file
// that cannot be read or written, is an error: nothing is reported kept that was
// not.
func copyDatabase(home string) (kept string, files []string, err error) {
	if _, err := os.Stat(home); err != nil {
		return "", nil, err
	}
	kept, err = os.MkdirTemp("", "dsh-scenario-db-*")
	if err != nil {
		return "", nil, err
	}
	err = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !(strings.Contains(d.Name(), ".db") || strings.Contains(d.Name(), ".sqlite")) {
			return nil
		}
		rel, err := filepath.Rel(home, p)
		if err != nil {
			return err
		}
		if err := copyDatabaseFile(p, filepath.Join(kept, rel)); err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return kept, files, err
}

func copyDatabaseFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
