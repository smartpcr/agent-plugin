package cli

// dsh import upstream (DH-D-STORE-10, DH-D-CLI-8, C178): the one-way import of
// upstream format-4 sessions. It reads the upstream directory through
// session/upstreamimport, which reaches the store only through the export
// importer, one transaction per session after the session's attachments
// (INV-M5-4). A dry run translates every file and lists what it would import and
// what it refuses through the read-only admin tree, so it writes nothing to the
// home.

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upstreamimport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func importCommand() *command {
	return &command{
		spec: cmdline.Spec{Name: "dsh import", Summary: "Import sessions written by another program"},
		children: []*command{{
			spec: cmdline.Spec{Name: "dsh import upstream", Summary: "Import the format-4 sessions of an upstream directory",
				Description: "Translates every session under <dir> whole: a file of a format other than 4,\n" +
					"or with an event, field or attachment the translation does not map, is refused\n" +
					"whole and writes nothing. Each other session is stored, unheld, with its\n" +
					"attachments first and its events in one transaction. A session an earlier\n" +
					"import of <dir> stored is listed as already imported and left as it is, so the\n" +
					"command can be run again to resume or to add new sessions; a session whose id\n" +
					"the home holds otherwise is refused. A refusal exits non-zero with its reason,\n" +
					"after the other sessions are stored. --dry-run lists the imports and the\n" +
					"refusals the files alone decide, writes nothing to the home, and exits as the\n" +
					"import of them would.",
				Options: []cmdline.Option{{Name: "dry-run", Kind: cmdline.Bool, Help: "List what would be imported and refused, writing nothing"}, jsonOption()},
				Args:    cmdline.Args{Name: "dir", Help: "The upstream sessions directory", Min: 1, Max: 1},
				Examples: []cmdline.Example{{Command: "dsh import upstream ~/.upstream/sessions --dry-run"},
					{Command: "dsh import upstream ~/.upstream/sessions --json"}}},
			run:    runImportUpstream,
			access: adminWrite,
		}, importChatCommand()},
	}
}

// importUpstreamDoc is the JSON form of `dsh import upstream --json`.
type importUpstreamDoc struct {
	Root     string                   `json:"root"`
	DryRun   bool                     `json:"dryRun"`
	Sessions []upstreamimport.Session `json:"sessions"`
	// Existing are the sessions an earlier import stored, left as they are; a
	// dry run, which reads no database, lists none.
	Existing []upstreamimport.Session `json:"alreadyImported"`
	Refusals []upstreamimport.Refusal `json:"refusals"`
}

func runImportUpstream(st *state, v *cmdline.Values) error {
	root := v.Args()[0]
	if !filepath.IsAbs(root) {
		root = filepath.Join(st.env.Request.Cwd, root)
	}
	dry := v.Bool("dry-run")
	reg := event.Default()
	var doc importUpstreamDoc
	var runErr error
	if dry {
		// A dry run changes nothing, so it runs in the read-only tree, which
		// prepares no home and opens no database (as dsh store rebuild --verify).
		st.access = adminRead
		t, err := st.openAdmin()
		if err != nil {
			return err
		}
		defer t.close(st.env.Stderr)
		plan, err := upstreamimport.Scan(st.ctx, root, reg)
		if err != nil {
			return err
		}
		doc = importUpstreamDoc{Root: root, DryRun: true, Sessions: plan.Sessions, Existing: []upstreamimport.Session{}, Refusals: plan.Refusals}
	} else {
		plan, err := upstreamimport.Scan(st.ctx, root, reg)
		if err != nil {
			return err
		}
		t, s, err := st.openStore()
		if err != nil {
			return err
		}
		defer t.close(st.env.Stderr)
		dst, ok := s.(upstreamimport.Target)
		if !ok {
			return fmt.Errorf("the home's session store (%T) imports no export file", s)
		}
		blobs, err := blob.New(home.New(t.state.Data.Home))
		if err != nil {
			return err
		}
		res, err := upstreamimport.Run(st.ctx, plan, reg, blobs, dst)
		runErr = storeErr(err)
		doc = importUpstreamDoc{Root: root, Sessions: res.Imported, Existing: res.Existing, Refusals: res.Refusals}
	}
	if err := writeImportUpstream(st, doc); err != nil {
		return err
	}
	fail := runErr
	if fail == nil && len(doc.Refusals) > 0 {
		fail = refusedErr(doc)
	}
	if fail == nil {
		return nil
	}
	if st.res.JSON() {
		// The result already lists what was imported and refused: the failure
		// goes to standard error only, so standard output stays one JSON value.
		fmt.Fprintf(st.res.Diag(), "dsh import upstream: %s\n", fail.Error())
		return output.Exit(output.Status(fail))
	}
	return fail
}

// refusedErr is the failure of an import that refused files: the first
// refusal's reason, and how many files were refused.
func refusedErr(doc importUpstreamDoc) error {
	first := doc.Refusals[0]
	if len(doc.Refusals) == 1 {
		return first.Err()
	}
	return herr.Newf(first.Reason, "%d files refused, the first %s: %s", len(doc.Refusals), first.File, first.Message)
}

func writeImportUpstream(st *state, doc importUpstreamDoc) error {
	if st.res.JSON() {
		return st.res.Value(doc)
	}
	var b strings.Builder
	verb := "imported"
	if doc.DryRun {
		verb = "would import"
	}
	for _, s := range doc.Sessions {
		fmt.Fprintf(&b, "%s %s (%d events, %d attachments) from %s", verb, s.ID, s.Events, s.Blobs, s.File)
		if s.Unlinked != "" {
			fmt.Fprintf(&b, "; parent %s is not imported with it, so the link is dropped", s.Unlinked)
		}
		b.WriteString("\n")
	}
	for _, s := range doc.Existing {
		fmt.Fprintf(&b, "already imported %s from %s\n", s.ID, s.File)
	}
	for _, r := range doc.Refusals {
		fmt.Fprintf(&b, "refused %s: %s: %s\n", r.File, r.Reason, r.Message)
	}
	if b.Len() == 0 {
		fmt.Fprintf(&b, "no upstream session under %s\n", doc.Root)
	}
	return st.res.Text(b.String())
}
