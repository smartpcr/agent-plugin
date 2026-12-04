package scenario

import (
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
)

// CheckLibreOffice reads the release in out, the output of `soffice --version`,
// and fails when it is below the minimum the product accepts
// (soffice.DefaultMinVersion). A scenario that provisions LibreOffice checks it
// with this, the product's own parsing, without importing the office package
// (the scenarioimport rule, DH-D-UTIL-8).
func CheckLibreOffice(out string) error {
	got, err := soffice.ParseVersion(out)
	if err != nil {
		return err
	}
	min, err := version.Parse(soffice.DefaultMinVersion)
	if err != nil {
		return fmt.Errorf("the minimum LibreOffice version %q: %w", soffice.DefaultMinVersion, err)
	}
	if got.Compare(min) < 0 {
		return fmt.Errorf("LibreOffice %v is below the minimum %s", got, soffice.DefaultMinVersion)
	}
	return nil
}
