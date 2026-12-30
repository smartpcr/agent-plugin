//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_contribution_points.feature:
// the shell's contribution points (DH-T-UICORE; TC-08a). Proofs are in-process:
// a cordis tree holding the real ui/shell, a feature loaded and unloaded as a
// fiber below the root, and the real host/stream hub writing shell events into
// an in-memory stream body (the fake hub writer). Nothing is skipped.

import (
	"context"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var cpMarkView = ui.Register[template.HTML]("e2e.contribution.mark",
	template.Must(ui.Template("e2e.contribution").Parse(`{{define "e2e.contribution.mark"}}{{.}}{{end}}`)))

// cpMark is v as trusted HTML through a registered view: the strings are markup
// the steps write themselves.
func cpMark(v string) ui.SafeHTML {
	h, err := cpMarkView.HTML(ui.Req{}, template.HTML(v))
	if err != nil {
		panic(err)
	}
	return h
}

func cpText(v string) func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
	return func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) { return cpMark(v), nil }
}

// cpRegion maps the layout element a scenario names to the shell region filling it.
func cpRegion(id string) (string, error) {
	switch id {
	case "#header":
		return shell.RegionHeader, nil
	case "#nav":
		return shell.RegionNav, nil
	}
	return "", fmt.Errorf("no shell region for %q", id)
}

// cpWire is an in-memory stream body.
type cpWire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *cpWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *cpWire) Flush() error { return nil }

// fills are the data of the shell events written so far that fill element id.
func (w *cpWire) fills(id string) []string {
	w.mu.Lock()
	text := w.buf.String()
	w.mu.Unlock()
	var out []string
	for _, block := range strings.Split(text, "\n\n") {
		if !strings.HasPrefix(block, "event: "+stream.EventShell+"\n") {
			continue
		}
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if d, ok := strings.CutPrefix(line, "data: "); ok {
				data = append(data, d)
			}
		}
		if ev := strings.Join(data, "\n"); strings.HasPrefix(ev, `<div id="`+id+`" hx-swap-oob="innerHTML"`) {
			out = append(out, ev)
		}
	}
	return out
}

// cpJournal is a session journal that never delivers and stays open.
type cpJournal struct{ ch chan event.Record }

func (j cpJournal) Events() <-chan event.Record { return j.ch }
func (j cpJournal) Err() error                  { return nil }
func (j cpJournal) Close()                      {}

func cpWait(what string, cond func() bool) error {
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", what)
		}
		<-tick.C
	}
	return nil
}

type cpState struct {
	root  *cordis.Context
	shell shell.Shell
	hub   stream.Hub

	ownerName string
	region    string
	epoch     uint64

	feature     *cordis.Fiber
	featureName string
	loadErr     error

	conn   interface{ Close() }
	wire   *cpWire
	navID  string
	before int
}

func (s *cpState) dispose() {
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
}

func (s *cpState) settle(name string, body func(*cordis.Context) error) (*cordis.Fiber, error) {
	f, err := s.root.Apply(name, body)
	if err != nil {
		return nil, fmt.Errorf("apply %s: %w", name, err)
	}
	return f, f.Wait()
}

// --- Scenario: Second writer for a One region fails at load ---

func (s *cpState) oneRegionOwnedBy(id, owner string) error {
	region, err := cpRegion(id)
	if err != nil {
		return err
	}
	if owner != shell.Name {
		return fmt.Errorf("the owner is %q, the scenario's shell component is %q", owner, shell.Name)
	}
	s.root, s.shell, s.ownerName, s.region = cordis.New(cordis.WithExporters()), shell.New(), owner, region
	return nil
}

// ownerContributes loads the owner: it declares the One region and contributes
// id to it, once from its own fiber and once from a fiber loaded below it.
func (s *cpState) ownerContributes(id, region string) error {
	r, err := cpRegion(region)
	if err != nil {
		return err
	}
	if r != s.region {
		return fmt.Errorf("the owner declared %s, not %s", s.region, r)
	}
	if _, err := s.settle(s.ownerName, func(c *cordis.Context) error {
		if err := s.shell.Declare(c, shell.Region{Name: r, Kind: shell.One, Phases: []string{"override", "default"}}); err != nil {
			return err
		}
		if err := s.shell.Contribute(c, shell.Contribution{Region: r, ID: id, Phase: "default", Render: cpText(id)}); err != nil {
			return err
		}
		sub, err := c.Apply(s.ownerName+".part", func(c *cordis.Context) error {
			return s.shell.Contribute(c, shell.Contribution{Region: r, ID: id + ".part", Phase: "default", Priority: 1, Render: cpText("")})
		})
		if err != nil {
			return err
		}
		return sub.Wait()
	}); err != nil {
		return fmt.Errorf("the owner's own contributions to its One region were refused: %w", err)
	}
	s.epoch = s.shell.Epoch()
	return nil
}
func (s *cpState) featureContributes(name, id, region string) error {
	r, err := cpRegion(region)
	if err != nil {
		return err
	}
	s.featureName = name
	s.feature, s.loadErr = s.settle(name, func(c *cordis.Context) error {
		return s.shell.Contribute(c, shell.Contribution{Region: r, ID: id, Phase: "override", Render: cpText(id)})
	})
	return nil
}

func (s *cpState) loadFails(name string) error {
	if name != s.featureName {
		return fmt.Errorf("no load of %q was attempted", name)
	}
	if s.loadErr == nil {
		return fmt.Errorf("%s's contribution to %s's One region loaded", name, s.ownerName)
	}
	return nil
}

func (s *cpState) errorNames(region, owner string) error {
	r, err := cpRegion(region)
	if err != nil {
		return err
	}
	for _, want := range []string{`"` + r + `"`, `"` + owner + `"`, "one writer per region"} {
		if !strings.Contains(s.loadErr.Error(), want) {
			return fmt.Errorf("load error %q does not name %s", s.loadErr, want)
		}
	}
	return nil
}

func (s *cpState) epochUnchanged() error {
	if got := s.shell.Epoch(); got != s.epoch {
		return fmt.Errorf("a refused contribution moved the epoch from %d to %d", s.epoch, got)
	}
	return nil
}

func (s *cpState) stillRenders(region, id string) error {
	r, err := cpRegion(region)
	if err != nil {
		return err
	}
	if got := s.shell.RenderRegion(context.Background(), ui.Req{}, r, shell.Scope{}, ui.SafeHTML{}).String(); got != id {
		return fmt.Errorf("%s = %q, want the owner's %q", region, got, id)
	}
	return nil
}

func (s *cpState) notPlaced(id string) error {
	for _, c := range s.shell.Contributions() {
		if c.ID == id {
			return fmt.Errorf("the refused contribution is placed: %+v", c.Contribution)
		}
	}
	return nil
}

// --- Scenario: A feature's UI leaves with it ---

func (s *cpState) regionsWithSource(owner string) error {
	s.root, s.shell, s.hub = cordis.New(cordis.WithExporters()), shell.New(shell.WithTabIDs(func() string { return "t" })), stream.New()
	_, err := s.settle(owner, func(c *cordis.Context) error {
		for _, r := range []shell.Region{{Name: shell.RegionNotices, Kind: shell.List}, {Name: shell.RegionNav, Kind: shell.List},
			{Name: shell.RegionHeader, Kind: shell.List}, {Name: shell.RegionAside, Kind: shell.Keyed}} {
			if err := s.shell.Declare(c, r); err != nil {
				return err
			}
		}
		return s.hub.Register(c, shell.Source(s.shell, nil))
	})
	return err
}

func (s *cpState) featureContributing(name, region, item string) error {
	r, err := cpRegion(region)
	if err != nil {
		return err
	}
	s.featureName, s.navID = name, strings.TrimPrefix(region, "#")
	s.feature, err = s.settle(name, func(c *cordis.Context) error {
		return s.shell.Contribute(c, shell.Contribution{Region: r, ID: name + ".link", Render: cpText(`<a href="/` + name + `">` + item + `</a>`)})
	})
	if err != nil {
		return fmt.Errorf("%s did not load: %w", name, err)
	}
	return nil
}

func (s *cpState) page() (string, error) {
	var b strings.Builder
	if err := s.shell.Render(context.Background(), &b, ui.Req{Lang: "en"}, shell.Page{Title: "T", Main: cpMark("<p>main</p>")}); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (s *cpState) renderShows(item string) error {
	p, err := s.page()
	if err != nil {
		return err
	}
	if !strings.Contains(p, item) {
		return fmt.Errorf("the page lacks %q while the feature is loaded", item)
	}
	return nil
}

func (s *cpState) streamBaseline(region, item string) error {
	s.wire = &cpWire{}
	c, err := s.hub.Connect(context.Background(), stream.Request{Tab: s.hub.NewTab(access.OwnerPrincipal()).ID(),
		Kind: stream.KindSession, Session: "s1", Journal: cpJournal{make(chan event.Record)},
		Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "en"}, Writer: s.wire})
	if err != nil {
		return err
	}
	s.conn = c
	id := strings.TrimPrefix(region, "#")
	if err := cpWait("the baseline "+region, func() bool { return len(s.wire.fills(id)) == 1 }); err != nil {
		return err
	}
	if got := s.wire.fills(id)[0]; !strings.Contains(got, item) {
		return fmt.Errorf("baseline %s = %q, want %q", region, got, item)
	}
	s.before = 1
	return nil
}

func (s *cpState) featureUnloads(name string) error {
	if name != s.featureName || s.feature == nil {
		return fmt.Errorf("%q is not loaded", name)
	}
	s.epoch = s.shell.Epoch()
	s.feature.Dispose()
	return nil
}

func (s *cpState) epochIncrements() error {
	if got := s.shell.Epoch(); got != s.epoch+1 {
		return fmt.Errorf("Epoch = %d after the unload, want %d", got, s.epoch+1)
	}
	return nil
}

func (s *cpState) renderLacks(item string) error {
	p, err := s.page()
	if err != nil {
		return err
	}
	if strings.Contains(p, item) {
		return fmt.Errorf("the next shell render still shows the unloaded feature's %q", item)
	}
	return nil
}

func (s *cpState) oneReplacement(region string) error {
	id := strings.TrimPrefix(region, "#")
	if err := cpWait("the "+region+" replacement", func() bool { return len(s.wire.fills(id)) > s.before }); err != nil {
		return err
	}
	// Give a duplicate replacement 100 ms to arrive before counting, ending
	// the window early once one has.
	window := time.NewTimer(100 * time.Millisecond)
	defer window.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
hold:
	for len(s.wire.fills(id))-s.before <= 1 {
		select {
		case <-window.C:
			break hold
		case <-tick.C:
		}
	}
	if got := s.wire.fills(id)[s.before:]; len(got) != 1 {
		return fmt.Errorf("the unload wrote %d %s replacements, want one: %q", len(got), region, got)
	}
	return nil
}

func (s *cpState) replacementLacks(item string) error {
	got := s.wire.fills(s.navID)[s.before]
	if strings.Contains(got, item) {
		return fmt.Errorf("replacement %q still carries %q", got, item)
	}
	if want := `data-shell-epoch="` + strconv.FormatUint(s.epoch+1, 10) + `"`; !strings.Contains(got, want) {
		return fmt.Errorf("replacement %q does not carry %s", got, want)
	}
	return nil
}

func (s *cpState) noContributionOf(name string) error {
	for _, c := range s.shell.Contributions() {
		if c.Owner == s.feature || c.ID == name+".link" {
			return fmt.Errorf("the unloaded %s's contribution is still listed: %+v", name, c.Contribution)
		}
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_contribution_points(ctx *godog.ScenarioContext) {
	s := &cpState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^region "([^"]+)" of kind One owned by "([^"]+)"$`, s.oneRegionOwnedBy)
	ctx.Step(`^the owner contributes "([^"]+)" to "([^"]+)"$`, s.ownerContributes)
	ctx.Step(`^a feature "([^"]+)" contributes "([^"]+)" to "([^"]+)"$`, s.featureContributes)
	ctx.Step(`^the load of "([^"]+)" fails$`, s.loadFails)
	ctx.Step(`^the load error names the region "([^"]+)" and the owner "([^"]+)"$`, s.errorNames)
	ctx.Step(`^the shell's Epoch is unchanged$`, s.epochUnchanged)
	ctx.Step(`^"([^"]+)" still renders the owner's "([^"]+)"$`, s.stillRenders)
	ctx.Step(`^no contribution "([^"]+)" is placed$`, s.notPlaced)

	ctx.Step(`^the shell regions declared by "([^"]+)" with its stream source on a hub$`, s.regionsWithSource)
	ctx.Step(`^a feature "([^"]+)" contributing a "([^"]+)" item "([^"]+)"$`, s.featureContributing)
	ctx.Step(`^the shell render shows "([^"]+)"$`, s.renderShows)
	ctx.Step(`^an in-memory stream subscribed to the shell whose baseline "([^"]+)" shows "([^"]+)"$`, s.streamBaseline)
	ctx.Step(`^the feature "([^"]+)" unloads$`, s.featureUnloads)
	ctx.Step(`^the shell's Epoch increments by one$`, s.epochIncrements)
	ctx.Step(`^the next shell render lacks "([^"]+)"$`, s.renderLacks)
	ctx.Step(`^the stream receives exactly one shell replacement for "([^"]+)"$`, s.oneReplacement)
	ctx.Step(`^that replacement lacks "([^"]+)" and carries the new Epoch$`, s.replacementLacks)
	ctx.Step(`^no contribution of "([^"]+)" is placed$`, s.noContributionOf)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_contribution_points(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "dh_s_20_ui_shell_and_design_system_contribution_points",
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_contribution_points,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_contribution_points.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("dh_s_20_ui_shell_and_design_system_contribution_points: a scenario failed or is undefined")
	}
}
