//go:build scenario

package scenarios

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// storage4Lines is how many 13-byte lines ("line 0000001\n") the remote
// command prints: 2,080,000 bytes, about 2 MB.
const storage4Lines = 160_000

// storage4Command prints storage4Lines numbered lines on the remote host.
var storage4Command = `awk 'BEGIN { for (i = 1; i <= 160000; i++) printf "line %07d\n", i }'`

// storage4Ref is the saved file's id in a notice that names the read tool.
var storage4Ref = regexp.MustCompile(`Full result saved to (\S+), kept until`)

// TestRemoteSpillIsReadThroughTheTool is the DH-E-STORAGE-4 scenario
// (docs/harness/areas/storage.md; DH-D-STORAGE-6, DH-ADR-STORAGE-5; batch 28.3
// of DH-S-28) on the E3 scratch account DSH_SSH_HOST_ALIAS names, with a real
// model API.
//
// Given the built dsh installed as the helper under a directory of the remote
// home this run made (remoteScratch), and a headless host whose execution world
// is that host (fs.ssh and shellexec.ssh mounted, the session's working
// directory the remote workspace) with the spill policy naming spill_read,
// When the model is asked to run a remote command printing about 2 MB and
// quote its last line, then its 10,000th line,
// Then the shell result's notice names spill_read and a saved-file id, not a
// path of this machine; the model reads the 10,000th line back through
// spill_read (the shell result keeps only the tail; the whole remote stdout is
// saved under the stdout spill id it names); and a second session calling spill_read with that id gets
// spill/not-owner.
// Cleanup: both sessions live in the run's home, which the scenario removes;
// on the host only the run's directory is removed (remoteScratch).
//
// Inputs: DSH_SCENARIO_STORAGE4_LAYER a layer template over {host},
// {workspace} and {locks} on the signed-in real route: it mounts fs.ssh with
// config host {host}, workspace {workspace} and locks {locks}, shellexec.ssh
// beside it in place of sandbox.local, the shell tool (shellexec.tools), the
// spill_read tool and the spill policy with readTool spill_read, and makes
// {workspace} the session's working directory.
//
//dsh:scenario DH-E-STORAGE-4
func TestRemoteSpillIsReadThroughTheTool(t *testing.T) {
	scenario.Run(t, "DH-E-STORAGE-4", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute, OS: []string{"linux"},
		Env: []string{"DSH_SSH_HOST_ALIAS", "DSH_SCENARIO_STORAGE4_LAYER"}, Programs: []string{"ssh"},
	}, func(s *scenario.S) {
		alias := need(t, "DSH_SSH_HOST_ALIAS", "the ssh alias of the E3 scratch account")
		layerT := need(t, "DSH_SCENARIO_STORAGE4_LAYER", "a layer on the real route over {host}, {workspace} and {locks} mounting fs.ssh, shellexec.ssh, the shell and spill_read tools")
		scratch := remoteScratch(t, s, alias, "storage-4")
		if r := dshIn(t, s, 5*time.Minute, nil, "ssh", "install", "--path", scratch+"/bin/dsh", "--binary", os.Getenv("DSH_BIN"), alias); r.code != 0 {
			t.Fatalf("dsh ssh install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		ws, locks := scratch+"/ws", scratch+"/locks"
		if out, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'mkdir -p \""+ws+"\" \""+locks+"\"'"); err != nil {
			t.Fatalf("make the remote workspace: %s %v", out, err)
		}
		layer := writeLayer(t, expand(layerT, map[string]string{"host": alias, "workspace": ws, "locks": locks}))
		run := func(prompt string) (string, []*toolOutcome) {
			res := dshIn(t, s, 10*time.Minute, []string{"DSH_HOME=" + s.Home}, "--home", s.Home, "--layer", layer, "headless", "--json", prompt)
			if res.code != 0 {
				t.Fatalf("the headless run exited %d:\n%s%s", res.code, res.stdout, res.stderr)
			}
			id := runResultLine(t, res.stdout).Session
			return id, toolOutcomes(t, storedHistory(t, s, s.Home, id))
		}

		first, outs := run("Run this shell command once: " + storage4Command +
			"\nThen quote its last line. Then quote its 10,000th line exactly. The shell result keeps only the tail of the output; " +
			"the whole stdout is saved under the stdout spill id the result names, so read that id back with spill_read to find it.")
		// The id the model read line 10,000 from, taken from that call's own
		// arguments, must be one a shell result of this session issued (the
		// stdout stream's spill id, or the shaped result's notice id).
		var ref, notice string
		var shells []string
		for _, o := range outs {
			t.Logf("evidence: %s %s: error %t: args %s: %.400s", o.Name, o.ID, o.IsError, o.Args, o.Raw)
			switch {
			case o.Name == "spill_read":
				if a := spillReadRef(t, o); ref == "" && !o.IsError && strings.Contains(string(o.Raw), "line 0010000") {
					ref = a
				}
			default:
				shells = append(shells, string(o.Raw))
				if notice == "" && strings.Contains(string(o.Raw), "Full result saved to") {
					m := storage4Ref.FindSubmatch(o.Raw)
					if m == nil || !strings.Contains(string(o.Raw), "spill_read") {
						t.Fatalf("the spilled shell result does not cite an id and spill_read: %.600s", o.Raw)
					}
					notice = strings.TrimRight(string(m[1]), ".,")
				}
			}
		}
		if notice == "" {
			t.Fatalf("session %s: no shell result over %d lines was spilled", first, storage4Lines)
		}
		if ref == "" {
			t.Fatalf("session %s: the model did not read line 10,000 back through spill_read", first)
		}
		issued := false
		for _, sh := range shells {
			issued = issued || strings.Contains(sh, ref)
		}
		// An id is <owner>/<name>, so it holds a slash; a local path is
		// absolute or names the home.
		if !issued || strings.HasPrefix(ref, "/") || strings.Contains(ref, s.Home) {
			t.Fatalf("session %s: line 10,000 was read from %q, not a spill id a shell result of the session cites", first, ref)
		}

		second, outs := run("Call the spill_read tool exactly once with ref " + quoteJSON(ref) + " and offset 0, then report what it returned.")
		var refused bool
		for _, o := range outs {
			t.Logf("evidence: second session %s: %s %s: error %t: %.400s", second, o.Name, o.ID, o.IsError, o.Raw)
			if o.Name == "spill_read" {
				if got := spillReadRef(t, o); got != ref {
					t.Errorf("the second session read %q, want the same id %q", got, ref)
				}
				if !o.IsError || !o.has("spill/not-owner") {
					t.Errorf("another session's spill_read of %s: %.400s, want spill/not-owner", ref, o.Raw)
				}
				refused = true
			}
		}
		if !refused {
			t.Errorf("the second session made no spill_read call")
		}
	})
}

// spillReadRef is the ref argument of a spill_read call.
func spillReadRef(t *testing.T, o *toolOutcome) string {
	t.Helper()
	var a struct {
		Ref string `json:"ref"`
	}
	if err := json.Unmarshal(o.Args, &a); err != nil {
		t.Fatalf("spill_read %s arguments %s: %v", o.ID, o.Args, err)
	}
	return a.Ref
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
