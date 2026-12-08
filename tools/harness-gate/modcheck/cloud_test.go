package modcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// committedLibs is LibsDir of the checkout.
func committedLibs() fstest.MapFS {
	out := fstest.MapFS{}
	for _, v := range CloudVendors {
		if data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(LibsDir), v.Doc)); err == nil {
			out[v.Doc] = &fstest.MapFile{Data: data}
		}
	}
	return out
}

// withCloudRequire is the fixture repository whose harness module adds path as an
// indirect require, as "go mod tidy" writes a dependency of a tagged package.
func withCloudRequire(path string) Repo {
	repo := fixtureRepo()
	repo.Mods["src/harness"] = []byte(fixtureHarness + "\nrequire " + path + " v1.0.0 // indirect\n")
	return repo
}

func TestCloudJustificationsCommittedFilesPass(t *testing.T) {
	if err := CheckCloudJustifications(committedRepo(t), os.DirFS(filepath.Join(repoRoot, filepath.FromSlash(LibsDir)))); err != nil {
		t.Fatal(err)
	}
}

// TestCloudRegistryRecordsExist: each registered vendor has its record, the record
// names its build tag, and the chosen modules of the record belong to the vendor.
func TestCloudRegistryRecordsExist(t *testing.T) {
	libs := committedLibs()
	chosen := map[string][]string{
		"AWS":    {"github.com/aws/aws-sdk-go-v2/config", "github.com/aws/aws-sdk-go-v2", "github.com/aws/smithy-go"},
		"Google": {"golang.org/x/oauth2", "cloud.google.com/go/compute/metadata"},
		"Azure":  {"github.com/Azure/azure-sdk-for-go/sdk/azidentity", "github.com/AzureAD/microsoft-authentication-library-for-go"},
	}
	for _, v := range CloudVendors {
		f, ok := libs[v.Doc]
		if !ok {
			t.Errorf("%s: %s/%s does not exist", v.Name, LibsDir, v.Doc)
			continue
		}
		if !strings.Contains(string(f.Data), "`"+v.Tag+"`") {
			t.Errorf("%s/%s does not name the build tag %s", LibsDir, v.Doc, v.Tag)
		}
		for _, m := range chosen[v.Name] {
			if got, ok := CloudVendorOf(m); !ok || got.Name != v.Name {
				t.Errorf("CloudVendorOf(%s) = %q, %v; want %s", m, got.Name, ok, v.Name)
			}
			if err := CheckCloudJustifications(withCloudRequire(m), libs); err != nil {
				t.Errorf("a require of %s, named by %s, fails: %v", m, v.Doc, err)
			}
		}
	}
}

func TestCloudJustificationsRejectUnnamedModule(t *testing.T) {
	err := CheckCloudJustifications(withCloudRequire("github.com/aws/aws-sdk-go-v2/service/s3"), committedLibs())
	wantFailure(t, err, "src/harness/go.mod:", "github.com/aws/aws-sdk-go-v2/service/s3", "aws-sdk-go-v2.md does not choose", "M5-C-3")
}

// TestCloudJustificationsRejectAlternative: a module the record names only as a
// rejected option (cloud.google.com/go/auth) or in its usage notes, not in its
// chosen-module table, is not approved.
//
//dsh:test DH-T-AWSSDK-3, DH-T-GOOGLEADC-3, DH-T-AZIDENTITY-3
func TestCloudJustificationsRejectAlternative(t *testing.T) {
	libs := committedLibs()
	doc := string(libs["golang-oauth2-google.md"].Data)
	if !strings.Contains(doc, "`cloud.google.com/go/auth`") {
		t.Fatal("golang-oauth2-google.md no longer names cloud.google.com/go/auth; pick another rejected alternative")
	}
	err := CheckCloudJustifications(withCloudRequire("cloud.google.com/go/auth"), libs)
	wantFailure(t, err, "cloud.google.com/go/auth", "golang-oauth2-google.md does not choose", "M5-C-3")

	// A usage table and an option table name modules too; only chosen rows count.
	doc = "## 2. How\n\n| Package | Why |\n|---|---|\n| `github.com/aws/x` | used |\n\n" +
		ChoiceSection + "\n\n" + ChoiceHeader + " Licence |\n|---|---|---|\n| `github.com/aws/y` | v1 | MIT |\n\n| Option |\n|---|\n| `github.com/aws/z` |\n"
	libs = fstest.MapFS{"aws-sdk-go-v2.md": {Data: []byte(doc)}}
	if err := CheckCloudJustifications(withCloudRequire("github.com/aws/y"), libs); err != nil {
		t.Errorf("chosen module rejected: %v", err)
	}
	for _, m := range []string{"github.com/aws/x", "github.com/aws/z"} {
		wantFailure(t, CheckCloudJustifications(withCloudRequire(m), libs), m, "does not choose")
	}
}

// TestChosenModulesRefusesAMalformedRecord: a record without the section, without the
// table under it, with an empty table or with a row that is not one backticked path
// approves nothing, and the check names why.
func TestChosenModulesRefusesAMalformedRecord(t *testing.T) {
	sep := "|---|---|\n"
	for name, tc := range map[string]struct{ doc, want string }{
		"no section":      {"# x\n" + ChoiceHeader + "\n" + sep + "| `a` | v1 |\n", "has no \"## 5. Go choice\" section"},
		"table elsewhere": {ChoiceSection + "\n\n## 6. Notes\n" + ChoiceHeader + "\n" + sep + "| `a` | v1 |\n", "has no \"| Module | Version |\" table"},
		"empty table":     {ChoiceSection + "\n" + ChoiceHeader + "\n" + sep + "\ntext\n", "has an empty"},
		"bare cell":       {ChoiceSection + "\n" + ChoiceHeader + "\n" + sep + "| a | v1 |\n", "does not start with one backticked module path"},
		"two paths":       {ChoiceSection + "\n" + ChoiceHeader + "\n" + sep + "| `a` `b` | v1 |\n", "does not start with one backticked module path"},
	} {
		if _, err := ChosenModules(tc.doc); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: ChosenModules = %v, want %q", name, err, tc.want)
		}
	}
	libs := fstest.MapFS{"aws-sdk-go-v2.md": {Data: []byte("# AWS\n`github.com/aws/y`\n")}}
	wantFailure(t, CheckCloudJustifications(withCloudRequire("github.com/aws/y"), libs), "aws-sdk-go-v2.md has no \"## 5. Go choice\" section", "M5-C-3")
	got, err := ChosenModules(strings.ReplaceAll(ChoiceSection+"\n"+ChoiceHeader+"\n"+sep+"| `a` | v1 |\n| `b/c` | v2 |\n", "\n", "\r\n"))
	if err != nil || len(got) != 2 || !got["a"] || !got["b/c"] {
		t.Errorf("ChosenModules over CRLF = %v, %v; want a and b/c", got, err)
	}
}

func TestCloudJustificationsRejectMissingRecord(t *testing.T) {
	err := CheckCloudJustifications(withCloudRequire("github.com/Azure/azure-sdk-for-go/sdk/azidentity"), fstest.MapFS{})
	wantFailure(t, err, "github.com/Azure/azure-sdk-for-go/sdk/azidentity", "azure-sdk-for-go-azidentity.md does not exist", "M5-C-3")
}

// TestCloudJustificationsScope: a test module is checked, a tools module is not, and
// no record is read when no cloud module is required.
func TestCloudJustificationsScope(t *testing.T) {
	repo := fixtureRepo()
	repo.Tests = map[string][]byte{"src/harness/test": []byte("module x\n\nrequire golang.org/x/oauth2 v0.38.0\n")}
	wantFailure(t, CheckCloudJustifications(repo, fstest.MapFS{}), "src/harness/test/go.mod:", "golang.org/x/oauth2")

	repo = fixtureRepo()
	repo.Tools = map[string][]byte{"tools/hugo": []byte("module x\n\nrequire cloud.google.com/go v0.123.0 // indirect\n")}
	if err := CheckCloudJustifications(repo, nil); err != nil {
		t.Fatalf("a tools module or a cloud-free repository was checked: %v", err)
	}
}

func TestCloudVendorOfIsPathBounded(t *testing.T) {
	for path, want := range map[string]string{
		"github.com/aws/smithy-go":                                        "AWS",
		"github.com/awslabs/amazon-ecr-credential-helper":                 "",
		"github.com/AzureAD/microsoft-authentication-library-for-go/apps": "Azure",
		"golang.org/x/oauth2/google":                                      "Google",
		"golang.org/x/oauth2x":                                            "",
		"google.golang.org/genproto/googleapis/rpc":                       "",
		"github.com/smartpcr/agent-plugin/src/harness":                    "",
	} {
		got, _ := CloudVendorOf(path)
		if got.Name != want {
			t.Errorf("CloudVendorOf(%s) = %q, want %q", path, got.Name, want)
		}
	}
}
