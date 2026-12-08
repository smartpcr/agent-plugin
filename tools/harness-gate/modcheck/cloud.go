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

// CheckCloudJustifications fails when a product or test module under src/ requires a
// cloud module (direct or indirect) that its vendor's record in libs does not name in
// backticks, or whose record is missing (M5-C-3: the justification precedes the
// import). libs is LibsDir of the checkout; it is read only when a cloud module is
// required. The tools modules are not checked: they build the repository and are never
// linked into a shipped binary (hugo and goreleaser require cloud modules of their own).
func CheckCloudJustifications(repo Repo, libs fs.FS) error {
	docs := map[string]string{}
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
				doc, seen := docs[vendor.Doc]
				if !seen {
					data, err := fs.ReadFile(libs, vendor.Doc)
					if err != nil && !errors.Is(err, fs.ErrNotExist) {
						return err
					}
					doc = string(data)
					docs[vendor.Doc] = doc
				}
				switch {
				case doc == "":
					errs = append(errs, fmt.Errorf("%s: %s is a %s cloud module and %s/%s does not exist (M5-C-3)", d, path, vendor.Name, LibsDir, vendor.Doc))
				case !strings.Contains(doc, "`"+path+"`"):
					errs = append(errs, fmt.Errorf("%s: %s is a %s cloud module that %s/%s does not name (M5-C-3)", d, path, vendor.Name, LibsDir, vendor.Doc))
				}
			}
		}
	}
	return errors.Join(errs...)
}
