// Package openpath is on the Detach allow-list: "open in" starts the user's
// application detached (INV-M5-17).
package openpath

import "internal/world/subprocess"

// Open is a detached start the allow-list admits.
var Open = subprocess.Spec{Argv: []string{"editor"}, Launch: subprocess.Launch{Reason: "fixture"}, Detach: true}
