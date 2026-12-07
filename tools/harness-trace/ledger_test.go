package main

import "testing"

// Only relative links between documents are checked: URLs, any URI with a
// scheme (mailto:, or an example such as dsh-session: quoted in a page) and
// autolinks are not documents of the tree; paths and anchors are.
func TestExternalTarget(t *testing.T) {
	for target, want := range map[string]bool{
		"https://example.com/x": true,
		"mailto:owner@example":  true,
		"dsh-session:…":         true,
		"dsh-attachment:a1":     true,
		"<https://example.com>": true,
		"areas/execution.md":    false,
		"../design.md#dh-o-1":   false,
		"#dh-d-exec-7":          false,
		"lexical.md":            false,
	} {
		if got := externalTarget(target); got != want {
			t.Errorf("externalTarget(%q) = %v, want %v", target, got, want)
		}
	}
}
