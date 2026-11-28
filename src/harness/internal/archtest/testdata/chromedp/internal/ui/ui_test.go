package ui

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// A seeded violation of rule 9 in a test file: tests are not exempt.
func TestDriver(t *testing.T) { _ = chromedp.Driver }
