// Package candidate opens the acceptance-candidate runs of the acceptance runner
// (impl.md 37.8, Stage 6.8; step 39.14).
//
// A profile that ships disabled (acp, sdk-minimal) launches only when
// DSH_ACCEPTANCE_RUN names a run of the runner's ledger that runs its gate's
// stage, on that run's scratch home (src/harness/internal/boot/profile.Admit). A
// DH-S-39 run of "harness-gate acceptance" opens such a run before its scenarios
// and closes it after them (Within), so DH-E-BUNDLE-5 never needs an operator to
// write the ledger. The ledger's form is profile's (LedgerRun, LedgerFile): one
// {"run","stage","home"} object per line, under the user's cache directory.
package candidate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RunEnv is profile.AcceptanceRunEnv: the variable naming the run to a launch.
const RunEnv = "DSH_ACCEPTANCE_RUN"

// Entry is one line of the run ledger (profile.LedgerRun).
type Entry struct {
	Run   string `json:"run"`
	Stage string `json:"stage"`
	Home  string `json:"home"`
}

// Ledger is the run ledger dsh reads: <user cache dir>/dsh/acceptance/runs.jsonl
// (profile.LedgerPath).
func Ledger() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dsh", "acceptance", "runs.jsonl"), nil
}

// Run is an open acceptance run: its ledger line and scratch home exist until
// Close.
type Run struct {
	Entry
	ledger string
}

// Open adds run of stage to the ledger at ledger with a new scratch home. A run
// already in the ledger is refused: its home may be another run's.
func Open(ledger, stage, run string) (*Run, error) {
	if run = strings.TrimSpace(run); run == "" || strings.ContainsAny(run, `/\`) || strings.ContainsFunc(run, func(r rune) bool { return r <= ' ' }) {
		return nil, fmt.Errorf("acceptance run %q: a candidate run needs a plain ID", run)
	}
	entries, _, err := read(ledger)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Run == run {
			return nil, fmt.Errorf("acceptance run %s is already in the ledger %s (home %s): remove it or choose another --run", run, ledger, e.Home)
		}
	}
	home, err := os.MkdirTemp("", "dsh-acceptance-"+run+"-")
	if err != nil {
		return nil, err
	}
	r := &Run{Entry: Entry{Run: run, Stage: stage, Home: home}, ledger: ledger}
	line, err := json.Marshal(r.Entry)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(ledger), 0o700)
	}
	var f *os.File
	if err == nil {
		f, err = os.OpenFile(ledger, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	}
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		_ = os.RemoveAll(home)
		return nil, fmt.Errorf("opening acceptance run %s in %s: %w", run, ledger, err)
	}
	return r, nil
}

// Close removes the run's ledger line, keeping every other line as it was, and
// its scratch home.
func (r *Run) Close() error {
	_, lines, err := read(r.ledger)
	if err == nil {
		var keep bytes.Buffer
		for _, l := range lines {
			var e Entry
			if json.Unmarshal(l, &e) == nil && e.Run == r.Run {
				continue
			}
			keep.Write(l)
			keep.WriteByte('\n')
		}
		tmp := r.ledger + ".tmp"
		if err = os.WriteFile(tmp, keep.Bytes(), 0o600); err == nil {
			err = os.Rename(tmp, r.ledger)
		}
	}
	return errors.Join(err, os.RemoveAll(r.Home))
}

// Within runs fn inside an open run of stage named run in ledger, handing it the
// RunEnv setting; the run is closed after fn whatever fn returned. A run that
// cannot be opened never calls fn.
func Within(ledger, stage, run string, fn func(r *Run, env string) error) error {
	r, err := Open(ledger, stage, run)
	if err != nil {
		return err
	}
	err = fn(r, RunEnv+"="+r.Run)
	if cerr := r.Close(); cerr != nil {
		err = errors.Join(err, fmt.Errorf("closing acceptance run %s: %w", r.Run, cerr))
	}
	return err
}

// read returns the ledger's entries and its non-blank lines; a missing ledger is
// empty. A line that is no entry is kept as a line and not read as one.
func read(ledger string) ([]Entry, [][]byte, error) {
	data, err := os.ReadFile(ledger)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var entries []Entry
	var lines [][]byte
	for _, l := range bytes.Split(data, []byte("\n")) {
		if l = bytes.TrimSpace(l); len(l) == 0 {
			continue
		}
		lines = append(lines, l)
		var e Entry
		if json.Unmarshal(l, &e) == nil {
			entries = append(entries, e)
		}
	}
	return entries, lines, nil
}
