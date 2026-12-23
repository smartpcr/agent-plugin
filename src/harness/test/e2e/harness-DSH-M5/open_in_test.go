//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// The e2e suite of Stage 3.5 (C179, C183): each scenario runs the package test
// that holds its proof. A test that does not run is a failure: the output must
// name its pass.

type oiState struct {
	name, out string
	err       error
}

func (s *oiState) run(name, pkg string, args ...string) error {
	root, err := ufiModuleRoot()
	if err != nil {
		return err
	}
	cmd := exec.Command("go", append(append([]string{"test", "-v"}, args...), "-run", "^"+name+"$", pkg)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	s.name, s.out, s.err = name, string(out), err
	return nil
}

func (s *oiState) passed() error {
	if s.err != nil || !strings.Contains(s.out, "--- PASS: "+s.name+" ") {
		return errors.Join(s.err, fmt.Errorf("%s did not pass:\n%s", s.name, s.out))
	}
	return nil
}

func InitializeScenario_open_in(sc *godog.ScenarioContext) {
	s := &oiState{}
	sc.Step(`^the open-in proof "([^"]*)" runs in "([^"]*)"$`, func(n, p string) error { return s.run(n, p) })
	sc.Step(`^the browser-lane open-in proof "([^"]*)" runs in "([^"]*)"$`, func(n, p string) error { return s.run(n, p, "-tags", "scenario") })
	sc.Step(`^the open-in proof passes$`, s.passed)
}

func TestE2E_open_in(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "open_in",
		ScenarioInitializer: InitializeScenario_open_in,
		Options:             &godog.Options{Format: "pretty", Paths: []string{"open_in.feature"}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("open_in e2e scenarios failed")
	}
}
