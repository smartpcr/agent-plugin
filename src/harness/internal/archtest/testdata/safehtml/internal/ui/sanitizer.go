package ui

// FromSanitizer stands in for the real one: the owner may define it, and its
// conversion is allowed, but only internal/ui/render may call it (rule 1).
func FromSanitizer(b []byte) SafeHTML { return SafeHTML{s: string(b)} }

// Unsanitized is an owner shortcut around the sanitizer.
func Unsanitized(s string) SafeHTML {
	return FromSanitizer([]byte(s)) // seeded: a FromSanitizer call inside internal/ui itself
}
