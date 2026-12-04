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
	"bufio"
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
	if err := os.MkdirAll(filepath.Dir(ledger), 0o700); err != nil {
		return nil, err
	}
	var r *Run
	err := locked(ledger, func() error {
		data, entries, _, err := read(ledger)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Run == run {
				return fmt.Errorf("acceptance run %s is already in the ledger %s (home %s): remove it or choose another --run", run, ledger, e.Home)
			}
		}
		home, err := os.MkdirTemp("", "dsh-acceptance-"+run+"-")
		if err != nil {
			return err
		}
		r = &Run{Entry: Entry{Run: run, Stage: stage, Home: home}, ledger: ledger}
		line, err := json.Marshal(r.Entry)
		// A last line without its newline is still an entry (profile.ParseLedger):
		// it is ended first, so the new entry is a line of its own.
		if len(data) > 0 && data[len(data)-1] != '\n' {
			line = append([]byte{'\n'}, line...)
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
			r = nil
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("opening acceptance run %s in %s: %w", run, ledger, err)
	}
	return r, nil
}

// Close removes the run's ledger line, keeping every other line as it was, and
// its scratch home. It reads lines, not entries, so a line another writer broke
// during the run cannot keep this run's line in the ledger.
func (r *Run) Close() error {
	err := locked(r.ledger, func() error {
		data, err := os.ReadFile(r.ledger)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		lines := split(data)
		var keep bytes.Buffer
		for _, l := range lines {
			var e Entry
			if json.Unmarshal(l, &e) == nil && e.Run == r.Run {
				continue
			}
			keep.Write(l)
			keep.WriteByte('\n')
		}
		tmp, err := os.CreateTemp(filepath.Dir(r.ledger), filepath.Base(r.ledger)+".*.tmp")
		if err != nil {
			return err
		}
		_, err = tmp.Write(keep.Bytes())
		if err = errors.Join(err, tmp.Close()); err == nil {
			err = os.Rename(tmp.Name(), r.ledger)
		}
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
		return err
	})
	return errors.Join(err, os.RemoveAll(r.Home))
}

// locked runs fn holding the ledger's lock file (<ledger>.lock) exclusively, so
// a read, its check and its write are one step for every runner process on the
// machine: no two open one ID, and no rewrite drops or restores another's line.
// The operating system releases the lock when its holder ends.
func locked(ledger string, fn func() error) error {
	f, err := os.OpenFile(ledger+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFile(f); err != nil {
		return fmt.Errorf("locking %s: %w", f.Name(), err)
	}
	return fn()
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

// read returns the ledger's bytes, its entries and its non-blank lines; a
// missing ledger is empty. The entries are decoded as dsh decodes them
// (profile.ParseLedger: one object per line, unknown fields refused), so a
// ledger that would keep every candidate launch from booting is an error here
// too; the error names its file and line.
func read(ledger string) ([]byte, []Entry, [][]byte, error) {
	data, err := os.ReadFile(ledger)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	lines := split(data)
	entries, err := parse(ledger, data)
	return data, entries, lines, err
}

// split returns data's non-blank lines, trimmed.
func split(data []byte) [][]byte {
	var lines [][]byte
	for _, l := range bytes.Split(data, []byte("\n")) {
		if l = bytes.TrimSpace(l); len(l) != 0 {
			lines = append(lines, l)
		}
	}
	return lines
}

// parse is profile.ParseLedger over Entry.
func parse(name string, data []byte) ([]Entry, error) {
	var out []Entry
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		var e Entry
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%s:%d: %w (dsh refuses the whole ledger, so no candidate launch would boot)", name, n, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}
