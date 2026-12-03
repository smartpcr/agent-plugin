//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/fstest"
	sshworld "github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// fs5Tools are the file tools whose schemas the two worlds must send alike.
var fs5Tools = []string{"read", "write", "edit", "apply_patch", "glob", "grep"}

// fs5BigSize is the remote file the interrupted edit rewrites: within one
// remote write (base64 in a 1 MiB message), and large enough that its write
// message is still on the wire when sandbox6Cutter cuts at sandbox6CutAt.
const fs5BigSize = 580_000

// TestRemoteFileToolsMatchTheLocalWorld is the DH-E-FS-5 scenario
// (docs/harness/areas/filesystem.md; DH-D-FS-4 over DH-D-SANDBOX-9; batch 28.3
// of DH-S-28) on the E3 scratch account DSH_SSH_HOST_ALIAS names.
//
// Given the built dsh installed as the helper under a directory of the remote
// home this run made, and the same (empty) workspace locally and remotely,
// When the same file-tool calls (write, a line-range read, edit, a multi-file
// apply_patch, glob, grep) run in a session of a host with the local file
// tools and in one of a host with fs.ssh mounted in their place,
// Then the six file tools' schemas in the first model request are equal, every
// call fails or succeeds alike with results of the same shape, and both
// workspaces end with the same bytes;
// When the fs.FS conformance suite (DH-T-FS-8, world/fs/fstest) runs on fs.ssh
// connected to the host itself, every subtest in its own remote directory,
// Then it passes, its links made on the host with ln -s;
// When a remote edit of a large file is cut by killing its ssh child mid-write,
// Then its result is ssh/outcome-unknown, run once, and the next read (over a
// new connection) shows the file as the host holds it: wholly before or after.
// Cleanup: the run's remote directory is removed (remoteScratch).
//
// Inputs: DSH_SCENARIO_FS5_LOCAL_LAYER a layer template over {endpoint}
// registering the route on the scripted endpoint with the default file tools;
// DSH_SCENARIO_FS5_REMOTE_LAYER that layer over {endpoint}, {host}, {program},
// {workspace} and {locks}, also mounting fs.ssh with config host {host},
// program {program}, workspace {workspace} and locks {locks};
// DSH_SCENARIO_FS5_ROUTE and DSH_SCENARIO_FS5_MODEL the route and model. Both
// sessions run danger-full-access, so the policy is the same in both worlds.
//
//dsh:scenario DH-E-FS-5
func TestRemoteFileToolsMatchTheLocalWorld(t *testing.T) {
	scenario.Run(t, "DH-E-FS-5", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute, OS: []string{"linux"},
		Env: []string{"DSH_SSH_HOST_ALIAS"}, Programs: []string{"ssh"},
	}, func(s *scenario.S) {
		alias := need(t, "DSH_SSH_HOST_ALIAS", "the ssh alias of the E3 scratch account")
		localT := need(t, "DSH_SCENARIO_FS5_LOCAL_LAYER", "a layer registering the route on the scripted endpoint {endpoint} with the default file tools")
		remoteT := need(t, "DSH_SCENARIO_FS5_REMOTE_LAYER", "that layer over {endpoint}, also mounting fs.ssh over {host}, {program}, {workspace} and {locks}")
		route := &protocol.ModelRoute{
			Provider: need(t, "DSH_SCENARIO_FS5_ROUTE", "the route the layers register on the scripted endpoint"),
			Model:    need(t, "DSH_SCENARIO_FS5_MODEL", "a model of that route"),
		}
		bin := os.Getenv("DSH_BIN")
		scratch := remoteScratch(t, s, alias, "fs-5")
		if r := dshIn(t, s, 5*time.Minute, nil, "ssh", "install", "--path", scratch+"/bin/dsh", "--binary", bin, alias); r.code != 0 {
			t.Fatalf("dsh ssh install: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		rws, locks := scratch+"/ws", scratch+"/locks"
		if out, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'mkdir -p \""+rws+"\" \""+locks+"\"'"); err != nil {
			t.Fatalf("make the remote workspace: %s %v", out, err)
		}
		lws := filepath.Join(s.TempDir(), "ws")
		if err := os.MkdirAll(lws, 0o700); err != nil {
			t.Fatal(err)
		}
		remoteVars := func(m *scriptedModel, program string) map[string]string {
			return map[string]string{"endpoint": m.URL, "host": alias, "program": program, "workspace": rws, "locks": locks}
		}

		// session runs calls in a fresh host over layer and returns the first
		// model request and the outcomes, in call order.
		session := func(layer, cwd string, m *scriptedModel, calls []scriptedCall) (string, []*toolOutcome) {
			h := startSDK(t, bin, nil, []string{"--home", s.Home, "--layer", writeLayer(t, layer)})
			id := h.createIn(t, route, cwd, "danger-full-access")
			h.keepExport(t, id)
			m.script(calls...)
			outs := toolOutcomes(t, h.runPrompt(t, id, "Run the scripted calls.", 10*time.Minute))
			if n := m.pending(); n != 0 || len(outs) != len(calls) {
				t.Fatalf("%d of %d calls ran, %d scripted calls not made", len(outs), len(calls), n)
			}
			return m.requests()[0], outs
		}

		lm := startScriptedModel(t)
		lreq, local := session(expand(localT, map[string]string{"endpoint": lm.URL}), lws, lm, fs5Calls(lws))
		rm := startScriptedModel(t)
		rreq, remote := session(expand(remoteT, remoteVars(rm, "ssh")), s.TempDir(), rm, fs5Calls(rws))

		lt, rt := fs5Schemas(t, lreq), fs5Schemas(t, rreq)
		for _, name := range fs5Tools {
			if lt[name] == nil || !reflect.DeepEqual(lt[name], rt[name]) {
				t.Errorf("the %s tool sent to the model differs:\nlocal  %v\nremote %v", name, lt[name], rt[name])
			}
		}
		for i := range local {
			l, r := local[i], remote[i]
			if l.Name != r.Name || l.IsError != r.IsError || !reflect.DeepEqual(fs5Shape(l.Raw), fs5Shape(r.Raw)) {
				t.Errorf("call %d (%s) differs:\nlocal  error %t %s\nremote error %t %s", i, l.Name, l.IsError, l.Raw, r.IsError, r.Raw)
			}
			t.Logf("evidence: %s: local error %t, remote error %t: %.200s", l.Name, l.IsError, r.IsError, r.Raw)
		}
		for _, rel := range []string{"a.txt", "sub/b.txt"} {
			want, err := os.ReadFile(filepath.Join(lws, rel))
			got, rerr := shell(t, "ssh -o BatchMode=yes "+alias+" 'cat \""+rws+"/"+rel+"\"'")
			if err != nil || rerr != nil || got != string(want) {
				t.Errorf("%s: local %q (%v), remote %q (%v)", rel, want, err, got, rerr)
			}
		}

		// The fs.FS conformance suite (DH-T-FS-8) against the host itself, each
		// subtest over its own connection and directory of the remote workspace.
		var suiteN int
		fstest.Run(t, func(st *testing.T) fstest.Subject {
			suiteN++
			base := fmt.Sprintf("%s/fstest/%03d", rws, suiteN)
			if out, err := shell(st, "ssh -o BatchMode=yes "+alias+" 'mkdir -p \""+base+"\"'"); err != nil {
				st.Fatalf("make %s: %s %v", base, out, err)
			}
			c, err := sshworld.Open(sshworld.Config{Host: alias, HelperPath: scratch + "/bin/dsh", Workspace: base, Locks: locks}, nil)
			if err != nil {
				st.Fatal(err)
			}
			st.Cleanup(func() { _ = c.Close(context.Background()) })
			return fstest.Subject{
				FS:   remotefs.New(c),
				Base: func(*testing.T) string { return base },
				Symlink: func(target, link string) error {
					out, err := shell(st, "ssh -o BatchMode=yes "+alias+" 'ln -s \""+target+"\" \""+link+"\"'")
					if err != nil {
						return fmt.Errorf("ln -s %s %s: %s: %w", target, link, out, err)
					}
					return nil
				},
			}
		})
		if t.Failed() {
			t.Fatal("fs.ssh failed the conformance suite against the host")
		}
		t.Logf("evidence: the fstest suite passed against %s in %d subtests", alias, suiteN)

		// The interrupted edit: the first ssh child is killed mid-write.
		big := rws + "/big.txt"
		if out, err := shell(t, "ssh -o BatchMode=yes "+alias+" '{ echo MARK-OLD; yes 0123456789abcdef | head -c "+fmt.Sprint(fs5BigSize-9)+"; } > \""+big+"\"'"); err != nil {
			t.Fatalf("make the large remote file: %s %v", out, err)
		}
		dir := s.TempDir()
		cm := startScriptedModel(t)
		_, cut := session(expand(remoteT, remoteVars(cm, sandbox6Cutter(t, dir))), s.TempDir(), cm, []scriptedCall{
			{Name: "edit", Tag: "cut", Args: map[string]any{"file_path": big, "old_string": "MARK-OLD", "new_string": "MARK-NEW"}},
			{Name: "read", Tag: "after", Args: map[string]any{"file_path": big, "limit": 1}},
		})
		how, err := os.ReadFile(filepath.Join(dir, "cut"))
		if err != nil {
			t.Fatalf("the first ssh child was not cut: %v", err)
		}
		t.Logf("evidence: %s", strings.TrimSpace(string(how)))
		if e := cut[0]; !e.IsError || !strings.Contains(string(e.Raw), "outcome-unknown") || e.calls != 1 {
			t.Errorf("the cut edit: error %t, %d runs: %s; want ssh/outcome-unknown, run once", e.IsError, e.calls, e.Raw)
		}
		head, err := shell(t, "ssh -o BatchMode=yes "+alias+" 'head -1 \""+big+"\"; wc -c < \""+big+"\"'")
		lines := strings.Fields(head)
		if err != nil || len(lines) != 2 || (lines[0] != "MARK-OLD" && lines[0] != "MARK-NEW") || lines[1] != fmt.Sprint(fs5BigSize) {
			t.Fatalf("the large file after the cut is torn: %q, %v", head, err)
		}
		other := map[string]string{"MARK-OLD": "MARK-NEW", "MARK-NEW": "MARK-OLD"}[lines[0]]
		if r := cut[1]; r.IsError || !strings.Contains(string(r.Raw), lines[0]) || strings.Contains(string(r.Raw), other) {
			t.Errorf("the read after the cut does not show the host's %s: error %t: %.300s", lines[0], r.IsError, r.Raw)
		}
		t.Logf("evidence: after the cut the host's file starts %s, and the next read showed it", lines[0])
	})
}

// fs5Calls are the scripted file-tool calls on workspace ws.
func fs5Calls(ws string) []scriptedCall {
	a, b := ws+"/a.txt", ws+"/sub/b.txt"
	patch := "*** Begin Patch\n*** Update File: " + a + "\n@@\n-alpha\n+delta\n*** Add File: " + b + "\n+bravo\n*** End Patch\n"
	return []scriptedCall{
		{Name: "write", Tag: "write", Args: map[string]any{"file_path": a, "content": "alpha\nbeta\n"}},
		{Name: "read", Tag: "read", Args: map[string]any{"file_path": a, "offset": 1, "limit": 1}},
		{Name: "edit", Tag: "edit", Args: map[string]any{"file_path": a, "old_string": "beta", "new_string": "gamma"}},
		{Name: "apply_patch", Tag: "patch", Args: map[string]any{"input": patch}},
		{Name: "glob", Tag: "glob", Args: map[string]any{"pattern": "**/*.txt", "path": ws}},
		{Name: "grep", Tag: "grep", Args: map[string]any{"pattern": "gam+a", "path": ws}},
	}
}

// fs5Schemas is every tool entry of a model request body, by name.
func fs5Schemas(t *testing.T, body string) map[string]any {
	t.Helper()
	var req struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("a model request is not JSON: %v", err)
	}
	out := map[string]any{}
	for _, tool := range req.Tools {
		if name, _ := tool["name"].(string); name != "" {
			out[name] = tool
		}
	}
	return out
}

// fs5Shape is the structure of a result: its keys and value kinds, with no
// values, so paths and digests that differ between worlds do not count.
func fs5Shape(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "text"
	}
	var shape func(v any) any
	shape = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			m := map[string]any{}
			for k, e := range x {
				m[k] = shape(e)
			}
			return m
		case []any:
			if len(x) == 0 {
				return []any{}
			}
			return []any{shape(x[0])}
		default:
			return fmt.Sprintf("%T", x)
		}
	}
	return shape(v)
}
