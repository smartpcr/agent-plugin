package web

import (
	"regexp"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The catalogue keys of one form issue, each taking the field's path first, and
// the separator between issues.
const (
	msgFormIssueRequired  ui.MsgKey = "web.form.issue.required"
	msgFormIssueUnknown   ui.MsgKey = "web.form.issue.unknown"
	msgFormIssueType      ui.MsgKey = "web.form.issue.type"
	msgFormIssueEnum      ui.MsgKey = "web.form.issue.enum"
	msgFormIssueTooShort  ui.MsgKey = "web.form.issue.too-short"
	msgFormIssueTooLong   ui.MsgKey = "web.form.issue.too-long"
	msgFormIssueTooSmall  ui.MsgKey = "web.form.issue.too-small"
	msgFormIssueTooLarge  ui.MsgKey = "web.form.issue.too-large"
	msgFormIssueAbove     ui.MsgKey = "web.form.issue.above"
	msgFormIssueBelow     ui.MsgKey = "web.form.issue.below"
	msgFormIssuePattern   ui.MsgKey = "web.form.issue.pattern"
	msgFormIssueOther     ui.MsgKey = "web.form.issue.other"
	msgFormIssueSeparator ui.MsgKey = "web.form.issue.separator"
)

// issueKinds reads a schema issue's English message (internal/schema's
// validator) as a catalogue key and the parameters after the path; the first
// match wins. A message no pattern reads is msgFormIssueOther, so no English
// explanation reaches the answer.
var issueKinds = []struct {
	re  *regexp.Regexp
	key ui.MsgKey
}{
	{regexp.MustCompile(`^is required$`), msgFormIssueRequired},
	{regexp.MustCompile(`^is not a known field$`), msgFormIssueUnknown},
	{regexp.MustCompile(`^(?:must be [a-z]+(?: or [a-z]+)*, not [a-z]+|is not a number)$`), msgFormIssueType},
	{regexp.MustCompile(`^must be one of (.+)$`), msgFormIssueEnum},
	{regexp.MustCompile(`^must be at least (\d+) characters$`), msgFormIssueTooShort},
	{regexp.MustCompile(`^must be at most (\d+) characters$`), msgFormIssueTooLong},
	{regexp.MustCompile(`^must be at least (\S+)$`), msgFormIssueTooSmall},
	{regexp.MustCompile(`^must be at most (\S+)$`), msgFormIssueTooLarge},
	{regexp.MustCompile(`^must be above (\S+)$`), msgFormIssueAbove},
	{regexp.MustCompile(`^must be below (\S+)$`), msgFormIssueBelow},
	{regexp.MustCompile(`^must match `), msgFormIssuePattern},
}

// localIssues is issues in lang: each issue's path and its explanation, joined by
// the catalogue's separator.
func localIssues(r ui.Req, issues schema.Issues) string {
	parts := make([]string, len(issues))
	for i, is := range issues {
		path := is.Path
		if path == "" {
			path = "/"
		}
		key, args := msgFormIssueOther, []any{path}
		for _, k := range issueKinds {
			if m := k.re.FindStringSubmatch(is.Message); m != nil {
				key = k.key
				for _, a := range m[1:] {
					args = append(args, a)
				}
				break
			}
		}
		parts[i] = r.T(key, args...)
	}
	return strings.Join(parts, text(r.Lang, msgFormIssueSeparator, "; "))
}

func issueKeys() []ui.MsgKey {
	return []ui.MsgKey{msgFormIssueRequired, msgFormIssueUnknown, msgFormIssueType, msgFormIssueEnum,
		msgFormIssueTooShort, msgFormIssueTooLong, msgFormIssueTooSmall, msgFormIssueTooLarge,
		msgFormIssueAbove, msgFormIssueBelow, msgFormIssuePattern, msgFormIssueOther, msgFormIssueSeparator}
}
