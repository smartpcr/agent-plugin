//go:build testhook && e2e

package scenariodriver

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// ReplayRoute and ReplayModel are the model selection of serve --replay.
const (
	ReplayRoute = "drv"
	ReplayModel = "replay"
)

// textReply is a reply of one text block.
func textReply(text string) []any {
	return []any{map[string]any{"kind": "text", "text": map[string]any{"text": text}}}
}

// writeReplay writes a keyless llm.replay script of n "Done." replies under
// {home}.driver/{proc}.replay/ and the layer inserting it on route ReplayRoute,
// returning the layer's path. The STORE templates use it so that no committed
// file has to name a host path.
func writeReplay(root, proc string, n int) (string, error) {
	replies := make([][]any, n)
	for i := range replies {
		replies[i] = textReply("Done.")
	}
	return writeReplies(root, proc, replies)
}

// writeReplies is writeReplay of the given replies, each a message's blocks.
// children[i], when given, are the replies of every session's (i+1)-th child
// (llm.replay's child-N, children/child-N.jsonl), whose start the root's log
// records.
func writeReplies(root, proc string, replies [][]any, children ...[][]any) (string, error) {
	dir := filepath.Join(StateDir(root), proc+".replay")
	for _, d := range []string{StateDir(root), dir, filepath.Join(dir, "script"), filepath.Join(dir, "requests")} {
		if err := home.EnsurePrivateDir(d); err != nil {
			return "", err
		}
	}
	export := func(replies [][]any, started int) ([]byte, error) {
		lines := []string{`{"dsh_export":1}`}
		for i := 1; i <= started; i++ {
			data, _ := json.Marshal(map[string]string{"child": fmt.Sprintf("child-%d", i)})
			line, err := json.Marshal(map[string]any{"seq": len(replies) + i, "type": "subagent/started", "pv": 4, "data": string(data)})
			if err != nil {
				return nil, err
			}
			lines = append(lines, string(line))
		}
		for i, blocks := range replies {
			data, err := json.Marshal(map[string]any{
				"message": map[string]any{
					"id": fmt.Sprintf("drv-msg-%d", i), "role": "assistant",
					"blocks": blocks,
				},
				"request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1},
			})
			if err != nil {
				return nil, err
			}
			line, err := json.Marshal(map[string]any{"seq": i, "type": "assistant/message", "pv": 4, "data": string(data)})
			if err != nil {
				return nil, err
			}
			lines = append(lines, string(line))
		}
		return []byte(strings.Join(lines, "\n") + "\n"), nil
	}
	raw, err := export(replies, len(children))
	if err != nil {
		return "", err
	}
	if err := writeFile(filepath.Join(dir, "script", "session.jsonl"), raw); err != nil {
		return "", err
	}
	if len(children) > 0 {
		if err := home.EnsurePrivateDir(filepath.Join(dir, "script", "children")); err != nil {
			return "", err
		}
	}
	for i, c := range children {
		raw, err := export(c, 0)
		if err == nil {
			err = writeFile(filepath.Join(dir, "script", "children", fmt.Sprintf("child-%d.jsonl", i+1)), raw)
		}
		if err != nil {
			return "", err
		}
	}
	requests := filepath.Join(dir, "requests")
	layer := "- insert:\n    - id: replay\n      name: llm.replay\n      config:\n" +
		"        scenario: " + strconv.Quote(filepath.Join(dir, "script")) + "\n" +
		"        mode: replay\n" +
		"        route: " + ReplayRoute + "\n" +
		"        model: " + ReplayModel + "\n" +
		"        requests: " + strconv.Quote(requests) + "\n"
	path := filepath.Join(dir, "layer.yml")
	if err := writeFile(path, []byte(layer)); err != nil {
		return "", err
	}
	return path, nil
}
