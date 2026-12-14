package browsermcp

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
)

// playwright is the Playwright MCP recipe (libs/playwrightmcp.md). Its launch
// arguments are R1's, with the session's guard proxy, whose certificates the
// browser accepts (--ignore-https-errors; see proxy.tunnel), and <-loopback> as
// the bypass list so loopback hosts go through the proxy as well, whatever the
// inherited environment says. R2 removes every inherited PLAYWRIGHT_MCP_*
// variable. The tool names and the proxy option are
// read from the installed server by DH-E-XCUA-3.
var playwright = recipe{
	name:    "playwright",
	install: "Node >=18 and @playwright/mcp (the operator's own install; nothing is downloaded)",
	dropEnv: "PLAYWRIGHT_MCP_",
	args: func(c Config, proxy string) []string {
		a := []string{"--browser", "chromium", "--isolated"}
		if c.headless() {
			a = append(a, "--headless")
		}
		if c.ExecutablePath != "" {
			a = append(a, "--executable-path", c.ExecutablePath)
		}
		return append(a, "--proxy-server", proxy, "--proxy-bypass", "<-loopback>", "--ignore-https-errors")
	},
	dialect: dialect{
		navigate: func(url string) call { return call{"browser_navigate", map[string]any{"url": url}} },
		snapshot: call{tool: "browser_snapshot"},
		click: func(ref string) call {
			return call{"browser_click", map[string]any{"element": "element " + ref, "ref": ref}}
		},
		typeText: func(ref, text string, submit bool) []call {
			return []call{{"browser_type", map[string]any{"element": "field " + ref, "ref": ref, "text": text, "submit": submit}}}
		},
		pressKey: func(key string) call { return call{"browser_press_key", map[string]any{"key": key}} },
		screenshot: func(full bool) call {
			return call{"browser_take_screenshot", map[string]any{"type": "png", "fullPage": full}}
		},
		listTabs:  call{"browser_tabs", map[string]any{"action": "list"}},
		newTab:    call{"browser_tabs", map[string]any{"action": "new"}},
		selectTab: func(i int) call { return call{"browser_tabs", map[string]any{"action": "select", "index": i}} },
		closeTab:  func(i int) call { return call{"browser_tabs", map[string]any{"action": "close", "index": i}} },
		waitFor: func(c browser.Condition) (call, error) {
			a := map[string]any{}
			switch {
			case c.Text != "" && c.Gone:
				a["textGone"] = c.Text
			case c.Text != "":
				a["text"] = c.Text
			default:
				a["time"] = c.Timeout.Seconds()
			}
			return call{"browser_wait_for", a}, nil
		},
		scroll: func(ref string, dx, dy int) call {
			if ref == "" {
				return call{"browser_evaluate", map[string]any{"function": fmt.Sprintf("() => window.scrollBy(%d, %d)", dx, dy)}}
			}
			return call{"browser_evaluate", map[string]any{"function": fmt.Sprintf("(element) => element.scrollBy(%d, %d)", dx, dy), "element": "element " + ref, "ref": ref}}
		},
		credential: func(ref string) call {
			return call{"browser_evaluate", map[string]any{"function": credentialScript, "element": "field " + ref, "ref": ref}}
		},
		closeAll: call{tool: "browser_close"},
		parse:    parsePlaywright,
		tabs:     tabsPlaywright,
		value:    resultSection,
	},
}

// credentialScript tells whether an element is a password or one-time-code field.
const credentialScript = "(element) => element.type === 'password' || element.autocomplete === 'one-time-code'"

var (
	pwURL   = regexp.MustCompile(`(?m)^- Page URL: (.*)$`)
	pwTitle = regexp.MustCompile(`(?m)^- Page Title: (.*)$`)
	pwRef   = regexp.MustCompile(`\[ref=([^\]]+)\]`)
	pwField = regexp.MustCompile(`^\s*- (textbox|searchbox|combobox)\b`)
	pwTab   = regexp.MustCompile(`^- (\d+):( \(current\))? \[(.*)\] \((.*)\)$`)
)

// parsePlaywright reads a snapshot answer: the page URL and title lines, and
// each line of the yaml block as a node.
func parsePlaywright(text string) parsed {
	var ps parsed
	if m := pwURL.FindStringSubmatch(text); m != nil {
		ps.url = strings.TrimSpace(m[1])
	}
	if m := pwTitle.FindStringSubmatch(text); m != nil {
		ps.title = strings.TrimSpace(m[1])
	}
	in := false
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, "\r")
		switch {
		case strings.HasPrefix(l, "```yaml"):
			in = true
		case strings.HasPrefix(l, "```"):
			in = false
		case in && strings.HasPrefix(strings.TrimSpace(l), "- "):
			n := node{line: l, field: pwField.MatchString(l)}
			if m := pwRef.FindStringSubmatch(l); m != nil {
				n.ref = m[1]
			}
			ps.nodes = append(ps.nodes, n)
		}
	}
	return ps
}

func tabsPlaywright(text string) []browser.Tab {
	var out []browser.Tab
	for _, l := range strings.Split(text, "\n") {
		if m := pwTab.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			out = append(out, browser.Tab{Title: m[3], URL: m[4], Active: m[2] != ""})
		}
	}
	return out
}

// resultSection is the value of an evaluate answer: the first line under its
// "### Result" heading, or the whole answer when it has none.
func resultSection(text string) string {
	if i := strings.Index(text, "### Result"); i >= 0 {
		for _, l := range strings.Split(text[i+len("### Result"):], "\n") {
			if l = strings.TrimSpace(l); l != "" {
				return l
			}
		}
		return ""
	}
	return strings.TrimSpace(text)
}
