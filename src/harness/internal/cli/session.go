package cli

// dsh session and dsh store (DH-D-CLI-7, C149): the admin commands of the
// session store. They run in the admin tree (DH-D-CLI-9) and reach the home's
// store through the tree's session.store entry, so they work with or without a
// host on the home: the store's lease rule (M4-C-23, SP-9) decides, not the
// command. A session a live process holds is refused session/owned (status 6)
// and left as it was.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons the session and store commands raise.
const (
	// reasonSessionOwned: a live process holds the session's lease.
	reasonSessionOwned herr.Reason = "session/owned"
	// reasonSessionNotFound: the home has no such session.
	reasonSessionNotFound herr.Reason = "session/not-found"
	// reasonStoreDamaged: dsh store check found damage.
	reasonStoreDamaged herr.Reason = "store/damaged"
	// reasonStoreBusy: the store could not be locked in time.
	reasonStoreBusy herr.Reason = "store/busy"
)

func sessionCommand() *command {
	return &command{
		spec: cmdline.Spec{Name: "dsh session", Summary: "List and delete the sessions of the home"},
		children: []*command{{
			spec: cmdline.Spec{Name: "dsh session list", Summary: "List the sessions stored in the home",
				Description: "Prints one row per session, most recent first: its id, its number of events,\n" +
					"when it was created and the process that last held its lease. Works with or\n" +
					"without a host on the home.",
				Options:  []cmdline.Option{jsonOption()},
				Examples: []cmdline.Example{{Command: "dsh session list"}, {Command: "dsh --home ./h session list --json"}}},
			run:    runSessionList,
			access: adminWrite,
		}, {
			spec: cmdline.Spec{Name: "dsh session delete", Summary: "Delete a session, its events and its spill files",
				Description: "Removes the session and every subagent session it created. A session a live\n" +
					"process holds, such as one a running host is turning, is refused with\n" +
					"session/owned (status 6) and left as it was.",
				Options:  []cmdline.Option{jsonOption()},
				Args:     cmdline.Args{Name: "id", Help: "The session's id, as dsh session list prints it", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh session delete 01J9Z3K7Q8"}}},
			run:    runSessionDelete,
			access: adminWrite,
		}},
	}
}

func storeCommand() *command {
	return &command{
		spec: cmdline.Spec{Name: "dsh store", Summary: "Check the session store of the home"},
		children: []*command{{
			spec: cmdline.Spec{Name: "dsh store check", Summary: "Check the integrity of the session store",
				Description: "Runs SQLite's integrity check and the store's own checks in one snapshot and\n" +
					"changes no session. Damage is printed on standard error and exits 1.",
				Options:  []cmdline.Option{jsonOption()},
				Examples: []cmdline.Example{{Command: "dsh store check"}, {Command: "dsh --home ./h store check --json"}}},
			run:    runStoreCheck,
			access: adminWrite,
		}},
	}
}

// openStore mounts the admin tree and returns the store of its session.store
// entry; the caller closes the tree.
func (st *state) openStore() (*adminTree, store.Store, error) {
	t, err := st.openAdmin()
	if err != nil {
		return nil, nil, err
	}
	s, err := adminService(t, sqlite.Name, session.StoreKey)
	if err != nil {
		t.close(st.env.Stderr)
		return nil, nil, err
	}
	return t, s, nil
}

// storeFailure is a store error with the reason the status table maps; its
// message is the store's own, which already names the code.
type storeFailure struct {
	reason herr.Reason
	err    error
}

func (e storeFailure) Error() string  { return e.err.Error() }
func (e storeFailure) Unwrap() error  { return e.err }
func (e storeFailure) Reason() string { return string(e.reason) }

// storeErr gives a store error its reason: owned and not-found keep their
// session codes, and a deleted session is not found.
func storeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrOwned):
		return storeFailure{reasonSessionOwned, err}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrDeleted):
		return storeFailure{reasonSessionNotFound, err}
	case errors.Is(err, context.DeadlineExceeded):
		return storeFailure{reasonStoreBusy, err}
	}
	return err
}

// sessionDoc is one row of `dsh session list --json`; the field names are part of
// the contract.
type sessionDoc struct {
	ID          string     `json:"id"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastEventAt *time.Time `json:"lastEventAt,omitempty"`
	Cwd         string     `json:"cwd,omitempty"`
	Origin      string     `json:"origin,omitempty"`
	Creator     string     `json:"creator,omitempty"`
	Events      int64      `json:"events"`
	Holder      *holderDoc `json:"holder,omitempty"`
}

// holderDoc is the process that last took a session's lease.
type holderDoc struct {
	PID  int    `json:"pid"`
	Kind string `json:"kind,omitempty"`
}

func sessionDocOf(s store.Summary) sessionDoc {
	d := sessionDoc{ID: s.Header.ID, CreatedAt: s.Header.CreatedAt.UTC(), Cwd: s.Header.Cwd,
		Origin: s.Header.Origin, Creator: s.Header.Creator, Events: int64(s.Durable)}
	if !s.LastEventAt.IsZero() {
		at := s.LastEventAt.UTC()
		d.LastEventAt = &at
	}
	if s.Holder != nil {
		d.Holder = &holderDoc{PID: s.Holder.PID, Kind: s.Holder.Kind}
	}
	return d
}

func runSessionList(st *state, _ *cmdline.Values) error {
	t, s, err := st.openStore()
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	docs := []sessionDoc{}
	q := store.Query{Limit: store.MaxPage}
	for {
		page, err := s.List(st.ctx, q)
		if err != nil {
			return storeErr(err)
		}
		for _, sum := range page.Summaries {
			docs = append(docs, sessionDocOf(sum))
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	if st.res.JSON() {
		return st.res.Value(docs)
	}
	if len(docs) == 0 {
		return st.res.Line("no sessions in this home")
	}
	var b strings.Builder
	for _, d := range docs {
		fmt.Fprintf(&b, "%s  %d events  created %s", d.ID, d.Events, d.CreatedAt.Format(time.RFC3339))
		if d.Holder != nil {
			fmt.Fprintf(&b, "  last held by pid %d", d.Holder.PID)
		}
		b.WriteByte('\n')
	}
	return st.res.Text(b.String())
}

// deleteDoc is the JSON form of `dsh session delete --json`.
type deleteDoc struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

func runSessionDelete(st *state, v *cmdline.Values) error {
	id := v.Args()[0]
	t, s, err := st.openStore()
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	if err := s.Delete(st.ctx, id, store.DeleteOptions{}); err != nil {
		return storeErr(err)
	}
	if st.res.JSON() {
		return st.res.Value(deleteDoc{ID: id, Deleted: true})
	}
	return st.res.Line("deleted " + id)
}

// checker is a store with the integrity check of DH-D-STORE-6.
type checker interface {
	Check(ctx context.Context) (sqlite.CheckReport, error)
}

// checkDoc is the JSON form of `dsh store check --json`.
type checkDoc struct {
	Sessions  int      `json:"sessions"`
	Clean     bool     `json:"clean"`
	Integrity []string `json:"integrity"`
	Problems  []string `json:"problems"`
	Deleting  []string `json:"deleting"`
	Backups   []string `json:"backups"`
}

func runStoreCheck(st *state, _ *cmdline.Values) error {
	t, s, err := st.openStore()
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	c, ok := s.(checker)
	if !ok {
		return herr.Newf(reasonStoreDamaged, "the home's session store (%T) has no integrity check", s)
	}
	rep, err := c.Check(st.ctx)
	if err != nil {
		return storeErr(err)
	}
	if !rep.Clean() {
		var b strings.Builder
		for _, f := range rep.Integrity {
			fmt.Fprintf(&b, "integrity: %s\n", f)
		}
		for _, p := range rep.Problems {
			fmt.Fprintf(&b, "problem: %s\n", p)
		}
		_, _ = io.WriteString(st.env.Stderr, b.String())
		return herr.Newf(reasonStoreDamaged, "the session store is damaged: %d integrity finding(s), %d problem(s)",
			len(rep.Integrity), len(rep.Problems))
	}
	if st.res.JSON() {
		return st.res.Value(checkDoc{Sessions: rep.Sessions, Clean: true, Integrity: orNone(rep.Integrity),
			Problems: orNone(rep.Problems), Deleting: orNone(rep.Deleting), Backups: orNone(rep.Backups)})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "ok: %d session(s) checked\n", rep.Sessions)
	for _, id := range rep.Deleting {
		fmt.Fprintf(&b, "still being deleted: %s\n", id)
	}
	for _, p := range rep.Backups {
		fmt.Fprintf(&b, "layout backup kept: %s\n", p)
	}
	return st.res.Text(b.String())
}
