package acceptance

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The Safari and macOS rows are pre-filled NotRunMacOS: the table says so, and a
// run on either lane records them so without ever probing them.
func TestS48MacOSRowsPrefilled(t *testing.T) {
	table := S48PreflightTable()
	for _, s := range []Service{ServiceSafari, ServiceMacOS} {
		if !strings.Contains(table, string(s)+" | - | ") || !strings.Contains(table, NotRunMacOS) {
			t.Errorf("table lacks the pre-filled %s row:\n%s", s, table)
		}
	}
	for _, lane := range Lanes {
		probed := map[Service]bool{}
		got, err := RunS48Preflights(context.Background(), lane, func(_ context.Context, s Service) error {
			probed[s] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range got {
			if r.Preflight.MacOS && (r.Result() != NotRunMacOS || probed[r.Preflight.Service]) {
				t.Errorf("lane %s: %s recorded %q (probed %v), want %q unprobed", lane, r.Preflight.Service, r.Result(), probed[r.Preflight.Service], NotRunMacOS)
			}
		}
	}
}

// Each lane probes its own machines, in order, and a failed preflight records
// "fail (preflight: <service>)" while later rows are still checked.
func TestRunS48Preflights(t *testing.T) {
	cases := []struct {
		lane string
		want []string
	}{
		{"wsl", []string{"linux-wsl | wsl | pass", "chromium | wsl | pass", "firefox | wsl | fail (preflight: firefox): DSH_FIREFOX is not set",
			"safari | - | " + NotRunMacOS, "macos-host | - | " + NotRunMacOS}},
		{"win", []string{"windows-host | win | pass", "chromium | win | pass", "firefox | win | fail (preflight: firefox): DSH_FIREFOX is not set",
			"clean-vm | win | pass", "safari | - | " + NotRunMacOS, "macos-host | - | " + NotRunMacOS}},
	}
	for _, c := range cases {
		t.Run(c.lane, func(t *testing.T) {
			got, err := RunS48Preflights(context.Background(), c.lane, func(_ context.Context, s Service) error {
				if s == ServiceFirefox {
					return errors.New("DSH_FIREFOX is not set")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, r := range got {
				lines = append(lines, r.String())
			}
			if strings.Join(lines, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("results\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
	if _, err := RunS48Preflights(context.Background(), "mac", nil); err == nil {
		t.Error("an unknown lane was accepted")
	}
}

func TestS48FirefoxProbe(t *testing.T) {
	for _, tc := range []struct {
		name, env, out, want string
	}{
		{name: "pinned firefox", env: "/opt/firefox/firefox", out: "Mozilla Firefox 128.0\n"},
		{name: "unset", want: FirefoxEnv + " is not set"},
		{name: "not firefox", env: "/opt/firefox/firefox", out: "Google Chrome 126\n", want: "printed no expected output"},
	} {
		p := S48Probe{fakeHost{
			path: map[string]string{"/opt/firefox/firefox": "/opt/firefox/firefox"},
			out:  map[string]string{"firefox": tc.out},
			env:  map[string]string{FirefoxEnv: tc.env},
		}.probe(nil)}
		err := p.Check(context.Background(), ServiceFirefox)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// Chromium is the Chrome pinned by BrowserEnv: with it unset, a Chrome on PATH
// (which Base, the DH-S-32 probe, would accept) never passes the row.
func TestS48ChromiumProbe(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		baseErr   error
		want      string
	}{
		{name: "pinned chrome", env: "/opt/chrome/chrome"},
		{name: "unset with a Chrome on PATH", want: BrowserEnv + " is not set"},
		{name: "pinned chrome fails its start", env: "/opt/chrome/chrome", baseErr: errors.New("headless start timed out"), want: "headless start timed out"},
	} {
		based := false
		base := func(_ context.Context, s Service) error {
			based = true
			if s != ServiceChromium {
				t.Errorf("%s: base asked for %s", tc.name, s)
			}
			return tc.baseErr
		}
		p := S48Probe{fakeHost{
			path: map[string]string{"google-chrome": "/usr/bin/google-chrome"},
			out:  map[string]string{"google-chrome": "Google Chrome 126.0.6478.126\n"},
			env:  map[string]string{BrowserEnv: tc.env},
		}.probe(base)}
		err := p.Check(context.Background(), ServiceChromium)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
		if wantBase := tc.env != ""; based != wantBase {
			t.Errorf("%s: base probed %v, want %v", tc.name, based, wantBase)
		}
	}
}

// The clean Windows VM must be Windows, have no go on its PATH and no ZONEINFO.
func TestS48CleanWindowsVMProbe(t *testing.T) {
	type answer struct {
		code int
		out  string
	}
	for _, tc := range []struct {
		name, alias string
		vm          map[string]answer // remote program -> its answer; absent is 127
		want        string
	}{
		{name: "clean", alias: "vm", vm: map[string]answer{"where.exe": {1, ""}, "cmd": {1, "Environment variable ZONEINFO not defined"}}},
		{name: "zone database set", alias: "vm", vm: map[string]answer{"where.exe": {1, ""}, "cmd": {0, `ZONEINFO=C:\zoneinfo.zip`}}, want: "has ZONEINFO set"},
		{name: "go present", alias: "vm", vm: map[string]answer{"where.exe": {0, `C:\Go\bin\go.exe`}}, want: "has go on its PATH"},
		{name: "linux VM", alias: "vm", vm: map[string]answer{"command": {1, ""}}, want: "needs its Windows clean VM"},
		{name: "set fails", alias: "vm", vm: map[string]answer{"where.exe": {1, ""}, "cmd": {sshExitFailed, ""}}, want: "`set ZONEINFO` exited 255"},
		{name: "no alias", want: CleanVMWinEnv + " is not set"},
	} {
		p := S48Probe{S39Probe{
			GOOS:     "linux", // the controller's own system does not pick the VM: DH-S-48 always needs the Windows one
			Getenv:   func(n string) string { return map[string]string{CleanVMWinEnv: tc.alias}[n] },
			LookPath: func(n string) (string, error) { return "/usr/bin/" + n, nil },
			Run: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
				a, ok := tc.vm[args[5]]
				if !ok {
					return nil, 127, nil
				}
				return []byte(a.out), a.code, nil
			},
		}}
		err := p.Check(context.Background(), ServiceCleanVM)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
	}
}
