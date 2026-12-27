package update

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// DrawNamespace is the kv namespace of the home database that keeps this
// installation's rollout draw (DH-ADR-ELECTRONUPDATER-4).
const DrawNamespace = "update"

const drawKey = "rollout-draw"

type drawRecord struct {
	Draw  int       `json:"draw"`
	Drawn time.Time `json:"drawn"`
}

// StoredDraw is the installation's rollout number, 0 to 99: drawn once from
// rnd (nil is crypto/rand) and stored in db, then read back unchanged on every
// later start. Concurrent hosts on one home get one value. A stored number
// outside 0 to 99 is an error, not silently redrawn.
func StoredDraw(ctx context.Context, db kv.DB, rnd io.Reader, now func() time.Time) (int, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	if now == nil {
		now = time.Now
	}
	ns, err := kv.Open(ctx, db, kv.Spec[drawRecord]{Namespace: DrawNamespace, Version: 1, Authority: kv.Authoritative, Now: now})
	if err != nil {
		return 0, err
	}
	var draw int
	err = ns.Update(ctx, func(tx *kv.Txn[drawRecord]) error {
		r, ok, err := tx.Get(drawKey)
		if err != nil {
			return err
		}
		if ok {
			if r.Draw < 0 || r.Draw > 99 {
				return fmt.Errorf("update: the stored rollout draw %d is outside 0 to 99", r.Draw)
			}
			draw = r.Draw
			return nil
		}
		if draw, err = uniform100(rnd); err != nil {
			return err
		}
		return tx.Put(drawKey, drawRecord{Draw: draw, Drawn: now().UTC()})
	})
	if err != nil {
		return 0, err
	}
	return draw, nil
}

// uniform100 is a uniform number 0 to 99 from rnd: one byte's low seven bits,
// redrawn while they are 100 or more.
func uniform100(rnd io.Reader) (int, error) {
	var b [1]byte
	for {
		if _, err := io.ReadFull(rnd, b[:]); err != nil {
			return 0, fmt.Errorf("update: rollout draw: %w", err)
		}
		if n := int(b[0] & 0x7f); n < 100 {
			return n, nil
		}
	}
}
