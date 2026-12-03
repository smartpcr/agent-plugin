package goal

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// AppendRaw appends c as a goal/change without the service's checks, as a
// forged or damaged log would hold it.
func AppendRaw(ctx context.Context, s session.Session, c Change) error {
	d, err := changeType.Draft(c)
	if err == nil {
		_, err = s.Append(ctx, d)
	}
	return err
}
