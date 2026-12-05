package work

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Contribute places cs once every region they name is declared. The session
// panel's regions are ui.sessionpanel's, which waits on services of its own
// (ui.prefs) and so may mount after a work view: placed at once only when the
// regions are there, otherwise as soon as the shell declares them.
func Contribute(ctx *cordis.Context, sh shell.Shell, cs []shell.Contribution) error {
	place := func() error {
		for _, c := range cs {
			if err := sh.Contribute(ctx, c); err != nil {
				return err
			}
		}
		return nil
	}
	if declared(sh, cs) {
		return place()
	}
	life := ctx.Lifetime()
	go func() {
		for {
			changed := sh.Changed()
			if declared(sh, cs) {
				if err := place(); err != nil {
					ctx.Logger().Errorf("ui/work: the session panel's sections: %v", err)
				}
				return
			}
			select {
			case <-life.Done():
				return
			case <-changed:
			}
		}
	}()
	return nil
}

// declared reports whether the shell has declared every region cs name.
func declared(sh shell.Shell, cs []shell.Contribution) bool {
	have := map[string]bool{}
	for _, r := range sh.Regions() {
		have[r.Name] = true
	}
	for _, c := range cs {
		if !have[c.Region] {
			return false
		}
	}
	return true
}
