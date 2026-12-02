//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// keepRecorder is a testing.TB that records failures and logs instead of
// ending the real test, so a check can run a failing scenario.Run. Name,
// Cleanup and TempDir are the real test's.
type keepRecorder struct {
	testing.TB
	mu       sync.Mutex
	failures []string
	logs     []string
}

func (r *keepRecorder) Helper() {}
func (r *keepRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}
func (r *keepRecorder) Error(args ...any) { r.Errorf("%s", fmt.Sprint(args...)) }
func (r *keepRecorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}
func (r *keepRecorder) Fatal(args ...any) { r.Fatalf("%s", fmt.Sprint(args...)) }
func (r *keepRecorder) FailNow()          { r.Fatalf("FailNow") }
func (r *keepRecorder) Skipf(format string, args ...any) {
	r.Fatalf("unexpected skip: "+format, args...)
}
func (r *keepRecorder) SkipNow() { r.Skipf("SkipNow") }
func (r *keepRecorder) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.failures) > 0
}
func (r *keepRecorder) Logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}
func (r *keepRecorder) Log(args ...any) { r.Logf("%s", fmt.Sprint(args...)) }

var keptAt = regexp.MustCompile(`^evidence: kept the database files of (.+) at (.+): (.+)$`)

// How runKeep's scenario fails, if it does.
const (
	keepPasses     = ""
	keepBodyFails  = "body"
	keepGuardFails = "guard"
)

// runKeep runs a scenario through scenario.Run on a keepRecorder with the
// DH-E-VIEW-2 fixture (view2Fixture: scratch repository, keepDatabase,
// guardRepository) whose body writes a database (and its WAL) into the home.
// With keepBodyFails the body asserts and fails; with keepGuardFails the body
// passes but changes the repository's README.md, so the first failure is the
// repository guard's, in a cleanup. It returns the recorder and the home.
func runKeep(t *testing.T, failure string) (*keepRecorder, string) {
	t.Helper()
	t.Setenv(scenario.ReportEnv, filepath.Join(t.TempDir(), "report.jsonl"))
	t.Setenv(scenario.RequireEnv, "")
	r := &keepRecorder{TB: t}
	var home string
	scenario.Run(r, "DH-E-VIEW-2", scenario.Needs{Programs: []string{"git"}}, func(s *scenario.S) {
		home = s.Home
		view2Fixture(t, s)
		db := filepath.Join(s.Home, "store")
		if err := os.MkdirAll(db, 0o700); err != nil {
			s.Errorf("%v", err)
			return
		}
		for name, data := range map[string]string{"dsh.db": "pages", "dsh.db-wal": "frames", "notes.txt": "not a database"} {
			if err := os.WriteFile(filepath.Join(db, name), []byte(data), 0o600); err != nil {
				s.Errorf("%v", err)
				return
			}
		}
		switch failure {
		case keepBodyFails:
			s.Errorf("an assertion of the scenario failed")
		case keepGuardFails:
			if err := os.WriteFile(filepath.Join(s.Workspace, "README.md"), []byte("changed by the run\n"), 0o600); err != nil {
				s.Errorf("%v", err)
			}
		}
	})
	return r, home
}

// TestKeepDatabaseSurvivesAFailingScenario: whether the body's assertion or the
// repository guard's cleanup assertion fails first, keepDatabase copies the
// home's database files before scenario.Run removes the home, and logs where;
// the copies hold the bytes the scenario wrote.
func TestKeepDatabaseSurvivesAFailingScenario(t *testing.T) {
	for _, c := range []struct{ failure, want string }{
		{keepBodyFails, "an assertion of the scenario failed"},
		{keepGuardFails, "DH-E-VIEW-2: the run changed changed README.md"},
	} {
		t.Run(c.failure, func(t *testing.T) { checkKept(t, c.failure, c.want) })
	}
}

func checkKept(t *testing.T, failure, want string) {
	r, home := runKeep(t, failure)
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("scenario.Run left the home %s (stat: %v)", home, err)
	}
	var kept, files string
	for _, l := range r.logs {
		if m := keptAt.FindStringSubmatch(l); m != nil && m[1] == home {
			kept, files = m[2], m[3]
		}
	}
	if kept == "" {
		t.Fatalf("no kept-database line; logs %q, failures %q", r.logs, r.failures)
	}
	t.Cleanup(func() { _ = os.RemoveAll(kept) })
	if files != "store/dsh.db, store/dsh.db-wal" {
		t.Errorf("kept %q, want store/dsh.db, store/dsh.db-wal", files)
	}
	for name, want := range map[string]string{"dsh.db": "pages", "dsh.db-wal": "frames"} {
		got, err := os.ReadFile(filepath.Join(kept, "store", name))
		if err != nil || string(got) != want {
			t.Errorf("kept %s = %q (%v), want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(kept, "store", "notes.txt")); !os.IsNotExist(err) {
		t.Errorf("kept a file that is not a database (stat: %v)", err)
	}
	if len(r.failures) != 1 || !strings.HasPrefix(r.failures[0], want) {
		t.Errorf("failures %q, want only %q", r.failures, want)
	}
}

// TestKeepDatabaseKeepsNothingOnAPass: a passing scenario keeps no copy.
func TestKeepDatabaseKeepsNothingOnAPass(t *testing.T) {
	r, _ := runKeep(t, keepPasses)
	if len(r.failures) != 0 {
		t.Fatalf("failures %q", r.failures)
	}
	for _, l := range r.logs {
		if strings.Contains(l, "kept the database") {
			t.Errorf("a passing scenario kept its database: %q", l)
		}
	}
}

// TestCopyDatabaseReportsAMissingHome: a home already removed is an error, not
// an empty directory reported as kept.
func TestCopyDatabaseReportsAMissingHome(t *testing.T) {
	kept, files, err := copyDatabase(filepath.Join(t.TempDir(), "gone"))
	if err == nil || kept != "" || files != nil {
		t.Fatalf("copyDatabase of a missing home = %q, %v, %v; want an error and nothing kept", kept, files, err)
	}
}
