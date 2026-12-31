package cli

// dsh import chat (DH-D-XINSPECT-7, C227): the import of a chat export of the
// vendor's website through x/chatimport. A dry run reads the home through the
// read-only admin tree, so it writes nothing.

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/chatimport"
)

func importChatCommand() *command {
	return &command{
		spec: cmdline.Spec{Name: "dsh import chat", Summary: "Import the conversations of a chat export of the vendor's website",
			Description: "Stores each conversation of the export, a ZIP or the directory it was extracted\n" +
				"to, as a session of a workspace that can be continued: the branch the website\n" +
				"shows, one turn per question, with its images. The newest 1,000 conversations\n" +
				"are taken. One an earlier import stored is left as it is, unless the website\n" +
				"changed it since. A conversation that cannot be imported is listed with its\n" +
				"reason and the next older one takes its place; an export of another version or\n" +
				"over a limit (512 MiB in all, 256 MiB a file) is refused whole. --dry-run lists\n" +
				"what would be imported and writes nothing; it does not check the workspace.",
			Options: []cmdline.Option{
				{Name: "workspace", Kind: cmdline.String, Value: "id", Help: "The workspace the sessions join; required without --dry-run"},
				{Name: "dry-run", Kind: cmdline.Bool, Help: "List what would be imported, writing nothing"},
				{Name: "copy", Kind: cmdline.Bool, Help: "Import conversations the home already holds once more"},
				jsonOption()},
			Args: cmdline.Args{Name: "export", Help: "The export's ZIP file or directory", Min: 1, Max: 1},
			Examples: []cmdline.Example{{Command: "dsh import chat export.zip --dry-run"},
				{Command: "dsh import chat export.zip --workspace ws_0123456789abcdef"}}},
		run:    runImportChat,
		access: adminWrite,
	}
}

// importChatDoc is the JSON form of `dsh import chat --json`.
type importChatDoc struct {
	Export string             `json:"export"`
	DryRun bool               `json:"dryRun"`
	Plan   *chatimport.Plan   `json:"plan,omitempty"`
	Result *chatimport.Result `json:"result,omitempty"`
}

func runImportChat(st *state, v *cmdline.Values) error {
	path := v.Args()[0]
	if !filepath.IsAbs(path) {
		path = filepath.Join(st.env.Request.Cwd, path)
	}
	o := chatimport.Options{Workspace: v.String("workspace"), Copy: v.Bool("copy")}
	doc := importChatDoc{Export: path, DryRun: v.Bool("dry-run")}
	if o.Workspace == "" && !doc.DryRun {
		return cmdline.Usagef("dsh import chat", "--workspace is required")
	}
	src, closeSrc, err := openExport(path)
	if err != nil {
		return err
	}
	defer closeSrc.Close()
	var fail error
	if doc.DryRun {
		plan, err := planChat(st, src, o)
		if err != nil {
			return err
		}
		doc.Plan = &plan
	} else {
		res, err := importChat(st, src, o)
		if res == nil {
			return err
		}
		doc.Result, fail = res, err
	}
	if err := writeImportChat(st, doc); err != nil {
		return err
	}
	if fail != nil && st.res.JSON() {
		// Standard output stays one JSON value.
		fmt.Fprintf(st.res.Diag(), "dsh import chat: %s\n", fail.Error())
		return output.Exit(output.Status(fail))
	}
	return fail
}

// openExport opens the export at path as the file system the importer reads.
func openExport(path string) (fs.FS, io.Closer, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, herr.Wrap(chatimport.ReasonBadArchive, err, "open the export")
	}
	if info.IsDir() {
		return os.DirFS(path), io.NopCloser(nil), nil
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, nil, herr.Wrap(chatimport.ReasonBadArchive, err, "open "+path)
	}
	return z, z, nil
}

func planChat(st *state, src fs.FS, o chatimport.Options) (chatimport.Plan, error) {
	st.access = adminRead
	t, s, err := st.inspect()
	if err != nil {
		return chatimport.Plan{}, err
	}
	defer st.closeInspect(t, s)
	var d chatimport.Deps
	if s != nil { // a home without a database holds no session
		d.Store = s
	}
	plan, err := chatimport.New(chatimport.Config{}, d).Plan(st.ctx, src, o)
	return plan, storeErr(err)
}

// importChat runs the import. The result is nil when the import did not start.
func importChat(st *state, src fs.FS, o chatimport.Options) (*chatimport.Result, error) {
	t, s, err := st.openStore()
	if err != nil {
		return nil, err
	}
	defer t.close(st.env.Stderr)
	dst, ok := s.(interface {
		chatimport.Store
		kv.DB
	})
	if !ok {
		return nil, fmt.Errorf("the home's session store (%T) imports no export file", s)
	}
	workspaces, err := workspace.Open(st.ctx, dst)
	if err != nil {
		return nil, storeErr(err)
	}
	blobs, err := blob.New(home.New(t.state.Data.Home))
	if err != nil {
		return nil, err
	}
	im := chatimport.New(chatimport.Config{}, chatimport.Deps{Store: dst, Blobs: blobs, Workspaces: workspaces})
	res, err := im.Run(st.ctx, src, o, nil)
	if err != nil && len(res.Sessions)+len(res.Skipped)+res.AlreadyImported == 0 {
		return nil, storeErr(err)
	}
	return &res, storeErr(err)
}

func writeImportChat(st *state, doc importChatDoc) error {
	if st.res.JSON() {
		return st.res.Value(doc)
	}
	var b strings.Builder
	var skipped []chatimport.Skip
	omitted := 0
	if p := doc.Plan; p != nil {
		skipped, omitted = p.Skipped, p.OmittedByLimit
		for _, c := range p.Conversations {
			if c.Status == chatimport.StatusImported {
				fmt.Fprintf(&b, "already imported %s\n", c.Conversation)
				continue
			}
			fmt.Fprintf(&b, "would import %s (%d events, %d images) %s\n", c.Conversation, c.Events, c.Images, c.Title)
		}
	}
	if r := doc.Result; r != nil {
		skipped, omitted = r.Skipped, r.OmittedByLimit
		for _, id := range r.Sessions {
			fmt.Fprintf(&b, "imported %s\n", id)
		}
		if r.AlreadyImported > 0 {
			fmt.Fprintf(&b, "%d conversations were already imported\n", r.AlreadyImported)
		}
	}
	for _, s := range skipped {
		fmt.Fprintf(&b, "skipped %q: %s: %s\n", s.Conversation, s.Reason, s.Message)
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "%d older conversations were left out\n", omitted)
	}
	if b.Len() == 0 {
		b.WriteString("the export holds no conversation\n")
	}
	return st.res.Text(b.String())
}
