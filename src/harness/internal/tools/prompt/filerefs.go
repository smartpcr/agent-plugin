package prompt

// SectionFileReferences is the guidance on referring the user to files
// (DH-D-FS-10), registered by tool.present for a carrier that shows file links.
const SectionFileReferences = "file-references"

// fileLinkGuidance and fileCardGuidance are the section's text: the link
// sentences for every carrier that shows file links, the card sentences only
// when the carrier also shows cards and present is visible.
const (
	fileLinkGuidance = "When you mention a file in the workspace, write its path as a Markdown link, " +
		"for example [main.go](src/main.go) or [main.go:42](src/main.go#L42) for a line, so the user can open it. " +
		"Use a path relative to the working directory; do not put a link inside a code block."
	fileCardGuidance = " When you have produced a file the user asked for (a report, an image, a document), " +
		"call present with its path: the user then sees it as a card they can open or download, " +
		"even after it is later changed or deleted. Present only finished files, once each."
)

// FileReferences is the file-reference guidance: empty without links, the
// card sentences added only with cards.
func FileReferences(links, cards bool) string {
	if !links {
		return ""
	}
	if cards {
		return fileLinkGuidance + fileCardGuidance
	}
	return fileLinkGuidance
}
