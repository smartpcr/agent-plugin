package candidate

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// churnEnv makes the test binary a runner process of TestProcessesShareTheLedger:
// "<ledger>|<id>|<rounds>".
const churnEnv = "CANDIDATE_TEST_CHURN"

func TestMain(m *testing.M) {
	if spec := os.Getenv(churnEnv); spec != "" {
		if err := churn(spec); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// churn opens and closes rounds runs, checking each is in the ledger while open
// and gone after its close; another process's rewrite that dropped or restored a
// line fails it.
func churn(spec string) error {
	parts := strings.Split(spec, "|")
	rounds, err := strconv.Atoi(parts[2])
	if err != nil {
		return err
	}
	has := func(run string) (bool, error) {
		_, entries, _, err := read(parts[0])
		return slices.ContainsFunc(entries, func(e Entry) bool { return e.Run == run }), err
	}
	for i := range rounds {
		run := fmt.Sprintf("%s-%d", parts[1], i)
		r, err := Open(parts[0], "DH-S-39", run)
		if err != nil {
			return err
		}
		if ok, err := has(run); !ok || err != nil {
			return fmt.Errorf("%s is not in the ledger while open (%v)", run, err)
		}
		if err := r.Close(); err != nil {
			return err
		}
		if ok, err := has(run); ok || err != nil {
			return fmt.Errorf("%s is in the ledger after its close (%v)", run, err)
		}
	}
	return nil
}

// Runner processes opening and closing runs on one ledger at once neither lose
// nor restore one another's lines, and leave only the lines that were there.
func TestProcessesShareTheLedger(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "runs.jsonl")
	keep := `{"run":"kept","stage":"DH-S-39","home":"/h/kept"}` + "\n"
	if err := os.WriteFile(ledger, []byte(keep), 0o600); err != nil {
		t.Fatal(err)
	}
	var cmds []*exec.Cmd
	for p := range 4 {
		c := exec.Command(os.Args[0], "-test.run=^$")
		c.Env = append(os.Environ(), fmt.Sprintf("%s=%s|p%d|25", churnEnv, ledger, p))
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Process.Kill() })
		cmds = append(cmds, c)
	}
	for i, c := range cmds {
		if out, err := c.Process.Wait(); err != nil || !out.Success() {
			t.Errorf("runner process %d: %v %v", i, out, err)
		}
	}
	if data, _ := os.ReadFile(ledger); string(data) != keep {
		t.Errorf("ledger after the runs %q, want %q", data, keep)
	}
}

// Of runners opening one ID at once exactly one gets it.
func TestOneIDOpensOnce(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "runs.jsonl")
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		runs []*Run
	)
	for range 8 {
		wg.Go(func() {
			if r, err := Open(ledger, "DH-S-39", "same"); err == nil {
				mu.Lock()
				runs = append(runs, r)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(runs) != 1 {
		t.Errorf("%d runs opened %q, want 1", len(runs), "same")
	}
	for _, r := range runs {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}
}

// A valid last entry without its newline stays an entry of its own, and the new
// run is a line the ledger's readers find.
func TestOpenEndsAnUnterminatedLastLine(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "runs.jsonl")
	last := `{"run":"r1","stage":"DH-S-39","home":"/h/r1"}`
	if err := os.WriteFile(ledger, []byte(last), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Within(ledger, "DH-S-39", "s39", func(r *Run, _ string) error {
		_, entries, _, err := read(ledger)
		want := []Entry{{Run: "r1", Stage: "DH-S-39", Home: "/h/r1"}, r.Entry}
		if err != nil || !slices.Equal(entries, want) {
			t.Errorf("ledger during the run: %+v (%v), want %+v", entries, err, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(ledger); string(data) != last+"\n" {
		t.Errorf("ledger after the run %q, want %q", data, last+"\n")
	}
}

// Within opens a DH-S-39 run in the ledger with a scratch home, hands fn its
// DSH_ACCEPTANCE_RUN setting, and removes both afterwards, keeping the other
// lines of the ledger, even when fn fails (impl.md 39.14).
func TestWithinOpensAndClosesTheRun(t *testing.T) {
	for _, fail := range []bool{false, true} {
		ledger := filepath.Join(t.TempDir(), "dsh", "acceptance", "runs.jsonl")
		other := `{"run":"r1","stage":"DH-S-39","home":"/h/r1"}`
		if err := os.MkdirAll(filepath.Dir(ledger), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ledger, []byte(other+"\nnot json\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var home string
		err := Within(ledger, "DH-S-39", "s39-win", func(r *Run, env string) error {
			home = r.Home
			if env != "DSH_ACCEPTANCE_RUN=s39-win" {
				t.Errorf("env %q, want DSH_ACCEPTANCE_RUN=s39-win", env)
			}
			if info, err := os.Stat(r.Home); err != nil || !info.IsDir() {
				t.Errorf("scratch home %s: %v", r.Home, err)
			}
			_, entries, _, err := read(ledger)
			if err != nil || len(entries) != 2 || entries[1] != (Entry{Run: "s39-win", Stage: "DH-S-39", Home: r.Home}) {
				t.Errorf("ledger during the run: %+v, %v", entries, err)
			}
			if fail {
				return errors.New("a scenario failed")
			}
			return nil
		})
		if fail != (err != nil) {
			t.Errorf("fail=%v: Within = %v", fail, err)
		}
		data, rerr := os.ReadFile(ledger)
		if rerr != nil || string(data) != other+"\nnot json\n" {
			t.Errorf("fail=%v: ledger after the run %q (%v), want only the other lines", fail, data, rerr)
		}
		if _, serr := os.Stat(home); !os.IsNotExist(serr) {
			t.Errorf("fail=%v: scratch home %s remains (%v)", fail, home, serr)
		}
	}
}

// A run already in the ledger, or an ID that is not a plain name, is refused and
// fn never runs; the ledger is untouched.
func TestOpenRefusesTakenAndBadIDs(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "runs.jsonl")
	taken := `{"run":"s39","stage":"DH-S-39","home":"/h/s39"}` + "\n"
	if err := os.WriteFile(ledger, []byte(taken), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s39", "", " ", "a/b", `a\b`, "a b"} {
		err := Within(ledger, "DH-S-39", id, func(*Run, string) error {
			t.Errorf("%q: fn ran", id)
			return nil
		})
		if err == nil {
			t.Errorf("%q: Within passed", id)
		} else if id == "s39" && !strings.Contains(err.Error(), "already in the ledger") {
			t.Errorf("%q: %v, want already in the ledger", id, err)
		}
	}
	if data, _ := os.ReadFile(ledger); string(data) != taken {
		t.Errorf("ledger changed: %q", data)
	}
}
