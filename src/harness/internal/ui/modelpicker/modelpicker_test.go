package modelpicker_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/modelpicker"
)

func catalogue(t *testing.T) *llm.Catalogue {
	t.Helper()
	entry := func(id, route, model, name string) llm.Entry {
		return llm.Entry{ID: vocab.RouteID(id), Route: vocab.RouteID(route), Model: model, Wire: llm.WireAnthropic, DisplayName: name, ContextWindow: 1000}
	}
	c, err := llm.NewCatalogue("ds/chat",
		entry("ds/chat", string(modelpicker.VendorRoute), "deepseek-chat", "DeepSeek Chat"),
		entry("ds/reasoner", string(modelpicker.VendorRoute), "deepseek-reasoner", "DeepSeek Reasoner"),
		entry("cc/sonnet", "claude-code", "sonnet", "Sonnet"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every route advertises efforts here; the picker must still offer none for
// the vendor route.
func levels(vocab.RouteID, string) []string { return []string{"low", "high"} }

// DH-T-UICHAT-15 (D-7): the picker groups by route and marks the current
// choice; the vendor route draws no effort selector, another route draws its
// advertised levels with the current one selected; a selection the catalogue
// does not hold shows "Select model".
func TestPicker(t *testing.T) {
	cat := catalogue(t)
	cur := agent.ModelSelection{Route: modelpicker.VendorRoute, Model: "deepseek-reasoner"}

	p := modelpicker.Build(cat, levels, cur, "")
	var routes []string
	for _, g := range p.Groups {
		routes = append(routes, g.Route)
	}
	if !slices.Equal(routes, []string{string(modelpicker.VendorRoute), "claude-code"}) || p.Chosen != "ds/reasoner" ||
		!p.Groups[0].Options[1].Current || p.Groups[0].Options[0].Current || p.Efforts != nil || p.Missing {
		t.Fatalf("vendor current: %+v", p)
	}
	p.Session = "s1"
	h, err := modelpicker.HTML(ui.Req{Lang: "en"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if s := h.String(); strings.Contains(s, `name="effort"`) || !strings.Contains(s, `<option value="ds/reasoner" selected data-current="yes">DeepSeek Reasoner</option>`) ||
		!strings.Contains(s, `hx-put="/sessions/s1/model"`) {
		t.Fatalf("vendor form: %s", s)
	}

	// Choosing another route's model draws its levels.
	p = modelpicker.Build(cat, levels, agent.ModelSelection{Route: "claude-code", Model: "sonnet", Controls: vocab.Controls{Effort: "high"}}, "")
	if p.Chosen != "cc/sonnet" || !slices.Equal(p.Efforts, []string{"low", "high"}) || p.Effort != "high" {
		t.Fatalf("claude-code current: %+v", p)
	}
	h, err = modelpicker.HTML(ui.Req{Lang: "en"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if s := h.String(); !strings.Contains(s, `<select class="k-input" id="model-picker-effort" name="effort">`) || !strings.Contains(s, `<option value="high" selected>high</option>`) {
		t.Fatalf("claude-code form: %s", s)
	}
	if p = modelpicker.Build(cat, levels, cur, "ds/chat"); p.Chosen != "ds/chat" || p.Efforts != nil {
		t.Fatalf("vendor chosen: %+v", p)
	}

	// A stored selection gone from the catalogue.
	p = modelpicker.Build(cat, levels, agent.ModelSelection{Route: "gone"}, "")
	h, err = modelpicker.HTML(ui.Req{Lang: "en"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Missing || p.Chosen != "" || !strings.Contains(h.String(), `<option value="" selected>Select model</option>`) {
		t.Fatalf("missing: %+v %s", p, h)
	}
}

// A session with no live agent (a host restarted since) shows the choice its
// log holds, effort included, not the catalogue's default; a session that
// chose nothing shows none.
func TestPickerReadsADormantSessionsChoice(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	defer root.Dispose()
	svc := session.NewService(root, memstore.New(), session.Config{})
	for _, id := range []session.ID{"chose", "fresh"} {
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
		if err != nil {
			t.Fatal(err)
		}
		if id == "chose" {
			m, err := agent.OpenModel(ctx, h, agent.ModelOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Select(ctx, agent.ModelSelection{Route: "claude-code", Model: "sonnet", Controls: vocab.Controls{Effort: "high"}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	chose, err := modelpicker.Stored(ctx, svc, "chose")
	if err != nil {
		t.Fatal(err)
	}
	p := modelpicker.Build(catalogue(t), levels, chose, "")
	if p.Chosen != "cc/sonnet" || p.Effort != "high" || !p.Groups[1].Options[0].Current {
		t.Fatalf("dormant session's picker %+v, want cc/sonnet at high effort", p)
	}
	if sel, err := modelpicker.Stored(ctx, svc, "fresh"); err != nil || sel.Route != "" {
		t.Fatalf("a session that chose nothing reads %+v, %v", sel, err)
	}
	// A log that cannot be read is an error, not a session that chose nothing
	// (drawn as the catalogue default).
	if sel, err := modelpicker.Stored(ctx, svc, "gone"); err == nil {
		t.Fatalf("an unreadable session reads %+v with no error", sel)
	}
	broken := errors.New("disk on fire")
	if _, err := modelpicker.Stored(ctx, failing{broken}, "chose"); !errors.Is(err, broken) {
		t.Fatalf("a failed read gave %v, want %v", err, broken)
	}
}

type failing struct{ err error }

func (f failing) OpenRead(context.Context, session.ID) (session.ReadSession, func(), error) {
	return nil, nil, f.err
}
