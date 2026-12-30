package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runGateArgs runs the built harness-gate with args and returns its stdout and exit
// code.
func runGateArgs(t *testing.T, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(buildGate(t), args...)
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), 0
	case errors.As(err, &exit):
		return stdout.String(), exit.ExitCode()
	default:
		t.Fatalf("run harness-gate: %v\n%s", err, stderr.String())
		return "", 0
	}
}

// GatesThrough keeps the fixed order and stops at the named gate.
func TestGatesThroughIsAPrefixOfTheFixedList(t *testing.T) {
	all := Gates(&Config{})
	got, err := GatesThrough(all, "vet")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "gofmt" || got[1].Name != "vet" {
		t.Errorf("--through vet = %v, want [gofmt vet]", gateNames(got))
	}
	last := all[len(all)-1].Name
	if got, err := GatesThrough(all, last); err != nil || len(got) != len(all) {
		t.Errorf("--through %s = %d gates, %v; want all %d", last, len(got), err, len(all))
	}
}

// An unknown name is refused before any gate starts, naming the valid gates.
func TestThroughUnknownGateExits2(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--root", t.TempDir(), "--through", "lint"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit = %d, want 2\n%s%s", code, stdout.String(), stderr.String())
	}
	for _, want := range []string{`--through "lint": no such gate`, "gofmt, vet, staticcheck"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
	if strings.Contains(stdout.String(), "gate 1/") {
		t.Errorf("a gate ran for an unknown --through:\n%s", stdout.String())
	}
}

// An evidence record is a run of every gate, so --through is refused with
// --evidence and no record is written.
func TestThroughRefusedWithEvidence(t *testing.T) {
	record := filepath.Join(t.TempDir(), "out.txt")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--root", t.TempDir(), "--through", "vet", "--evidence", record}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit = %d, want 2\n%s%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "--through cannot be used with --evidence") {
		t.Errorf("stderr does not explain the refusal:\n%s", stderr.String())
	}
	if _, err := os.Stat(record); err == nil {
		t.Errorf("an evidence file was written for a partial run")
	}
}

// A module that passes gofmt and vet but fails staticcheck (gate 3) passes
// --through vet, starts no later gate and says it was not a full pass.
func TestThroughVetStopsBeforeStaticcheck(t *testing.T) {
	requireSelfGate(t)
	out, code := runGateArgs(t, "--root", scratch(t, "staticcheck-seeded"), "--through", "vet")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	for _, want := range []string{"PASS gofmt", "PASS vet", "--through vet ran 2 of "} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, " staticcheck -- ") {
		t.Errorf("--through vet started staticcheck:\n%s", out)
	}
}

// A failure inside the prefix still fails the run and names the gate.
func TestThroughVetStillFailsOnGofmt(t *testing.T) {
	t.Parallel()
	out, code := runGateArgs(t, "--root", scratch(t, "unformatted-file"), "--through", "vet")
	assertStoppedAt(t, out, code, "gofmt")
	if strings.Contains(out, "not a full gate pass") {
		t.Errorf("a failed partial run printed the partial-pass line:\n%s", out)
	}
}

func gateNames(gates []Gate) []string {
	names := make([]string, len(gates))
	for i, g := range gates {
		names[i] = g.Name
	}
	return names
}
