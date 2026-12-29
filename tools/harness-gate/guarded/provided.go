package guarded

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ProvidedService is an outside service of a batch: the run-time input that
// alone names it, the scenarios that need it, and the class of the account they
// run on, as their record rows name it.
type ProvidedService struct {
	Input   string
	IDs     []string
	Account string
	// Probe checks the service at the input's value before any scenario starts and
	// says what it saw; neither that nor its error holds the value. Nil: the
	// scenarios that need the service preflight it themselves.
	Probe func(ctx context.Context, value string) (string, error)
}

// probeDiscovery is Discover as a Probe.
func probeDiscovery(ctx context.Context, value string) (string, error) {
	_, err := Discover(ctx, http.DefaultClient, value)
	return "the discovery document loads", err
}

// HostedMCPInput names the hosted OAuth MCP service of the test account
// (harness:DSH-M5 e2e-scenarios.md "DH-S-52").
const HostedMCPInput = "DSH_HOSTED_OAUTH_MCP_URL"

// The listings of batch 52.14, as its scenarios log them.
const (
	ListPluginsBefore = "plugin dir before"
	ListPluginsAfter  = "plugin dir after"
	ListCopiesAfter   = "attached copies after"
	ListLinked        = "authorisations after link"
	ListUnlinked      = "authorisations after unlink"
)

// The inputs of batches 50.9 and 50.9u (harness:DSH-M5 e2e-scenarios.md "DH-S-50"):
// a directory of real upstream session files, the vendor's upload endpoint, the
// capturing proxy in front of it, the second machine's browser and the private
// test-key release feed.
const (
	UpstreamSessionsInput = "DSH_UPSTREAM_SESSIONS_DIR"
	VendorUploadInput     = "DSH_VENDOR_UPLOAD_URL"
	TLSProxyInput         = "DSH_TLS_PROXY_URL"
	SecondBrowserInput    = "DSH_SECOND_BROWSER_URL"
	UpdateFeedInput       = "DSH_UPDATE_FEED_URL"
)

// The listings of batches 50.9 and 50.9u, as their scenarios log them.
const (
	ListHomeBefore    = "home before import"
	ListHomeAfter     = "home after import"
	ListUploadsBefore = "uploads captured before consent"
	ListUploadsAfter  = "uploads captured after consent"
	ListBinaryBefore  = "binary sha256 before update"
	ListBinaryAfter   = "binary sha256 after update"
)

// ListVersions is the evidence line that names the external programs of a run,
// each as "<program> <version>": the Versions cell of its record row.
const ListVersions = "versions"

// AccountClass is the class of the account id runs on, never the account: the
// client's own sign-in, a provided test account, or none.
func (b Batch) AccountClass(id string) string {
	if _, ok := RoutePreflight[id]; ok {
		return "signed-in-route"
	}
	for _, svc := range b.Provided {
		if svc.Account != "" && slices.Contains(svc.IDs, id) {
			return svc.Account
		}
	}
	return "none"
}

// Unprovided splits run into what starts and, by service name, the IDs whose
// service nobody provided: its input is unset in lookup.
func (b Batch) Unprovided(run []string, lookup func(string) (string, bool)) (start []string, dropped map[string][]string) {
	start, dropped = slices.Clone(run), map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(b.Provided)) {
		svc := b.Provided[name]
		if v, _ := lookup(svc.Input); strings.TrimSpace(v) != "" {
			continue
		}
		for _, id := range svc.IDs {
			if i := slices.Index(start, id); i >= 0 {
				start = slices.Delete(start, i, i+1)
				dropped[name] = append(dropped[name], id)
			}
		}
	}
	return start, dropped
}

// MissingListings names the listings of id absent from lines, the evidence
// lines of a run ("<test>: <evidence>"); test is id's scenario test.
func (b Batch) MissingListings(id, test string, lines []string) []string {
	var missing []string
	for _, l := range b.Listings[id] {
		if !slices.ContainsFunc(lines, func(s string) bool { return strings.HasPrefix(s, test+": "+l+": ") }) {
			missing = append(missing, l)
		}
	}
	return missing
}

// discoveryTimeout bounds each discovery request.
const discoveryTimeout = 20 * time.Second

// Discover fetches the protected-resource document (RFC 9728) of the MCP
// server at raw and returns the address that served it. It sends no credential,
// and its errors name the document's place, never the address.
func Discover(ctx context.Context, client *http.Client, raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", errors.New("the service address is not an absolute URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return "", errors.New("the service address is not https")
	}
	if u.User != nil {
		return "", errors.New("the service address holds a credential")
	}
	base := u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"
	docs := []string{base}
	if p := strings.TrimRight(u.EscapedPath(), "/"); p != "" {
		docs = []string{base + p, base}
	}
	var errs []error
	for _, d := range docs {
		if err := discovered(ctx, client, d); err != nil {
			place := "the origin's discovery document"
			if d != base {
				place = "the server's own discovery document"
			}
			errs = append(errs, fmt.Errorf("%s: %w", place, err))
			continue
		}
		return d, nil
	}
	return "", errors.Join(errs...)
}

func discovered(ctx context.Context, client *http.Client, doc string) error {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doc, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		// The error's text can hold the address, so only its kind is told.
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return fmt.Errorf("the request failed (%T)", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %d", res.StatusCode)
	}
	var meta struct {
		Servers []string `json:"authorization_servers"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&meta); err != nil {
		return fmt.Errorf("not JSON: %w", err)
	}
	if len(meta.Servers) == 0 {
		return errors.New("names no authorization server")
	}
	return nil
}
