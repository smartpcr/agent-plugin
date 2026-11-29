//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_typed_partial_library.feature:
// C72, the typed partial library ui/kit (DH-T-UIKIT-2; TC-09a). Proofs are
// in-process: the registered kit views render into a buffer. Nothing is skipped.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

const tplToken = "form-p1"

type tplState struct {
	button kit.Button
	data   kit.Data
	err    error
	out    string
}

func tplLang(lang string) (ui.Req, error) {
	for _, l := range ui.Langs {
		if l == lang {
			return ui.Req{Lang: lang}, nil
		}
	}
	return ui.Req{}, fmt.Errorf("language %q is not in ui.Langs %v", lang, ui.Langs)
}

// --- Scenario: Button without a name fails validation ---

func (s *tplState) aButtonWithNoLabel(route string) error {
	s.button = kit.Button{Action: kit.Action{Do: &kit.Request{
		Route: route,
		Path:  "/sessions/s1/cancel",
		Token: tplToken,
	}}}
	return nil
}

func (s *tplState) itIsValidated() error {
	s.err = s.button.Validate()
	return nil
}

func (s *tplState) errorNamesMissingName(route string) error {
	if s.err == nil {
		return errors.New("Validate accepted a button with no accessible name")
	}
	if !errors.Is(s.err, kit.ErrInvalid) {
		return fmt.Errorf("Validate error %v does not wrap kit.ErrInvalid", s.err)
	}
	for _, want := range []string{"no accessible name", route} {
		if !strings.Contains(s.err.Error(), want) {
			return fmt.Errorf("Validate error %q does not name %q", s.err, want)
		}
	}
	return nil
}

func (s *tplState) renderingFailsAndWritesNothing() error {
	var w bytes.Buffer
	err := kit.Views.Button.Render(&w, ui.Req{Lang: "en"}, s.button)
	if err == nil {
		return errors.New("Render accepted a button with no accessible name")
	}
	if w.Len() != 0 {
		return fmt.Errorf("a refused button wrote %q", w.String())
	}
	return nil
}

func (s *tplState) givenLabelAndRendered(key, lang string) error {
	env, err := tplLang(lang)
	if err != nil {
		return err
	}
	if !msg.Has(msg.Key(key)) {
		return fmt.Errorf("label key %q is not in the catalogue", key)
	}
	s.button.ID = "cancel"
	s.button.Label = kit.Msg(msg.Key(key))
	if err := s.button.Validate(); err != nil {
		return fmt.Errorf("Validate of the labelled button: %w", err)
	}
	var w bytes.Buffer
	if err := kit.Views.Button.Render(&w, env, s.button); err != nil {
		return fmt.Errorf("Render of the labelled button: %w", err)
	}
	s.out = w.String()
	return nil
}

func (s *tplState) outputIsElementLabelled(tag, label string) error {
	if !strings.Contains(s.out, tag) {
		return fmt.Errorf("output %q has no %s element", s.out, tag)
	}
	if want := `<span class="k-button-label">` + label + `</span></button>`; !strings.Contains(s.out, want) {
		return fmt.Errorf("output %q lacks the label %q", s.out, want)
	}
	return nil
}

func (s *tplState) outputCarriesRouteAndToken(route, token string) error {
	for _, want := range []string{
		`data-route="` + route + `"`,
		`<input type="hidden" name="_token" value="` + token + `">`,
		`method="post" action="/sessions/s1/cancel"`,
		`hx-post="/sessions/s1/cancel"`,
	} {
		if !strings.Contains(s.out, want) {
			return fmt.Errorf("output %q lacks %s", s.out, want)
		}
	}
	return nil
}

func (s *tplState) outputPassesLint() error {
	if err := kit.Lint(s.out); err != nil {
		return fmt.Errorf("kit lint of %q: %w", s.out, err)
	}
	return nil
}

// --- Scenario: Data renders escaped text only ---

func (s *tplState) aDataWithValue(v string) error {
	s.data = kit.Data{Value: v}
	return nil
}

func (s *tplState) dataIsRendered() error {
	if err := s.data.Validate(); err != nil {
		return fmt.Errorf("Validate of data: %w", err)
	}
	var w bytes.Buffer
	if err := kit.Views.Data.Render(&w, ui.Req{Lang: "en"}, s.data); err != nil {
		return fmt.Errorf("Render of data: %w", err)
	}
	s.out = w.String()
	return nil
}

func (s *tplState) outputIsExactly(want string) error {
	if s.out != want {
		return fmt.Errorf("output %q, want %q", s.out, want)
	}
	return nil
}

func (s *tplState) outputContainsNoElement() error {
	if strings.ContainsAny(s.out, "<>") {
		return fmt.Errorf("output %q contains markup", s.out)
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_typed_partial_library(ctx *godog.ScenarioContext) {
	s := &tplState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = tplState{}
		return c, nil
	})

	ctx.Step(`^a kit\.Button whose action is the "([^"]*)" request with no label key$`, s.aButtonWithNoLabel)
	ctx.Step(`^it is validated$`, s.itIsValidated)
	ctx.Step(`^it returns an error naming the missing accessible name of "([^"]*)"$`, s.errorNamesMissingName)
	ctx.Step(`^rendering it fails and writes nothing$`, s.renderingFailsAndWritesNothing)
	ctx.Step(`^the button is given the label key "([^"]*)" and rendered in "([^"]*)"$`, s.givenLabelAndRendered)
	ctx.Step(`^the output is a "([^"]*)" element labelled "([^"]*)"$`, s.outputIsElementLabelled)
	ctx.Step(`^the output carries the route name "([^"]*)" and the form token "([^"]*)"$`, s.outputCarriesRouteAndToken)
	ctx.Step(`^the output passes the kit lint$`, s.outputPassesLint)

	ctx.Step(`^a kit\.Data whose value is "([^"]*)"$`, s.aDataWithValue)
	ctx.Step(`^it is rendered$`, s.dataIsRendered)
	ctx.Step(`^the output is exactly "([^"]*)"$`, s.outputIsExactly)
	ctx.Step(`^the output contains no element$`, s.outputContainsNoElement)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_typed_partial_library(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_typed_partial_library,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_typed_partial_library.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("typed partial library scenarios failed")
	}
}
