package browser

import (
	"slices"
	"testing"

	"github.com/chromedp/cdproto/network"
)

// Each request keeps the loader of the document load it belongs to, so a
// caller can tell a replaced document's unanswered requests from the current
// document's; a request sent with no loader keeps an empty one.
func TestRecordKeepsTheLoaderOfEachRequest(t *testing.T) {
	b := newBrowser()
	b.record(&network.EventRequestWillBeSent{RequestID: "L1", LoaderID: "L1", Type: network.ResourceTypeDocument, Request: &network.Request{Method: "GET", URL: "http://x/a"}})
	b.record(&network.EventRequestWillBeSent{RequestID: "2", LoaderID: "L1", Type: network.ResourceTypeOther, Request: &network.Request{Method: "GET", URL: "http://x/icon.png"}})
	b.record(&network.EventRequestWillBeSent{RequestID: "L3", LoaderID: "L3", Type: network.ResourceTypeDocument, Request: &network.Request{Method: "GET", URL: "http://x/b"}})
	b.record(&network.EventRequestWillBeSent{RequestID: "4", Request: &network.Request{Method: "GET", URL: "http://x/c"}})

	got := b.Evidence().Requests
	want := []Request{
		{Method: "GET", URL: "http://x/a", Type: "Document", Loader: "L1"},
		{Method: "GET", URL: "http://x/icon.png", Type: "Other", Loader: "L1"},
		{Method: "GET", URL: "http://x/b", Type: "Document", Loader: "L3"},
		{Method: "GET", URL: "http://x/c"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requests = %+v, want %+v", got, want)
	}
}
