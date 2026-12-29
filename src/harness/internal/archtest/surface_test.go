package archtest

import (
	"slices"
	"strings"
	"testing"
)

// checkSurface runs every surface rule over s and returns the violations by rule
// number ("5", "6", "9", "10").
func checkSurface(s Surface) map[string][]string {
	out := map[string][]string{}
	for _, r := range SurfaceRules {
		num, _, _ := strings.Cut(strings.TrimPrefix(r.Name, "M5 rule "), ":")
		out[num] = append(out[num], r.Check(s)...)
	}
	return out
}

// cleanSurface passes every surface rule: x/forge reads, the viewer reaches its
// five operations, MCP OAuth's callback is under /connect/, and the owner's
// settings page alone applies a profile change.
func cleanSurface() Surface {
	m := HarnessModule + "/internal/"
	return Surface{
		Routes: []Route{{ForgePackage + "/ui", "GET", "/x/forge/panel"}, {m + "x/worktree", "POST", "/x/worktree/create"}},
		Verbs:  []Verb{{ForgePackage + "/github", "gh", []string{"pr", "view", "12", "--json", "state"}}, {ForgePackage + "/gitlab", "glab", []string{"mr", "list"}}},
		Registrations: []Registration{
			{ConnectMCPPackage + "/oauth", CallbackRoute, "mcp-oauth", "/connect/mcp/oauth/callback"},
		},
		Calls: []Call{
			{PluginToolPackage + ".attach", HarnessModule + "/internal/boot/plugins.Service.Attach"},
			{FeatureGuidePackage + ".Skill", HarnessModule + "/internal/boot/plugins.Manager.List"},
			{m + "ui/settingspage.save", ConfigApply},
		},
		Access: map[string][]string{
			"owner":         {"session.open", "session.prompt", "config.apply"},
			ViewerPrincipal: {"share.status", "session.open", "session.history", "session.follow", "session.attachment"},
		},
	}
}

func TestSurfaceRulesPassTheCleanSurface(t *testing.T) {
	for num, bad := range checkSurface(cleanSurface()) {
		if len(bad) > 0 {
			t.Errorf("rule %s: %q", num, bad)
		}
	}
}

// TestViewerPrincipalMapsToTheNamedOperations is the stage 1.3 scenario "The
// viewer principal maps to exactly the named operations": over the access table
// built in the test, rule 6 passes the five operations; adding session.prompt,
// or dropping one, fails it.
func TestViewerPrincipalMapsToTheNamedOperations(t *testing.T) {
	s := cleanSurface()
	s.Access[ViewerPrincipal] = append(s.Access[ViewerPrincipal], "session.prompt")
	got := checkSurface(s)["6"]
	if len(got) != 1 || !strings.HasPrefix(got[0], "share-viewer reaches session.prompt: the viewer reaches only session.open, session.history, session.follow, session.attachment, share.status") {
		t.Fatalf("rule 6 = %q, want the one extra operation named", got)
	}
	s.Access[ViewerPrincipal] = []string{"session.open", "session.history"}
	if got := checkSurface(s)["6"]; len(got) != 1 || got[0] != "share-viewer does not reach session.follow, session.attachment, share.status" {
		t.Fatalf("rule 6 = %q, want the missing operations named", got)
	}
}

// TestViewerRuleWaitsForTheSharePackage is the stage 1.3 scenario "Viewer rule
// waits for the share package": without x/sessionshare in the graph an absent
// share-viewer row passes; with it the same table has one violation naming the
// missing row; a row holding session.prompt fails in both graphs.
func TestViewerRuleWaitsForTheSharePackage(t *testing.T) {
	access := map[string][]string{"reader": {"session.open", "session.history"}}
	without := Surface{Packages: []Package{{ImportPath: HarnessModule + "/internal/x/worktree"}}, Access: access}
	with := Surface{Packages: []Package{{ImportPath: SessionSharePackage}}, Access: access}
	if got := viewerOperations(without); len(got) != 0 {
		t.Errorf("rule 6 without x/sessionshare = %q, want none", got)
	}
	if got := viewerOperations(with); len(got) != 1 || !strings.HasPrefix(got[0], "share-viewer does not reach session.open") {
		t.Errorf("rule 6 with x/sessionshare = %q, want the missing share-viewer row named", got)
	}
	prompt := map[string][]string{ViewerPrincipal: append(slices.Clone(ViewerOperations), "session.prompt")}
	for _, s := range []Surface{{Packages: without.Packages, Access: prompt}, {Packages: with.Packages, Access: prompt}} {
		if got := viewerOperations(s); len(got) != 1 || !strings.HasPrefix(got[0], "share-viewer reaches session.prompt") {
			t.Errorf("rule 6 over %s = %q, want session.prompt refused", s.Packages[0].ImportPath, got)
		}
	}
}

// TestNoModelPathNoVendorSignInNoForgeWrite is the stage 1.3 scenario "No
// model-reachable path to config.Service.Apply, no vendor sign-in, no forge write
// route": a graph with an edge from x/featureguide to config.Service.Apply, a
// callback route named vendor-signin and a "gh pr merge" verb under x/forge has
// three violations, one per rule 5, 9 and 10.
func TestNoModelPathNoVendorSignInNoForgeWrite(t *testing.T) {
	s := cleanSurface()
	s.Calls = append(s.Calls, Call{FeatureGuidePackage + ".Enable", ConfigApply})
	s.Registrations = append(s.Registrations, Registration{HarnessModule + "/internal/llm/provider/deepseek", CallbackRoute, "vendor-signin", "/auth/deepseek/callback"})
	s.Verbs = append(s.Verbs, Verb{ForgePackage + "/github", "gh", []string{"pr", "merge", "12"}})
	got := checkSurface(s)
	want := map[string]string{
		"5":  ForgePackage + `/github runs "gh pr merge 12": not on the closed read list of gh`,
		"6":  "",
		"9":  HarnessModule + "/internal/llm/provider/deepseek registers callback route vendor-signin at /auth/deepseek/callback",
		"10": FeatureGuidePackage + " reaches config.Service.Apply: " + FeatureGuidePackage + ".Enable -> " + ConfigApply,
	}
	for num, w := range want {
		switch {
		case w == "" && len(got[num]) != 0:
			t.Errorf("rule %s = %q, want none", num, got[num])
		case w != "" && (len(got[num]) != 1 || !strings.HasPrefix(got[num][0], w)):
			t.Errorf("rule %s = %q, want one violation starting %q", num, got[num], w)
		}
	}
}

// Rule 5 refuses a write route under x/forge and the raw api command; rule 9
// refuses an MCP callback outside /connect/ and a credential kind anywhere; rule
// 10 follows a path through intermediate calls from a tool package.
func TestSurfaceRulesEdges(t *testing.T) {
	s := cleanSurface()
	tools := HarnessModule + "/internal/world/fs/tools"
	s.Routes = append(s.Routes, Route{ForgePackage + "/ui", "post", "/x/forge/merge"})
	s.Verbs = append(s.Verbs, Verb{ForgePackage + "/gitlab", "glab", []string{"api", "-X", "POST", "projects"}}, Verb{ForgePackage, "gh", nil})
	s.Registrations = append(s.Registrations,
		Registration{ConnectMCPPackage + "/oauth", CallbackRoute, "mcp-oauth", "/oauth/callback"},
		Registration{HarnessModule + "/internal/human/secret", CredentialKind, "anthropic-account", ""})
	s.Calls = append(s.Calls, Call{tools + ".Write", HarnessModule + "/internal/boot/profile.Save"}, Call{HarnessModule + "/internal/boot/profile.Save", ConfigApply})
	got := checkSurface(s)
	if len(got["5"]) != 3 || !strings.Contains(got["5"][0], "registers post /x/forge/merge") {
		t.Errorf("rule 5 = %q, want the write route, the api command and the empty vector", got["5"])
	}
	if len(got["9"]) != 2 {
		t.Errorf("rule 9 = %q, want the misplaced callback and the credential kind", got["9"])
	}
	if len(got["10"]) != 1 || !strings.HasSuffix(got["10"][0], "profile.Save -> "+ConfigApply+"; the model cannot change the profile") {
		t.Errorf("rule 10 = %q, want the path through profile.Save", got["10"])
	}
	if p := symbolPackage(ConfigApply); p != HarnessModule+"/internal/boot/config" {
		t.Errorf("symbolPackage(%s) = %s", ConfigApply, p)
	}
	if !slices.Equal(callPath(map[string][]string{"a": {"b"}, "b": {"a"}}, "a", "c"), nil) {
		t.Error("a cycle without the target found a path")
	}
}

// Rule 10 roots every tool body, wherever it lives: a function tools.Define or
// tools.Dynamic calls (delegate/plan's exit tool, tools/items/todo) that
// reaches config.Service.Apply is a violation, and so is a direct edge from a
// tools/items function; a body that does not reach Apply passes, and the
// settings page's save (no tool body) stays the one legitimate caller.
func TestRule10RootsEveryToolBody(t *testing.T) {
	m := HarnessModule + "/internal/"
	s := cleanSurface()
	s.Calls = append(s.Calls,
		Call{ToolDefine, m + "delegate/plan.exitBody"},
		Call{m + "delegate/plan.exitBody", m + "boot/profile.Save"},
		Call{m + "boot/profile.Save", ConfigApply},
		Call{ToolDynamic, m + "tools/items/todo.Tool"},
		Call{m + "tools/items/todo.Tool", m + "tools/items/todo.list"},
		Call{m + "tools/items/todo.write", ConfigApply},
		Call{ToolDefine, m + "delegate/plan.readBody"},
		Call{ToolDefine + "$1", m + "agent/compact.Tool$1"},
		Call{m + "agent/compact.Tool$1", ConfigApply},
		// A model-reachable declarer reaches each body only through Define's
		// shared node; the bodies are roots of their own, the declarer is not.
		Call{m + "connect/web/tools.Set.Declarations", ToolDefine},
	)
	got := checkSurface(s)["10"]
	want := []string{
		m + "agent/compact reaches config.Service.Apply: " + m + "agent/compact.Tool$1 -> " + ConfigApply,
		m + "delegate/plan reaches config.Service.Apply: " + m + "delegate/plan.exitBody -> " + m + "boot/profile.Save -> " + ConfigApply,
		m + "tools/items/todo reaches config.Service.Apply: " + m + "tools/items/todo.write -> " + ConfigApply,
	}
	if len(got) != len(want) {
		t.Fatalf("rule 10 = %q, want %d violations", got, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("rule 10[%d] = %q, want %q", i, got[i], w)
		}
	}
}

// Rule 10 roots no package initialiser: x/featureguide's init reaches Apply
// only through the import initialisation of boot/profile, once at startup, so
// it is no violation. The tool body a tools package's init declares, and a
// package-level closure (init$1) a featureguide function calls, still are.
func TestRule10SkipsInitialisers(t *testing.T) {
	m := HarnessModule + "/internal/"
	s := cleanSurface()
	s.Calls = append(s.Calls,
		Call{FeatureGuidePackage + ".init", m + "boot/profile.init"},
		Call{m + "boot/profile.init", m + "boot/profile.Save"},
		Call{m + "boot/profile.Save", ConfigApply},
		Call{m + "connect/web/tools.init", ToolDefine},
		Call{ToolDefine, m + "delegate/plan.exitBody"},
		Call{m + "delegate/plan.exitBody", m + "boot/profile.Save"},
		Call{FeatureGuidePackage + ".Enable", FeatureGuidePackage + ".init$1"},
		Call{FeatureGuidePackage + ".init$1", ConfigApply},
	)
	got := checkSurface(s)["10"]
	want := []string{
		m + "delegate/plan reaches config.Service.Apply: " + m + "delegate/plan.exitBody -> " + m + "boot/profile.Save -> " + ConfigApply,
		FeatureGuidePackage + " reaches config.Service.Apply: " + FeatureGuidePackage + ".Enable -> " + FeatureGuidePackage + ".init$1 -> " + ConfigApply,
	}
	if len(got) != len(want) {
		t.Fatalf("rule 10 = %q, want %d violations", got, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("rule 10[%d] = %q, want %q", i, got[i], w)
		}
	}
}

// Rule 5 admits the forge panel's listed method and pattern pairs and nothing near
// them: another method on a listed pattern, another pattern, another package of
// x/forge or one below the panel.
func TestRule5AdmitsOnlyThePanelsControls(t *testing.T) {
	s := cleanSurface()
	panel := ForgePackage + "/ui"
	for _, c := range PanelControls {
		s.Routes = append(s.Routes, Route{panel, c.Method, c.Path})
	}
	if got := checkSurface(s)["5"]; len(got) != 0 {
		t.Errorf("rule 5 refuses the panel's controls: %q", got)
	}
	refused := []Route{
		{panel, "HEAD", "/sessions/{sid}/forge"}, {panel, "POST", "/x/forge/{sid}/refresh"}, {panel, "POST", "/x/forge/merge"},
		{panel, "POST", "/sessions/{sid}/worktree/leave/merge"}, {panel, "DELETE", "/sessions/{sid}/forge/refresh"},
	}
	for _, c := range PanelControls {
		refused = append(refused, Route{panel, "PUT", c.Path})
		for _, p := range []string{ForgePackage, ForgePackage + "/bind", ForgePackage + "/github", panel + "/more"} {
			refused = append(refused, Route{p, c.Method, c.Path})
		}
	}
	for _, r := range refused {
		s := cleanSurface()
		s.Routes = append(s.Routes, r)
		if got := checkSurface(s)["5"]; len(got) != 1 {
			t.Errorf("rule 5 on %v = %q, want one violation", r, got)
		}
	}
}
