package launch

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// DH-D-UTIL-9: the operating system's proxy setting, read through an injected
// reader, is frozen in the launch snapshot as the source "system" below every
// other source, and egress reading the trusted view routes by it: the snapshot,
// its source attribution and egress agree. No other source names a proxy here,
// so the system setting is used whole (TestSystemProxyDroppedWholeWhenAnySourceSetsAProxy
// covers the other case).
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
			Environ: []string{"A=process"}})
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]struct {
			value string
			from  Source
		}{
			"A":           {"process", SourceProcess},
			"HTTP_PROXY":  {"http://proxy.test:3128", SourceSystem},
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
			"HTTP_PROXY=http://proxy.test:3128",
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

// DH-D-UTIL-9 with DH-ADR-BOOT-4 (the review fix of #397): the system setting
// is one policy, used whole or not at all. When the process environment or the
// home file sets any proxy name, in either case and even to the empty value,
// no name comes from the system source, so a user's proxy never pairs with the
// system's bypass list or its proxy for another scheme. Without such a name
// the system supplies its proxy names, and only those.
//
//dsh:test DH-T-UTIL-21
func TestSystemProxyDroppedWholeWhenAnySourceSetsAProxy(t *testing.T) {
	system := map[string]string{"HTTP_PROXY": "http://os.test:3128", "HTTPS_PROXY": "http://os.test:3128",
		"NO_PROXY": "internal.corp", "EDITOR": "ignored"}
	for _, goos := range []string{"linux", "windows"} {
		for _, c := range []struct {
			name     string
			environ  []string
			homeFile string
			want     map[string]string // the proxy names set, with their values
			from     Source            // the source of every name in want
		}{
			{"user https_proxy", []string{"https_proxy=http://mine.test:8080"}, "",
				map[string]string{"https_proxy": "http://mine.test:8080"}, SourceProcess},
			{"home-file empty no_proxy", nil, "no_proxy=\n",
				map[string]string{"no_proxy": ""}, SourceHome},
			{"system only", []string{"A=process"}, "",
				map[string]string{"HTTP_PROXY": "http://os.test:3128", "HTTPS_PROXY": "http://os.test:3128", "NO_PROXY": "internal.corp"}, SourceSystem},
		} {
			cwd, root := t.TempDir(), t.TempDir()
			read := files(map[string]string{filepath.Join(root, "config", ".env"): c.homeFile})
			_, env, err := Build(Request{Cwd: cwd, Home: root, OS: goos, ReadFile: read, Environ: c.environ, SystemProxy: system})
			if err != nil {
				t.Fatalf("%s %s: %v", goos, c.name, err)
			}
			for name, want := range c.want {
				if v, from, ok := env.Lookup(name); !ok || v != want || from != c.from {
					t.Errorf("%s %s: %s = %q from %s (%v); want %q from %s", goos, c.name, name, v, from, ok, want, c.from)
				}
			}
			for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "FTP_PROXY", "EDITOR"} {
				if _, listed := c.want[name]; listed {
					continue
				}
				if v, from, ok := env.Lookup(name); ok && (from == SourceSystem || name == "EDITOR") {
					t.Errorf("%s %s: %s = %q from %s; the system setting must add nothing here", goos, c.name, name, v, from)
				}
			}
		}
	}
}
