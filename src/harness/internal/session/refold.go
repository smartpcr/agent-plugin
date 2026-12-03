package session

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// refoldPage is how many records RefoldCore reads at a time.
const refoldPage = 1024

// RefoldCore is the session core's refold for the store's rebuild (`dsh store
// rebuild`, DH-D-STORE-6; sqlite.Refold): it replays a session's whole log from
// position 0 through the core folds, ignoring every stored checkpoint, and
// returns their checkpoint at the last seq, the row a live session writes when
// it closes. A session without events has none. reg nil is event.Default().
func RefoldCore(reg *event.Registry) func(ctx context.Context, r store.Reader) ([]store.Checkpoint, error) {
	if reg == nil {
		reg = event.Default()
	}
	return func(ctx context.Context, r store.Reader) ([]store.Checkpoint, error) {
		id := ID(r.Header().ID)
		st := surface.NewState(reg)
		for {
			recs, err := r.Read(ctx, st.Len(), refoldPage, store.ReadOptions{})
			if err != nil {
				return nil, err
			}
			for _, rec := range recs {
				if rec.Seq != st.Len() {
					return nil, brokenStore(id, "a read from %d has seq %d", st.Len(), rec.Seq)
				}
				if err := st.Fold(rec, true); err != nil {
					return nil, err
				}
			}
			if len(recs) < refoldPage {
				break
			}
		}
		if st.Len() == 0 {
			return nil, nil
		}
		state, err := st.Checkpoint()
		if err != nil {
			return nil, err
		}
		return []store.Checkpoint{{Key: surface.CheckpointKey, StateVersion: surface.CheckpointVersion,
			Seq: st.Len() - 1, State: state}}, nil
	}
}
