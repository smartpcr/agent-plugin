//go:build scenario

package scenarios

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret resolves the stored key back through the product's secret wrapper
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret/file opens the home's managed store and names its files
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret/keychain names the fake keychain seam and the store's keychain item
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the scratch home's secrets directory
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// providerRing reads the fake keychain a testhook dsh keeps in a directory
// (keychain.DirRing, which only testhook builds compile): one file per item,
// named by the hex of its service and account.
type providerRing struct{ dir string }

func (r providerRing) path(service, account string) string {
	return filepath.Join(r.dir, hex.EncodeToString([]byte(service+"\x00"+account)))
}

func (r providerRing) Get(service, account string) (string, error) {
	b, err := os.ReadFile(r.path(service, account))
	if errors.Is(err, fs.ErrNotExist) {
		return "", keychain.ErrNotFound
	}
	return string(b), err
}

func (r providerRing) Set(string, string, string) error { return errors.New("read only") }
func (r providerRing) Delete(string, string) error      { return errors.New("read only") }

var (
	providerVersion = regexp.MustCompile(`id="settings-providers"[^>]* data-version="([^"]+)"`)
	providerOutcome = regexp.MustCompile(`data-outcome="([a-z]+)"`)
	formField       = regexp.MustCompile(`name="([^"]+)" value="([^"]*)"`)
)

// TestSettingsProviderKeyThroughTheKeychain is the provider half of Stage 8.7
// (DH-D-UISET-4, C155 over C136; implementation-plan.md 43.4).
//
// Given dsh web, built with the testhook tag from this checkout, on a scratch
// fresh home whose secret store keeps its data key in a fake keychain
// directory, with no sharing configured,
// When the signed-in owner sets the model-request endpoint and switches model
// requests on with the Data sharing section's own forms, then adds a provider
// and saves its key through the settings page's provider routes,
// Then the settings layer holds the route with only the key's secret
// reference, no file of the home holds the key, the store's data key is the
// one keychain item, the key resolves back through the secret wrapper over
// that keychain, and no answer of the providers section carries it.
// Cleanup: the host stops and the scratch directories are removed.
func TestSettingsProviderKeyThroughTheKeychain(t *testing.T) {
	const key = "sk-scenario-provider-Wv93"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	// A short home: the control socket's path must fit a Unix socket address.
	root, err := os.MkdirTemp("", "dshp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dshHome, ring := filepath.Join(root, "home"), filepath.Join(root, "ring")
	layer := s19NoOpen + "- id: secrets\n  merge:\n    backend: keychain\n"
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + dshHome, keychain.TestHookEnv + "=" + ring}, dshBinary(t, "testhook"),
		"--home", dshHome, "--layer", writeLayer(t, layer), "web")
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	c := storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))

	var answers []string
	write := func(method, path string, form url.Values, version string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, c.origin+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-DSH-Token", c.token)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("If-Match", version)
		code, body := c.do(req, method+" "+path, "text/html")
		answers = append(answers, string(body))
		if code != http.StatusOK {
			t.Fatalf("%s %s answered %d:\n%s", method, path, code, body)
		}
		return string(body)
	}
	page := func() string {
		t.Helper()
		code, body := c.send(http.MethodGet, "/settings?section=providers", nil, "text/html")
		answers = append(answers, string(body))
		if code != http.StatusOK {
			t.Fatalf("the providers section answered %d:\n%s", code, body)
		}
		return string(body)
	}
	versionOf := func(body string) string {
		t.Helper()
		m := providerVersion.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("the providers section carries no settings version:\n%s", body)
		}
		return m[1]
	}
	outcomeOf := func(body string) string {
		if m := providerOutcome.FindStringSubmatch(body); m != nil {
			return m[1]
		}
		return ""
	}

	// Fresh home: model requests are off, so the page's add button is disabled; the
	// sharing section's endpoint field and switch, posted as they post, turn
	// them on (DH-D-UISET-3/4).
	if body := page(); !strings.Contains(body, `id="providers-consent" data-on="false"`) || !strings.Contains(body, `id="provider-add-save" disabled`) {
		t.Fatalf("a fresh home shows model requests on or lets a provider be added:\n%s", body)
	}
	submit := func(elem, value string) {
		t.Helper()
		code, body := c.send(http.MethodGet, "/settings?section=sharing", nil, "text/html")
		start := strings.Index(string(body), ` id="`+elem+`" hx-put="`)
		if code != http.StatusOK || start < 0 {
			t.Fatalf("the sharing section (%d) has no form %s:\n%s", code, elem, body)
		}
		part := string(body[start:])
		part = part[:strings.Index(part, "</form>")]
		fields := url.Values{}
		for _, m := range formField.FindAllStringSubmatch(part, -1) {
			fields.Set(m[1], html.UnescapeString(m[2]))
		}
		if value != "" {
			fields.Set("value", value)
		}
		var headers map[string]string
		action := regexp.MustCompile(`hx-put="([^"]+)"`).FindStringSubmatch(part)
		hm := regexp.MustCompile(`hx-headers="([^"]+)"`).FindStringSubmatch(part)
		if action == nil || hm == nil || json.Unmarshal([]byte(html.UnescapeString(hm[1])), &headers) != nil {
			t.Fatalf("form %s has no action or headers: %s", elem, part)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.origin+html.UnescapeString(action[1]), strings.NewReader(fields.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", c.origin)
		req.Header.Set("HX-Request", "true")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if code, b := c.do(req, elem, ""); code != http.StatusOK {
			t.Fatalf("%s answered %d:\n%s", elem, code, b)
		}
	}
	submit("sharing-model-request-endpoint-form", "http://127.0.0.1:9/v1")
	submit("sharing-model-request-switch", "")

	first := page()
	if !strings.Contains(first, `id="providers-consent" data-on="true"`) {
		t.Fatalf("model requests are not shown opted in:\n%s", first)
	}
	added := write(http.MethodPost, "/providers", url.Values{"name": {"llm.openai-chat"}, "id": {"work"},
		"baseURL": {"http://127.0.0.1:9/v1"}, "models": {"m-1\nm-2"}}, versionOf(first))
	if outcomeOf(added) != "saved" || !strings.Contains(added, `id="provider-work"`) {
		t.Fatalf("adding the provider was not saved:\n%s", added)
	}
	saved := write(http.MethodPut, "/providers/work/key", url.Values{"key": {key}, "rev": {secret.RevisionAbsent}}, versionOf(added))
	if outcomeOf(saved) != "saved" || !strings.Contains(saved, `data-provider="work" data-key="set"`) {
		t.Fatalf("saving the key was not saved:\n%s", saved)
	}
	edited := write(http.MethodPut, "/providers/work/models", url.Values{"models": {"m-3"}}, versionOf(saved))
	if outcomeOf(edited) != "saved" || !strings.Contains(edited, ">m-3</textarea>") {
		t.Fatalf("editing the models was not saved:\n%s", edited)
	}
	if body := page(); !strings.Contains(body, `data-provider="work" data-key="set"`) {
		t.Fatalf("a fresh page does not show the stored key:\n%s", body)
	}
	// The credential route describes it by presence and a masked preview.
	_, cred := c.send(http.MethodGet, "/api/credentials/work/api-key", nil, "application/json")
	if strings.Contains(string(cred), key) {
		t.Error("the credential route carries the stored key")
	}
	if !strings.Contains(string(cred), `"configured":true`) {
		t.Errorf("the credential route does not describe the key as configured: %s", cred)
	}

	// The settings hold the reference, no file of the home the key.
	ref := "secret://work/api-key"
	holders := 0
	err = filepath.WalkDir(dshHome, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil // a locked database file; the store files are read below
		}
		if strings.Contains(string(b), key) {
			t.Errorf("%s holds the plaintext key", p)
		}
		if strings.HasSuffix(p, ".yml") && strings.Contains(string(b), ref) {
			holders++
			if !strings.Contains(string(b), "name: llm.openai-chat") {
				t.Errorf("%s holds the reference without its route:\n%s", p, b)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if holders != 1 {
		t.Errorf("%d settings layers hold %s, want the writable one", holders, ref)
	}
	secrets := home.New(dshHome).Secrets()
	raw, err := os.ReadFile(filepath.Join(secrets, file.StoreFileName))
	if err != nil || strings.Contains(string(raw), key) {
		t.Fatalf("the managed store is missing or holds the plaintext key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(secrets, file.KeyFileName)); err == nil {
		t.Error("backend keychain left a store.key beside the store")
	}
	if items, _ := filepath.Glob(filepath.Join(ring, "*")); len(items) != 1 {
		t.Errorf("the fake keychain holds %d items, want the store's data key only", len(items))
	}

	// The key round-trips through the wrapper over the same keychain item.
	r, err := secret.Parse(ref)
	if err != nil {
		t.Fatal(err)
	}
	store := secret.NewStore(file.New(secrets, file.Options{Keys: keychain.Key(providerRing{ring}, secrets)}))
	v, _, err := store.Resolve(ctx, r)
	if err != nil || v.Reveal() != key {
		t.Fatalf("the stored key does not resolve back through the keychain: %v", err)
	}

	for _, a := range append(answers, html.UnescapeString(strings.Join(answers, "\n"))) {
		if strings.Contains(a, key) || strings.Contains(a, key[len(key)-4:]) {
			t.Fatal("an answer of the providers section carries the stored key")
		}
	}
}
