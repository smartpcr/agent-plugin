package browser

import (
	"slices"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/inspector"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
)

// The recorder tests feed record the events the browser would send; they
// need no browser (M3-C-15). browser_chromium_test.go drives a real one.

func TestRecordKeepsEventsInOrder(t *testing.T) {
	b := newBrowser()
	b.record(&runtime.EventConsoleAPICalled{Type: runtime.ConsoleAPICalledTypeLog,
		Args: []*runtime.RemoteObject{{Type: runtime.RemoteObjectTypeString, Value: []byte(`"ignored"`)}}})
	b.record(&runtime.EventConsoleAPICalled{Type: runtime.ConsoleAPICalledTypeError,
		Args: []*runtime.RemoteObject{
			{Type: runtime.RemoteObjectTypeString, Value: []byte(`"first"`)},
			{Type: runtime.RemoteObjectTypeNumber, Value: []byte(`2`)},
		}})
	b.record(&runtime.EventBindingCalled{Name: cspBinding, Payload: `{"directive":"script-src-elem","blocked":"inline"}`})
	b.record(&runtime.EventBindingCalled{Name: "someoneElse", Payload: `not json`})
	b.record(&runtime.EventExceptionThrown{ExceptionDetails: &runtime.ExceptionDetails{Text: "Uncaught", URL: "http://x/a.js", LineNumber: 3}})
	b.record(&cdplog.EventEntryAdded{Entry: &cdplog.Entry{Level: cdplog.EntryLevelError, Source: cdplog.EntrySourceNetwork, Text: "404", URL: "http://x/m.js"}})
	b.record(&cdplog.EventEntryAdded{Entry: &cdplog.Entry{Level: cdplog.EntryLevelWarning, Text: "ignored"}})
	b.record(&runtime.EventBindingCalled{Name: cspBinding, Payload: `{"directive":"img-src","blocked":"http://y/i.png"}`})

	ev := b.Evidence()
	want := []string{"error: first 2", "exception: Uncaught at http://x/a.js:3", "error (network): 404 at http://x/m.js:0"}
	if strings.Join(ev.ConsoleErrors, "|") != strings.Join(want, "|") {
		t.Fatalf("console errors = %q, want %q", ev.ConsoleErrors, want)
	}
	if len(ev.Violations) != 2 || ev.Violations[0].Directive != "script-src-elem" || ev.Violations[1].Directive != "img-src" {
		t.Fatalf("violations = %+v, want script-src-elem then img-src", ev.Violations)
	}
	if err := b.Err(); err != nil {
		t.Fatalf("Err = %v, want nil", err)
	}
}

func TestRecordKeepsEachRedirectHopsStatus(t *testing.T) {
	b := newBrowser()
	id := network.RequestID("1")
	b.record(&network.EventRequestWillBeSent{RequestID: id, Request: &network.Request{Method: "GET", URL: "http://x/r1"}})
	b.record(&network.EventRequestWillBeSent{RequestID: id, Request: &network.Request{Method: "GET", URL: "http://x/r2"},
		RedirectResponse: &network.Response{Status: 302}})
	b.record(&network.EventRequestWillBeSent{RequestID: id, Request: &network.Request{Method: "GET", URL: "http://x/page"},
		RedirectResponse: &network.Response{Status: 301}})
	b.record(&network.EventResponseReceived{RequestID: id, Response: &network.Response{Status: 200}})
	b.record(&network.EventRequestWillBeSent{RequestID: "2", Request: &network.Request{Method: "GET", URL: "http://x/gone.js"}})
	b.record(&network.EventLoadingFailed{RequestID: "2", ErrorText: "net::ERR_FAILED"})

	got := b.Evidence().Requests
	want := []Request{
		{Method: "GET", URL: "http://x/r1", Status: 302},
		{Method: "GET", URL: "http://x/r2", Status: 301},
		{Method: "GET", URL: "http://x/page", Status: 200},
		{Method: "GET", URL: "http://x/gone.js", Failed: "net::ERR_FAILED"},
	}
	if len(got) != len(want) {
		t.Fatalf("requests = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestRecordKeepsTheStatusOfACorsRefusedResponse(t *testing.T) {
	b := newBrowser()
	// The wire status arrives before the failure...
	b.record(&network.EventRequestWillBeSent{RequestID: "1", Request: &network.Request{Method: "GET", URL: "http://h/a"}})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "1", StatusCode: 403})
	b.record(&network.EventLoadingFailed{RequestID: "1", ErrorText: "net::ERR_FAILED"})
	// ...or after it.
	b.record(&network.EventRequestWillBeSent{RequestID: "2", Request: &network.Request{Method: "POST", URL: "http://h/b"}})
	b.record(&network.EventLoadingFailed{RequestID: "2", ErrorText: "net::ERR_FAILED"})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "2", StatusCode: 401})
	// A redirect hop's wire status is not the refused hop's.
	b.record(&network.EventRequestWillBeSent{RequestID: "3", Request: &network.Request{Method: "GET", URL: "http://h/r"}})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "3", StatusCode: 303})
	b.record(&network.EventRequestWillBeSent{RequestID: "3", Request: &network.Request{Method: "GET", URL: "http://o/c"},
		RedirectResponse: &network.Response{Status: 303}})
	b.record(&network.EventLoadingFailed{RequestID: "3", ErrorText: "net::ERR_CONNECTION_REFUSED"})
	// A delivered response keeps responseReceived's status.
	b.record(&network.EventRequestWillBeSent{RequestID: "4", Request: &network.Request{Method: "GET", URL: "http://h/d"}})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "4", StatusCode: 304})
	b.record(&network.EventResponseReceived{RequestID: "4", Response: &network.Response{Status: 200}})

	got := b.Evidence().Requests
	want := []Request{
		{Method: "GET", URL: "http://h/a", Status: 403, Failed: "net::ERR_FAILED"},
		{Method: "POST", URL: "http://h/b", Status: 401, Failed: "net::ERR_FAILED"},
		{Method: "GET", URL: "http://h/r", Status: 303},
		{Method: "GET", URL: "http://o/c", Failed: "net::ERR_CONNECTION_REFUSED"},
		{Method: "GET", URL: "http://h/d", Status: 200},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requests = %+v, want %+v", got, want)
	}
}

// A redirect's extra-info may come after the next hop started (CDP's
// redirectHasExtraInfo): each one belongs to its own hop, in hop order.
func TestRecordMatchesDelayedRedirectExtraInfoToItsHop(t *testing.T) {
	b := newBrowser()
	// A -> 303 -> B; A's extra-info comes late, then B fails, then B's comes.
	b.record(&network.EventRequestWillBeSent{RequestID: "1", Request: &network.Request{Method: "GET", URL: "http://h/a"}})
	b.record(&network.EventRequestWillBeSent{RequestID: "1", Request: &network.Request{Method: "GET", URL: "http://h/b"},
		RedirectResponse: &network.Response{Status: 303}, RedirectHasExtraInfo: true})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "1", StatusCode: 303})
	b.record(&network.EventLoadingFailed{RequestID: "1", ErrorText: "net::ERR_FAILED"})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "1", StatusCode: 403})
	// C -> 302 (no extra-info) -> D; D's extra-info, after D failed, is D's.
	b.record(&network.EventRequestWillBeSent{RequestID: "2", Request: &network.Request{Method: "GET", URL: "http://h/c"}})
	b.record(&network.EventRequestWillBeSent{RequestID: "2", Request: &network.Request{Method: "GET", URL: "http://h/d"},
		RedirectResponse: &network.Response{Status: 302}})
	b.record(&network.EventLoadingFailed{RequestID: "2", ErrorText: "net::ERR_FAILED"})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "2", StatusCode: 401})
	// E -> 307 -> F -> 308 -> G, both redirects' extra-info late, G refused.
	b.record(&network.EventRequestWillBeSent{RequestID: "3", Request: &network.Request{Method: "POST", URL: "http://h/e"}})
	b.record(&network.EventRequestWillBeSent{RequestID: "3", Request: &network.Request{Method: "POST", URL: "http://h/f"},
		RedirectResponse: &network.Response{Status: 307}, RedirectHasExtraInfo: true})
	b.record(&network.EventRequestWillBeSent{RequestID: "3", Request: &network.Request{Method: "POST", URL: "http://h/g"},
		RedirectResponse: &network.Response{Status: 308}, RedirectHasExtraInfo: true})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "3", StatusCode: 307})
	b.record(&network.EventLoadingFailed{RequestID: "3", ErrorText: "net::ERR_FAILED"})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "3", StatusCode: 308})
	b.record(&network.EventResponseReceivedExtraInfo{RequestID: "3", StatusCode: 403})

	got := b.Evidence().Requests
	want := []Request{
		{Method: "GET", URL: "http://h/a", Status: 303},
		{Method: "GET", URL: "http://h/b", Status: 403, Failed: "net::ERR_FAILED"},
		{Method: "GET", URL: "http://h/c", Status: 302},
		{Method: "GET", URL: "http://h/d", Status: 401, Failed: "net::ERR_FAILED"},
		{Method: "POST", URL: "http://h/e", Status: 307},
		{Method: "POST", URL: "http://h/f", Status: 308},
		{Method: "POST", URL: "http://h/g", Status: 403, Failed: "net::ERR_FAILED"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requests = %+v, want %+v", got, want)
	}
}

func TestRecordKeepsTypeProtocolAndStreamMessages(t *testing.T) {
	b := newBrowser()
	b.record(&network.EventRequestWillBeSent{RequestID: "1", LoaderID: "L1", Type: network.ResourceTypeEventSource, Request: &network.Request{Method: "GET", URL: "http://x/live"}})
	b.record(&network.EventResponseReceived{RequestID: "1", Response: &network.Response{Status: 200, Protocol: "h2", MimeType: "text/event-stream"}})
	b.record(&network.EventEventSourceMessageReceived{RequestID: "1", EventName: "session", EventID: "s1:4"})
	b.record(&network.EventEventSourceMessageReceived{RequestID: "9", EventName: "message"})

	ev := b.Evidence()
	want := Request{Method: "GET", URL: "http://x/live", Status: 200, Type: "EventSource", Protocol: "h2", MIME: "text/event-stream", Loader: "L1"}
	if len(ev.Requests) != 1 || ev.Requests[0] != want {
		t.Errorf("requests = %+v, want [%+v]", ev.Requests, want)
	}
	wantMsgs := []Message{{URL: "http://x/live", Event: "session", ID: "s1:4"}, {Event: "message"}}
	if !slices.Equal(ev.Messages, wantMsgs) {
		t.Errorf("messages = %+v, want %+v", ev.Messages, wantMsgs)
	}
}

func TestRecordingFaultsMakeTheEvidenceIncomplete(t *testing.T) {
	b := newBrowser()
	b.record(&runtime.EventBindingCalled{Name: cspBinding, Payload: `{"directive":`})
	b.record(&inspector.EventTargetCrashed{})
	b.record(&inspector.EventDetached{Reason: "target_closed"})
	ev := b.Evidence()
	if len(ev.Faults) != 3 {
		t.Fatalf("faults = %q, want 3", ev.Faults)
	}
	err := b.Err()
	if err == nil || !strings.Contains(err.Error(), "did not decode") || !strings.Contains(err.Error(), "crashed") || !strings.Contains(err.Error(), "target_closed") {
		t.Fatalf("Err = %v, want the decode, crash and detach faults", err)
	}

	closing := newBrowser()
	closing.closing = true
	closing.record(&inspector.EventDetached{Reason: "target_closed"})
	if err := closing.Err(); err != nil {
		t.Fatalf("a detach during Close is a fault: %v", err)
	}
}

func TestEvidenceIsACopy(t *testing.T) {
	b := newBrowser()
	b.record(&runtime.EventConsoleAPICalled{Type: runtime.ConsoleAPICalledTypeError,
		Args: []*runtime.RemoteObject{{Type: runtime.RemoteObjectTypeString, Value: []byte(`"kept"`)}}})
	b.record(&runtime.EventBindingCalled{Name: cspBinding, Payload: `{"directive":"script-src"}`})
	b.record(&network.EventRequestWillBeSent{RequestID: "1", Request: &network.Request{URL: "http://x/"}})
	b.record(&inspector.EventTargetCrashed{})

	ev := b.Evidence()
	ev.ConsoleErrors[0], ev.Violations[0].Directive, ev.Requests[0].URL, ev.Faults[0] = "x", "x", "x", "x"
	_ = append(ev.ConsoleErrors[:0], "y")

	again := b.Evidence()
	if again.ConsoleErrors[0] != "error: kept" || again.Violations[0].Directive != "script-src" ||
		again.Requests[0].URL != "http://x/" || again.Faults[0] != "the page crashed" {
		t.Fatalf("mutating Evidence changed the record: %+v", again)
	}
}
