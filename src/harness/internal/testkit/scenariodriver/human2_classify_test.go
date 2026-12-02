//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// human2-classify prints ClassifyHuman2Answer's verdict on each refusal of the
// contract table and on an accepted answer, with lang en; a missing body file or
// bad flags exit 2 with a message on stderr.
func TestHuman2ClassifyPrintsTheContractVerdict(t *testing.T) {
	dir := t.TempDir()
	cases := append(human2RefusalCases(), human2RefusalCase{name: "accepted", status: http.StatusNoContent})
	for i, c := range cases {
		path := filepath.Join(dir, strconv.Itoa(i)+".body")
		if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code := Main([]string{"human2-classify", "--status", strconv.Itoa(c.status), "--body-file", path}, &stdout, &stderr); code != ExitOK {
			t.Fatalf("%s: exit %d, stderr %q", c.name, code, stderr.String())
		}
		var got struct {
			Status int    `json:"status"`
			Code   string `json:"code"`
			Detail string `json:"detail"`
			Lang   string `json:"lang"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("%s: stdout %q: %v", c.name, stdout.String(), err)
		}
		want := ClassifyHuman2Answer(c.status, c.body)
		if got.Status != want.Status || got.Code != want.Code || got.Detail != want.Detail || got.Lang != "en" {
			t.Errorf("%s: printed %+v, want %+v with lang en", c.name, got, want)
		}
		if got.Code != c.want {
			t.Errorf("%s: code %q, want %q", c.name, got.Code, c.want)
		}
	}
	for name, args := range map[string][]string{
		"missing body file": {"--status", "403", "--body-file", filepath.Join(dir, "absent")},
		"no status":         {"--body-file", filepath.Join(dir, "0.body")},
		"no body file":      {"--status", "403"},
		"bad status":        {"--status", "x", "--body-file", filepath.Join(dir, "0.body")},
		"extra argument":    {"--status", "403", "--body-file", filepath.Join(dir, "0.body"), "more"},
	} {
		var stdout, stderr bytes.Buffer
		if code := Main(append([]string{"human2-classify"}, args...), &stdout, &stderr); code != ExitUsage || stderr.Len() == 0 || stdout.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 2 with a message on stderr only", name, code, stdout.String(), stderr.String())
		}
	}
}
