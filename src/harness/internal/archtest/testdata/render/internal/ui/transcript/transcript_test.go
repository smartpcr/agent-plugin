package transcript

import (
	"testing"

	"github.com/microcosm-cc/bluemonday"
)

// A seeded violation of rule 1 in a test file: tests are not exempt.
func TestPolicy(t *testing.T) { _ = bluemonday.Policy }
