package variants

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
)

// TestCloudTagsMatchModcheck: the build tags are the registry's, in its order, so a
// vendor's record, its modules and its tag cannot drift apart.
func TestCloudTagsMatchModcheck(t *testing.T) {
	var want []string
	for _, v := range modcheck.CloudVendors {
		want = append(want, v.Tag)
	}
	if !slices.Equal(CloudTags, want) {
		t.Errorf("CloudTags = %q, modcheck.CloudVendors tags = %q", CloudTags, want)
	}
}

// TestBuildsReleaseOnlyUntagged: the one release variant is untagged, and every cloud
// tag is compiled alone and with the others.
func TestBuildsReleaseOnlyUntagged(t *testing.T) {
	alone := map[string]bool{}
	combined := false
	for _, b := range Builds {
		if b.Release != (len(b.Tags) == 0) {
			t.Errorf("build %s: Release = %v with tags %q; only the untagged build is the release", b.Name, b.Release, b.Tags)
		}
		if len(b.Tags) == 1 {
			alone[b.Tags[0]] = true
		}
		combined = combined || slices.Equal(b.Tags, CloudTags)
	}
	for _, tag := range CloudTags {
		if !alone[tag] {
			t.Errorf("no build compiles %s alone", tag)
		}
	}
	if !combined {
		t.Error("no build compiles every cloud tag together")
	}
	if got := Builds[0].TagsFlag(); got != "-tags=" {
		t.Errorf("default build flag = %q, want -tags=", got)
	}
	if got := (Build{Tags: CloudTags}).TagsFlag(); got != "-tags=dsh_bedrock,dsh_vertex,dsh_azure" {
		t.Errorf("cloud build flag = %q", got)
	}
}

func TestReleaseConfigsCommittedUntagged(t *testing.T) {
	for _, name := range ReleaseConfigs {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckReleaseUntagged(name, data); err != nil {
			t.Error(err)
		}
	}
}

func TestReleaseUntaggedRejectsTags(t *testing.T) {
	for _, tc := range []struct{ name, yaml string }{
		{"tags key", "builds:\n  - id: dsh\n    tags:\n      - dsh_bedrock\n"},
		{"flags", "builds:\n  - id: dsh\n    flags:\n      - -trimpath\n      - -tags=dsh_azure\n"},
		{"GOFLAGS", "builds:\n  - env:\n      - GOFLAGS=-tags=dsh_vertex\n"},
		{"flag list", "builds:\n  - flags: [-trimpath, -tags, dsh_azure]\n"},
		{"ldflags style", "builds:\n  - flags: -trimpath -tags dsh_bedrock\n"},
	} {
		if err := CheckReleaseUntagged("x.yaml", []byte(tc.yaml)); err == nil {
			t.Errorf("%s: passed, want a failure", tc.name)
		}
	}
	ok := "# a comment naming -tags\nbefore:\n  hooks:\n    - git describe --tags --abbrev=0\n    - git fetch --skip-tags\nchangelog:\n  ignore_tags:\n    - 'src/*' # not -tags\n"
	if err := CheckReleaseUntagged("x.yaml", []byte(ok)); err != nil {
		t.Errorf("comments and ignore_tags fail: %v", err)
	}
}

func TestCloudTagsIn(t *testing.T) {
	if got := CloudTagsIn("testhook, dsh_azure,netgo,dsh_bedrock"); !slices.Equal(got, []string{"dsh_azure", "dsh_bedrock"}) {
		t.Errorf("CloudTagsIn = %q", got)
	}
	if got := CloudTagsIn(""); got != nil {
		t.Errorf("CloudTagsIn(\"\") = %q, want none", got)
	}
}
