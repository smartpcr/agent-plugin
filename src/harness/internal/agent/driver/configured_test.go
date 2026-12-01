package driver_test

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// DH-T-AGENT-25: a configured agent's entry is checked at load: a missing or
// unknown start mode, a resume with no session, a relative directory and two
// entries with one session identity are load errors, refused by cordis when
// the driver is used with the config.
func TestConfiguredAgentsAreCheckedAtLoad(t *testing.T) {
	abs, _ := filepath.Abs(".")
	cases := []struct {
		name string
		cfg  driver.Config
		bad  string // the issue path, "" for a valid config
	}{
		{"valid", driver.Config{Agents: []driver.AgentConfig{
			{Label: "a", Start: driver.StartFresh, Dir: abs},
			{Label: "b", Start: driver.StartResumeOrCreate},
			{Label: "c", Start: driver.StartResume, Session: "kept"},
			{Label: "d", Start: driver.StartFresh},
		}}, ""},
		{"no start", driver.Config{Agents: []driver.AgentConfig{{Label: "a"}}}, "agents[0].start"},
		{"unknown start", driver.Config{Agents: []driver.AgentConfig{{Label: "a", Start: "always"}}}, "agents[0].start"},
		{"resume without session", driver.Config{Agents: []driver.AgentConfig{{Label: "a", Start: driver.StartResume}}}, "agents[0].session"},
		{"fresh with session", driver.Config{Agents: []driver.AgentConfig{{Label: "a", Start: driver.StartFresh, Session: "s"}}}, "agents[0].session"},
		{"bad label", driver.Config{Agents: []driver.AgentConfig{{Label: "A b", Start: driver.StartFresh}}}, "agents[0].label"},
		{"relative dir", driver.Config{Agents: []driver.AgentConfig{{Label: "a", Start: driver.StartFresh, Dir: "rel"}}}, "agents[0].dir"},
		{"same label", driver.Config{Agents: []driver.AgentConfig{
			{Label: "a", Start: driver.StartFresh}, {Label: "a", Start: driver.StartFresh}}}, "agents[1].label"},
		// b's derived session id is its label, the one a names.
		{"same session", driver.Config{Agents: []driver.AgentConfig{
			{Label: "a", Start: driver.StartResume, Session: "b"}, {Label: "b", Start: driver.StartResumeOrCreate}}}, "agents[1].session"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.cfg.Validate()
			if c.bad == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			var ce *cordis.ConfigError
			if !errors.As(err, &ce) {
				t.Fatalf("Validate = %v, want a *cordis.ConfigError", err)
			}
			found := false
			for _, is := range ce.Issues {
				found = found || is.Path == c.bad
			}
			if !found {
				t.Fatalf("issues %+v, want one at %s", ce.Issues, c.bad)
			}
			// The injected services are placeholders: a refused config never
			// runs the component.
			root := cordis.New()
			root.Loggers().ClearExporters()
			defer root.Dispose()
			must(agent.Agents.Provide(root, nil))
			must(session.Key.Provide(root, nil))
			must(scope.TableKey.Provide(root, nil))
			must(llm.RuntimeKey.Provide(root, nil))
			must(tools.Key.Provide(root, nil))
			must(prompt.Key.Provide(root, nil))
			f, err := root.Use(driver.Component, c.cfg)
			if err == nil {
				err = f.Wait()
			}
			if !errors.As(err, &ce) {
				t.Fatalf("loading the driver with the config = %v, want a config error", err)
			}
		})
	}
}

// DH-T-AGENT-25: the three start modes through the registry, each in its own
// goroutine: fresh creates a new session, resume-or-create creates its
// session the first time and resumes it once stored, resume opens a stored
// session; a resume of a missing session notifies StartFailed and the others
// still start.
func TestConfiguredAgentsStart(t *testing.T) {
	l := newLife(t, lifeOptions{})
	for _, id := range []session.ID{"kept", "again"} {
		h := must(l.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(id)}}))
		must(0, h.Close(bg))
	}
	var mu sync.Mutex
	var failed []driver.StartFailedNotice
	must(driver.StartFailed.On(l.root, func(_ *cordis.Context, n driver.StartFailedNotice) error {
		mu.Lock()
		failed = append(failed, n)
		mu.Unlock()
		return nil
	}))
	_, owner := l.fiber("standing")
	model := &driver.ModelConfig{Route: route}
	<-driver.StartConfigured(owner, l.reg, []driver.AgentConfig{
		{Label: "fresh", Start: driver.StartFresh, Model: model},
		{Label: "new", Start: driver.StartResumeOrCreate, Model: model},
		{Label: "again", Start: driver.StartResumeOrCreate, Model: model},
		{Label: "kept", Start: driver.StartResume, Session: "kept", Model: model},
		{Label: "gone", Start: driver.StartResume, Session: "gone", Model: model},
	}, nil)

	var live []string
	for _, a := range l.reg.List() {
		live = append(live, string(a.Ref().Session))
	}
	if len(live) != 4 || live[0] != "again" || !strings.HasPrefix(live[1], "fresh-") || live[2] != "kept" || live[3] != "new" {
		t.Fatalf("live agents %v, want again, fresh-<random>, kept and new", live)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(failed) != 1 || failed[0].Label != "gone" || failed[0].Session != "gone" || failed[0].Err == nil {
		t.Fatalf("StartFailed notices %+v, want one for gone", failed)
	}
}
