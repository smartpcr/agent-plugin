package computer

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// PolicyName and GuardName name the seam's listeners in tool results.
const (
	PolicyName = "computer.service"
	GuardName  = "computer.service"
)

// args is what the listeners read of a computer call's arguments; the tools'
// schemas name these fields.
type args struct {
	App    AppID  `json:"app"`
	Window string `json:"window"`
}

func argsOf(c tools.Call) args {
	var a args
	_ = json.Unmarshal(c.Arguments(), &a)
	return a
}

// Policy is the seam's listener on tools.Decide (§6.2): computer_list_apps
// follows the session's ordinary policy; every other call asks for an
// application grant of the application its app argument names in the
// session's latest listing (scope app:<identity>, matched as
// <provider>:<identity>), unless the operator pre-granted it. With no provider
// the call goes on to answer computer/unavailable; a call the guard refuses
// is refused before any prompt.
func (s *Seam) Policy(_ context.Context, c tools.Call) tools.Decision {
	if !strings.HasPrefix(c.Name(), ToolPrefix) || c.Name() == ToolListApps {
		return tools.Allow()
	}
	a := argsOf(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slot == nil {
		return tools.Allow()
	}
	app, ok := s.appOf(c.Agent(), a.App)
	if !ok {
		return tools.Ask("control an application that is not in this session's latest listing", "")
	}
	if slices.Contains(s.cfg.PreGrantedApps, app.Identity) {
		return tools.Allow()
	}
	what := app.Name + " (" + app.Identity + ")"
	if app.Identity == DesktopID {
		what = "the entire desktop, every application"
	}
	return tools.AskFor("see and control "+what, "", tools.Subject{
		Kind: tools.SubjectApplication, Name: s.slot.info.Name + ":" + app.Identity, Label: "app:" + app.Identity})
}

// Guard is the seam's deny-only guard, run before any prompt: the lease held
// by another session, an app or window not in the session's latest listing,
// and a refused target.
func (s *Seam) Guard(_ context.Context, c tools.Call) *tools.Denial {
	if !strings.HasPrefix(c.Name(), ToolPrefix) || c.Name() == ToolListApps {
		return nil
	}
	a := argsOf(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slot == nil {
		return nil
	}
	var err error
	if !s.lease.IsZero() && s.lease != c.Agent() {
		err = herr.Newf(ReasonBusy, "the desktop is in use by session %s for its turn; try again after that turn ends", s.lease)
	} else if l := s.seen[c.Agent()]; c.Name() == ToolListWindows {
		err = s.appListed(l, a.App)
	} else {
		err = s.listed(l, WindowRef{App: a.App, Window: a.Window})
	}
	if err == nil {
		return nil
	}
	r, _ := herr.ReasonOf(err)
	return &tools.Denial{Code: tools.Code(r), Reason: err.Error()}
}

// appOf is the application app names in r's latest listing; s.mu is held.
func (s *Seam) appOf(r agent.Ref, app AppID) (App, bool) {
	l := s.seen[r]
	if l == nil {
		return App{}, false
	}
	a, ok := l.apps[app]
	return a, ok
}

// appListed refuses an app not in the latest listing, or a refused one; s.mu
// is held.
func (s *Seam) appListed(l *listing, app AppID) error {
	a, ok := App{}, false
	if l != nil {
		a, ok = l.apps[app]
	}
	if !ok {
		return herr.Newf(ReasonStaleReference, "app %q is not in this session's latest listing; call computer_list_apps", app)
	}
	return s.refused(a)
}

// listed refuses a window not listed under its app in the latest listing, so a
// grant for one application cannot be spent on another; s.mu is held.
func (s *Seam) listed(l *listing, w WindowRef) error {
	if err := s.appListed(l, w.App); err != nil {
		return err
	}
	if !l.windows[w.App][w.Window] {
		return herr.Newf(ReasonStaleReference, "window %q is not listed under app %q in this session's latest listing; call computer_list_windows", w.Window, w.App)
	}
	return nil
}

// refused is the refused-target rule (DH-ADR-CUADRIVER-2 (d)): the harness's
// own interface and the system's credential and privacy prompts always;
// terminals and password managers unless the operator listed them.
func (s *Seam) refused(a App) error {
	switch a.Kind {
	case KindHarness:
		return herr.Newf(ReasonTargetRefused, "%s is the harness's own interface, which computer use may not control", a.Name)
	case KindSystemPrompt:
		return herr.Newf(ReasonTargetRefused, "%s is an operating-system credential or privacy prompt; the user answers it by hand", a.Name)
	case KindTerminal, KindPasswordManager:
		if !slices.Contains(s.cfg.AllowedSensitiveTargets, a.Identity) {
			return herr.Newf(ReasonTargetRefused, "%s is a %s the operator has not listed in allowedSensitiveTargets", a.Name, a.Kind)
		}
	}
	return nil
}

// kind is what a is: the harness itself, else what the provider reported,
// else what its identity is known to be.
func (s *Seam) kind(a App) Kind {
	if a.Identity != "" && slices.Contains(s.self, a.Identity) {
		return KindHarness
	}
	if a.Kind != KindOrdinary {
		return a.Kind
	}
	base := strings.ToLower(path.Base(strings.ReplaceAll(a.Identity, `\`, "/")))
	return knownKinds[base]
}

// knownKinds are identities (bundle identifiers, lower-cased executable file
// names) of well-known terminals, password managers and system prompts.
var knownKinds = map[string]Kind{
	"com.apple.terminal": KindTerminal, "com.googlecode.iterm2": KindTerminal, "dev.warp.warp-stable": KindTerminal,
	"windowsterminal.exe": KindTerminal, "cmd.exe": KindTerminal, "powershell.exe": KindTerminal,
	"pwsh.exe": KindTerminal, "conhost.exe": KindTerminal, "wt.exe": KindTerminal,
	"com.1password.1password": KindPasswordManager, "com.bitwarden.desktop": KindPasswordManager,
	"org.keepassxc.keepassxc": KindPasswordManager, "com.apple.keychainaccess": KindPasswordManager,
	"com.apple.passwords": KindPasswordManager, "1password.exe": KindPasswordManager,
	"bitwarden.exe": KindPasswordManager, "keepass.exe": KindPasswordManager, "keepassxc.exe": KindPasswordManager,
	"com.apple.securityagent": KindSystemPrompt, "com.apple.localauthentication.uiagent": KindSystemPrompt,
	"com.apple.tccd": KindSystemPrompt, "consent.exe": KindSystemPrompt, "credentialuibroker.exe": KindSystemPrompt,
}
