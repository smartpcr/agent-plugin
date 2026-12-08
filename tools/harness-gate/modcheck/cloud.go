package modcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// LibsDir is the repository directory of the library justification records
// (docs/harness/libs/<module>.md), relative to the repository root.
const LibsDir = "docs/harness/libs"

// CloudVendor is one cloud platform whose credential and signing modules the model
// providers may import (M5 Stage 4.1, DH-ADR-PIAI-3): the build tag that alone may
// link them (D-M5-3), the justification record under LibsDir that must name each of
// its modules before any go.mod requires one (M5-C-3), and the module path prefixes
// that belong to the platform.
type CloudVendor struct {
	Name     string
	Tag      string
	Doc      string
	Prefixes []string
}

// CloudVendors is the registry of cloud platforms, in the order of the build tags.
// golang.org/x/oauth2 counts as Google's: its only planned use is application-default
// credentials, and a later use elsewhere updates this registry and its record together.
var CloudVendors = []CloudVendor{
	{Name: "AWS", Tag: "dsh_bedrock", Doc: "aws-sdk-go-v2.md", Prefixes: []string{"github.com/aws"}},
	{Name: "Google", Tag: "dsh_vertex", Doc: "golang-oauth2-google.md", Prefixes: []string{
		"cloud.google.com", "google.golang.org/api", "github.com/googleapis", "golang.org/x/oauth2",
	}},
	{Name: "Azure", Tag: "dsh_azure", Doc: "azure-sdk-for-go-azidentity.md", Prefixes: []string{"github.com/Azure", "github.com/AzureAD"}},
}

// CloudVendorOf returns the vendor a module or package path belongs to: the path is
// one of its prefixes or lies below one ("github.com/aws" holds
// "github.com/aws/smithy-go" but not "github.com/awslabs/x").
func CloudVendorOf(path string) (CloudVendor, bool) {
	for _, v := range CloudVendors {
		for _, p := range v.Prefixes {
			if path == p || strings.HasPrefix(path, p+"/") {
				return v, true
			}
		}
	}
	return CloudVendor{}, false
}

// ChoiceSection and ChoiceHeader locate a record's chosen-module table: the first
// table under ChoiceSection whose header row starts with ChoiceHeader.
const (
	ChoiceSection = "## 5. Go choice"
	ChoiceHeader  = "| Module | Version |"
)

// ChosenModules returns the module paths of a record's chosen-module table: the
// backticked first cell of each row. A module the record names anywhere else (an
// alternative in the option table, a usage note) is not chosen. It fails when the
// record has no such table, or a row's first cell is not one backticked path.
func ChosenModules(doc string) (map[string]bool, error) {
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	start := slices.Index(lines, ChoiceSection)
	if start < 0 {
		return nil, fmt.Errorf("has no %q section", ChoiceSection)
	}
	var header int
	for header = start + 1; header < len(lines); header++ {
		if strings.HasPrefix(lines[header], "## ") {
			header = len(lines)
		} else if strings.HasPrefix(lines[header], ChoiceHeader) {
			break
		}
	}
	if header+1 >= len(lines) {
		return nil, fmt.Errorf("has no %q table under %q", ChoiceHeader, ChoiceSection)
	}
	chosen := map[string]bool{}
	for _, row := range lines[header+2:] {
		if !strings.HasPrefix(row, "|") {
			break
		}
		cell := strings.TrimSpace(strings.Split(row, "|")[1])
		path, ok := strings.CutPrefix(cell, "`")
		if path, ok = strings.CutSuffix(path, "`"); !ok || path == "" || strings.ContainsAny(path, "` ") {
			return nil, fmt.Errorf("has a chosen-module row %q that does not start with one backticked module path", row)
		}
		chosen[path] = true
	}
	if len(chosen) == 0 {
		return nil, fmt.Errorf("has an empty %q table under %q", ChoiceHeader, ChoiceSection)
	}
	return chosen, nil
}

// CheckCloudJustifications fails when a product or test module under src/ requires a
// cloud module (direct or indirect) that is not a row of its vendor's chosen-module
// table (ChosenModules), or whose record is missing or has no such table (M5-C-3: the
// justification precedes the import). A module the record mentions only as a rejected
// alternative fails. libs is LibsDir of the checkout; it is read only when a cloud
// module is required. The tools modules are not checked: they build the repository
// and are never linked into a shipped binary (hugo and goreleaser require cloud
// modules of their own).
func CheckCloudJustifications(repo Repo, libs fs.FS) error {
	type record struct {
		chosen map[string]bool
		err    error
	}
	docs := map[string]record{}
	var errs []error
	for _, group := range []map[string][]byte{repo.Mods, repo.Tests} {
		var dirs []string
		for dir := range group {
			dirs = append(dirs, dir)
		}
		slices.Sort(dirs)
		for _, dir := range dirs {
			file, err := Parse(dir+"/go.mod", group[dir])
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, d := range file.All("require") {
				path, _, _ := strings.Cut(d.Args, " ")
				vendor, ok := CloudVendorOf(path)
				if !ok {
					continue
				}
				rec, seen := docs[vendor.Doc]
				if !seen {
					data, err := fs.ReadFile(libs, vendor.Doc)
					switch {
					case errors.Is(err, fs.ErrNotExist):
						rec.err = errors.New("does not exist")
					case err != nil:
						return err
					default:
						rec.chosen, rec.err = ChosenModules(string(data))
					}
					docs[vendor.Doc] = rec
				}
				switch {
				case rec.err != nil:
					errs = append(errs, fmt.Errorf("%s: %s is a %s cloud module and %s/%s %v (M5-C-3)", d, path, vendor.Name, LibsDir, vendor.Doc, rec.err))
				case !rec.chosen[path]:
					errs = append(errs, fmt.Errorf("%s: %s is a %s cloud module that the %q table of %s/%s does not choose (M5-C-3)", d, path, vendor.Name, ChoiceSection, LibsDir, vendor.Doc))
				}
			}
		}
	}
	return errors.Join(errs...)
}
