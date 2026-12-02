package local_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/internal/mint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// sbplQuoted is p as the profile quotes it.
func sbplQuoted(p string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
}

// TestSeatbeltProfileFromPolicy: a workspace-write policy with one writable
// root, network denied and the tool endpoint's directory gives exactly the
// committed profile, as a pure function on every lane (DH-T-SANDBOX-6, TC-13).
// Fixture paths are written as tokens so the golden is the same on every lane.
//
//dsh:test DH-T-SANDBOX-6
func TestSeatbeltProfileFromPolicy(t *testing.T) {
	var tokens [][2]string
	path := func(token, p string) string {
		tokens = append(tokens, [2]string{sbplQuoted(p), `"` + token + `"`})
		return p
	}
	home := path("<HOME>", fixture("home"))
	path("<HOME>/secrets", filepath.Join(home, "secrets"))
	path("<HOME>/run", filepath.Join(home, "run"))
	p := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Roots: []mint.Root{
		{Path: path("<P>", fixture("project")), Source: string(sandbox.SourceWorkingDirectory)},
	}})
	text, err := local.SeatbeltProfile(local.SeatbeltArgs{
		Host:     local.Host{Exe: path("<DSH>", fixture("dsh")), Home: home},
		Canary:   path("<CANARY>", fixture("canary")),
		Temp:     []string{path("<TMP>", fixture("tmp"))},
		Endpoint: path("<ENDPOINT>", fixture("endpoint")),
		Policy:   p,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range tokens {
		text = strings.ReplaceAll(text, tok[0], tok[1])
	}
	golden.Assert(t, "sandbox/seatbelt", text)
}

// TestSeatbeltProfileRules: the home is reopened only for a root inside it,
// read-only gets no temp area, the network allowed has no network rule but
// still denies run/, Canon is applied to every path, and a confined policy is
// required.
//
//dsh:test DH-T-SANDBOX-6
func TestSeatbeltProfileRules(t *testing.T) {
	home := fixture("home")
	scratch := filepath.Join(home, "scratch")
	host := local.Host{Exe: fixture("dsh"), Home: home}
	nested, err := local.SeatbeltProfile(local.SeatbeltArgs{Host: host, Canary: fixture("canary"),
		Policy: issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true, Roots: []mint.Root{
			{Path: fixture("project"), Source: string(sandbox.SourceWorkingDirectory)},
			{Path: scratch, Source: string(sandbox.SourceScratch)},
		}})})
	if err != nil {
		t.Fatal(err)
	}
	homeDeny := "(deny file-write* (subpath " + sbplQuoted(home) + "))\n"
	reopen := homeDeny + "(allow file-write* (subpath " + sbplQuoted(scratch) + "))\n"
	if !strings.Contains(nested, reopen) {
		t.Errorf("the scratch inside the home is not allowed again right after the home's deny:\n%s", nested)
	}
	if strings.Contains(nested, "(deny network*)") || !strings.Contains(nested, "(deny network-outbound (subpath "+sbplQuoted(filepath.Join(home, "run"))+"))") {
		t.Errorf("network allowed: want no network deny and run/ still denied:\n%s", nested)
	}

	canon := func(p string) (string, error) { return p + "-canon", nil }
	ro, err := local.SeatbeltProfile(local.SeatbeltArgs{Host: local.Host{Exe: fixture("dsh")}, Canary: fixture("canary"),
		Temp: []string{fixture("tmp")}, Canon: canon, Policy: sandboxtest.Policy(sandbox.ReadOnly)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ro, sbplQuoted(fixture("tmp")+"-canon")) || !strings.Contains(ro, sbplQuoted(fixture("canary")+"-canon")) {
		t.Errorf("read-only: want no temp area and every path canonical:\n%s", ro)
	}
	if strings.Contains(ro, "(allow network-outbound") {
		t.Errorf("no endpoint was named, yet a connect rule was written:\n%s", ro)
	}

	// A root named through a link that resolves inside the home is compared
	// in canonical form, so it is reopened after the home's deny.
	alias := fixture("alias")
	real := filepath.Join(home, "real")
	viaLink := func(p string) (string, error) {
		if p == alias {
			return real, nil
		}
		return p, nil
	}
	linked, err := local.SeatbeltProfile(local.SeatbeltArgs{Host: host, Canary: fixture("canary"), Canon: viaLink,
		Policy: issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Roots: []mint.Root{
			{Path: alias, Source: string(sandbox.SourceScratch)},
		}})})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(linked, homeDeny+"(allow file-write* (subpath "+sbplQuoted(real)+"))\n") {
		t.Errorf("a root linked into the home is not reopened after the home's deny:\n%s", linked)
	}

	failing := func(string) (string, error) { return "", errors.New("loop") }
	for name, a := range map[string]local.SeatbeltArgs{
		"danger-full-access": {Host: host, Canary: fixture("canary"), Policy: sandboxtest.Policy(sandbox.DangerFullAccess)},
		"zero policy":        {Host: host, Canary: fixture("canary")},
		"relative canary":    {Host: host, Canary: "canary", Policy: sandboxtest.Policy(sandbox.ReadOnly)},
		"control character":  {Host: host, Canary: fixture("can\nary"), Policy: sandboxtest.Policy(sandbox.ReadOnly)},
		"unresolvable":       {Host: host, Canary: fixture("canary"), Canon: failing, Policy: sandboxtest.Policy(sandbox.ReadOnly)},
	} {
		if _, err := local.SeatbeltProfile(a); herr.Kind(err) != sandbox.CodeLaunchFailed {
			t.Errorf("%s: SeatbeltProfile = %v, want %s", name, err, sandbox.CodeLaunchFailed)
		}
	}
}

// TestSeatbeltWrapsTheStage: a start under Seatbelt runs its stage as the
// command of `sandbox-exec -p <profile> --`, the probe under a network-denied
// profile; a missing sandbox-exec makes the backend unavailable; and a root
// holding the harness home is prepared, because the profile keeps the home
// read-only inside it (DH-ADR-SANDBOX-5 (a)).
//
//dsh:test DH-T-SANDBOX-13
func TestSeatbeltWrapsTheStage(t *testing.T) {
	exec := fixture("sandbox-exec")
	present := func(string) (os.FileInfo, error) { return nil, nil }
	stage := &refusingStage{governed: sandbox.Effects}
	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	s, err := local.New(context.Background(), local.Config{Home: home}, []local.Backend{local.NewSeatbelt(exec, present, nil, stage.run)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if st := s.Describe(context.Background()); len(st) != 1 || !st[0].Available || st[0].Backend != sandbox.BackendSeatbelt {
		t.Fatalf("Describe = %+v; want seatbelt available", st)
	}
	if len(stage.prefixes) != 1 || !strings.Contains(stage.prefixes[0][2], "(deny network*)") {
		t.Fatalf("probe prefixes = %q; want one network-denied profile", stage.prefixes)
	}
	plan, prefix, err := local.PreparedPrefix(context.Background(), s, sandboxtest.Policy(sandbox.WorkspaceWrite, parent), command(t))
	if err != nil || plan.Backend != sandbox.BackendSeatbelt {
		t.Fatalf("Prepare of a root holding the home = %v, %v; want it prepared under seatbelt", plan, err)
	}
	if len(prefix) != 4 || prefix[0] != exec || prefix[1] != "-p" || prefix[3] != "--" || !strings.Contains(prefix[2], "(version 1)") {
		t.Errorf("prefix = %q; want sandbox-exec -p <profile> --", prefix)
	}
	if strings.Contains(prefix[2], "(allow network-outbound") {
		t.Errorf("a policy without an endpoint admitted one:\n%s", prefix[2])
	}
	ep := t.TempDir()
	withEP, err := sandboxtest.Policy(sandbox.ReadOnly).WithEndpoint(ep)
	if err != nil {
		t.Fatal(err)
	}
	_, prefix, err = local.PreparedPrefix(context.Background(), s, withEP, command(t))
	if err != nil || len(prefix) != 4 || !strings.Contains(prefix[2], "(allow network-outbound (subpath ") {
		t.Fatalf("prefix of a policy carrying the endpoint %s = %q, %v; want the endpoint admitted", ep, prefix, err)
	}

	gone := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	none := newService(t, local.NewSeatbelt(exec, gone, nil, stage.run))
	st := none.Describe(context.Background())
	if len(st) != 1 || st[0].Available || !strings.Contains(st[0].Reason, "sandbox-exec not found") {
		t.Fatalf("Describe without sandbox-exec = %+v; want unavailable", st)
	}
	if l, err := none.Prepare(context.Background(), sandboxtest.Policy(sandbox.ReadOnly), command(t)); herr.Kind(err) != sandbox.CodeUnavailable || l.Valid() {
		t.Fatalf("Prepare without sandbox-exec = %v, %v; want %s", l, err, sandbox.CodeUnavailable)
	}
}
