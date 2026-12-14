package browsermcp

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
)

// chromeDevTools is the Chrome DevTools MCP recipe (libs/chrome-devtools-mcp.md).
// Its launch arguments are R1's, usage statistics always off (R2), with the
// session's guard proxy passed to Chrome, whose certificates it accepts
// (--accept-insecure-certs; see proxy.tunnel). <-loopback> sends loopback hosts
// through the proxy too, which Chrome otherwise reaches directly, past the guard.
// The tool names and the proxy option
// are read from the installed server by DH-E-XCUA-3.
var chromeDevTools = recipe{
	name:    "chrome-devtools",
	install: "Node ^20.19.0 || ^22.12.0 || >=23 and chrome-devtools-mcp (the operator's own install; nothing is downloaded)",
	args: func(c Config, proxy string) []string {
		a := []string{"--no-usage-statistics", "--isolated", "--headless=" + strconv.FormatBool(c.headless())}
		if c.ExecutablePath != "" {
			a = append(a, "--executable-path", c.ExecutablePath)
		}
		return append(a, "--chrome-arg=--proxy-server="+proxy, "--chrome-arg=--proxy-bypass-list=<-loopback>", "--accept-insecure-certs")
	},
	dialect: dialect{
		navigate: func(url string) call { return call{"navigate_page", map[string]any{"url": url}} },
		snapshot: call{tool: "take_snapshot"},
		click:    func(ref string) call { return call{"click", map[string]any{"uid": ref}} },
		typeText: func(ref, text string, submit bool) []call {
			cs := []call{{"fill", map[string]any{"uid": ref, "value": text}}}
			if submit {
				cs = append(cs, call{"press_key", map[string]any{"key": "Enter"}})
			}
			return cs
		},
		pressKey: func(key string) call { return call{"press_key", map[string]any{"key": key}} },
		screenshot: func(full bool) call {
			return call{"take_screenshot", map[string]any{"format": "png", "fullPage": full}}
		},
		listTabs:  call{tool: "list_pages"},
		newTab:    call{"new_page", map[string]any{"url": "about:blank"}},
		selectTab: func(i int) call { return call{"select_page", map[string]any{"pageIdx": i}} },
		closeTab:  func(i int) call { return call{"close_page", map[string]any{"pageIdx": i}} },
		waitFor: func(c browser.Condition) (call, error) {
			if c.Text == "" || c.Gone {
				return call{}, fmt.Errorf("the chrome-devtools server waits only for text to appear")
			}
			return call{"wait_for", map[string]any{"text": c.Text}}, nil
		},
		scroll: func(ref string, dx, dy int) call {
			if ref == "" {
				return call{"evaluate_script", map[string]any{"function": fmt.Sprintf("() => window.scrollBy(%d, %d)", dx, dy)}}
			}
			return call{"evaluate_script", map[string]any{"function": fmt.Sprintf("(element) => element.scrollBy(%d, %d)", dx, dy), "args": []map[string]string{{"uid": ref}}}}
		},
		credential: func(ref string) call {
			return call{"evaluate_script", map[string]any{"function": credentialScript, "args": []map[string]string{{"uid": ref}}}}
		},
		// evaluate_script passes each listed uid's element as an argument, so one
		// script answers for every field of a snapshot.
		credentials: func(refs []string) call {
			args := make([]map[string]string, len(refs))
			for i, r := range refs {
				args[i] = map[string]string{"uid": r}
			}
			return call{"evaluate_script", map[string]any{"function": "(...elements) => elements.map(" + credentialScript + ")", "args": args}}
		},
		parse: parseDevTools,
		tabs:  tabsDevTools,
		value: jsonSection,
	},
}

var (
	cdNode  = regexp.MustCompile(`^\s*uid=(\S+) (\S+)`)
	cdRoot  = regexp.MustCompile(`RootWebArea "([^"]*)"`)
	cdURL   = regexp.MustCompile(`url="([^"]*)"`)
	cdField = map[string]bool{"textbox": true, "searchbox": true, "combobox": true}
	cdPage  = regexp.MustCompile(`^(\d+): (\S+)`)
)

// parseDevTools reads a take_snapshot answer: one node per uid line, the page
// title and URL from its RootWebArea line.
func parseDevTools(text string) parsed {
	var ps parsed
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, "\r")
		m := cdNode.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if m[2] == "RootWebArea" && ps.url == "" {
			if t := cdRoot.FindStringSubmatch(l); t != nil {
				ps.title = t[1]
			}
			if u := cdURL.FindStringSubmatch(l); u != nil {
				ps.url = u[1]
			}
		}
		ps.nodes = append(ps.nodes, node{line: l, ref: m[1], field: cdField[m[2]]})
	}
	return ps
}

func tabsDevTools(text string) []browser.Tab {
	var out []browser.Tab
	for _, l := range strings.Split(text, "\n") {
		if m := cdPage.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			out = append(out, browser.Tab{URL: m[2], Active: strings.Contains(l, "[selected]")})
		}
	}
	return out
}

// jsonSection is the value of an evaluate_script answer: the first line of its
// json block, or the whole answer when it has none.
func jsonSection(text string) string {
	if i := strings.Index(text, "```json"); i >= 0 {
		for _, l := range strings.Split(text[i+len("```json"):], "\n") {
			if l = strings.TrimSpace(l); l != "" {
				return l
			}
		}
		return ""
	}
	return strings.TrimSpace(text)
}
