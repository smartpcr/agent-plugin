package jobs_test

import (
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
)

// job/settled takes only a terminal status and a cause from the closed set;
// job/registered names its job, owner and kind.
func TestLifecycleEventsValidate(t *testing.T) {
	code := 2
	ok := jobs.SettledOf("shell-1", jobs.Settlement{Status: jobs.StatusFailed, Cause: jobs.CauseHostExit, ExitCode: &code})
	if _, err := jobs.SettledType.Draft(ok); err != nil {
		t.Fatalf("valid settled: %v", err)
	}
	for name, s := range map[string]jobs.Settled{
		"no id":       {Status: jobs.StatusCompleted},
		"running":     {JobID: "shell-1", Status: jobs.StatusRunning},
		"stray cause": {JobID: "shell-1", Status: jobs.StatusKilled, Cause: "reboot"},
	} {
		if _, err := jobs.SettledType.Draft(s); err == nil {
			t.Errorf("%s: drafted", name)
		}
	}
	if _, err := jobs.RegisteredType.Draft(jobs.Registered{JobID: "shell-1", Owner: "s1#1", Kind: "shell"}); err != nil {
		t.Fatalf("valid registered: %v", err)
	}
	if _, err := jobs.RegisteredType.Draft(jobs.Registered{JobID: "shell-1", Kind: "shell"}); err == nil {
		t.Fatal("registered without an owner drafted")
	}
}

// An *Error matches its code's sentinel only.
func TestErrorCodes(t *testing.T) {
	err := jobs.Errorf(jobs.CodeStaleToken, "token %d", 3)
	if !errors.Is(err, jobs.ErrStaleToken) || errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("errors.Is on %v", err)
	}
	if err.Error() != "jobs/stale-token: token 3" {
		t.Fatalf("message %q", err.Error())
	}
	for s, want := range map[jobs.Status]bool{jobs.StatusRunning: false, jobs.StatusStopping: false,
		jobs.StatusCompleted: true, jobs.StatusKilled: true, jobs.StatusFailed: true} {
		if s.Terminal() != want {
			t.Errorf("%s terminal %v", s, !want)
		}
	}
}
