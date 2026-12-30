package guarded

import (
	"maps"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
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

// batch509 is harness:DSH-M5 Stage 3.8's first batch: real upstream sessions
// imported into a scratch home, a vendor upload seen by a capturing proxy, and a
// second device following a session across an update. Step 50.9's updater scenario
// is batch509u.
var batch509 = Batch{
	Step: "50.9", Story: closure.M5Story, Stage: "DH-S-50",
	IDs:              []string{"DH-E-STORE-3", "DH-E-STORE-4", "DH-E-VIEW-4", "DH-E-WEBAPP-3"},
	Lanes:            []Lane{WSL},
	Environment:      "scratch homes, capturing proxy and second device",
	SecretScan:       true,
	OwnPreflights:    true,
	CredentialPolicy: []string{"DH-E-STORE-4"},
	Provided: map[string]ProvidedService{
		"upstream-sessions":      {Input: UpstreamSessionsInput, IDs: []string{"DH-E-STORE-3"}},
		"vendor-upload-endpoint": {Input: VendorUploadInput, IDs: []string{"DH-E-VIEW-4"}, Account: "opted-in vendor test account"},
		"tls-proxy":              {Input: TLSProxyInput, IDs: []string{"DH-E-VIEW-4"}},
		"second-machine-browser": {Input: SecondBrowserInput, IDs: []string{"DH-E-WEBAPP-3"}},
		"published-release":      {Input: UpdateFeedInput, IDs: []string{"DH-E-WEBAPP-3"}},
	},
	Listings: map[string][]string{
		"DH-E-STORE-3":  {ListHomeBefore, ListHomeAfter, ListVersions},
		"DH-E-VIEW-4":   {ListUploadsBefore, ListUploadsAfter, ListVersions},
		"DH-E-WEBAPP-3": {ListBinaryBefore, ListBinaryAfter, ListVersions},
	},
}

// batch509u is the updater third of step 50.9, on both lanes: WSL on the lane
// machine, Windows in the hosted updater2-windows job, which signs its candidates
// (P-32 (i)).
var batch509u = Batch{
	Key: "50.9u", Step: "50.9", Story: closure.M5Story, Stage: "DH-S-50",
	IDs:           []string{"DH-E-ELECTRONUPDATER-2"},
	Lanes:         []Lane{WSL, Windows},
	Environment:   "scratch home and private test-key feed of N and N+1",
	MacOS:         true,
	SecretScan:    true,
	OwnPreflights: true,
	Provided: map[string]ProvidedService{
		"published-release": {Input: UpdateFeedInput, IDs: []string{"DH-E-ELECTRONUPDATER-2"}},
	},
	Listings: map[string][]string{
		"DH-E-ELECTRONUPDATER-2": {ListBinaryBefore, ListBinaryAfter, ListVersions},
	},
}

// Missing names, for each ID of run that cannot start, every service it needs that
// nobody provided, sorted: the service's input is unset in lookup.
func (b Batch) Missing(run []string, lookup func(string) (string, bool)) map[string][]string {
	missing := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(b.Provided)) {
		svc := b.Provided[name]
		if v, _ := lookup(svc.Input); strings.TrimSpace(v) != "" {
			continue
		}
		for _, id := range svc.IDs {
			if slices.Contains(run, id) {
				missing[id] = append(missing[id], name)
			}
		}
	}
	return missing
}
