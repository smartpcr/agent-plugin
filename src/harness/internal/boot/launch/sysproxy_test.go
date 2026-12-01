package launch

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// DH-D-UTIL-9: the operating system's proxy setting, read through an injected
// reader, is frozen in the launch snapshot as the source "system" below every
// other source, and egress reading the trusted view routes by it: the snapshot,
// its source attribution and egress agree.
//
//dsh:test DH-T-UTIL-21
func TestSystemProxyFrozenAsLaunchSource(t *testing.T) {
	read := func(context.Context) (egress.SystemProxy, error) {
		return egress.SystemProxy{Source: "fake", HTTP: "proxy.test:3128", HTTPS: "proxy.test:3128", Bypass: []string{"localhost"}}, nil
	}
	names, diags := egress.SystemProxyEnv(read)
	if len(diags) != 0 {
		t.Fatalf("diagnostics %v", diags)
	}
	for _, goos := range []string{"linux", "windows"} {
		cwd, root := t.TempDir(), t.TempDir()
		_, env, err := Build(Request{Cwd: cwd, Home: root, OS: goos, SystemProxy: names,
			Environ: []string{"HTTP_PROXY=http://process.test:8080"}})
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]struct {
			value string
			from  Source
		}{
			"HTTP_PROXY":  {"http://process.test:8080", SourceProcess},
			"HTTPS_PROXY": {"http://proxy.test:3128", SourceSystem},
			"NO_PROXY":    {"localhost", SourceSystem},
		} {
			if v, from, ok := env.Trusted().Lookup(name); !ok || v != want.value || from != want.from {
				t.Errorf("%s: %s = %q from %s (%v); want %q from %s", goos, name, v, from, ok, want.value, want.from)
			}
		}
		svc, rdiags, err := egress.Resolve(egress.Lookup(env.Trusted().Func()), egress.Config{})
		if err != nil || len(rdiags) != 0 {
			t.Fatalf("%s: Resolve: %v, %v", goos, err, rdiags)
		}
		child, _ := svc.ChildEnv(egress.Trusted)
		svc.CloseIdleConnections()
		for _, want := range []string{
			"HTTPS_PROXY=http://proxy.test:3128",
			"HTTP_PROXY=http://process.test:8080",
		} {
			if !slices.Contains(child, want) {
				t.Errorf("%s: egress child overlay %v lacks %s", goos, child, want)
			}
		}
		if i := slices.IndexFunc(child, func(e string) bool { return strings.HasPrefix(e, "NO_PROXY=") }); i < 0 ||
			!slices.Contains(strings.Split(strings.TrimPrefix(child[i], "NO_PROXY="), ","), "localhost") {
			t.Errorf("%s: egress bypass does not exempt localhost: %v", goos, child)
		}
	}

	// A failed reader adds nothing to the snapshot and says so once.
	names, diags = egress.SystemProxyEnv(func(context.Context) (egress.SystemProxy, error) {
		return egress.SystemProxy{}, context.DeadlineExceeded
	})
	if len(names) != 0 || len(diags) != 1 || diags[0].Reason != egress.ReasonSystemProxyUnread {
		t.Fatalf("failed reader: %v, %v", names, diags)
	}
	_, env, err := Build(Request{Cwd: t.TempDir(), Home: t.TempDir(), OS: "linux", SystemProxy: names})
	if err != nil {
		t.Fatal(err)
	}
	if _, from, ok := env.Lookup("HTTPS_PROXY"); ok {
		t.Errorf("HTTPS_PROXY came from %s after a failed read", from)
	}
}
