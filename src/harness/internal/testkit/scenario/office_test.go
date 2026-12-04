package scenario

import (
	"strings"
	"testing"
)

// TestCheckLibreOffice accepts a release at or above the product's minimum and
// refuses one below it and output that names no LibreOffice release.
func TestCheckLibreOffice(t *testing.T) {
	for _, tc := range []struct {
		out, want string
	}{
		{out: "LibreOffice 24.2.0.3 420(Build:3)"},
		{out: "LibreOffice 7.0.0.3 8061b3e9204bef6b321a21033174034a5e2ea88e"},
		{out: "LibreOfficeDev 7.6.1.0.0"},
		{out: "LibreOffice 6.4.7.2 40(Build:2)", want: "below the minimum"},
		{out: "OpenOffice 4.1.15", want: "no LibreOffice release"},
	} {
		err := CheckLibreOffice(tc.out)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("CheckLibreOffice(%q) = %v, want %q", tc.out, err, tc.want)
		}
	}
}
