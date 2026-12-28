package sametree

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

const (
	// roleParent starts a subprocesstest.RoleStubborn child with Reexec, prints
	// its pid and waits to be stopped.
	roleParent = "sametree-parent"
	// roleReport writes a report to the file reportEnv names and exits.
	roleReport = "sametree-report"

	reportEnv = "SAMETREE_REPORT"
)

// report is what a roleReport child was started as.
type report struct {
	Pid  int
	Args []string
	Env  []string
}

func TestMain(m *testing.M) {
	switch os.Getenv(subprocesstest.RoleEnv) {
	case roleParent:
		pid, err := Reexec([]string{subprocesstest.RoleEnv + "=" + subprocesstest.RoleStubborn})
		if err != nil {
			fmt.Fprintln(os.Stderr, "sametree:", err)
			os.Exit(1)
		}
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt)
		fmt.Println(pid)
		<-stop
		os.Exit(0)
	case roleReport:
		if err := writeReport(os.Getenv(reportEnv)); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	subprocesstest.Main(m)
}

// writeReport renames the report into place, so a reader never sees half of it.
func writeReport(path string) error {
	raw, err := json.Marshal(report{Pid: os.Getpid(), Args: os.Args[1:], Env: os.Environ()})
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// The pid returned is the child's, and the child has the given environment and
// nothing of its caller's.
func TestReexecReturnsTheChildsPid(t *testing.T) {
	t.Setenv("SAMETREE_CALLER", "1")
	path := filepath.Join(t.TempDir(), "report.json")
	env := []string{subprocesstest.RoleEnv + "=" + roleReport, reportEnv + "=" + path}
	pid, err := Reexec(env)
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	procwait.Until(t.Context(), t, func() bool {
		raw, err = os.ReadFile(path)
		return err == nil && subprocesstest.Exited(pid)
	})
	var got report
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	slices.Sort(env)
	slices.Sort(got.Env)
	if got.Pid != pid || len(got.Args) != 0 || !slices.Equal(got.Env, env) {
		t.Errorf("Reexec = %d; the child reports %+v, want that pid, no arguments and the environment %q", pid, got, env)
	}
}

// The child ignores a polite stop, and its parent never stops it; it still ends
// with its parent's tree.
func TestChildEndsWithItsParentsTree(t *testing.T) {
	spec := subprocesstest.Spec(t, roleParent)
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close() })
	var stderr strings.Builder
	spec.Stdout, spec.Stderr = pw, &stderr
	parent := subprocesstest.Start(t, spec)
	// A parent that exits before it prints the pid ends the read.
	go func() {
		<-parent.Exited()
		_ = pw.CloseWithError(fmt.Errorf("the parent exited: %v: %s", parent.Wait(), stderr.String()))
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("the parent said %q: %v", line, err)
	}
	var child int
	if _, err := fmt.Sscan(line, &child); err != nil {
		t.Fatalf("the parent said %q: %v", line, err)
	}
	if child == parent.Pid() || subprocesstest.Exited(child) {
		t.Fatalf("the child %d of %d is not running, so its end proves nothing", child, parent.Pid())
	}
	if err := parent.StopTree(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if !subprocesstest.Exited(parent.Pid()) || !subprocesstest.Exited(child) {
		t.Errorf("the tree was stopped with the parent %d or the child %d still there", parent.Pid(), child)
	}
}

// Each refusal gives pid 0 and an error, and starts nothing.
func TestReexecRefuses(t *testing.T) {
	refused := func(t *testing.T, extra ...string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "report.json")
		pid, err := Reexec(append([]string{subprocesstest.RoleEnv + "=" + roleReport, reportEnv + "=" + path}, extra...))
		if pid != 0 || err == nil {
			t.Errorf("Reexec = %d, %v; want pid 0 and an error", pid, err)
		}
	}
	t.Run("outside a test binary", func(t *testing.T) {
		t.Cleanup(func() { inTest = testing.Testing })
		inTest = func() bool { return false }
		refused(t)
	})
	t.Run("a start the system refuses", func(t *testing.T) { refused(t, "SAMETREE_NUL=\x00") })
}
