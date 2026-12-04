package candidate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
			entries, _, err := read(ledger)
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
