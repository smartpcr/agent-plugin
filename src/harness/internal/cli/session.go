package cli

// dsh session and dsh store (DH-D-CLI-7, C149): the admin commands of the
// session store. They run in the admin tree (DH-D-CLI-9) and work with or
// without a host on the home. The commands that only look (list, show, export,
// store check) are read-only admin commands: they read the database through
// sqlite.Inspect, which registers no instance, upgrades nothing and finishes no
// deletion, so they change nothing in the home (DH-O-2). The commands that
// write (delete, import) reach the store through the tree's session.store
// entry, under the store's lease rule (M4-C-23, SP-9): a session a live process
// holds is refused session/owned (status 6) and left as it was.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/hostclient"
	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons the session and store commands raise; each but store/damaged is the
// code of the store error it stands for.
const (
	// reasonSessionOwned: a live process holds the session's lease.
	reasonSessionOwned herr.Reason = "session/owned"
	// reasonSessionNotFound: the home has no such session.
	reasonSessionNotFound herr.Reason = "session/not-found"
	// reasonSessionExists: an import names an id the home already holds.
	reasonSessionExists herr.Reason = "session/exists"
	// reasonStoreDamaged: dsh store check found damage.
	reasonStoreDamaged herr.Reason = "store/damaged"
	// reasonStoreBusy: another process held the store's locks past the busy timeout.
	reasonStoreBusy herr.Reason = "store/busy"
	// reasonInvalidExport: the file to import is not a whole, unaltered export.
	reasonInvalidExport herr.Reason = "store/invalid-export"
	// reasonExportTooLarge: the file to import decompresses past the limit.
	reasonExportTooLarge herr.Reason = "store/export-too-large"
	// reasonSeqConflict: the session grew while it was being rebuilt.
	reasonSeqConflict herr.Reason = "session/seq-conflict"
)

// storeReasons maps the store codes the commands translate to their reasons.
var storeReasons = map[store.Code]herr.Reason{
	store.CodeOwned:           reasonSessionOwned,
	store.CodeNotFound:        reasonSessionNotFound,
	store.CodeDeleted:         reasonSessionNotFound,
	store.CodeExists:          reasonSessionExists,
	sqlite.CodeBusy:           reasonStoreBusy,
	sqlite.CodeInvalidExport:  reasonInvalidExport,
	sqlite.CodeExportTooLarge: reasonExportTooLarge,
	store.CodeSeqConflict:     reasonSeqConflict,
}

func sessionCommand() *command {
	return &command{
		spec: cmdline.Spec{Name: "dsh session", Summary: "List, show, export, import and delete the sessions of the home"},
		children: []*command{{
			spec: cmdline.Spec{Name: "dsh session list", Summary: "List the sessions stored in the home",
				Description: "Prints one row per session, most recent first: its id, its number of events,\n" +
					"when it was created and the process that last held its lease. Reads the store\n" +
					"without changing it, with or without a host on the home.",
				Options:  []cmdline.Option{jsonOption()},
				Examples: []cmdline.Example{{Command: "dsh session list"}, {Command: "dsh --home ./h session list --json"}}},
			run:    runSessionList,
			access: adminRead,
		}, {
			spec: cmdline.Spec{Name: "dsh session show", Summary: "Print the summary of one session",
				Description: "Prints the session's header, its number of events and the process that last\n" +
					"held its lease. Reads the store without changing it.",
				Options:  []cmdline.Option{jsonOption()},
				Args:     cmdline.Args{Name: "id", Help: "The session's id, as dsh session list prints it", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh session show 01J9Z3K7Q8"}}},
			run:    runSessionShow,
			access: adminRead,
		}, {
			spec: cmdline.Spec{Name: "dsh session export", Summary: "Write a session to a portable export file",
				Description: "Writes the session's events, from one read snapshot, in the export format that\n" +
					"dsh session import reads; a file name ending in .gz is compressed. The file is\n" +
					"written whole or not at all. Reads the store without changing it, so a session\n" +
					"a host is turning exports up to its last durable event.",
				Options: []cmdline.Option{{Name: "out", Kind: cmdline.String, Default: "-",
					Help: "The file to write, or - for standard output"}, jsonOption()},
				Args: cmdline.Args{Name: "id", Help: "The session's id, as dsh session list prints it", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh session export 01J9Z3K7Q8 --out s.dshx.gz"},
					{Command: "dsh session export 01J9Z3K7Q8 > s.dshx"}}},
			run:    runSessionExport,
			access: adminRead,
		}, {
			spec: cmdline.Spec{Name: "dsh session import", Summary: "Store a session from an export file",
				Description: "Reads and validates the whole file first, then stores the session, unheld, in\n" +
					"one transaction: a refused file writes nothing. An id the home already holds is\n" +
					"refused with session/exists unless --id names another.",
				Options: []cmdline.Option{{Name: "id", Kind: cmdline.String, Help: "Import the session under this id"}, jsonOption()},
				Args:    cmdline.Args{Name: "file", Help: "An export file, or - for standard input", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh session import s.dshx.gz"},
					{Command: "dsh session import --id copy-1 s.dshx"}}},
			run:    runSessionImport,
			access: adminWrite,
		}, {
			spec: cmdline.Spec{Name: "dsh session delete", Summary: "Delete a session, its events and its spill files",
				Description: "Removes the session and every subagent session it created. A running host on\n" +
					"the home that holds the session idle is asked to let it go first; a session a\n" +
					"host is running a turn in, or another process holds, is refused with\n" +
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
		spec: cmdline.Spec{Name: "dsh store", Summary: "Check and rebuild the session store of the home"},
		children: []*command{{
			spec: cmdline.Spec{Name: "dsh store check", Summary: "Check the integrity of the session store",
				Description: "Runs SQLite's integrity check and the store's own checks in one snapshot and\n" +
					"writes nothing: a deletion a dead process left half done is reported, not\n" +
					"finished. Damage is printed on standard error and exits 1.",
				Options:  []cmdline.Option{jsonOption()},
				Examples: []cmdline.Example{{Command: "dsh store check"}, {Command: "dsh --home ./h store check --json"}}},
			run:    runStoreCheck,
			access: adminRead,
		}, {
			spec: cmdline.Spec{Name: "dsh store rebuild", Summary: "Discard and refold the derived data of the store",
				Description: "Replays each session's events from the start and replaces its derived data (the\n" +
					"core checkpoint and the search documents) with what the replay gives, for the\n" +
					"whole home or one session. Events are never changed. A session a host appended\n" +
					"to during its replay is left as it was and named. With --verify it compares and\n" +
					"changes nothing; a difference is printed on standard error and exits 1.",
				Options: []cmdline.Option{{Name: "session", Kind: cmdline.String, Help: "Rebuild only this session"},
					{Name: "verify", Kind: cmdline.Bool, Help: "Compare with the stored rows and change nothing"}, jsonOption()},
				Examples: []cmdline.Example{{Command: "dsh store rebuild"}, {Command: "dsh store rebuild --session 01J9Z3K7Q8 --verify"}}},
			run:    runStoreRebuild,
			access: adminWrite,
		}},
	}
}

// openStore mounts the writing admin tree and returns the store of its
// session.store entry; the caller closes the tree.
func (st *state) openStore() (*adminTree, store.Store, error) {
	t, err := st.openAdmin()
	if err != nil {
		return nil, nil, storeErr(err)
	}
	s, err := adminService(t, sqlite.Name, session.StoreKey)
	if err != nil {
		t.close(st.env.Stderr)
		return nil, nil, storeErr(err)
	}
	return t, s, nil
}

// inspect mounts the read-only admin tree and opens the home's database for
// reading (sqlite.Inspect); a home without one yields a nil store. The caller
// closes both.
func (st *state) inspect() (*adminTree, *sqlite.Store, error) {
	t, err := st.openAdmin()
	if err != nil {
		return nil, nil, err
	}
	s, err := sqlite.InspectHome(st.ctx, home.New(t.state.Data.Home))
	if errors.Is(err, sqlite.ErrNoDatabase) {
		return t, nil, nil
	}
	if err != nil {
		t.close(st.env.Stderr)
		return nil, nil, storeErr(err)
	}
	return t, s, nil
}

// closeInspect closes what inspect opened.
func (st *state) closeInspect(t *adminTree, s *sqlite.Store) {
	if s != nil {
		if err := s.Close(st.ctx); err != nil {
			fmt.Fprintf(st.env.Stderr, "dsh: closing the session store: %v\n", err)
		}
	}
	t.close(st.env.Stderr)
}

// storeFailure is a store error with the reason the status table maps. Its
// message is the whole error's, which already names the code; it unwraps to the
// bare code alone (errors.Is(err, store.ErrOwned) holds), so no reason an outer
// layer, such as the boot of the admin tree, wrapped around the store error
// hides this one.
type storeFailure struct {
	reason herr.Reason
	msg    string
	code   *store.Error
}

func (e storeFailure) Error() string  { return e.msg }
func (e storeFailure) Unwrap() error  { return e.code }
func (e storeFailure) Reason() string { return string(e.reason) }

// storeErr gives an error whose chain holds a store code of storeReasons (an
// *store.Error, or a *store.OwnedError) that code's reason; any other error is
// returned as it is.
func storeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrOwned) { // *store.OwnedError matches ErrOwned alone
		return storeFailure{reason: reasonSessionOwned, msg: err.Error(), code: &store.Error{Code: store.CodeOwned}}
	}
	for code, r := range storeReasons {
		if bare := (&store.Error{Code: code}); errors.Is(err, bare) {
			return storeFailure{reason: r, msg: err.Error(), code: bare}
		}
	}
	return err
}

// sessionDoc is one row of `dsh session list --json` and the value of `dsh
// session show --json`; the field names are part of the contract.
type sessionDoc struct {
	ID          string     `json:"id"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastEventAt *time.Time `json:"lastEventAt,omitempty"`
	Cwd         string     `json:"cwd,omitempty"`
	Origin      string     `json:"origin,omitempty"`
	Creator     string     `json:"creator,omitempty"`
	ForkSource  string     `json:"forkSource,omitempty"`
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
		Origin: s.Header.Origin, Creator: s.Header.Creator, ForkSource: s.Header.ForkSource, Events: int64(s.Durable)}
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
	t, s, err := st.inspect()
	if err != nil {
		return err
	}
	defer st.closeInspect(t, s)
	docs := []sessionDoc{}
	q := store.Query{Limit: store.MaxPage}
	for s != nil {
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

// stat is the summary of session id in s, which may be nil (no database).
func (st *state) stat(s *sqlite.Store, id string) (store.Summary, error) {
	if s == nil {
		return store.Summary{}, storeFailure{reason: reasonSessionNotFound, code: store.ErrNotFound,
			msg: fmt.Sprintf("%s: session %q: the home has no sessions", store.CodeNotFound, id)}
	}
	sum, err := s.Stat(st.ctx, id)
	return sum, storeErr(err)
}

func runSessionShow(st *state, v *cmdline.Values) error {
	t, s, err := st.inspect()
	if err != nil {
		return err
	}
	defer st.closeInspect(t, s)
	sum, err := st.stat(s, v.Args()[0])
	if err != nil {
		return err
	}
	d := sessionDocOf(sum)
	if st.res.JSON() {
		return st.res.Value(d)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "id:      %s\ncreated: %s\nevents:  %d\n", d.ID, d.CreatedAt.Format(time.RFC3339), d.Events)
	if d.LastEventAt != nil {
		fmt.Fprintf(&b, "last:    %s\n", d.LastEventAt.Format(time.RFC3339))
	}
	for _, f := range [][2]string{{"cwd", d.Cwd}, {"origin", d.Origin}, {"creator", d.Creator}, {"fork of", d.ForkSource}} {
		if f[1] != "" {
			fmt.Fprintf(&b, "%-8s %s\n", f[0]+":", f[1])
		}
	}
	if d.Holder != nil {
		fmt.Fprintf(&b, "held by: pid %d (%s)\n", d.Holder.PID, d.Holder.Kind)
	}
	return st.res.Text(b.String())
}

// exportDoc is the JSON form of `dsh session export --out <file> --json`.
type exportDoc struct {
	ID     string `json:"id"`
	Out    string `json:"out"`
	Events int64  `json:"events"`
	Gzip   bool   `json:"gzip"`
}

func runSessionExport(st *state, v *cmdline.Values) error {
	id, out := v.Args()[0], v.String("out")
	if out == "-" && st.res.JSON() {
		return cmdline.Usagef(st.command, "--json needs --out <file>: standard output carries the export")
	}
	t, s, err := st.inspect()
	if err != nil {
		return err
	}
	defer st.closeInspect(t, s)
	if s == nil {
		_, err := st.stat(s, id)
		return err
	}
	gz := strings.HasSuffix(out, ".gz")
	if out == "-" {
		return storeErr(s.Export(st.ctx, st.env.Stdout, id, sqlite.ExportOptions{}))
	}
	if !filepath.IsAbs(out) {
		out = filepath.Join(st.env.Request.Cwd, out)
	}
	// The count is the export's own snapshot's: a host appending meanwhile
	// cannot make it differ from the file's trailer.
	var events int64
	if err := writeWhole(out, func(w io.Writer) error {
		return s.Export(st.ctx, w, id, sqlite.ExportOptions{Gzip: gz, Written: &events})
	}); err != nil {
		return storeErr(err)
	}
	if st.res.JSON() {
		return st.res.Value(exportDoc{ID: id, Out: out, Events: events, Gzip: gz})
	}
	return st.res.Line(fmt.Sprintf("exported %s to %s", id, out))
}

// writeWhole writes path through fill into a temporary file beside it and
// renames it into place, so path is written whole or not at all.
func writeWhole(path string, fill func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = fill(f)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// importDoc is the JSON form of `dsh session import --json`.
type importDoc struct {
	ID     string `json:"id"`
	Events int64  `json:"events"`
}

func runSessionImport(st *state, v *cmdline.Values) error {
	name := v.Args()[0]
	var in io.Reader = st.env.Stdin
	if name != "-" {
		if !filepath.IsAbs(name) {
			name = filepath.Join(st.env.Request.Cwd, name)
		}
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	t, s, err := st.openStore()
	if err != nil {
		return err
	}
	defer t.close(st.env.Stderr)
	im, ok := s.(interface {
		Import(context.Context, io.Reader, sqlite.ImportOptions) (store.Header, error)
	})
	if !ok {
		return fmt.Errorf("the home's session store (%T) imports no export file", s)
	}
	h, err := im.Import(st.ctx, in, sqlite.ImportOptions{NewID: v.String("id")})
	if err != nil {
		return storeErr(err)
	}
	sum, err := s.Stat(st.ctx, h.ID)
	if err != nil {
		return storeErr(err)
	}
	if st.res.JSON() {
		return st.res.Value(importDoc{ID: h.ID, Events: int64(sum.Durable)})
	}
	return st.res.Line(fmt.Sprintf("imported %s (%d events)", h.ID, sum.Durable))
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
	err = s.Delete(st.ctx, id, store.DeleteOptions{})
	if errors.Is(err, store.ErrOwned) {
		released, rerr := st.releaseFromHosts(id)
		switch {
		case rerr != nil:
			return rerr
		case released:
			err = s.Delete(st.ctx, id, store.DeleteOptions{})
		}
	}
	if err != nil {
		return storeErr(err)
	}
	if st.res.JSON() {
		return st.res.Value(deleteDoc{ID: id, Deleted: true})
	}
	return st.res.Line("deleted " + id)
}

// releaseFromHosts asks each live host on the home to let go of session id
// (session.release) and reports whether one did. A host running a turn in it is
// session/owned; a host that does not answer is warned about and skipped, and
// a run directory that cannot be located or listed is warned about too.
func (st *state) releaseFromHosts(id string) (bool, error) {
	l, err := st.commandLayout()
	if err != nil {
		warnRecords(st.env.Stderr, fmt.Errorf("could not locate the run directory to ask hosts to release session %s: %w", id, err))
		return false, nil
	}
	found, err := hostclient.List(st.ctx, l.Run())
	warnRecords(st.env.Stderr, err)
	released := false
	for _, f := range found {
		if f.State != hostclient.Live {
			continue
		}
		var r hostlaunch.ReleaseResult
		err := hostclient.Call(st.ctx, f.Record.Socket, hostlaunch.MethodRelease, hostlaunch.ReleaseParams{Session: id}, &r)
		switch {
		case herr.Kind(err) == hostlaunch.ReasonSessionBusy:
			return false, herr.New(reasonSessionOwned, fmt.Sprintf("session %s: the host at %s is running a turn in it", id, f.Record.Origin))
		case err != nil:
			fmt.Fprintf(st.env.Stderr, "warning: the host at %s did not release session %s: %v\n", f.Record.Origin, id, err)
		case r.Released:
			released = true
		}
	}
	return released, nil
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
	t, s, err := st.inspect()
	if err != nil {
		return err
	}
	defer st.closeInspect(t, s)
	var rep sqlite.CheckReport
	if s != nil {
		if rep, err = s.Check(st.ctx); err != nil {
			return storeErr(err)
		}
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

// rebuildDoc is the JSON form of `dsh store rebuild --json`.
type rebuildDoc struct {
	Sessions    int      `json:"sessions"`
	Verify      bool     `json:"verify"`
	Differences []string `json:"differences"`
	Conflicts   []string `json:"conflicts"`
}

func runStoreRebuild(st *state, v *cmdline.Values) error {
	verify, id := v.Bool("verify"), v.String("session")
	o := sqlite.RebuildOptions{Session: id, Verify: verify, Refold: session.RefoldCore(nil)}
	var rep sqlite.RebuildReport
	if verify {
		// --verify changes nothing, so it reads through the read-only tree and
		// sqlite.Inspect: no home is prepared, no database created and no
		// unfinished deletion finished, as with `dsh store check`.
		st.access = adminRead
		t, s, err := st.inspect()
		if err != nil {
			return err
		}
		defer st.closeInspect(t, s)
		if s == nil {
			if id != "" {
				_, err := st.stat(nil, id)
				return err
			}
		} else if rep, err = s.Rebuild(st.ctx, o); err != nil {
			return storeErr(err)
		}
	} else {
		t, s, err := st.openStore()
		if err != nil {
			return err
		}
		defer t.close(st.env.Stderr)
		rb, ok := s.(interface {
			Rebuild(context.Context, sqlite.RebuildOptions) (sqlite.RebuildReport, error)
		})
		if !ok {
			return fmt.Errorf("the home's session store (%T) has no rebuild", s)
		}
		if rep, err = rb.Rebuild(st.ctx, o); err != nil {
			return storeErr(err)
		}
	}
	if verify && len(rep.Differences) > 0 {
		_, _ = io.WriteString(st.env.Stderr, strings.Join(rep.Differences, "\n")+"\n")
		return herr.Newf(reasonStoreDamaged, "the derived data of the store differs from a refold in %d place(s)", len(rep.Differences))
	}
	if st.res.JSON() {
		return st.res.Value(rebuildDoc{Sessions: rep.Sessions, Verify: verify,
			Differences: orNone(rep.Differences), Conflicts: orNone(rep.Conflicts)})
	}
	var b strings.Builder
	if verify {
		fmt.Fprintf(&b, "ok: %d session(s) verified\n", rep.Sessions)
	} else {
		fmt.Fprintf(&b, "rebuilt %d session(s), %d derived row(s) replaced\n", rep.Sessions, len(rep.Differences))
	}
	for _, id := range rep.Conflicts {
		fmt.Fprintf(&b, "left as it was (it grew during the rebuild): %s\n", id)
	}
	return st.res.Text(b.String())
}
