// Package ui is the seeded violation of rule 9: a product package importing chromedp.
package ui

import "github.com/chromedp/chromedp"

// Driver leaks the browser driver into the product.
const Driver = chromedp.Driver
