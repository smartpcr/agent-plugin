package web

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Each schema issue reads as its catalogued explanation with its path and
// parameters; a message no pattern reads is the generic one, never its English.
func TestLocalIssues(t *testing.T) {
	for _, c := range []struct {
		issues schema.Issues
		en, zh string
	}{
		{schema.Issues{{Path: "/n", Message: "must be integer, not string"}}, "/n: has the wrong type", "/n：类型错误"},
		{schema.Issues{{Path: "/k", Message: `must be one of ["a","b"]`}}, `/k: must be one of ["a","b"]`, `/k：必须是 ["a","b"] 之一`},
		{schema.Issues{{Path: "/t", Message: "must be at least 3 characters"}}, "/t: must be at least 3 characters", "/t：至少 3 个字符"},
		{schema.Issues{{Path: "/n", Message: "must be at most 9"}}, "/n: must be at most 9", "/n：不能大于 9"},
		{schema.Issues{{Path: "/n", Message: "must be above 0"}}, "/n: must be above 0", "/n：必须大于 0"},
		{schema.Issues{{Path: "/s", Message: "must match ^a+$"}}, "/s: does not have the expected form", "/s：格式不符合要求"},
		{schema.Issues{{Path: "", Message: "does not decode: boom"}}, "/: is not valid", "/：无效"},
		{schema.Issues{{Path: "/a", Message: "is required"}, {Path: "/b", Message: "is not a known field"}},
			"/a: is required; /b: is not a known field", "/a：必填；/b：不是已知字段"},
	} {
		if got := localIssues(ui.Req{Lang: "en"}, c.issues); got != c.en {
			t.Errorf("%v in en = %q, want %q", c.issues, got, c.en)
		}
		if got := localIssues(ui.Req{Lang: "zh"}, c.issues); got != c.zh {
			t.Errorf("%v in zh = %q, want %q", c.issues, got, c.zh)
		}
	}
}
