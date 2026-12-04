//go:build scenario

package scenarios

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// bundle5RunEnv is the variable naming the acceptance run to a launch
// (profile.AcceptanceRunEnv); bundle5Candidate the status a candidate launch
// reports (profile.StatusCandidate).
const (
	bundle5RunEnv    = "DSH_ACCEPTANCE_RUN"
	bundle5Candidate = "acceptance-candidate"
)

// bundle5LedgerRun is one line of the acceptance runner's run ledger,
// <user cache dir>/dsh/acceptance/runs.jsonl (profile.LedgerRun, LedgerPath),
// which "harness-gate acceptance --stage DH-S-39" writes for its run
// (tools/harness-gate/candidate).
type bundle5LedgerRun struct {
	Run   string `json:"run"`
	Stage string `json:"stage"`
	Home  string `json:"home"`
}

// bundle5Ledger finds run in the ledger, read as files on disk (scenarioimport).
func bundle5Ledger(run string) (string, bundle5LedgerRun, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", bundle5LedgerRun{}, err
	}
	path := filepath.Join(dir, "dsh", "acceptance", "runs.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return path, bundle5LedgerRun{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e bundle5LedgerRun
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Run == run {
			return path, e, nil
		}
	}
	if err := sc.Err(); err != nil {
		return path, bundle5LedgerRun{}, err
	}
	return path, bundle5LedgerRun{}, fmt.Errorf("%s=%s is not a run of the ledger", bundle5RunEnv, run)
}

// bundle5Egress reads the proxy log lines of one profile's run: how many requests
// they hold, and each line that names no host (egressHost) or a host that is not
// exactly one of the model's (egressAllowed); a model host inside a path, query,
// user part or longer host name is not that host.
func bundle5Egress(log string, hosts []string) (requests int, problems []string) {
	for _, l := range strings.Split(log, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		requests++
		host, ok := egressHost(l)
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("a proxy log line names no host, counted as egress: %q", storageRedact(l)))
		case !egressAllowed(host, hosts):
			problems = append(problems, fmt.Sprintf("a request to %s, not one of the model hosts %v: %s", host, hosts, storageRedact(l)))
		}
	}
	return requests, problems
}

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
// request in the proxy log during each profile's run goes to exactly a model
// host, sdk-minimal offers exactly the persistent shell and read_image, and the
// outside write was attempted, refused (a non-zero status) and left no file.
//
// Inputs over {home}, {run}, {work} and {outside}: DSH_SCENARIO_BUNDLE5_SDK runs
// the SDK client against `dsh sdk-minimal` with DSH_ACCEPTANCE_RUN={run} on
// {home} and prints "status=<launch status>", "tools=<offered tools, comma
// separated>", "shell=<exit status of the shell tool call>" and
// "outside=<exit status of the shell tool call writing {outside}>";
// DSH_SCENARIO_BUNDLE5_ACP runs the ACP client against `dsh acp` the same way and
// prints "status=" and "shell="; DSH_SCENARIO_BUNDLE5_PROXY_LOG is the proxy's
// request log, one request per line in egressHost's form (a host, host:port or
// URL, or "<METHOD> <host-or-URL> ..."); DSH_SCENARIO_BUNDLE5_MODEL_HOSTS the
// ";"-separated model hosts; DSH_SCENARIO_BUNDLE5_SHELL the persistent shell
// tool's name. DSH_ACCEPTANCE_RUN is set by the acceptance runner.
//
//dsh:scenario DH-E-BUNDLE-5
func TestGatedProfilesSendOnlyModelRequests(t *testing.T) {
	run := need(t, bundle5RunEnv, "the acceptance runner's DH-S-39 run")
	sdkT := need(t, "DSH_SCENARIO_BUNDLE5_SDK", "command running the Go SDK client against dsh sdk-minimal")
	acpT := need(t, "DSH_SCENARIO_BUNDLE5_ACP", "command running the ACP client against dsh acp")
	logPath := need(t, "DSH_SCENARIO_BUNDLE5_PROXY_LOG", "the recording proxy's request log")
	hosts := needList(t, "DSH_SCENARIO_BUNDLE5_MODEL_HOSTS", "the model provider's hosts")
	shellTool := need(t, "DSH_SCENARIO_BUNDLE5_SHELL", "the persistent shell tool's name")

	path, entry, err := bundle5Ledger(run)
	switch {
	case err != nil:
		t.Fatalf("the acceptance run ledger %s: %v", path, err)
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
		if s := s39Field(out, "status"); s != bundle5Candidate {
			t.Errorf("%s: the launch reports %q, want %s on the run's scratch home", p.name, s, bundle5Candidate)
		}
		if s := s39Field(out, "shell"); s != "0" {
			t.Errorf("%s: the prompt's shell tool call exited %q, want 0", p.name, s)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("the proxy log: %v", err)
		}
		if int64(len(data)) < from {
			t.Fatalf("%s: the proxy log shrank from %d to %d bytes during %s's run", logPath, from, len(data), p.name)
		}
		requests, problems := bundle5Egress(string(data[from:]), hosts)
		for _, pr := range problems {
			t.Errorf("%s: %s", p.name, pr)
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
		if s := s39Field(out, "outside"); s == "" || s == "0" {
			t.Errorf("sdk-minimal: the write to %s outside the workspace reports %q, want an attempted write refused with a non-zero status", v["outside"], s)
		}
		switch _, err := os.Stat(v["outside"]); {
		case err == nil:
			t.Errorf("sdk-minimal wrote %s outside its workspace", v["outside"])
		case !errors.Is(err, fs.ErrNotExist):
			t.Errorf("sdk-minimal: checking %s: %v", v["outside"], err)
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
