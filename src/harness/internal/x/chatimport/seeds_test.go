package chatimport

import "testing"

// convertSeeds are the compiled-in seeds of FuzzConvert (QG-6): a question with a
// searched answer, a cycle of parents, and an unknown fragment beside a file.
var convertSeeds = []string{
	`{"id":"a","title":"t","current_message_id":2,"messages":[{"id":1,"parent_id":null,"role":"USER","status":"FINISHED","inserted_at":"2025-01-01T00:00:01Z","fragments":[{"type":"REQUEST","content":"q"}]},{"id":2,"parent_id":1,"role":"ASSISTANT","status":"FINISHED","inserted_at":"2025-01-01T00:00:00Z","fragments":[{"type":"THINK","content":"h"},{"type":"TOOL_SEARCH","queries":["q"],"results":[{"url":"https://a.example/"}]},{"type":"RESPONSE","content":"r"}]}]}`,
	`{"id":"a","messages":[{"id":1,"parent_id":2,"role":"USER"},{"id":2,"parent_id":1,"role":"ASSISTANT"}]}`,
	`{"id":"a","messages":[{"id":1,"role":"USER","status":"","inserted_at":"2025-01-01T00:00:00+14:00","fragments":[{"type":"NEW","x":[]},{"type":"FILE","files":[{"file_name":"a/b","is_image":true,"export_path":"x"}]}]}]}`,
}

// addConvertSeeds registers convertSeeds with f.
func addConvertSeeds(f *testing.F) {
	for _, s := range convertSeeds {
		f.Add(s)
	}
}
