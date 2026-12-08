package authsign

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	thumb = "0123456789abcdef0123456789ABCDEF01234567"
	tool  = `C:\sdk\signtool.exe`
)

// fake answers the certificate-store and signature scripts with store and sig,
// records every argv and fails a signtool run whose verb is in fail.
type fake struct {
	store, sig string
	fail       []string
	calls      [][]string
}

func (f *fake) run(_ context.Context, argv, _ []string) (string, error) {
	f.calls = append(f.calls, argv)
	if argv[0] != tool {
		if strings.Contains(argv[len(argv)-1], "Get-AuthenticodeSignature") {
			return f.sig, nil
		}
		return f.store, nil
	}
	if slices.Contains(f.fail, argv[1]) {
		return "", errors.New("SignTool Error")
	}
	return "", nil
}

func opts(env string, f *fake) Options {
	return Options{Getenv: func(k string) string {
		if k == ThumbprintEnv {
			return env
		}
		return ""
	}, Tool: tool, Run: f.run, GOOS: "windows"}
}

var goodStore = strings.ToUpper(thumb) + "|True|1.3.6.1.5.5.7.3.3|CN=dsh test"

func TestBadInputsFailBeforeAnythingRuns(t *testing.T) {
	for name, env := range map[string]string{"unset": "", "short": "abc", "not hex": strings.Repeat("g", 40)} {
		f := &fake{store: goodStore}
		o := opts(env, f)
		_, perr := Preflight(t.Context(), o)
		serr := Sign(t.Context(), o, `C:\x\dsh.exe`)
		_, verr := Verify(t.Context(), o, `C:\x\dsh.exe`)
		for _, err := range []error{perr, serr, verr} {
			if err == nil || !strings.Contains(err.Error(), ThumbprintEnv) {
				t.Errorf("%s: error %v does not name %s", name, err, ThumbprintEnv)
			}
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: ran %v before the inputs were valid", name, f.calls)
		}
	}
	f := &fake{store: goodStore}
	o := opts(thumb, f)
	o.GOOS = "linux"
	if _, err := Preflight(t.Context(), o); err == nil || len(f.calls) != 0 {
		t.Errorf("off Windows: err %v, calls %v", err, f.calls)
	}
}

func TestPreflightChecksTheCertificate(t *testing.T) {
	for store, want := range map[string]string{
		"missing": "no certificate",
		strings.ToUpper(thumb) + "|False|1.3.6.1.5.5.7.3.3|CN=dsh test": "no private key",
		strings.ToUpper(thumb) + "|True|1.3.6.1.5.5.7.3.1|CN=dsh test":  "not for code signing",
		"garbage": "unexpected",
	} {
		f := &fake{store: store}
		if _, err := Preflight(t.Context(), opts(thumb, f)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("store %q: err %v, want %q", store, err, want)
		}
		if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err == nil {
			t.Errorf("store %q: Sign signed", store)
		}
		for _, c := range f.calls {
			if c[0] == tool {
				t.Errorf("store %q: ran signtool %v", store, c)
			}
		}
	}
	c, err := Preflight(t.Context(), opts(thumb, &fake{store: goodStore}))
	if err != nil || c.Subject != "CN=dsh test" || c.Thumbprint != strings.ToUpper(thumb) {
		t.Fatalf("Preflight = %+v, %v", c, err)
	}
}

func TestSignIsUntimestamped(t *testing.T) {
	f := &fake{store: goodStore}
	if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err != nil {
		t.Fatal(err)
	}
	want := []string{tool, "sign", "/sha1", strings.ToUpper(thumb), "/fd", "sha256", `C:\x\dsh.exe`}
	if last := f.calls[len(f.calls)-1]; !slices.Equal(last, want) {
		t.Fatalf("sign argv %q, want %q", last, want)
	}
	for _, c := range f.calls {
		for _, a := range c {
			if strings.EqualFold(a, "/tr") || strings.EqualFold(a, "/t") || strings.EqualFold(a, "/td") {
				t.Errorf("argv %q timestamps", c)
			}
		}
	}
	f.fail = []string{"sign"}
	if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err == nil {
		t.Error("a failing signtool sign signed")
	}
}

func TestVerifyNeedsBothChecks(t *testing.T) {
	good := "Valid|" + strings.ToUpper(thumb) + "|CN=dsh test"
	f := &fake{sig: good}
	c, err := Verify(t.Context(), opts(thumb, f), `C:\x\dsh.exe`)
	if err != nil || c.Subject != "CN=dsh test" {
		t.Fatalf("Verify = %+v, %v", c, err)
	}
	if want := []string{tool, "verify", "/pa", `C:\x\dsh.exe`}; !slices.Equal(f.calls[0], want) {
		t.Errorf("verify argv %q, want %q", f.calls[0], want)
	}
	for sig, want := range map[string]string{
		"NotSigned||":                                    "not Valid",
		"HashMismatch|" + thumb + "|CN=x":                "not Valid",
		"Valid|" + strings.Repeat("A", 40) + "|CN=other": "not the " + ThumbprintEnv,
		"Valid": "unexpected",
	} {
		if _, err := Verify(t.Context(), opts(thumb, &fake{sig: sig}), `C:\x\dsh.exe`); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("signature %q: err %v, want %q", sig, err, want)
		}
	}
	f = &fake{sig: good, fail: []string{"verify"}}
	if _, err := Verify(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err == nil || !strings.Contains(err.Error(), "/pa") {
		t.Errorf("signtool verify refused, Verify = %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("Get-AuthenticodeSignature ran after signtool refused: %v", f.calls)
	}
}
