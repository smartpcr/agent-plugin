package variants

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The build tags of the cloud model providers (M5 Stage 4.1, D-M5-3): each one alone
// links its platform's credential and signing modules (modcheck.CloudVendors). The
// default build and every release variant carry none of them.
const (
	TagBedrock = "dsh_bedrock"
	TagVertex  = "dsh_vertex"
	TagAzure   = "dsh_azure"
)

// CloudTags are the cloud build tags, in the order of modcheck.CloudVendors.
var CloudTags = []string{TagBedrock, TagVertex, TagAzure}

// Build is one build variant of cmd/dsh. Release marks the variant the release
// configurations build; it is the untagged one.
type Build struct {
	Name    string
	Tags    []string
	Release bool
}

// TagsFlag is the -tags flag of b ("-tags=" for the untagged build).
func (b Build) TagsFlag() string {
	return "-tags=" + strings.Join(b.Tags, ",")
}

// Builds are the build variants of cmd/dsh that the cross-compile gate compiles on
// every lane: the untagged default (the release), each cloud tag alone, and all three
// together.
var Builds = []Build{
	{Name: "default", Release: true},
	{Name: "bedrock", Tags: []string{TagBedrock}},
	{Name: "vertex", Tags: []string{TagVertex}},
	{Name: "azure", Tags: []string{TagAzure}},
	{Name: "cloud", Tags: CloudTags},
}

// ReleaseConfigs are the release configurations, relative to the repository root,
// whose builds must stay untagged.
var ReleaseConfigs = []string{".goreleaser.dsh.yaml", ".goreleaser.yaml"}

// CloudTagsIn returns the cloud tags in a comma-separated tag list, as recorded in a
// binary's "-tags" build setting.
func CloudTagsIn(tags string) []string {
	var out []string
	for _, t := range strings.Split(tags, ",") {
		if slices.Contains(CloudTags, strings.TrimSpace(t)) {
			out = append(out, strings.TrimSpace(t))
		}
	}
	return out
}

// tagsFlag matches the Go -tags flag as a token: a single leading hyphen after the
// line start, whitespace, a bracket, a comma, a quote or "=" (so "-tags=x", "[-tags, x]"
// and "GOFLAGS=-tags=x" match, but "--tags" and "skip-tags" do not).
var tagsFlag = regexp.MustCompile(`(^|[\s\[,'"=])-tags([=\s,\]'"]|$)`)

// CheckReleaseUntagged fails, naming each line, when the release configuration name
// sets build tags: a "tags:" key or a "-tags" flag outside a comment (D-M5-3: every
// release variant stays untagged).
func CheckReleaseUntagged(name string, data []byte) error {
	var errs []error
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for number := 1; scanner.Scan(); number++ {
		line := scanner.Text()
		if i := strings.Index(line, "#"); i >= 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			line = line[:i]
		}
		code := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if strings.HasPrefix(code, "tags:") || tagsFlag.MatchString(code) {
			errs = append(errs, fmt.Errorf("%s:%d: %s sets build tags; every release variant stays untagged (D-M5-3)", name, number, strings.TrimSpace(line)))
		}
	}
	if err := scanner.Err(); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}
	return errors.Join(errs...)
}
