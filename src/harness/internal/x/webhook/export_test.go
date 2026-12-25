package webhook

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// SetReadTimeout has the ingresses started during t give a request d to arrive.
func SetReadTimeout(t *testing.T, d time.Duration) {
	was := readTimeout
	readTimeout = d
	t.Cleanup(func() { readTimeout = was })
}

// Recover runs rt's recovery of the deliveries of dead runtimes with resolve in
// place of its own.
func Recover(ctx context.Context, rt Runtime, resolve func(session.ID) (bool, error)) error {
	return rt.(*runtime).records.recover(ctx, resolve)
}

type probedHome struct {
	home
	before func()
}

func (p probedHome) WriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	p.before()
	return p.home.WriteTx(ctx, fn)
}

// BeforeProbe has f called once when rt has read a record and is about to probe
// whether the process of its owner runs.
func BeforeProbe(rt Runtime, f func()) {
	r := rt.(*runtime).records
	r.home = probedHome{home: r.home, before: sync.OnceFunc(f)}
}

// OnSettled has f called after the rules of each delivery to rt have run.
func OnSettled(rt Runtime, f func()) {
	r := rt.(*runtime)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled = f
}
