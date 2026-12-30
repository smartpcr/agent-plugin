//go:build scenario

package scenarios

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestFrontNamesTheProgramOfARequest keeps DH-E-XFORGE-3 from passing when dsh asks a
// code host itself: a request of this process, as dsh would send one, is reported with
// its host, tunnelled or not, and one of Git's is not.
func TestFrontNamesTheProgramOfARequest(t *testing.T) {
	var reached atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		http.Error(w, "no way out", http.StatusBadGateway)
	}))
	t.Cleanup(upstream.Close)
	front := newXFFront(t, upstream.URL)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	gitCmd := exec.CommandContext(t.Context(), "git", "ls-remote", "https://gitlab.com/x/y.git")
	gitCmd.Dir, gitCmd.Env = t.TempDir(), append(os.Environ(), "HTTPS_PROXY="+front.addr, "https_proxy="+front.addr, "NO_PROXY=", "no_proxy=", "GIT_TERMINAL_PROMPT=0")
	if out, err := gitCmd.CombinedOutput(); err == nil {
		t.Fatalf("git reached gitlab.com past the proxy: %s", out)
	}
	asked := front.since(0)
	if len(asked) == 0 || slices.ContainsFunc(asked, func(r xfRequester) bool { return !strings.HasPrefix(r.program, "git") || r.host != "gitlab.com" }) {
		t.Fatalf("git's request is attributed to %+v", asked)
	}
	if direct := xfDirect(asked, self); len(direct) != 0 {
		t.Errorf("git's request counts as the program's own: %q", direct)
	}

	proxy, err := url.Parse(front.addr)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
	for _, u := range []string{"https://api.github.com/user", "https://gitlab.com/api/v4/user", "http://github.com/", "https://example.com/"} {
		if resp, err := client.Get(u); err == nil {
			_ = resp.Body.Close()
		}
	}
	own := xfDirect(front.since(len(asked)), self)
	want := []string{"api.github.com", "gitlab.com", "github.com"}
	if len(own) != len(want) {
		t.Fatalf("the program's own requests are %q, want one to each of %q", own, want)
	}
	for i, host := range want {
		if !strings.HasPrefix(own[i], host+" by ") {
			t.Errorf("request %d is %s, want one to %s", i, own[i], host)
		}
	}
	if n := int(reached.Load()); n != len(asked)+4 {
		t.Errorf("%d requests reached the proxy behind the front, want all %d", n, len(asked)+4)
	}
	if got := xfDirect([]xfRequester{{"", "github.com"}, {"gh", "api.github.com"}, {"dsh", "gitlab.com"}}, filepath.Join("bin", "dsh.exe")); len(got) != 2 {
		t.Errorf("reported %q, want the unknown program's request and dsh's", got)
	}
}

// TestGitTrustsTheProxysAuthority runs this system's Git with the configuration
// DH-E-XFORGE-3 gives a clone: it has to reach a server under that authority and to
// refuse one under another.
func TestGitTrustsTheProxysAuthority(t *testing.T) {
	if got := xfGitTrust("linux", "/ca.pem"); len(got) != 1 || got["http.sslCAInfo"] != "/ca.pem" {
		t.Errorf("on Linux Git is given %v, want the authority and its own TLS library", got)
	}
	if got := xfGitTrust("windows", "/ca.pem"); len(got) != 2 || got["http.sslBackend"] != "openssl" || got["http.sslCAInfo"] != "/ca.pem" {
		t.Errorf("on Windows Git is given %v, want the authority and openssl", got)
	}

	var reached atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000" + "004995dcfa3633004da0049d3d0fa03f80589cbcaf31 refs/heads/main\x00symref=HEAD\n0000"))
	}))
	t.Cleanup(server.Close)
	authority := func(raw []byte) string {
		file := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	ask := func(ca string) (string, error) {
		dir := t.TempDir()
		git(t, dir, "init", "-q")
		for k, v := range xfGitTrust(runtime.GOOS, ca) {
			git(t, dir, "config", k, v)
		}
		cmd := exec.CommandContext(t.Context(), "git", "-C", dir, "ls-remote", server.URL+"/x/y.git")
		cmd.Env = append(os.Environ(), "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := ask(authority(server.Certificate().Raw)); err != nil || !strings.Contains(out, "refs/heads/main") {
		t.Errorf("Git under the server's authority: %v\n%s", err, out)
	}
	before := reached.Load()
	if out, err := ask(authority(xfOtherAuthority(t))); err == nil || reached.Load() != before {
		t.Errorf("Git took the server under another authority: %v\n%s", err, out)
	}
}

// xfOtherAuthority is a fresh self-signed authority, in DER.
func xfOtherAuthority(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	raw, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
