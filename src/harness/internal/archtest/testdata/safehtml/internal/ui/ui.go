// Package ui is the owner: its conversion is allowed.
package ui

import "html/template"

type SafeHTML struct{ s string }

func (h SafeHTML) HTML() template.HTML { return template.HTML(h.s) }
