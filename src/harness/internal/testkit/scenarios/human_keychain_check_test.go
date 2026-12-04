//go:build scenario

package scenarios

import "testing"

// DH-E-HUMAN-3 binds the protection it accepts to the leg: a desktop leg that
// fell back to the file store fails even though set warned, and only the Linux
// headless leg may report protection=file.
func TestHuman3ProtectionIsBoundToTheLeg(t *testing.T) {
	const warned, quiet = "warning: no keychain, stored in the file store", "stored TEST_KEY"
	for _, c := range []struct {
		name, leg, protection string
		items                 int
		setOut, fileWithK     string
		fail                  bool
	}{
		{"desktop keychain", "desktop", "keychain", 1, quiet, "", false},
		{"desktop fallback despite a warning", "desktop", "file", 0, warned, "", true},
		{"desktop fallback without a warning", "desktop", "file", 0, quiet, "", true},
		{"desktop keychain with two items", "desktop", "keychain", 2, quiet, "", true},
		{"desktop keychain and a file holding K", "desktop", "keychain", 1, quiet, "secrets/TEST_KEY", true},
		{"headless fallback that warned", "headless", "file", 0, warned, "", false},
		{"headless fallback without a warning", "headless", "file", 0, quiet, "", true},
		{"headless with a keychain", "headless", "keychain", 1, quiet, "", false},
	} {
		if errs := human3Protection(c.leg, c.protection, c.items, c.setOut, c.fileWithK); (len(errs) > 0) != c.fail {
			t.Errorf("%s: human3Protection = %q, want failure %v", c.name, errs, c.fail)
		}
	}
	for _, c := range []struct {
		goos, v string
		ok      bool
	}{
		{"windows", "desktop", true},
		{"linux", "desktop", true},
		{"linux", "headless", true},
		{"windows", "headless", false},
		{"linux", "", false},
		{"linux", "server", false},
	} {
		if _, err := human3Leg(c.goos, c.v); (err == nil) != c.ok {
			t.Errorf("human3Leg(%q, %q) = %v, want ok %v", c.goos, c.v, err, c.ok)
		}
	}
}
