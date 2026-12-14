package computermcp

import (
	"encoding/json"
	"strconv"
)

// Cua Driver's tool and argument names (driver reference; upstream fixtures
// packages/experimental/computer-use-cua-driver-native/tests/fixtures/cua-driver.ts).
const (
	toolListApps    = "list_apps"
	toolListWindows = "list_windows"
	toolWindowState = "get_window_state"
	toolClick       = "click"
	toolTypeText    = "type_text"
	toolPressKey    = "press_key"
	toolHotkey      = "hotkey"
	toolScroll      = "scroll"
	toolPermissions = "check_permissions"

	argPID          = "pid"
	argWindow       = "window_id"
	argToken        = "element_token"
	argX            = "x"
	argY            = "y"
	argText         = "text"
	argKey          = "key"
	argKeys         = "keys"
	argDirection    = "direction"
	argAmount       = "amount"
	argDelivery     = "delivery_mode"
	argScreenshot   = "include_screenshot"
	argMaxElements  = "max_elements"
	argMaxDepth     = "max_depth"
	argMaxImageSide = "max_image_dimension"

	// background is the only delivery mode the adapter sends: the harness never
	// takes the user's foreground or pointer (DH-ADR-CUADRIVER-2 (f)).
	background = "background"
)

// MaxImageDimension is the longest side the driver is asked to render a window
// screenshot at: the attachment limit of a model image, so the point scale
// between the driver's image and the stored one is normally one.
const MaxImageDimension = 1568

// CuaDriver is the cua-driver recipe (DH-LIB-CUADRIVER, DH-D-XCUA-1): the
// external Cua Driver program over MCP on stdio, `cua-driver mcp` by default,
// tested with upstream's pin 0.28.0. Until DH-E-XCUA-1 is recorded against a
// real driver the recipe is unproven.
var CuaDriver = Recipe{
	Name: "cua-driver", Driver: "Cua Driver", Command: "cua-driver", Args: []string{"mcp"},
	TestedVersion: "0.28.0",
	Needs: map[Capability][]Need{
		CapApps:       {{Tool: toolListApps}},
		CapWindows:    {{Tool: toolListWindows, Args: []string{argPID}}},
		CapSnapshot:   {{Tool: toolWindowState, Args: []string{argPID, argWindow, argScreenshot, argMaxElements, argMaxDepth}}},
		CapScreenshot: {{Tool: toolWindowState, Args: []string{argPID, argWindow, argScreenshot, argMaxImageSide}}},
		CapClick:      {{Tool: toolClick, Args: []string{argPID, argWindow, argToken, argX, argY, argDelivery}}},
		// Typing at a point clicks it first: type_text takes no point.
		CapType: {{Tool: toolTypeText, Args: []string{argPID, argWindow, argToken, argText, argDelivery}},
			{Tool: toolClick, Args: []string{argPID, argWindow, argX, argY, argDelivery}}},
		CapKey: {{Tool: toolPressKey, Args: []string{argPID, argWindow, argKey, argDelivery}},
			{Tool: toolHotkey, Args: []string{argPID, argWindow, argKeys, argDelivery}}},
		CapScroll: {{Tool: toolScroll, Args: []string{argPID, argWindow, argToken, argX, argY, argDirection, argAmount, argDelivery}}},
	},
	Permissions:         toolPermissions,
	PermissionArgs:      json.RawMessage(`{"prompt":false}`),
	RequiredPermissions: []string{"accessibility", "screen_recording"},
}

// The result shapes the adapter reads from the driver's structured content (or
// its first text block, as JSON).
type (
	appRow struct {
		Name     string `json:"name"`
		PID      int    `json:"pid"`
		Running  bool   `json:"running"`
		BundleID string `json:"bundle_id"`
		Path     string `json:"path"`
	}
	windowRow struct {
		ID     json.Number `json:"window_id"`
		Title  string      `json:"title"`
		Width  int         `json:"width"`
		Height int         `json:"height"`
	}
	stateResult struct {
		Tree     string `json:"tree"`
		Elements []struct {
			Token string `json:"element_token"`
		} `json:"elements"`
		Truncated bool `json:"truncated"`
		Degraded  bool `json:"degraded"`
		Width     int  `json:"screenshot_width"`
		Height    int  `json:"screenshot_height"`
	}
)

// identity is a running application's stable identifier where the driver
// reports one, otherwise its process id: a grant on a process id ends when the
// application exits.
func (a appRow) identity() string {
	switch {
	case a.BundleID != "":
		return a.BundleID
	case a.Path != "":
		return a.Path
	}
	return strconv.Itoa(a.PID)
}

// direction is the driver's scroll direction and amount for one axis delta.
func direction(d int, neg, pos string) (string, int) {
	if d < 0 {
		return neg, -d
	}
	return pos, d
}
