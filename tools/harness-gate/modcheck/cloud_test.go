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
	wantFailure(t, err, "src/harness/go.mod:", "github.com/aws/aws-sdk-go-v2/service/s3", "aws-sdk-go-v2.md does not name", "M5-C-3")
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
