package program_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/toolcmd"
	"github.com/smartpcr/agent-plugin/src/harness/internal/program"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

var fixedLimits = tools.ScriptLimits{NestedCallsPerMinute: 120, MaxNestedCalls: 200, MaxPending: 16,
	MaxParallelNested: 4, MaxNestedValueBytes: 1 << 20, MaxConnections: 8, RequestTimeout: 5 * time.Minute}

// DH-T-PTC-1: for a fixed tool set and bounds the section equals the stored text.
func TestContractGolden(t *testing.T) {
	got := program.Contract(program.Facts{Limits: fixedLimits, Tools: []string{"glob", "grep", "read"},
		Shells: []string{"bash", "pwsh"}, Example: true})
	golden.Assert(t, "program/contract", got+"\n")
	if strings.Contains(got, "run_in_background") {
		t.Error("the contract names run_in_background")
	}
	for _, want := range append([]string{toolcmd.Synopsis, "DSH_WORKFLOW_ARGS", "do not retry", "logged",
		"not in a background job", "except files", "--args-file"}, statusLines()...) {
		if !strings.Contains(got, want) {
			t.Errorf("the contract lacks %q", want)
		}
	}
}

func statusLines() []string {
	var out []string
	for _, s := range toolcmd.Statuses {
		out = append(out, "- "+strconv.Itoa(s.Status)+": "+s.Meaning)
	}
	return out
}

func TestContractWithoutHostingToolIsEmpty(t *testing.T) {
	if got := program.Contract(program.Facts{Limits: fixedLimits, Tools: []string{"grep"}, Example: true}); got != "" {
		t.Fatalf("no shell, got %q", got)
	}
}

func TestConfigValidate(t *testing.T) {
	for _, hosts := range [][]string{{""}, {" bash"}, {"bash", "bash"}} {
		if err := (program.Config{Hosts: hosts}).Validate(); err == nil {
			t.Errorf("hosts %q: no error", hosts)
		}
	}
	if err := (program.Config{Hosts: []string{"bash", "pwsh"}}).Validate(); err != nil {
		t.Error(err)
	}
}

type nopLog struct{}

func (nopLog) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{}, nil
}
func (nopLog) Flush(context.Context) (event.Offset, error) { var o event.Offset; return o, nil }

type hostIn struct{}
type hostOut struct {
	Env bool `json:"env"`
}

type env struct {
	root   *cordis.Context
	tools  tools.Service
	prompt *prompt.Service
	minted map[string]error
}

func newEnv(t *testing.T, mount *program.Config) *env {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	use := func(c *cordis.Component, cfg any) {
		f, err := root.Use(c, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
	}
	use(scope.Component, cordis.None{})
	use(core.Component, cordis.None{})
	use(prompt.Component, prompt.Config{})
	use(endpoint.Component, endpoint.Config{})
	e := &env{root: root, minted: map[string]error{}}
	g, err := root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) error {
		var err error
		if e.tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		e.prompt, err = prompt.Key.Get(c)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	host := func(name string) *tools.Declaration {
		return tools.Define(tools.Spec[hostIn, hostOut]{Name: name, Description: "Runs a script.", HostsScripts: tools.HostsCall,
			Run: func(_ context.Context, _ hostIn, run tools.Run) (hostOut, error) {
				_, err := run.ScriptEnv()
				e.minted[name] = err
				return hostOut{Env: err == nil}, nil
			}})
	}
	read := tools.Define(tools.Spec[hostIn, hostOut]{Name: "read", Description: "Reads.",
		Run: func(context.Context, hostIn, tools.Run) (hostOut, error) { return hostOut{}, nil }})
	if _, err := e.tools.RegisterSet(root, []*tools.Declaration{host("bash"), host("other"), read}); err != nil {
		t.Fatal(err)
	}
	if mount != nil {
		use(program.Component, *mount)
	}
	return e
}

func (e *env) section(t *testing.T) (string, bool) {
	t.Helper()
	v, err := e.tools.Resolve(context.Background(), tools.Target{})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	a, err := e.prompt.Assemble(context.Background(), prompt.Input{View: v})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range a.Sections {
		if s.Name == program.SectionName {
			if want := program.Contract(program.FactsOf(v, program.DefaultHosts, e.tools.ScriptLimits(), true)); s.Text != want {
				t.Errorf("section text differs from Contract:\n%s", golden.Diff(want, s.Text))
			}
			return s.Text, true
		}
	}
	return "", false
}

// mint runs one call of tool and reports whether its body got a token.
func (e *env) mint(t *testing.T, tool string) error {
	t.Helper()
	v, err := e.tools.Resolve(context.Background(), tools.Target{})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	if _, err := e.tools.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: nopLog{},
		Calls: []tools.CallRequest{{ID: "c-" + tool, Name: tool, Arguments: "{}"}}}); err != nil {
		t.Fatal(err)
	}
	got, ok := e.minted[tool]
	if !ok {
		t.Fatalf("%s did not run", tool)
	}
	return got
}

// DH-T-PTC-1: mounted, script calls are allowed for the configured hosting tools
// only and the section is present; unmounted, neither exists.
func TestMountedAndUnmounted(t *testing.T) {
	t.Run("mounted", func(t *testing.T) {
		e := newEnv(t, &program.Config{})
		text, ok := e.section(t)
		if !ok || !strings.Contains(text, "`bash`") || strings.Contains(text, "`pwsh`") || strings.Contains(text, "`other`") {
			t.Fatalf("section %v:\n%s", ok, text)
		}
		if !strings.Contains(text, "Tools a script may call: ") || !strings.Contains(text, "read") {
			t.Errorf("section lacks the reachable tools:\n%s", text)
		}
		if err := e.mint(t, "bash"); err != nil {
			t.Errorf("bash: %v", err)
		}
		if err := e.mint(t, "other"); !isUnavailable(err) {
			t.Errorf("other (not configured): %v", err)
		}
	})
	t.Run("unmounted", func(t *testing.T) {
		e := newEnv(t, nil)
		if text, ok := e.section(t); ok {
			t.Fatalf("section present:\n%s", text)
		}
		if err := e.mint(t, "bash"); !isUnavailable(err) {
			t.Errorf("bash: %v", err)
		}
	})
	t.Run("no examples", func(t *testing.T) {
		off := false
		e := newEnv(t, &program.Config{Hosts: []string{"bash", "other"}, Example: &off})
		v, err := e.tools.Resolve(context.Background(), tools.Target{})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		text := program.Contract(program.FactsOf(v, []string{"bash", "other"}, e.tools.ScriptLimits(), false))
		if strings.Contains(text, "Example (") || !strings.Contains(text, "`bash` or `other`") {
			t.Errorf("text:\n%s", text)
		}
		if err := e.mint(t, "other"); err != nil {
			t.Errorf("other (configured): %v", err)
		}
	})
}

func isUnavailable(err error) bool {
	var te *tools.Error
	return errors.As(err, &te) && te.Code == tools.CodeEndpointUnavailable
}
