//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// cajWorld is one scenario of connections_and_jobs.feature: the owning
// package's test and what its run printed.
type cajWorld struct {
	test, pkg, tags string
	out             string
	err             error
}

func (w *cajWorld) owned(test, pkg string) error {
	w.test, w.pkg = test, pkg
	return nil
}

func (w *cajWorld) browserLane(test, pkg string) error {
	if os.Getenv("DSH_BROWSER") == "" {
		return errors.New("fail (preflight: chromium): DSH_BROWSER names no Chrome")
	}
	w.tags = "scenario"
	return w.owned(test, pkg)
}

func (w *cajWorld) run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-tags="+w.tags, "-run", "^"+w.test+"$", "./"+w.pkg+"/")
	cmd.Dir = filepath.Join("..", "..", "..")
	b, err := cmd.CombinedOutput()
	w.out, w.err = string(b), err
	return ctx.Err()
}

// passed also requires the test's own PASS line: a run that matched no test, or
// skipped it, exits 0 too.
func (w *cajWorld) passed() error {
	if w.err != nil || !strings.Contains(w.out, "--- PASS: "+w.test+" ") {
		return fmt.Errorf("%s of %s did not pass: %v\n%s", w.test, w.pkg, w.err, w.out)
	}
	return nil
}

func (w *cajWorld) passedAgainst(golden string, holds *godog.Table) error {
	if err := w.passed(); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(w.pkg), "testdata", golden))
	if err != nil {
		return err
	}
	for _, row := range holds.Rows {
		if want := row.Cells[0].Value; !strings.Contains(string(b), want) {
			return fmt.Errorf("%s lacks %q", golden, want)
		}
	}
	return nil
}

func TestE2E_connections_and_jobs(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			w := &cajWorld{}
			sc.Step(`^one linked and one unlinked OAuth MCP server and a web provider without a credential, drawn by "([^"]+)" of "([^"]+)"$`, w.owned)
			sc.Step(`^a recorded session with a background workflow, drawn by "([^"]+)" of "([^"]+)"$`, w.owned)
			sc.Step(`^the browser lane with DSH_BROWSER and "([^"]+)" of "([^"]+)"$`, w.browserLane)
			sc.Step(`^the owning package's test runs$`, w.run)
			sc.Step(`^it passes against "([^"]+)", which holds:$`, w.passedAgainst)
			sc.Step(`^it passes in Chrome$`, w.passed)
		},
		Options: &godog.Options{Format: "pretty", Paths: []string{"connections_and_jobs.feature"}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("the connections and jobs suite failed")
	}
}
