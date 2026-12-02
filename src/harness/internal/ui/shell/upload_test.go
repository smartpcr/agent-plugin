package shell_test

import (
	"html/template"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var plainForm = ui.Register[string]("shell_test/form", template.Must(ui.Template("shell_test.form").Parse(
	`{{define "shell_test/form"}}<form method="post" action="{{.}}" enctype="multipart/form-data"><input type="file" name="file" multiple></form>{{end}}`)))

// The upload control renders its limit, drop target, chip list and row labels
// as attributes in the request's language, around the plain form it is given
// unchanged, and its island loads the manifest's upload.js.
//
//dsh:test DH-T-UICORE-14
func TestUploadControlAttributes(t *testing.T) {
	f, err := plainForm.HTML(ui.Req{}, "/sessions/s1/uploads")
	if err != nil {
		t.Fatal(err)
	}
	form := f.String()
	u := shell.Upload{For: "composer", Chips: "#composer .composer-attachments", MaxBytes: 1 << 20, Form: f}
	for _, lang := range []string{"en", "zh"} {
		h, err := shell.UploadControl(ui.Req{Lang: lang}, u)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(h.String(), form) || !strings.HasPrefix(h.String(), `<dsh-upload data-island=""`) {
			t.Fatalf("%s: the control does not hold the plain form:\n%s", lang, h)
		}
		golden.Assert(t, "upload-"+lang, h.String())
	}
	is := shell.UploadIsland()
	if is.Tag != shell.UploadTag || is.Module.URL != assets.URL(assets.Upload) || is.Module.Integrity != assets.Integrity(assets.Upload) {
		t.Fatalf("upload island %+v", is)
	}
}
