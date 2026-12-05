package scenario

import (
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
)

// ProbeControlDir is the home directory a testhook launch serves its probe
// control from: it writes <pid>.token, then <pid>.addr there (probe.ControlDir).
const ProbeControlDir = probe.ControlDir

// ProbeTokenHeader is the header every probe control call carries its token in
// (probe.TokenHeader).
const ProbeTokenHeader = probe.TokenHeader

// MountProbes readies home for the testkit probe entries and the control that
// reports them, as a testhook build reads both: it writes probe.Bundle as the
// user layer's probe bundle and creates the control directory. A scenario uses
// it instead of importing the boot and probe packages (DH-D-UTIL-8).
func MountProbes(home string) error {
	bundle := filepath.Join(filepath.Dir(profile.UserLayerPath(home)), probe.BundleFile)
	for _, d := range []string{filepath.Join(home, probe.ControlDir), filepath.Dir(bundle)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return os.WriteFile(bundle, []byte(probe.Bundle), 0o600)
}
