package boot

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
)

// admitSteps are the fake steps over real launch facts: the request's home and
// environment reach the admission as a launch would give them.
type admitSteps struct {
	fakeSteps
	req launch.Request
}

func (f *admitSteps) Facts(_ context.Context, s *State) error {
	f.record(s, "facts")
	d, env, err := launch.Build(f.req)
	s.Data, s.Env = d, env
	return err
}

// Boot refuses a gated profile before touching the home, naming the scenario, and
// boots the acceptance candidate of a ledger run on its scratch home only, its
// status and log labelled acceptance-candidate; the enabling table is unchanged.
func TestBootAdmitsGatedProfiles(t *testing.T) {
	acp, err := profile.Lookup(profile.ACP)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	scratch, real := filepath.Join(root, "h", "r39"), filepath.Join(root, "user")
	table := profile.EnablingTable{}
	ledger := func() (profile.RunLedger, error) {
		return profile.RunLedger{{Run: "r39", Stage: "DH-S-39", Home: scratch}}, nil
	}
	for _, tc := range []struct {
		name, run, home string
		boots           bool
	}{
		{"a no run", "", scratch, false},
		{"b run on its scratch home", "r39", scratch, true},
		{"c run on the real home", "r39", real, false},
		{"d unknown run", "r40", scratch, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"DSH_HOME=" + tc.home}
			if tc.run != "" {
				env = append(env, profile.AcceptanceRunEnv+"="+tc.run)
			}
			steps := &admitSteps{req: launch.Request{Cwd: root, Environ: env, Profile: acp.Name}}
			app := launch.NewApp()
			var stderr testkit.Buffer
			var state *State
			opts := Options{Profile: acp, Stderr: &stderr, App: app, Steps: steps, Enabling: table, Ledger: ledger,
				onHost: func(h Host) { state = h.(*fakeHost).s }}
			done := runJoined(t, app, func() int { return Run(context.Background(), opts) })
			if !tc.boots {
				if status := <-done; status != output.Unavailable {
					t.Fatalf("status = %d, want %d:\n%s", status, output.Unavailable, stderr.String())
				}
				if !strings.Contains(stderr.String(), "DH-E-BUNDLE-5") {
					t.Fatalf("stderr = %q, want the refusal naming DH-E-BUNDLE-5", stderr.String())
				}
				if got := steps.Calls(); !slices.Equal(got, []string{"facts"}) {
					t.Fatalf("calls = %q, want facts only", got)
				}
			} else {
				select {
				case <-app.Ready():
				case status := <-done:
					t.Fatalf("Run returned %d before ready:\n%s", status, stderr.String())
				case <-time.After(10 * time.Second):
					t.Fatal("never ready")
				}
				if state.Data.Status != profile.StatusCandidate || state.Admission.Run != "r39" {
					t.Errorf("status = %q, admission %+v; want acceptance-candidate of r39", state.Data.Status, state.Admission)
				}
				if !strings.Contains(stderr.String(), "dsh: profile acp: acceptance-candidate (run r39 of DH-S-39, gated on DH-E-BUNDLE-5)") {
					t.Errorf("stderr = %q, want the acceptance-candidate label", stderr.String())
				}
				app.Stop(launch.Completed, output.OK)
				<-done
			}
			if !reflect.DeepEqual(table, profile.EnablingTable{}) {
				t.Fatalf("the enabling table changed: %v", table)
			}
		})
	}
}
