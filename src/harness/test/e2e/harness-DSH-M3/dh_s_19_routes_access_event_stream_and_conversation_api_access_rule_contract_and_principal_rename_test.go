//go:build e2e

package e2e

// Step definitions of
// dh_s_19_routes_access_event_stream_and_conversation_api_access_rule_contract_and_principal_rename.feature:
// the access rule a route declares is a value apart from the principal a request
// acts as (access.Owner() is the owner-only Rule, access.OwnerPrincipal() the owner
// principal), a public rule needs both a class and a reason (TC-03a), and every M2
// package under internal/host still passes after the rename, including the listener
// tests that bind 127.0.0.1:0 (M3-C-13; TC-01s). Proof: in-process for TC-03a;
// service:loopback-http (the listener tests' own ephemeral loopback sockets) driven
// through service:go-toolchain for TC-01s. Nothing is skipped: a missing toolchain or
// a refused loopback bind fails the scenario.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
)

const (
	s21HostWithin = 30 * time.Minute
	s21ModPath    = "github.com/smartpcr/agent-plugin/src/harness"
)

type s21Input struct{ class, reason string }

type s21Built struct {
	rule access.Rule
	err  error
}

type s21Event struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

type s21State struct {
	ownerRule      access.Rule
	ownerPrincipal access.Principal
	inspected      bool

	inputs []s21Input
	built  map[s21Input]s21Built

	module   string
	modPath  string
	loopback string
	wantPkgs []string
	noTests  map[string]bool
	pkgEnd   map[string]string
	testEnd  map[string]string
	failOut  map[string]*strings.Builder
	runErr   error
	runLog   string
}

func (s *s21State) givenOwnerAndOwnerPrincipal() error {
	s.ownerRule = access.Owner()
	s.ownerPrincipal = access.OwnerPrincipal()
	return nil
}

func (s *s21State) whenInspected() error {
	s.inspected = true
	return nil
}

func (s *s21State) thenNonZeroRule(kind string) error {
	if !s.inspected {
		return errors.New("the values were not inspected")
	}
	if s.ownerRule.IsZero() {
		return fmt.Errorf("access.Owner() = %+v is the zero Rule", s.ownerRule)
	}
	if got := s.ownerRule.Kind(); got != access.RuleOwner || got.String() != kind {
		return fmt.Errorf("access.Owner().Kind() = %q; want %q", got, kind)
	}
	if len(s.ownerRule.From()) != 0 || s.ownerRule.Class() != "" || s.ownerRule.Reason() != "" {
		return fmt.Errorf("access.Owner() = %+v carries From, class or reason", s.ownerRule)
	}
	return nil
}

func (s *s21State) thenOwnerPrincipal() error {
	p := s.ownerPrincipal
	if !p.IsOwner() {
		return fmt.Errorf("access.OwnerPrincipal() = %+v; IsOwner() is false", p)
	}
	if p.Kind != access.KindOwner {
		return fmt.Errorf("access.OwnerPrincipal().Kind = %q; want %q", p.Kind, access.KindOwner)
	}
	if p.ID != "" {
		return fmt.Errorf("access.OwnerPrincipal().ID = %q; want empty", p.ID)
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if string(b) != `{"kind":"owner"}` {
		return fmt.Errorf("owner principal encodes as %s; want {\"kind\":\"owner\"}", b)
	}
	return nil
}

func (s *s21State) thenZeroRule() error {
	var r access.Rule
	if !r.IsZero() {
		return fmt.Errorf("zero access.Rule = %+v; IsZero() is false", r)
	}
	if r.Kind().String() != "none" {
		return fmt.Errorf("zero access.Rule kind = %q; want none", r.Kind())
	}
	for name, rule := range map[string]access.Rule{"Owner()": access.Owner(), "On()": access.On(), "Admitted()": access.Admitted()} {
		if rule.IsZero() {
			return fmt.Errorf("access.%s is the zero Rule", name)
		}
	}
	return nil
}

func (s *s21State) givenPublicInputs(table *godog.Table) error {
	if len(table.Rows) < 2 {
		return errors.New("the table has no input rows")
	}
	head := table.Rows[0].Cells
	if len(head) != 2 || head[0].Value != "class" || head[1].Value != "reason" {
		return errors.New("the table header is not | class | reason |")
	}
	for _, row := range table.Rows[1:] {
		s.inputs = append(s.inputs, s21Input{class: row.Cells[0].Value, reason: row.Cells[1].Value})
	}
	return nil
}

func (s *s21State) whenPublicConstructed() error {
	s.built = map[s21Input]s21Built{}
	for _, in := range s.inputs {
		r, err := access.Public(in.class, in.reason)
		s.built[in] = s21Built{rule: r, err: err}
	}
	return nil
}

func (s *s21State) result(class, reason string) (s21Built, error) {
	b, ok := s.built[s21Input{class, reason}]
	if !ok {
		return b, fmt.Errorf("access.Public(%q, %q) was not constructed", class, reason)
	}
	return b, nil
}

func (s *s21State) thenFailsNaming(class, reason, part string) error {
	b, err := s.result(class, reason)
	if err != nil {
		return err
	}
	if b.err == nil {
		return fmt.Errorf("access.Public(%q, %q) = %+v with no error; want an error naming the %s", class, reason, b.rule, part)
	}
	if !b.rule.IsZero() {
		return fmt.Errorf("access.Public(%q, %q) failed but returned the non-zero rule %+v", class, reason, b.rule)
	}
	msg := b.err.Error()
	if !strings.Contains(msg, "needs a "+part) {
		return fmt.Errorf("access.Public(%q, %q) error %q does not name the missing %s", class, reason, msg, part)
	}
	other := map[string]string{"class": "reason", "reason": "class"}[part]
	if strings.Contains(msg, other) {
		return fmt.Errorf("access.Public(%q, %q) error %q names the %s, which was given", class, reason, msg, other)
	}
	return nil
}

func (s *s21State) thenSucceeds(class, reason string) error {
	b, err := s.result(class, reason)
	if err != nil {
		return err
	}
	if b.err != nil {
		return fmt.Errorf("access.Public(%q, %q) failed: %v", class, reason, b.err)
	}
	r := b.rule
	if r.IsZero() || r.Kind() != access.RulePublic || r.Class() != class || r.Reason() != reason {
		return fmt.Errorf("access.Public(%q, %q) = kind %q class %q reason %q; want a public rule with that class and reason", class, reason, r.Kind(), r.Class(), r.Reason())
	}
	return nil
}

func s21Module() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
			if bytes.Contains(b, []byte("module "+s21ModPath+"\n")) ||
				bytes.Contains(b, []byte("module "+s21ModPath+"\r\n")) {
				return dir, nil
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", errors.New("no src/harness go.mod above the test directory")
		}
		dir = up
	}
}

func (s *s21State) givenTreeAndLoopback() error {
	mod, err := s21Module()
	if err != nil {
		return err
	}
	s.module = mod
	if _, err := exec.LookPath("go"); err != nil {
		return fmt.Errorf("service:go-toolchain: %w", err)
	}
	// service:loopback-http: the listener tests bind 127.0.0.1:0; prove this host
	// grants an ephemeral IPv4 loopback socket before relying on them.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("service:loopback-http: cannot bind 127.0.0.1:0: %w", err)
	}
	s.loopback = l.Addr().String()
	_ = l.Close()
	if !strings.HasPrefix(s.loopback, "127.0.0.1:") || strings.HasSuffix(s.loopback, ":0") {
		return fmt.Errorf("service:loopback-http: bound %q; want 127.0.0.1 with a real port", s.loopback)
	}

	s.modPath = s21ModPath
	// Each line is "<import path> <test files>": a helper package with no test
	// files (a test double such as userterm/usertermtest) has nothing to run, and
	// go test -json ends it with a package-level "skip".
	out, err := s21Go(mod, "list", "-f", "{{.ImportPath}} {{len .TestGoFiles}}{{len .XTestGoFiles}}", "./internal/host/...")
	if err != nil {
		return err
	}
	s.noTests = map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			return fmt.Errorf("go list ./internal/host/...: unexpected line %q", line)
		}
		s.wantPkgs = append(s.wantPkgs, f[0])
		if f[1] == "00" {
			s.noTests[f[0]] = true
		}
	}
	for _, need := range []string{"access", "auth", "listen", "web"} {
		if !containsString(s.wantPkgs, s.modPath+"/internal/host/"+need) {
			return fmt.Errorf("go list ./internal/host/... = %v; missing internal/host/%s", s.wantPkgs, need)
		}
	}
	return nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func s21Env() []string {
	env := []string{"GOFLAGS="}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "GOFLAGS=") {
			env = append(env, kv)
		}
	}
	return env
}

func s21Go(dir string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = s21Env()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}

func (s *s21State) whenHostTestsRun() error {
	if s.module == "" {
		return errors.New("the tree was not located")
	}
	ctx, cancel := context.WithTimeout(context.Background(), s21HostWithin)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "-shuffle=on", "-timeout", (s21HostWithin - time.Minute).String(), "./internal/host/...")
	cmd.Dir = s.module
	cmd.Env = s21Env()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	s.runErr = err
	s.runLog = stderr.String()
	s.pkgEnd = map[string]string{}
	s.testEnd = map[string]string{}
	s.failOut = map[string]*strings.Builder{}
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		var ev s21Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Package == "" {
			continue
		}
		b := s.failOut[ev.Package]
		if b == nil {
			b = &strings.Builder{}
			s.failOut[ev.Package] = b
		}
		if ev.Action == "output" && b.Len() < 64<<10 {
			b.WriteString(ev.Output)
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			if ev.Test == "" {
				s.pkgEnd[ev.Package] = ev.Action
			} else {
				s.testEnd[ev.Package+" "+ev.Test] = ev.Action
			}
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("go test ./internal/host/... did not finish within %s", s21HostWithin)
	}
	if len(s.pkgEnd) == 0 {
		return fmt.Errorf("go test ./internal/host/... reported no package (err %v)\n%s", s.runErr, s.runLog)
	}
	return nil
}

func (s *s21State) thenEveryHostPackagePasses() error {
	var bad []string
	for _, p := range s.wantPkgs {
		got := s.pkgEnd[p]
		detail := ""
		if b := s.failOut[p]; b != nil {
			detail = b.String()
		}
		// A package go list reports with no test files ends "skip" with
		// "[no test files]"; it has nothing to fail. Any other skip, or a skip of
		// a package that does have tests, is not a pass.
		if got == "pass" || (got == "skip" && s.noTests[p] && strings.Contains(detail, "[no test files]")) {
			continue
		}
		bad = append(bad, fmt.Sprintf("%s: %q\n%s", p, got, detail))
	}
	var failedTests []string
	for k, v := range s.testEnd {
		if v == "fail" {
			failedTests = append(failedTests, k)
		}
	}
	sort.Strings(failedTests)
	if len(bad) > 0 || len(failedTests) > 0 || s.runErr != nil {
		return fmt.Errorf("go test ./internal/host/... (err %v): packages not passing:\n%s\nfailed tests: %v\n%s",
			s.runErr, strings.Join(bad, "\n"), failedTests, s.runLog)
	}
	return nil
}

func (s *s21State) thenListenerTestPasses(test, rel string) error {
	pkg := s.modPath + "/" + rel
	if got := s.pkgEnd[pkg]; got != "pass" {
		return fmt.Errorf("package %s ended %q; want pass", pkg, got)
	}
	if got := s.testEnd[pkg+" "+test]; got != "pass" {
		return fmt.Errorf("%s.%s ended %q; want pass (it binds 127.0.0.1:0)", pkg, test, got)
	}
	src, err := os.ReadFile(filepath.Join(s.module, filepath.FromSlash(rel), "listen_test.go"))
	if err != nil {
		return err
	}
	if !bytes.Contains(src, []byte("func "+test+"(")) || !bytes.Contains(src, []byte("127.0.0.1:0")) {
		return fmt.Errorf("%s/listen_test.go no longer declares %s binding 127.0.0.1:0", rel, test)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_access_rule_contract_and_principal_rename(ctx *godog.ScenarioContext) {
	s := &s21State{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = s21State{}
		return c, nil
	})

	ctx.Step(`^access\.Owner\(\) and access\.OwnerPrincipal\(\)$`, s.givenOwnerAndOwnerPrincipal)
	ctx.Step(`^the test inspects them$`, s.whenInspected)
	ctx.Step(`^the first is a non-zero Rule of kind "([^"]*)"$`, s.thenNonZeroRule)
	ctx.Step(`^the second is a Principal with IsOwner\(\) true and an empty ID$`, s.thenOwnerPrincipal)
	ctx.Step(`^a zero-value access\.Rule reports IsZero\(\) true$`, s.thenZeroRule)

	ctx.Step(`^the public rule inputs:$`, s.givenPublicInputs)
	ctx.Step(`^each public rule is constructed$`, s.whenPublicConstructed)
	ctx.Step(`^construction of class "([^"]*)" with reason "([^"]*)" fails naming "([^"]*)"$`, s.thenFailsNaming)
	ctx.Step(`^construction of class "([^"]*)" with reason "([^"]*)" succeeds as a public rule$`, s.thenSucceeds)

	ctx.Step(`^the migrated tree and an ephemeral IPv4 loopback socket on port 0$`, s.givenTreeAndLoopback)
	ctx.Step(`^go test \./internal/host/\.\.\. runs on this lane$`, s.whenHostTestsRun)
	ctx.Step(`^every package under internal/host passes$`, s.thenEveryHostPackagePasses)
	ctx.Step(`^the listener test "([^"]*)" in package "([^"]*)" passes$`, s.thenListenerTestPasses)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_access_rule_contract_and_principal_rename(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_access_rule_contract_and_principal_rename,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_access_rule_contract_and_principal_rename.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
