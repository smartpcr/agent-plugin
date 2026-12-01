package boot

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Boot step 1 reads the system proxy setting through Options.SystemProxy once and
// freezes it in the launch environment as the source "system"; a request that
// already carries one is kept, and a failed read is a diagnostic, not a failure
// (DH-D-UTIL-9).
//
//dsh:test DH-T-UTIL-21
func TestFactsFreezesSystemProxy(t *testing.T) {
	calls := 0
	read := func(context.Context) (egress.SystemProxy, error) {
		calls++
		return egress.SystemProxy{HTTPS: "proxy.test:3128", Bypass: []string{"localhost"}}, nil
	}
	req := launch.Request{Cwd: t.TempDir(), Home: t.TempDir(), OS: "linux"}
	s := &State{Options: Options{Request: req, SystemProxy: read}}
	if err := (Real{}).Facts(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if v, from, ok := s.Env.Trusted().Lookup("HTTPS_PROXY"); calls != 1 || !ok || v != "http://proxy.test:3128" || from != launch.SourceSystem {
		t.Fatalf("HTTPS_PROXY = %q from %s (%v) after %d reads", v, from, ok, calls)
	}
	if len(s.SystemProxy) != 0 {
		t.Fatalf("diagnostics %v", s.SystemProxy)
	}

	req.SystemProxy = map[string]string{"HTTPS_PROXY": "http://given.test:1"}
	s = &State{Options: Options{Request: req, SystemProxy: read}}
	if err := (Real{}).Facts(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := s.Env.Lookup("HTTPS_PROXY"); calls != 1 || v != "http://given.test:1" {
		t.Fatalf("a request's own system proxy was replaced: %q after %d reads", v, calls)
	}

	req.SystemProxy = nil
	s = &State{Options: Options{Request: req, SystemProxy: func(context.Context) (egress.SystemProxy, error) {
		return egress.SystemProxy{}, egress.ErrNoSystemReader
	}}}
	if err := (Real{}).Facts(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Env.Lookup("HTTPS_PROXY"); ok || len(s.SystemProxy) != 1 || s.SystemProxy[0].Reason != egress.ReasonSystemProxyUnread {
		t.Fatalf("failed read: proxy set %v, diagnostics %v", ok, s.SystemProxy)
	}
}

// A launch prints the system proxy's diagnostic once on its diagnostic stream,
// before readiness: an unsupported PAC address is visible, not only in the ring
// (DH-ADR-UTIL-10).
//
//dsh:test DH-T-UTIL-21
func TestLaunchPrintsSystemProxyDiagnosticOnce(t *testing.T) {
	opts, _ := fixture(t, "[]\n")
	opts.SystemProxy = func(context.Context) (egress.SystemProxy, error) {
		return egress.SystemProxy{Source: "test", AutoConfig: "http://wpad.test/proxy.pac"}, nil
	}
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.App, opts.Stderr = app, &stderr
	done := runJoined(t, app, func() int { return Run(context.Background(), opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("boot ended with %d before ready:\n%s", status, stderr.String())
	}
	app.Stop(launch.Completed, 0)
	<-done
	got := stderr.String()
	if n := strings.Count(got, "dsh: proxy: "); n != 1 || strings.Count(got, string(egress.ReasonSystemProxyPAC)) != 1 {
		t.Fatalf("%d proxy lines, want one PAC warning:\n%s", n, got)
	}
	if strings.Contains(got, "wpad.test") {
		t.Errorf("the warning quotes the PAC address:\n%s", got)
	}
	if strings.Index(got, "dsh: proxy: ") > strings.Index(got, "dsh: audit:") {
		t.Errorf("the warning follows the audit:\n%s", got)
	}
}
