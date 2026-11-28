package browser

import (
	"strings"
	"testing"

	"github.com/chromedp/cdproto/inspector"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
)

// The recorder tests feed record the events the browser would send; they
// need no browser (M3-C-15). browser_scenario_test.go drives a real one.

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
