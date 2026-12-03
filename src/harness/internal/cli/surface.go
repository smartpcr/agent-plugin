package cli

// The published command surface (DH-D-CLI-7, INV-12, TC-26): `dsh help --all
// --json` prints every command of the tree with its usage, options, arguments and
// admin class, and internal/cli/testdata/cli/surface.golden holds it, so the
// binary and the published surface cannot drift apart.

import (
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
)

// Surface documents of `dsh help --all --json`; the field names are part of the
// contract.
type (
	SurfaceDocument struct {
		Commands []SurfaceCommand    `json:"commands"`
		Profiles []ProfileDoc        `json:"profiles"`
		Statuses []output.StatusInfo `json:"statuses"`
		Reserved []string            `json:"reserved"`
	}
	SurfaceCommand struct {
		CommandDoc
		// Args names the positional arguments; absent when the command takes none.
		Args *ArgsDoc `json:"args,omitempty"`
		// Admin is "read" or "write" for a command of the admin tree, absent otherwise.
		Admin string `json:"admin,omitempty"`
		// Group is true for a command that only routes to its children.
		Group bool `json:"group,omitempty"`
	}
	ArgsDoc struct {
		Name string `json:"name"`
		Help string `json:"help,omitempty"`
		Min  int    `json:"min"`
		// Max is -1 for any number.
		Max int `json:"max"`
	}
)

var accessNames = map[access]string{adminRead: "read", adminWrite: "write"}

func surfaceCommand(c *command) SurfaceCommand {
	spec := c.helpSpec()
	sc := SurfaceCommand{CommandDoc: commandDoc(spec, c.children), Admin: accessNames[c.access], Group: c.run == nil}
	if a := spec.Args; a.Name != "" {
		sc.Args = &ArgsDoc{Name: a.Name, Help: a.Help, Min: a.Min, Max: a.Max}
	}
	return sc
}

// SurfaceDoc is the published command surface of this build.
func SurfaceDoc() SurfaceDocument {
	ref := ReferenceDoc()
	doc := SurfaceDocument{Profiles: ref.Profiles, Statuses: ref.Statuses, Reserved: ref.Reserved}
	doc.Commands = append(doc.Commands, SurfaceCommand{CommandDoc: commandDoc(launcherSpec(), newTree().commands)})
	newTree().walk(func(c *command) { doc.Commands = append(doc.Commands, surfaceCommand(c)) })
	return doc
}

// surfaceText is the text form of `dsh help --all`: one line per command.
func surfaceText(doc SurfaceDocument) string {
	width := 0
	for _, c := range doc.Commands {
		width = max(width, len(c.Usage))
	}
	var b strings.Builder
	for _, c := range doc.Commands {
		line := fmt.Sprintf("%-*s  %s", width, c.Usage, c.Summary)
		if c.Admin != "" {
			line += " [admin " + c.Admin + "]"
		}
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	return b.String()
}

func runHelpAll(st *state, v *cmdline.Values) error {
	if len(v.Args()) > 0 {
		return cmdline.Usagef("dsh help", "--all takes no command")
	}
	doc := SurfaceDoc()
	if st.res.JSON() {
		return st.res.Value(doc)
	}
	return st.res.Text(surfaceText(doc))
}
