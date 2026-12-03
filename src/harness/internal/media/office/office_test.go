package office_test

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func TestReasonDeclarations(t *testing.T) {
	seen := map[herr.Reason]bool{}
	for _, r := range office.Reasons {
		if !r.Valid() || r.Domain() != "office" || seen[r] {
			t.Errorf("reason %q is not a unique office/<reason> code", r)
		}
		seen[r] = true
	}
	if len(seen) != 12 {
		t.Fatalf("%d reasons, want the 12 of document-browser-computer.md §6.2", len(seen))
	}
}

func TestFamilies(t *testing.T) {
	for f, want := range map[office.Format]office.Family{
		office.FormatDOCX: office.FamilyText, office.FormatRTF: office.FamilyText,
		office.FormatCSV: office.FamilySpreadsheet, office.FormatODS: office.FamilySpreadsheet,
		office.FormatPPT: office.FamilyPresentation, office.FormatPDF: office.FamilyNone,
		office.FormatPNG: office.FamilyNone, "exe": office.FamilyNone,
	} {
		if got := office.FamilyOf(f); got != want {
			t.Errorf("FamilyOf(%s) = %q, want %q", f, got, want)
		}
	}
	if (office.Status{State: office.StateTooOld}).Available() || !(office.Status{State: office.StateAvailable}).Available() {
		t.Fatal("Available disagrees with State")
	}
	if err := office.Unavailable("render", "a.pptx", office.Status{}); !strings.Contains(err.Error(), `cannot render "a.pptx": LibreOffice is not available on this machine.`) {
		t.Fatalf("Unavailable with no reason = %q", err)
	}
}

func TestUnavailableIsTheFixedText(t *testing.T) {
	err := office.Unavailable("convert", "docs/a.docx", office.Status{State: office.StateMissing, Reason: "was not found on this machine (searched soffice on PATH)"})
	want := `cannot convert "docs/a.docx": LibreOffice was not found on this machine (searched soffice on PATH). Tell the user that office tools need LibreOffice installed, or its path set in office.libreoffice.path; do not substitute another converter.`
	if herr.Kind(err) != office.ReasonUnavailable || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("Unavailable = %q (%s), want %q", err, herr.Kind(err), want)
	}
}
