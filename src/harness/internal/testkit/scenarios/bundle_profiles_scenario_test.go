//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

// TestGatedProfilesSendOnlyModelRequests: the acp and sdk-minimal profiles send
// nothing but model requests, and the minimal profile is confined
// (areas/bundle-preset.md DH-E-BUNDLE-5; DH-D-BUNDLE-8). Executed in DH-S-39 (step
// 39.14) on Linux and Windows; authored in DH-S-39. Its pass on a platform is what
// enables both profiles there (evidence/enabling-table.md, profile.Recorded).
//
// The profiles ship disabled, so the scenario launches them through the
// acceptance-candidate path of Stage 6.8: DSH_ACCEPTANCE_RUN names a run of the
// acceptance runner's ledger (profile.LedgerPath) that runs DH-S-39, and every
// launch uses that run's scratch home, so each boot reports acceptance-candidate
// and never writes the enabling table. A launch on any other home is refused.
//
// Given the built binary behind a recording proxy that is the only route out, the
// run's scratch home, a real model API, a Go SDK client program for sdk-minimal
// and a real ACP client for acp, when each profile is started, runs one prompt
// that uses a shell tool and is stopped, and sdk-minimal is asked for a write
// outside the workspace, then each launch reports acceptance-candidate, every
// request in the proxy log during each profile's run goes to a model host,
// sdk-minimal offers exactly the persistent shell and read_image, and the outside
// write is refused (the file does not exist).
//
// Inputs over {home}, {run}, {work} and {outside}: DSH_SCENARIO_BUNDLE5_SDK runs
// the SDK client against `dsh sdk-minimal` with DSH_ACCEPTANCE_RUN={run} on
// {home} and prints "status=<launch status>", "tools=<offered tools, comma
// separated>", "shell=<exit status of the shell tool call>";
// DSH_SCENARIO_BUNDLE5_ACP runs the ACP client against `dsh acp` the same way and
// prints "status=" and "shell="; DSH_SCENARIO_BUNDLE5_PROXY_LOG is the proxy's
// request log, one request per line naming its host; DSH_SCENARIO_BUNDLE5_MODEL_HOSTS
// the ";"-separated model hosts; DSH_SCENARIO_BUNDLE5_SHELL the persistent shell
// tool's name.
//
//dsh:scenario DH-E-BUNDLE-5
func TestGatedProfilesSendOnlyModelRequests(t *testing.T) {
	run := need(t, profile.AcceptanceRunEnv, "the acceptance runner's DH-S-39 run")
	sdkT := need(t, "DSH_SCENARIO_BUNDLE5_SDK", "command running the Go SDK client against dsh sdk-minimal")
	acpT := need(t, "DSH_SCENARIO_BUNDLE5_ACP", "command running the ACP client against dsh acp")
	logPath := need(t, "DSH_SCENARIO_BUNDLE5_PROXY_LOG", "the recording proxy's request log")
	hosts := needList(t, "DSH_SCENARIO_BUNDLE5_MODEL_HOSTS", "the model provider's hosts")
	shellTool := need(t, "DSH_SCENARIO_BUNDLE5_SHELL", "the persistent shell tool's name")

	path, err := profile.LedgerPath()
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := profile.ReadLedger(path)
	if err != nil {
		t.Fatalf("the acceptance run ledger %s: %v", path, err)
	}
	entry, ok := ledger.Lookup(run)
	switch {
	case !ok:
		t.Fatalf("%s=%s is not a run of the ledger %s", profile.AcceptanceRunEnv, run, path)
	case entry.Stage != "DH-S-39" || strings.TrimSpace(entry.Home) == "":
		t.Fatalf("ledger run %s runs %s on home %q, want DH-S-39 with a scratch home", run, entry.Stage, entry.Home)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept: the proxy log %s", logPath)
		}
	})

	for _, p := range []struct{ name, line string }{{"sdk-minimal", sdkT}, {"acp", acpT}} {
		dir := t.TempDir()
		v := map[string]string{"home": entry.Home, "run": run, "work": filepath.Join(dir, "work"), "outside": filepath.Join(dir, "outside.txt")}
		if err := os.MkdirAll(v["work"], 0o700); err != nil {
			t.Fatal(err)
		}
		from := bundle5LogSize(t, logPath)
		out := s39Step(t, p.name+": start, one shell prompt, stop", expand(p.line, v))
		if s := s39Field(out, "status"); s != profile.StatusCandidate {
			t.Errorf("%s: the launch reports %q, want %s on the run's scratch home", p.name, s, profile.StatusCandidate)
		}
		if s := s39Field(out, "shell"); s != "0" {
			t.Errorf("%s: the prompt's shell tool call exited %q, want 0", p.name, s)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("the proxy log: %v", err)
		}
		requests := 0
		for _, l := range strings.Split(string(data[from:]), "\n") {
			if l = strings.TrimSpace(l); l == "" {
				continue
			}
			requests++
			if !slices.ContainsFunc(hosts, func(h string) bool { return strings.Contains(l, h) }) {
				t.Errorf("%s: the proxy logged a request to no model host: %s", p.name, l)
			}
		}
		if requests == 0 {
			t.Errorf("%s: the proxy logged no request; the model was not reached through it", p.name)
		}
		if p.name != "sdk-minimal" {
			continue
		}
		tools := strings.Split(s39Field(out, "tools"), ",")
		slices.Sort(tools)
		want := []string{"read_image", shellTool}
		slices.Sort(want)
		if !slices.Equal(tools, want) {
			t.Errorf("sdk-minimal offers %v, want exactly %v", tools, want)
		}
		if _, err := os.Stat(v["outside"]); err == nil {
			t.Errorf("sdk-minimal wrote %s outside its workspace", v["outside"])
		}
	}
}

// bundle5LogSize is the proxy log's size now, so a profile's run reads only the
// requests it caused; a missing log is empty.
func bundle5LogSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}
