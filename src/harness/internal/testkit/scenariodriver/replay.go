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
func writeReplies(root, proc string, replies [][]any) (string, error) {
	dir := filepath.Join(StateDir(root), proc+".replay")
	for _, d := range []string{StateDir(root), dir, filepath.Join(dir, "script"), filepath.Join(dir, "requests")} {
		if err := home.EnsurePrivateDir(d); err != nil {
			return "", err
		}
	}
	lines := []string{`{"dsh_export":1}`}
	for i, blocks := range replies {
		data, err := json.Marshal(map[string]any{
			"message": map[string]any{
				"id": fmt.Sprintf("drv-msg-%d", i), "role": "assistant",
				"blocks": blocks,
			},
			"request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1},
		})
		if err != nil {
			return "", err
		}
		line, err := json.Marshal(map[string]any{"seq": i, "type": "assistant/message", "pv": 4, "data": string(data)})
		if err != nil {
			return "", err
		}
		lines = append(lines, string(line))
	}
	if err := writeFile(filepath.Join(dir, "script", "session.jsonl"), []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		return "", err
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
