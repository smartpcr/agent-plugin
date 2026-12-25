package hooks

import (
	"context"
	"time"
)

// WithLimit makes r end a run when limit says so.
func (r *Runner) WithLimit(limit func(context.Context, time.Duration) (context.Context, context.CancelFunc)) *Runner {
	r.limit = limit
	return r
}
