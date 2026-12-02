package profile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonDisabled: the profile is gated on an acceptance scenario with no recorded
// pass on this platform, and the launch is not an acceptance candidate of the
// stage that lists the scenario (status 4).
const ReasonDisabled herr.Reason = "profile/disabled"

// Launch statuses of an admitted profile.
const (
	// StatusEnabled: the profile has no gate, or its gate's scenario has a
	// recorded pass on this platform.
	StatusEnabled = "enabled"
	// StatusCandidate: a gated profile admitted for one acceptance run only.
	StatusCandidate = "acceptance-candidate"
)

// AcceptanceRunEnv names the acceptance runner's run that launches a gated profile
// as a candidate. It is launch-only (DSH_*): no discovered .env file sets it.
const AcceptanceRunEnv = "DSH_ACCEPTANCE_RUN"

// Gate is what enables a profile that ships disabled (impl.md 37.8): Scenario is
// the acceptance scenario whose recorded pass enables it, Stage the acceptance
// stage that lists that scenario. The zero Gate is no gate.
type Gate struct {
	Scenario string
	Stage    string
}

// bundle5 gates the acp and sdk-minimal profiles (bundle-preset.md DH-E-BUNDLE-5,
// run in DH-S-39).
var bundle5 = Gate{Scenario: "DH-E-BUNDLE-5", Stage: "DH-S-39"}

// EnablingTable maps an acceptance scenario to the platforms (GOOS values) its
// pass is recorded on (docs/stories/harness-DSH-M4/evidence/enabling-table.md).
// Only a recorded pass changes it; a boot reads it and never writes it.
type EnablingTable map[string][]string

// recorded is the compiled-in enabling table: the scenarios with a recorded pass.
// DH-E-BUNDLE-5 has none yet, so acp and sdk-minimal stay disabled.
var recorded = EnablingTable{}

// Recorded returns a copy of the compiled-in enabling table.
func Recorded() EnablingTable {
	out := make(EnablingTable, len(recorded))
	for k, v := range recorded {
		out[k] = slices.Clone(v)
	}
	return out
}

// Passed reports whether scenario has a recorded pass on goos.
func (t EnablingTable) Passed(scenario, goos string) bool {
	return slices.Contains(t[scenario], goos)
}

// LedgerRun is one run of the acceptance runner's run ledger: its id, the stage it
// runs and the scratch home it gives the launches it starts.
type LedgerRun struct {
	Run   string `json:"run"`
	Stage string `json:"stage"`
	Home  string `json:"home"`
}

// RunLedger is the acceptance runner's run ledger.
type RunLedger []LedgerRun

// LedgerFile is the run ledger's path under the user's cache directory.
const LedgerFile = "dsh/acceptance/runs.jsonl"

// LedgerPath returns the default run ledger: <user cache dir>/dsh/acceptance/runs.jsonl.
func LedgerPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.FromSlash(LedgerFile)), nil
}

// ReadLedger reads the run ledger at path; a missing file is an empty ledger.
func ReadLedger(path string) (RunLedger, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseLedger(path, bytes.NewReader(data))
}

// ParseLedger decodes a run ledger: one JSON object per line, blank lines skipped.
func ParseLedger(name string, r io.Reader) (RunLedger, error) {
	var out RunLedger
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		var run LedgerRun
		if err := dec.Decode(&run); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", name, n, err)
		}
		out = append(out, run)
	}
	return out, sc.Err()
}

// Lookup returns the ledger's run of id.
func (l RunLedger) Lookup(id string) (LedgerRun, bool) {
	i := slices.IndexFunc(l, func(r LedgerRun) bool { return r.Run == id })
	if i < 0 {
		return LedgerRun{}, false
	}
	return l[i], true
}

// AdmitInput is what admission reads. Table and Ledger are injected; Run is the
// value of AcceptanceRunEnv and Home the launch's resolved home.
type AdmitInput struct {
	Table  EnablingTable
	Ledger func() (RunLedger, error)
	OS     string
	Run    string
	Home   string
}

// Admission is the outcome of admitting a profile.
type Admission struct {
	// Status is StatusEnabled or StatusCandidate.
	Status string
	// Gate is the profile's gate; zero when it has none.
	Gate Gate
	// Run is the acceptance run of a candidate launch.
	Run string
}

// Admit decides whether def may launch. A profile without a gate, or whose gate's
// scenario has a recorded pass on in.OS, is enabled. Otherwise it launches only as
// an acceptance candidate: in.Run names a ledger run of the gate's stage and
// in.Home is that run's scratch home. Every refusal is ReasonDisabled and names the
// scenario. The table is only read.
func Admit(def Definition, in AdmitInput) (Admission, error) {
	g := def.Gate
	if g == (Gate{}) || in.Table.Passed(g.Scenario, in.OS) {
		return Admission{Status: StatusEnabled, Gate: g}, nil
	}
	refuse := func(why string) (Admission, error) {
		return Admission{}, herr.Newf(ReasonDisabled,
			"profile %s is disabled until %s passes in %s on %s: %s", def.Name, g.Scenario, g.Stage, in.OS, why)
	}
	if in.Run == "" {
		return refuse("no pass is recorded in the enabling table")
	}
	var ledger RunLedger
	if in.Ledger != nil {
		var err error
		if ledger, err = in.Ledger(); err != nil {
			return refuse(fmt.Sprintf("%s=%s: the run ledger is unreadable: %v", AcceptanceRunEnv, in.Run, err))
		}
	}
	run, ok := ledger.Lookup(in.Run)
	switch {
	case !ok:
		return refuse(fmt.Sprintf("%s=%s is not a run of the acceptance runner's ledger", AcceptanceRunEnv, in.Run))
	case run.Stage != g.Stage:
		return refuse(fmt.Sprintf("%s=%s runs %s, not %s", AcceptanceRunEnv, in.Run, run.Stage, g.Stage))
	case !samePath(run.Home, in.Home, in.OS):
		return refuse(fmt.Sprintf("%s=%s: the home %s is not the run's scratch home", AcceptanceRunEnv, in.Run, in.Home))
	}
	return Admission{Status: StatusCandidate, Gate: g, Run: run.Run}, nil
}

// samePath compares two homes as paths: cleaned, and case-blind on Windows.
func samePath(a, b, goos string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if goos == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
