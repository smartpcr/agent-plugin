package web

import (
	"net/http"
	"testing"
)

type createForm struct{ Title string }

type otherForm struct{ Seq int }

// FormAs answers the decoded form as the route's declared pointer type.
func TestFormAsMatch(t *testing.T) {
	f := &createForm{Title: "t"}
	rq := &Request{form: f, requestID: "req-1"}
	got, bad := FormAs[*createForm](rq)
	if bad != nil {
		t.Fatalf("FormAs = %+v, want no problem", bad)
	}
	if got != f {
		t.Errorf("FormAs = %p, want the decoded form %p", got, f)
	}
}

// A form of another type is a programming error answered as the pipeline's
// internal-error Problem carrying the request id, never a panic.
func TestFormAsMismatch(t *testing.T) {
	for name, form := range map[string]any{"other type": &otherForm{Seq: 1}, "no form": nil} {
		t.Run(name, func(t *testing.T) {
			rq := &Request{form: form, requestID: "req-2"}
			got, bad := FormAs[*createForm](rq)
			if got != nil {
				t.Errorf("FormAs value = %+v, want the zero value", got)
			}
			if bad == nil {
				t.Fatal("FormAs answered no problem for a mismatched form")
			}
			if bad.Status != http.StatusInternalServerError || bad.Code != CodeInternal || bad.RequestID != "req-2" {
				t.Errorf("FormAs problem = %+v, want status 500, code %q, request id req-2", bad, CodeInternal)
			}
		})
	}
}
