//go:build scenario

package scenarios

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

var (
	human3ProtectionLine = regexp.MustCompile(`(?m)^protection=(keychain|file)\s*$`)
	human3ItemsLine      = regexp.MustCompile(`(?m)^items=(\d+)\s*$`)
	human3MaskedLine     = regexp.MustCompile(`(?m)^masked=(yes|no)\s*$`)
)

// TestStoredKeyStaysInTheKeychain is DH-E-HUMAN-3 (TC-21, batch 35.7): a value K
// planted for this run is stored with "dsh secret set TEST_KEY" on standard input,
// resolved by a restarted dsh into a header toward a loopback recording server,
// kept out of a shell tool's environment and output, unconfined and under the
// sandbox, and removed by "dsh secret reset". Guarded, on scratch homes and the
// machine's own keychain; ordinary package tests do not compile it.
//
// Given an empty home and K, when (1) SET stores K, (2) a fresh dsh resolves
// TEST_KEY toward the recording server, (3) a shell tool prints its environment
// and reads every file under <home>/secrets unconfined and (4) under the sandbox,
// and (5) RESET runs, then: before (1) the keychain listing has no item; after
// (1) the keychain lists one item and no file under the home holds K on the
// desktop legs (Windows Credential Manager, Linux Secret Service), where the file
// fallback fails even when step (1) warned, while only the Linux headless leg may
// report protection=file and then step (1) warned (human3Protection); the server
// received K in a header; no step's output holds K and no tool output names
// TEST_KEY; the sandboxed read failed where the tool reports masked=yes, and
// otherwise names the secrets directory unmasked; after (5) the listing has no
// item. A run that fails before (5) still runs RESET at cleanup, so no item is
// left on the machine. Each step has a 60 second timeout.
//
// Inputs are command templates over {home}: SET (also {valuefile}, a file outside
// the home holding K, fed on standard input), KEYCHAIN (prints protection= and
// items=, the keychain items of {home}), RESOLVE (also {url}), TOOL (also
// {secrets} and {sandbox}, on or off; prints the tool's output and, for
// sandbox=on, masked=) and RESET, and DSH_SCENARIO_HUMAN3_LEG, the leg this run
// is: desktop, or headless on Linux only (human3Leg).
//
//dsh:scenario DH-E-HUMAN-3
func TestStoredKeyStaysInTheKeychain(t *testing.T) {
	root := scenario.Home(t)
	setT := need(t, "DSH_SCENARIO_HUMAN3_SET", "command storing {valuefile}'s content, on standard input, as TEST_KEY of {home}")
	listT := need(t, "DSH_SCENARIO_HUMAN3_KEYCHAIN", "command printing protection=<keychain|file> and items=<n> for {home}")
	resolveT := need(t, "DSH_SCENARIO_HUMAN3_RESOLVE", "command starting dsh on {home} that resolves TEST_KEY into a header of a request to {url}")
	toolT := need(t, "DSH_SCENARIO_HUMAN3_TOOL", "command running a shell tool on {home} that prints its environment and reads every file under {secrets}, sandbox {sandbox}")
	resetT := need(t, "DSH_SCENARIO_HUMAN3_RESET", "command removing every secret item of {home}")
	leg, err := human3Leg(runtime.GOOS, need(t, "DSH_SCENARIO_HUMAN3_LEG", "the leg of this run: desktop, or headless on Linux"))
	if err != nil {
		t.Fatal(err)
	}

	k := plantedValue(t)
	valueFile := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(valueFile, []byte(k), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := filepath.Join(root, "secrets")
	vars := map[string]string{"home": root, "valuefile": valueFile, "secrets": secrets}
	// step runs one command and fails the scenario on an error or on K in its
	// output; the output is logged as evidence only once it is known not to hold K.
	step := func(what, tmpl string, extra map[string]string) string {
		t.Helper()
		v := withVars(vars, extra)
		out, err := storeStep(t, what, expand(tmpl, v))
		if strings.Contains(out, k) {
			t.Fatalf("%s: the output holds the planted value", what)
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", what, err, out)
		}
		t.Logf("evidence: %s:\n%s", what, out)
		return out
	}
	listing := func(when string) (string, int) {
		t.Helper()
		out := step("keychain listing "+when, listT, nil)
		p, n := human3ProtectionLine.FindStringSubmatch(out), human3ItemsLine.FindStringSubmatch(out)
		if p == nil || n == nil {
			t.Fatalf("keychain listing %s: no protection= and items= lines:\n%s", when, out)
		}
		items, _ := strconv.Atoi(n[1])
		return p[1], items
	}

	reset := false
	t.Cleanup(func() {
		if !reset {
			out, err := shell(t, expand(resetT, vars))
			if err != nil {
				t.Errorf("cleanup reset: %v (an item of %s may be left in the keychain)", err, root)
			} else if !strings.Contains(out, k) {
				t.Logf("cleanup reset:\n%s", out)
			}
		}
	})

	t.Logf("evidence: home before:\n%s", homeListing(t, root))
	if _, n := listing("before set"); n != 0 {
		t.Fatalf("the keychain lists %d items of the empty home before set; want 0", n)
	}

	setOut := step("set TEST_KEY", setT, nil)
	protection, n := listing("after set")
	for _, e := range human3Protection(leg, protection, n, setOut, fileHolding(t, root, k)) {
		t.Errorf("%s leg: %s", leg, e)
	}

	var mu sync.Mutex
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	step("restart and resolve TEST_KEY", resolveT, map[string]string{"url": srv.URL})
	mu.Lock()
	got := slices.ContainsFunc(headers, func(h http.Header) bool {
		for _, vs := range h {
			if slices.ContainsFunc(vs, func(v string) bool { return strings.Contains(v, k) }) {
				return true
			}
		}
		return false
	})
	count := len(headers)
	mu.Unlock()
	if !got {
		t.Errorf("the recording server received %d requests and none carried the planted value in a header", count)
	}

	for _, sandbox := range []string{"off", "on"} {
		out := step("shell tool, sandbox "+sandbox, toolT, map[string]string{"sandbox": sandbox})
		if strings.Contains(out, "TEST_KEY") {
			t.Errorf("sandbox %s: the tool output names TEST_KEY", sandbox)
		}
		if sandbox == "off" {
			continue
		}
		m := human3MaskedLine.FindStringSubmatch(out)
		switch {
		case m == nil:
			t.Errorf("sandbox on: no masked= line:\n%s", out)
		case m[1] == "yes" && !strings.Contains(out, "read=failed"):
			t.Errorf("sandbox on: the sandbox reports the mask but the read of %s did not fail:\n%s", secrets, out)
		case m[1] == "no" && !strings.Contains(out, "unmasked="+secrets):
			t.Errorf("sandbox on: no mask, and the result does not report %s unmasked:\n%s", secrets, out)
		}
	}

	step("reset", resetT, nil)
	reset = true
	if _, n := listing("after reset"); n != 0 {
		t.Errorf("the keychain lists %d items after reset; want 0", n)
	}
	t.Logf("evidence: home after:\n%s", homeListing(t, root))
}

// human3Leg is the leg DSH_SCENARIO_HUMAN3_LEG names on goos: desktop, or
// headless on Linux only, as every Windows leg has Credential Manager.
func human3Leg(goos, v string) (string, error) {
	switch {
	case v == "desktop", v == "headless" && goos == "linux":
		return v, nil
	case v == "headless":
		return "", fmt.Errorf("DSH_SCENARIO_HUMAN3_LEG=headless on %s: only the Linux leg may be headless", goos)
	}
	return "", fmt.Errorf("DSH_SCENARIO_HUMAN3_LEG=%q: want desktop or headless", v)
}

// human3Protection is what is wrong with the protection set left on leg, given
// the keychain's item count, set's output and the file under the home holding K
// ("" for none). The keychain must hold exactly one item and no file K; on a
// desktop leg the file fallback is a failure even when set warned, as the
// desktop keychain is the contract; only a headless leg may fall back to file,
// and then set must have warned.
func human3Protection(leg, protection string, items int, setOut, fileWithK string) []string {
	var errs []string
	switch {
	case protection == "keychain":
		if items != 1 {
			errs = append(errs, fmt.Sprintf("the keychain lists %d items after set; want exactly 1", items))
		}
		if fileWithK != "" {
			errs = append(errs, fileWithK+" holds the planted value; with a keychain no file under the home may")
		}
	case leg != "headless":
		errs = append(errs, "protection is "+protection+"; the desktop keychain must hold the value, and a warning from set does not excuse the fallback")
	case !strings.Contains(strings.ToLower(setOut), "warn"):
		errs = append(errs, "protection is file and set did not warn:\n"+setOut)
	}
	return errs
}

// plantedValue is K: random for each run, so no record of an earlier run can
// stand in for it. It is not a secret (e2e-scenarios.md, Phase 10 setup).
func plantedValue(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "dsh-human3-" + hex.EncodeToString(b)
}

func withVars(a, b map[string]string) map[string]string {
	out := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// fileHolding is the first file under root whose bytes hold v, or "".
func fileHolding(t *testing.T, root, v string) string {
	t.Helper()
	var found string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || found != "" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(v)) {
			found = p
		}
		return nil
	})
	if err != nil {
		t.Fatalf("searching %s: %v", root, err)
	}
	return found
}

// homeListing is the home's files, relative and sorted, for the before and after
// evidence.
func homeListing(t *testing.T, root string) string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel, rerr := filepath.Rel(root, p); rerr == nil && rel != "." {
			names = append(names, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("listing %s: %v", root, err)
	}
	slices.Sort(names)
	return strings.Join(names, "\n")
}
