package builtin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/headless"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// TestMain runs the package's tests through dshbin, which builds the release dsh
// and the claude-standin program once into one temp directory and removes it.
func TestMain(m *testing.M) { dshbin.Main(m) }

// selectModel is the model the selection layer names; the text fixture's client
// reports it too.
const selectModel = "claude-sonnet-4-5"

// releaseWithin bounds one run of the release binary, its whole tree included.
const releaseWithin = 2 * time.Minute

// The errors of a program that dsh gave up on because it did not start within
// dsh's own limit, which a loaded Windows host can reach.
const (
	probeLimit  = "the version probe did not finish within"
	launchLimit = "sandbox/launch-failed: wait for the stage"
)

// repeatStart calls run, which runs the release dsh on a new home, again while its
// stdout holds limit, at most five times, and returns the last run. dsh's limits stay
// as they are, and the test judges the last run whatever it holds.
func repeatStart(t *testing.T, limit string, run func() (*launcher.Host, string)) (*launcher.Host, string) {
	t.Helper()
	for try := 1; ; try++ {
		h, root := run()
		if try == 5 || !strings.Contains(h.Stdout.String(), limit) {
			return h, root
		}
		t.Logf("try %d: %q; repeated on a new home", try, limit)
	}
}

// selectLayer expands testdata/claude-code-select.yml with program, fixture and
// route and writes it to a temp file, returning its path. Each placeholder and
// its quotes become a JSON string, so a Windows path keeps its backslashes.
func selectLayer(t *testing.T, program, fixture, route string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude-code-select.yml"))
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	text := strings.NewReplacer(
		`"{program}"`, quote(program),
		`"{fixture}"`, quote(fixture),
		`"{model}"`, quote(selectModel),
	).Replace(string(raw))
	if route != "claude-code" {
		text = strings.Replace(text, "route: claude-code", "route: "+quote(route), 1)
	}
	if strings.Contains(text, `"{`) {
		t.Fatalf("selection layer keeps a placeholder:\n%s", text)
	}
	p := filepath.Join(t.TempDir(), "claude-code-select.yml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// releaseRun runs the release dsh headless with the selection layer for route and
// returns its host, its home root and the stand-in's record directory.
func releaseRun(t *testing.T, route string) (*launcher.Host, string, string) {
	t.Helper()
	bin := dshbin.Path(t)
	program := dshbin.Program(t, "./internal/testkit/claudestandin/cmd/claude-standin", "e2e")
	fixture, err := filepath.Abs(filepath.Join("..", "..", "llm", "provider", "claudecode", "testdata", "text.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	layer := selectLayer(t, program, fixture, route)
	record := t.TempDir()
	h, root := repeatStart(t, probeLimit, func() (*launcher.Host, string) {
		root := temphome.New(t).Root()
		h, err := launcher.Run(t, releaseWithin, launcher.Program{
			Argv:      []string{bin, "--home", root, "--layer", layer, "headless", "--json", "say ready"},
			Dir:       t.TempDir(),
			Env:       []string{standin.RecordEnv + "=" + record, "ANTHROPIC_API_KEY=", "CLAUDE_CODE_OAUTH_TOKEN="},
			MaxOutput: 4 << 20,
		})
		if err != nil {
			t.Fatalf("%v\nstdout:\n%s\nstderr:\n%s", err, h.Stdout.String(), h.Stderr.String())
		}
		return h, root
	})
	return h, root, record
}

// TestReleaseClaudeCodeRouteAnswersHeadless (DH-D-LLM-12, K1): a dsh built with no
// tags selects llm.claude-code through cli.headless's route config and answers a
// turn over the stand-in client; an unknown route in the same place is refused
// before any client starts, and headless still has no --model flag.
func TestReleaseClaudeCodeRouteAnswersHeadless(t *testing.T) {
	t.Run("claude-code", func(t *testing.T) {
		h, root, record := releaseRun(t, "claude-code")
		out, errOut := h.Stdout.String(), h.Stderr.String()
		if code := h.Process.ExitCode(); code != 0 {
			t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		var res struct{ Type, Session string }
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || res.Type != "run/result" || res.Session == "" {
			t.Fatalf("the last stdout line is not a run/result (%v):\n%s", err, out)
		}
		if !strings.Contains(out, "Hello there.") {
			t.Errorf("stdout lacks the fixture's assistant text:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(record, "seen.json")); err != nil {
			t.Errorf("the stand-in recorded no run: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		st, err := sqlite.Open(ctx, home.New(root).DB())
		if err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		err = st.Export(ctx, &log, res.Session, sqlite.ExportOptions{})
		if cerr := st.Close(ctx); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
		header, selection := false, false
		for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
			var ev struct {
				Type string
				Data string
			}
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("export line %q: %v", line, err)
			}
			switch ev.Type {
			case "request/header":
				// The header names the route; the model in force is the step's
				// model/selection (RequestHeaderPayload carries no model).
				var d struct{ Route string }
				if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
					t.Fatal(err)
				}
				if d.Route == "claude-code" {
					header = true
				}
			case "model/selection":
				var d struct {
					Selection struct{ Route, Model string }
				}
				if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
					t.Fatal(err)
				}
				if d.Selection.Route == "claude-code" && d.Selection.Model == selectModel {
					selection = true
				}
			}
		}
		if !header || !selection {
			t.Errorf("the session names route claude-code in no request header (%v) or route claude-code with model %s in no model/selection (%v):\n%s", header, selectModel, selection, log.String())
		}
	})

	t.Run("no-such-route", func(t *testing.T) {
		h, _, record := releaseRun(t, "no-such-route")
		if h.Process.ExitCode() == 0 {
			t.Fatalf("an unknown route exited 0:\n%s", h.Stdout.String())
		}
		if all := h.Stdout.String() + h.Stderr.String(); !strings.Contains(all, "no-such-route") {
			t.Errorf("the refusal does not name the route:\n%s", all)
		}
		if entries, err := os.ReadDir(record); err != nil || len(entries) != 0 {
			t.Errorf("the stand-in started for an unknown route (%v): %v", err, entries)
		}
	})

	t.Run("no-model-flag", func(t *testing.T) {
		if _, err := headless.Parse([]string{"--model", "x"}); err == nil || !strings.Contains(err.Error(), "--model") {
			t.Errorf("Parse(--model x) = %v, want a usage error naming the flag", err)
		}
	})
}
