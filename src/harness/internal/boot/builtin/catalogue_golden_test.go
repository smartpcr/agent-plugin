package builtin

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// cloudTagged names each build-tagged cloud route (DH-ADR-25) and the tag that
// adds it to the catalogue.
var cloudTagged = map[string]string{
	"llm.azure-entra": "dsh_azure",
	"llm.bedrock":     "dsh_bedrock",
	"llm.vertex":      "dsh_vertex",
}

// builtTags are the cloud tags of this test build; each tagged
// cloudtag_*_test.go file adds its own.
var builtTags []string

// signIn matches a component name or service that would be a model-vendor
// sign-in flow, a callback route or an account credential kind (INV-M5-11).
var signIn = regexp.MustCompile(`(?i)sign-?in|log-?in|callback|oauth|account|device-?code`)

// M5-TC-14 (INV-M5-6, INV-M5-11): the composed catalogue of this build is the
// default catalogue of testdata/catalogue.golden plus exactly the cloud routes
// of the tags it was built with, and no item is a sign-in flow, a callback
// route or an account credential kind. Run it untagged and under each of
// dsh_bedrock and dsh_vertex: every build renders the same golden.
func TestCatalogueGolden(t *testing.T) {
	c, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	families := map[string][]string{}
	var cloudGot, cloudWant []string
	hooks := map[string]bool{}
	for _, it := range extra {
		hooks[it.Name] = true
	}
	for _, it := range c.Items() {
		for _, s := range append([]string{it.Name}, it.Provides...) {
			if signIn.MatchString(s) {
				t.Errorf("%s: %q reads as a sign-in, callback or account credential (INV-M5-11)", it.Name, s)
			}
		}
		// A testhook build's own items (testhook*.go) are test seams, not part
		// of any shipped catalogue; they are checked above but not rendered.
		if hooks[it.Name] {
			continue
		}
		if _, ok := cloudTagged[it.Name]; ok {
			cloudGot = append(cloudGot, it.Name)
			continue
		}
		family, _, _ := strings.Cut(it.Name, ".")
		families[family] = append(families[family], it.Name)
	}
	for name, tag := range cloudTagged {
		if slices.Contains(builtTags, tag) {
			cloudWant = append(cloudWant, name)
		}
	}
	slices.Sort(cloudGot)
	slices.Sort(cloudWant)
	if !slices.Equal(cloudGot, cloudWant) {
		t.Errorf("cloud routes %v in a build tagged %v, want %v", cloudGot, builtTags, cloudWant)
	}

	var b strings.Builder
	b.WriteString("# default build: family: components\n")
	for _, f := range slices.Sorted(maps.Keys(families)) {
		slices.Sort(families[f])
		b.WriteString(f + ": " + strings.Join(families[f], " ") + "\n")
	}
	b.WriteString("# cloud routes: tag: component added to the default build\n")
	var tagged []string
	for name, tag := range cloudTagged {
		tagged = append(tagged, tag+": "+name)
	}
	slices.Sort(tagged)
	b.WriteString(strings.Join(tagged, "\n") + "\n")
	golden.Assert(t, "catalogue", b.String())
}
