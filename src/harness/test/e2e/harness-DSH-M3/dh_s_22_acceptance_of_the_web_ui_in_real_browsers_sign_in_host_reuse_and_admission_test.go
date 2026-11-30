//go:build e2e

package e2e

// The Stage 5.3 suite (implementation-plan Stage 5.3, impl.md step 22.2):
// TC-21s, DH-E-HOST-1 in a real Chromium, and TC-22s, DH-E-API-2, with the dsh
// this checkout builds. DH-E-API-2's acceptance runs only on E5, the operator's
// second machine and trusted TLS proxy (DSH_SCENARIO_HOST2_BROWSER and _PROXY,
// bridged, bridge_test.go); without them its row records "not run (E5 absent)"
// (e2e-scenarios.md, M3-R-04) and acceptance stays open. Every run also makes a
// local pre-check (testdata/e5/e5.sh): two network namespaces joined by a veth
// pair, one holding dsh, the scenario and a prefix-stripping TLS proxy, the
// other a Chromium driven over DevTools across that link. The pre-check must
// pass, but it is recorded under evidence/pre-checks, never as an acceptance
// row: namespaces on one machine are not a second machine.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

const (
	s53Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission.feature"
	s53Host1   = "DH-E-HOST-1"
	s53API2    = "DH-E-API-2"
	s53SignIn  = "TestBrowserSignInReuseAndOtherOrigins"
	s53Admit   = "TestSecondMachineAdmittedOnlyAfterApproval"
	// s53Chrome is the Chrome for Testing build the provisioned second machine runs.
	s53Chrome = "158.0.8127.88"
	// s53E5Host and s53E5Name are the provisioned host's address and the name its
	// certificate is for (testdata/e5/layer.yaml trusts it).
	s53E5Host = "10.9.0.1"
	s53E5Name = "dsh-e5.test"
)

// s53Defaults are the scenario inputs a lane machine needs that have a value
// that works anywhere: the arguments starting the web host, and a host name
// Chromium resolves to the loopback address (*.localhost) that no allow-list holds.
var s53Defaults = map[string]string{
	"DSH_SCENARIO_WEB_ARGS":    "web",
	"DSH_SCENARIO_HOST1_ALIAS": "dsh-alias.localhost",
}

// s53E5 are the inputs whose presence means the operator provides E5 (realenv_test.go needE5).
var s53E5 = []string{"DSH_SCENARIO_HOST2_BROWSER", "DSH_SCENARIO_HOST2_PROXY"}

// s53Step matches one browser step the scenarios log: its name, the URL asked
// for ("" for a reload), the URL the tab ended at and the document's status.
var s53Step = regexp.MustCompile(`(?:chromium|remote) (\S+) (\S*): (\S+) (\d+), \d+ tabs`)

type s53BrowserStep struct {
	name, asked, at string
	status          int
}

func s53Steps(output string) []s53BrowserStep {
	var out []s53BrowserStep
	for _, m := range s53Step.FindAllStringSubmatch(output, -1) {
		var status int
		fmt.Sscanf(m[4], "%d", &status)
		out = append(out, s53BrowserStep{name: m[1], asked: m[2], at: m[3], status: status})
	}
	return out
}

func s53Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// s53Entry is the DH-S-22 entry's verdict, taken once per run.
var s53Entry struct {
	once sync.Once
	root string
	err  error
}

var s53T testing.TB

type s53Scenario struct {
	pre      s22Preflight
	root     string
	restore  []func()
	host1    *brgRun
	host1Out string
	api2     *brgRun // DH-E-API-2's acceptance run: the operator's E5, else not run (E5 absent)
	api2Out  string
	check    *brgRun // DH-E-API-2's local pre-check on the provisioned namespaces
	checkOut string
	lab      bool   // the operator provides E5
	e5       string // the pre-check's work directory
}

func (s *s53Scenario) setenv(k, v string) {
	old, had := os.LookupEnv(k)
	os.Setenv(k, v)
	s.restore = append(s.restore, func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	})
}

// prepare gives the bridged runs their defaults and, where the temporary
// directory is too long for the host's control socket path (AF_UNIX allows
// about 108 bytes; the scenario nests its home several levels below it), a
// short one.
func (s *s53Scenario) prepare() error {
	for k, v := range s53Defaults {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			s.setenv(k, v)
		}
	}
	if len(os.TempDir()) <= 16 {
		return nil
	}
	short := "/tmp"
	if runtime.GOOS == "windows" {
		short = filepath.VolumeName(os.TempDir()) + `\dsh-t`
	}
	if err := os.MkdirAll(short, 0o755); err != nil {
		return fmt.Errorf("a short temporary directory for the control socket: %w", err)
	}
	for _, k := range []string{"TMP", "TEMP", "TMPDIR"} {
		s.setenv(k, short)
	}
	return nil
}

func (s *s53Scenario) cleanup() {
	for i := len(s.restore) - 1; i >= 0; i-- {
		s.restore[i]()
	}
	s.restore = nil
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over
// this checkout. When it holds, the rows are the story's evidence; when it is
// refused (M3-DEC-1: DH-S-21 and DH-S-17 not closed yet) the refusal must be
// the gate's own non-zero exit naming a cause, and the rows go to a scratch
// tree holding a copy of the acceptance index, so no run file is taken for
// evidence before the entry.
func (s *s53Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s53Entry.once.Do(func() {
		repo, err := brgRepoRoot()
		if err != nil {
			s53Entry.err = err
			return
		}
		err = s22Entry(s53T, repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s53Entry.root = repo
			return
		case !errors.As(err, &refused):
			s53Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s53Entry.err = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s53T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); rows go to a scratch tree:\n%v", err)
		root, err := os.MkdirTemp("", "s53-root-")
		if err != nil {
			s53Entry.err = err
			return
		}
		s53T.Cleanup(func() { _ = os.RemoveAll(root) })
		index, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(brgIndex)))
		if err == nil {
			dst := filepath.Join(root, filepath.FromSlash(brgIndex))
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.WriteFile(dst, index, 0o644)
			}
		}
		s53Entry.root, s53Entry.err = root, err
	})
	s.root = s53Entry.root
	return s53Entry.err
}

func (s *s53Scenario) bridge(id, test string) (*brgRun, string, error) {
	if s.root == "" {
		return nil, "", errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	repo, err := brgRepoRoot()
	if err != nil {
		return nil, "", err
	}
	b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout}
	r, err := b.run(s53T, id, test)
	if r == nil {
		return nil, "", fmt.Errorf("the bridge did not run %s %s: %v", id, test, err)
	}
	data, rerr := os.ReadFile(r.File)
	if rerr != nil {
		return r, "", fmt.Errorf("%s's run file %s: %w", id, r.File, rerr)
	}
	if !strings.Contains(string(data), "result: "+r.Result+"\n") || !strings.Contains(string(data), "row: "+r.Row+"\n") {
		return r, "", fmt.Errorf("%s's run file %s does not record its result %q and row", id, r.File, r.Result)
	}
	return r, string(data), nil
}

func (s *s53Scenario) runHost1() error {
	r, out, err := s.bridge(s53Host1, s53SignIn)
	s.host1, s.host1Out = r, out
	if r != nil && out != "" {
		return nil
	}
	return err
}

func (s *s53Scenario) host1Passed() error {
	if s.host1 == nil {
		return errors.New("DH-E-HOST-1 has not run")
	}
	if !s.host1.passed() {
		return fmt.Errorf("the DH-E-HOST-1 row reads %q, want passed; the run's output is in %s", s.host1.Result, s.host1.File)
	}
	return nil
}

func (s *s53Scenario) host1Steps() ([]s53BrowserStep, error) {
	if err := s.host1Passed(); err != nil {
		return nil, err
	}
	steps := s53Steps(s.host1Out)
	if len(steps) == 0 {
		return nil, fmt.Errorf("the DH-E-HOST-1 run %s logs no browser step", s.host1.File)
	}
	return steps, nil
}

// signedIn: the first open of a printed link shows the UI (200) at an
// address with no token.
func (s *s53Scenario) signedIn() error {
	steps, err := s.host1Steps()
	if err != nil {
		return err
	}
	for _, st := range steps {
		if st.name == "open" && strings.Contains(st.asked, "token=") {
			if st.status != 200 || strings.Contains(st.at, "token=") {
				return fmt.Errorf("the printed link ended at %s (%d), want the UI with no token in the address bar", st.at, st.status)
			}
			return nil
		}
	}
	return errors.New("the DH-E-HOST-1 run never opened a printed link")
}

// sameHost: the second link (the one the running host printed for the second
// dsh) opens the UI on the first link's origin.
func (s *s53Scenario) sameHost() error {
	steps, err := s.host1Steps()
	if err != nil {
		return err
	}
	var opens []s53BrowserStep
	for _, st := range steps {
		if st.name == "open" && strings.Contains(st.asked, "token=") {
			opens = append(opens, st)
		}
	}
	if len(opens) < 2 {
		return fmt.Errorf("the DH-E-HOST-1 run opened %d printed links, want the first and the second dsh's", len(opens))
	}
	first, second := s53Origin(opens[0].at), opens[1]
	if second.status != 200 || s53Origin(second.at) != first || first == "" {
		return fmt.Errorf("the second dsh's link ended at %s (%d), want the UI on the same host %s", second.at, second.status, first)
	}
	return nil
}

// signedOut: the reload after sign-out is the host's 401 sign-in refusal on
// the host's origin (the scenario checks the page is auth/unauthorized).
func (s *s53Scenario) signedOut() error {
	steps, err := s.host1Steps()
	if err != nil {
		return err
	}
	for i, st := range steps {
		if st.name != "sign-out" {
			continue
		}
		for _, next := range steps[i+1:] {
			if next.name == "reload" {
				if next.status != 401 || s53Origin(next.at) != s53Origin(st.at) {
					return fmt.Errorf("after sign-out / answered %d at %s, want the host's 401 sign-in refusal", next.status, next.at)
				}
				return nil
			}
		}
		return errors.New("the DH-E-HOST-1 run never reloaded after sign-out")
	}
	return errors.New("the DH-E-HOST-1 run never signed out")
}

// provideE5 notes whether the operator provides E5 (DSH_SCENARIO_HOST2_BROWSER
// and _PROXY both set) and provisions the local pre-check: a work directory
// holding testdata/e5 and a fresh certificate pair for s53E5Name and s53E5Host,
// which e5.sh turns into the two namespaces. The pre-check needs Linux, or WSL
// on Windows; without either the step fails, it never skips.
func (s *s53Scenario) provideE5() error {
	provided := 0
	for _, k := range s53E5 {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			provided++
		}
	}
	switch provided {
	case len(s53E5):
		s.lab = true
	case 0:
	default:
		return fmt.Errorf("E5 is half provided: set all of %s or none", strings.Join(s53E5, ", "))
	}
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("wsl"); err != nil {
			return fmt.Errorf("the namespace pre-check on Windows needs WSL: %w", err)
		}
	} else if runtime.GOOS != "linux" {
		return fmt.Errorf("the namespace pre-check needs Linux or WSL, not %s", runtime.GOOS)
	}
	dir, err := os.MkdirTemp("", "s53-e5-")
	if err != nil {
		return err
	}
	s53T.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, f := range []string{"e5.sh", "layer.yaml", "proxy/main.go", "proxy/go.mod"} {
		data, err := os.ReadFile(filepath.Join("testdata", "e5", filepath.FromSlash(f)))
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), 0o755); err != nil {
			return err
		}
	}
	s.e5 = dir
	return s53Pair(dir)
}

// s53Pair writes cert.pem and key.pem, a self-signed P-256 pair for s53E5Name
// and s53E5Host, and spki, the base64 SHA-256 of its public key, which the
// second machine's Chromium trusts (--ignore-certificate-errors-spki-list).
func s53Pair(dir string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: s53E5Name},
		DNSNames: []string{s53E5Name}, IPAddresses: []net.IP{net.ParseIP(s53E5Host)},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(spki)
	for name, data := range map[string][]byte{
		"cert.pem": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"key.pem":  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}),
		"spki":     []byte(base64.StdEncoding.EncodeToString(sum[:]) + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// runAPI2 runs DH-E-API-2's local pre-check, then its acceptance: bridged on
// the operator's E5, else recorded "not run (E5 absent)".
func (s *s53Scenario) runAPI2() error {
	var err error
	if s.check, s.checkOut, err = s.runE5(); s.check == nil || s.checkOut == "" {
		return err
	}
	if !s.lab {
		s.api2, s.api2Out, err = s.e5Absent()
		return err
	}
	s.api2, s.api2Out, err = s.bridge(s53API2, s53Admit)
	if s.api2 != nil && s.api2Out != "" {
		return nil
	}
	return err
}

// s53PreChecks holds the pre-check run files, beside evidence/runs and apart from it.
var s53PreChecks = path.Join(path.Dir(brgRuns), "pre-checks")

// s53Absent is the acceptance result without E5 (e2e-scenarios.md, M3-R-04).
var s53Absent = "not run (E5 absent: " + strings.Join(s53E5, " and ") +
	" unset; a namespace pre-check is not a second machine and is not acceptance)"

// e5Absent records DH-E-API-2's acceptance run as not run, as the bridge
// records a run that never reached its test: a run file under evidence/runs
// holding the verdict, the reason and the row, and no output.
func (s *s53Scenario) e5Absent() (*brgRun, string, error) {
	repo, err := brgRepoRoot()
	if err != nil {
		return nil, "", err
	}
	r := &brgRun{ID: s53API2, Test: s53Admit, Tests: []string{s53Admit}, Passes: map[string]int{},
		Variant: brgVariant(s53API2), Env: "-", Result: s53Absent}
	if r.Evidence, err = brgEvidenceKind(filepath.Join(s.root, filepath.FromSlash(brgIndex)), s53API2); err != nil {
		return nil, "", err
	}
	if r.Commit, _, err = brgCommit(filepath.Join(repo, "src", "harness")); err != nil {
		return nil, "", err
	}
	name := brgRunName(s53API2, r.Variant, r.Commit)
	r.File = filepath.Join(s.root, filepath.FromSlash(brgRuns), name)
	r.Row = fmt.Sprintf("| %s | %s | acceptance | required | %s | %s | %s | %s | evidence/runs/%s |",
		r.ID, r.Variant, r.Evidence, r.Env, r.Commit, r.Result, name)
	text := fmt.Sprintf("%s %s %s\ncommit: %s\ncommand: none (E5 absent)\nenvironment: none\nexit: not run\nresult: %s\nrow: %s\n"+
		"\npre-check: %s (%s); it does not stand for this row\n", brgStage, r.ID, r.Test, r.Commit, r.Result, r.Row, s.check.Result, s.check.File)
	kept, err := s53WriteAbsent(r.File, text)
	if err != nil {
		return r, "", err
	}
	if kept != "" {
		s53T.Logf("%s already records %s's acceptance at %s as %q; that acceptance stands and this run without E5 leaves it untouched",
			r.File, r.ID, r.Commit, kept)
	}
	fmt.Println("row: " + r.Row)
	return r, text, nil
}

// s53WriteAbsent writes a "not run" acceptance record to file unless file
// already records another result (an acceptance run recorded on E5 for the
// same commit): that evidence is never overwritten, and its result is
// returned as kept.
func s53WriteAbsent(file, text string) (kept string, err error) {
	if old, err := os.ReadFile(file); err == nil {
		if m := regexp.MustCompile(`(?m)^result: (.*)$`).FindSubmatch(old); m == nil || !strings.HasPrefix(string(m[1]), "not run") {
			if m == nil {
				return "unreadable result", nil
			}
			return strings.TrimSpace(string(m[1])), nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	return "", os.WriteFile(file, []byte(text), 0o644)
}

// TestS53AbsentKeepsAcceptance: a run without E5 never overwrites an
// acceptance run file that records a result other than "not run", and
// refreshes one that is itself "not run".
func TestS53AbsentKeepsAcceptance(t *testing.T) {
	file := filepath.Join(t.TempDir(), "runs", "DH-S-22-DH-E-API-2-0a1b2c3.txt")
	absent := "result: " + s53Absent + "\n"
	if kept, err := s53WriteAbsent(file, absent); err != nil || kept != "" {
		t.Fatalf("a new absent record: kept %q, err %v", kept, err)
	}
	if kept, err := s53WriteAbsent(file, absent+"again\n"); err != nil || kept != "" {
		t.Fatalf("an absent record over an absent one: kept %q, err %v", kept, err)
	}
	if got, _ := os.ReadFile(file); string(got) != absent+"again\n" {
		t.Fatalf("an absent record over an absent one left %q", got)
	}
	passed := "DH-S-22 DH-E-API-2 x\ncommit: 0a1b2c3\nresult: passed\n"
	if err := os.WriteFile(file, []byte(passed), 0o644); err != nil {
		t.Fatal(err)
	}
	if kept, err := s53WriteAbsent(file, absent); err != nil || kept != "passed" {
		t.Fatalf("an absent record over a passed one: kept %q, err %v; want passed", kept, err)
	}
	if got, _ := os.ReadFile(file); string(got) != passed {
		t.Fatalf("the passed acceptance run file was overwritten with %q", got)
	}
}

// runE5 runs DH-E-API-2's local pre-check on the provisioned namespaces and
// records it as the bridge records a run (command, environment, verdict, row,
// full output), but under evidence/pre-checks with a pre-check row: it is
// never an acceptance row.
func (s *s53Scenario) runE5() (*brgRun, string, error) {
	if s.root == "" {
		return nil, "", errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	repo, err := brgRepoRoot()
	if err != nil {
		return nil, "", err
	}
	harness := filepath.Join(repo, "src", "harness")
	r := &brgRun{ID: s53API2, Test: s53Admit, Tests: []string{s53Admit}, Passes: map[string]int{},
		Variant: brgVariant(s53API2), Env: "linux/amd64"}
	if r.Evidence, err = brgEvidenceKind(filepath.Join(s.root, filepath.FromSlash(brgIndex)), s53API2); err != nil {
		return nil, "", err
	}
	if r.Commit, _, err = brgCommit(harness); err != nil {
		return nil, "", err
	}
	wslPath := func(p string) (string, error) { return p, nil }
	argv := []string{"bash"}
	if runtime.GOOS == "windows" {
		wslPath = func(p string) (string, error) {
			out, err := exec.Command("wsl", "-e", "wslpath", "-a", p).Output()
			return strings.TrimSpace(string(out)), err
		}
		argv = []string{"wsl", "-e", "bash"}
	}
	dir, err := wslPath(s.e5)
	if err != nil {
		return nil, "", fmt.Errorf("the pre-check work directory in WSL: %w", err)
	}
	src, err := wslPath(harness)
	if err != nil {
		return nil, "", fmt.Errorf("src/harness in WSL: %w", err)
	}
	ctx, cancel := brgContext(s53T)
	defer cancel()
	kernel := "unknown kernel"
	if out, err := exec.CommandContext(ctx, argv[0], append(argv[1:], "-c", "uname -sr")...).Output(); err == nil {
		kernel = strings.TrimSpace(string(out))
	}
	if runtime.GOOS == "windows" {
		kernel += " (WSL)"
	}
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], dir+"/e5.sh")...)
	cmd.Env = append(os.Environ(), "E5_DIR="+dir, "E5_HARNESS="+src, "E5_CHROME="+s53Chrome, "E5_TEST="+s53Admit,
		"WSLENV="+strings.Trim(os.Getenv("WSLENV")+":E5_DIR:E5_HARNESS:E5_CHROME:E5_TEST", ":"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	r.Exit = cmd.Run()

	output, evidence := r.read(stdout.Bytes())
	r.Result = r.verdict(brgScenarios, output)
	name := brgRunName(s53API2, r.Variant, r.Commit)
	r.File = filepath.Join(s.root, filepath.FromSlash(s53PreChecks), name)
	r.Row = fmt.Sprintf("| %s | %s | pre-check | local-only | %s | %s | %s | %s | evidence/pre-checks/%s |",
		r.ID, r.Variant, r.Evidence, r.Env, r.Commit, r.Result, name)
	exit := "0"
	if r.Exit != nil {
		exit = r.Exit.Error()
	}
	var doc strings.Builder
	fmt.Fprintf(&doc, "%s %s %s: local pre-check, not acceptance (namespaces on one machine are not a second machine)\n", brgStage, r.ID, r.Test)
	fmt.Fprintf(&doc, "commit: %s\n", r.Commit)
	fmt.Fprintf(&doc, "command: %s %s/e5.sh (namespace pre-check, test/e2e/harness-DSH-M3/testdata/e5)\n", strings.Join(argv, " "), dir)
	fmt.Fprintf(&doc, "environment: %s, %s; not E5, not the lab and not Windows: a host network namespace %s (dsh, scenario, TLS proxy) and a browser network namespace 10.9.0.2 (Chromium %s) of one Linux kernel, joined by one veth link\n",
		r.Env, kernel, s53E5Host, s53Chrome)
	fmt.Fprintf(&doc, "exit: %s\nresult: %s\nrow: %s\n\nevidence:\n", exit, r.Result, r.Row)
	for _, l := range evidence {
		doc.WriteString(l + "\n")
	}
	doc.WriteString("\noutput:\n" + output)
	if stderr.Len() > 0 {
		doc.WriteString("\nstderr:\n" + stderr.String())
	}
	text := brgToken.ReplaceAllString(doc.String(), "${1}REDACTED")
	if err := os.MkdirAll(filepath.Dir(r.File), 0o755); err != nil {
		return r, "", err
	}
	if err := os.WriteFile(r.File, []byte(text), 0o644); err != nil {
		return r, "", err
	}
	fmt.Println("pre-check row: " + r.Row)
	s53T.Logf("%s %s local pre-check: %s (%s)", r.ID, r.Test, r.Result, r.File)
	s53T.Logf("%s pre-check network log at each walk's submit:\n%s", r.ID, s53Walks(output))
	return r, text, nil
}

// s53Walks are the walk's network-log entries in out: each "walk:" line and
// its deeper-indented continuation lines.
func s53Walks(out string) string {
	var b strings.Builder
	indent := -1
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		depth := len(line) - len(trimmed)
		if strings.Contains(line, ": walk: ") {
			indent = depth
			b.WriteString(trimmed + "\n")
		} else if indent >= 0 && depth > indent && trimmed != "" {
			b.WriteString("  " + trimmed + "\n")
		} else {
			indent = -1
		}
	}
	return b.String()
}

// checkRow: the local pre-check passed and is recorded under
// evidence/pre-checks with a pre-check row, never an acceptance row.
func (s *s53Scenario) checkRow() error {
	if s.check == nil {
		return errors.New("DH-E-API-2's pre-check has not run")
	}
	if !s.check.passed() {
		return fmt.Errorf("the DH-E-API-2 pre-check reads %q, want passed; its output is in %s:\n%s",
			s.check.Result, s.check.File, s.checkOut)
	}
	rel, err := filepath.Rel(s.root, filepath.Dir(s.check.File))
	if err != nil || filepath.ToSlash(rel) != s53PreChecks {
		return fmt.Errorf("the pre-check is recorded in %s, want %s", s.check.File, s53PreChecks)
	}
	if !strings.Contains(s.check.Row, "| pre-check | local-only |") || strings.Contains(s.check.Row, "| acceptance |") {
		return fmt.Errorf("the pre-check row %q is not a local-only pre-check row", s.check.Row)
	}
	return nil
}

// acceptRow: DH-E-API-2's acceptance row reads passed on the operator's E5;
// without E5 it reads "not run (E5 absent)" whatever the pre-check did, and
// acceptance stays open.
func (s *s53Scenario) acceptRow() error {
	if s.api2 == nil {
		return errors.New("DH-E-API-2's acceptance has not been recorded")
	}
	if !strings.Contains(s.api2.Row, "| acceptance | required |") || !strings.Contains(s.api2Out, "row: "+s.api2.Row+"\n") {
		return fmt.Errorf("DH-E-API-2's acceptance row %q is not recorded as one in its run file:\n%s", s.api2.Row, s.api2Out)
	}
	if s.lab {
		if !s.api2.passed() {
			return fmt.Errorf("on E5 the DH-E-API-2 row reads %q, want passed; the run's output is in %s:\n%s",
				s.api2.Result, s.api2.File, s.api2Out)
		}
		return nil
	}
	if s.api2.Result != s53Absent || strings.Contains(s.api2Out, "result: passed") {
		return fmt.Errorf("without E5 the DH-E-API-2 row reads %q, want %q:\n%s", s.api2.Result, s53Absent, s.api2Out)
	}
	s53T.Logf("DH-E-API-2 acceptance stays open: %s", s.api2.Result)
	return nil
}

// runs are the outputs the behaviour steps read: the pre-check always, and the
// acceptance run when E5 ran it.
func (s *s53Scenario) runs() (map[string]string, error) {
	if err := s.checkRow(); err != nil {
		return nil, err
	}
	runs := map[string]string{"the pre-check": s.checkOut}
	if s.lab {
		if err := s.acceptRow(); err != nil {
			return nil, err
		}
		runs["E5"] = s.api2Out
	}
	return runs, nil
}

// admitted: on two origins (the host's own and the proxy's) the second
// browser's tokenless open in a fresh profile is refused with 401 or 403, and
// a later open of the owner's link (launch.open) reaches the UI at that origin
// with no token left in the address bar.
func (s *s53Scenario) admitted() error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	for run, out := range runs {
		steps := s53Steps(out)
		origins := map[string]bool{}
		for i, st := range steps {
			if st.name != "private" || strings.Contains(st.asked, "token=") || (st.status != 401 && st.status != 403) {
				continue
			}
			for _, next := range steps[i+1:] {
				if strings.Contains(next.asked, "token=") && next.status == 200 &&
					!strings.Contains(next.at, "token=") && s53Origin(next.at) == s53Origin(st.at) {
					origins[s53Origin(st.at)] = true
					break
				}
			}
		}
		if len(origins) < 2 {
			return fmt.Errorf("%s: refused then admitted on %d origins (%v), want the host's and the proxy's:\n%s", run, len(origins), origins, out)
		}
	}
	return nil
}

// forgery: each page of another origin, posted as the whole tab, ends on the
// host's sign-out with 403 (the run's pass holds the web/forgery code it shows).
func (s *s53Scenario) forgery() error {
	runs, err := s.runs()
	if err != nil {
		return err
	}
	for run, out := range runs {
		pages := map[string]bool{}
		for _, st := range s53Steps(out) {
			if st.name == "visit" && strings.HasSuffix(st.asked, "/top") && strings.HasSuffix(st.at, "/auth/sign-out") &&
				st.status == 403 && s53Origin(st.asked) != s53Origin(st.at) {
				pages[s53Origin(st.asked)] = true
			}
		}
		if len(pages) < 2 {
			return fmt.Errorf("%s: %d pages of other origins had their post refused 403 (%v), want the cross-site and the same-site page:\n%s",
				run, len(pages), pages, out)
		}
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission(ctx *godog.ScenarioContext) {
	s := &s53Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		return c, s.prepare()
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, nil
	})
	ctx.Step(s22PreflightRe, s.pre.step(s53T))
	ctx.Step(`^the DH-S-22 entry decides where the rows are recorded$`, s.entry)
	ctx.Step(`^the bridge runs TestBrowserSignInReuseAndOtherOrigins for DH-E-HOST-1$`, s.runHost1)
	ctx.Step(`^the DH-E-HOST-1 row reads passed$`, s.host1Passed)
	ctx.Step(`^the printed link signed the browser in with no token left in the address bar$`, s.signedIn)
	ctx.Step(`^the second dsh's fresh link opened the same host$`, s.sameHost)
	ctx.Step(`^after sign-out "/" answers the host's sign-in refusal$`, s.signedOut)
	ctx.Step(`^E5 is the operator's second machine and trusted TLS proxy when provided, and a local pre-check of two network namespaces joined by one link is provisioned here$`, s.provideE5)
	ctx.Step(`^TestSecondMachineAdmittedOnlyAfterApproval runs for DH-E-API-2 as the pre-check and, when E5 is provided, on E5$`, s.runAPI2)
	ctx.Step(`^the pre-check reads passed and is recorded under evidence/pre-checks, apart from the acceptance rows$`, s.checkRow)
	ctx.Step(`^the DH-E-API-2 acceptance row reads passed on E5, else "not run \(E5 absent\)" whatever the pre-check did$`, s.acceptRow)
	ctx.Step(`^on each run the second browser's tokenless open is refused with 401 or 403 and the owner's link reaches the shell, on the host and behind the proxy$`, s.admitted)
	ctx.Step(`^on each run a post from a page of another origin, cross-site and same-site, is refused 403 by the host$`, s.forgery)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission(t *testing.T) {
	s53T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_sign_in_host_reuse_and_admission,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s53Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.3 scenarios failed")
	}
}
