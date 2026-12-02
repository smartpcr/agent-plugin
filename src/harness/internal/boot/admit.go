package boot

import (
	"fmt"
	"io"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

// admit admits the launched profile against the enabling table (impl.md 37.8): an
// ungated or enabled profile launches; a gated one without a recorded pass launches
// only as the acceptance candidate of a ledger run whose scratch home is the
// launch's home. The outcome is the launch's status, s.Data.Status. The enabling
// table is only read.
func (s *State) admit() error {
	table := s.Options.Enabling
	if table == nil {
		table = profile.Recorded()
	}
	ledger := s.Options.Ledger
	if ledger == nil {
		ledger = func() (profile.RunLedger, error) {
			path, err := profile.LedgerPath()
			if err != nil {
				return nil, err
			}
			return profile.ReadLedger(path)
		}
	}
	var run string
	if s.Env != nil {
		run, _, _ = s.Env.Lookup(profile.AcceptanceRunEnv)
	}
	a, err := profile.Admit(s.Options.Profile, profile.AdmitInput{
		Table: table, Ledger: ledger, OS: s.Data.OS, Run: run, Home: s.Data.Home,
	})
	if err != nil {
		return err
	}
	s.Admission, s.Data.Status = a, a.Status
	return nil
}

// printAdmission labels an acceptance-candidate launch once on the diagnostic
// stream and in the ring, so its log and any report carry the label.
func (s *State) printAdmission() {
	a := s.Admission
	if a.Status != profile.StatusCandidate {
		return
	}
	line := fmt.Sprintf("dsh: profile %s: %s (run %s of %s, gated on %s)\n",
		s.Options.Profile.Name, a.Status, a.Run, a.Gate.Stage, a.Gate.Scenario)
	_, _ = io.WriteString(s.Stderr, line)
	if s.Ring != nil {
		_, _ = io.WriteString(s.Ring, line)
	}
}
