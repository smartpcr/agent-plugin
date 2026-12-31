package model

import "fmt"

// TwoRouteLayer is a user layer's operations for a host that has a session on the
// signed-in Claude Code client and one on a keyed Chat Completions server at baseURL:
// both adapters, and the model catalogue that offers each, by the id of its route.
// Without the catalogue host.conversation admits its own configured route alone.
// keyRef is the secret reference of the server's key.
func TwoRouteLayer(claudeModel, keyed, keyedModel, baseURL, keyRef string) string {
	return fmt.Sprintf(`- insert:
    - {id: claude, name: llm.claude-code}
    - id: keyed.route
      name: llm.openai-chat
      config: {route: %[2]q, baseURL: %[4]q, key: %[5]q, models: [%[3]q]}
    - id: catalogue
      name: llm.catalogue
      config:
        default: claude-code
        entries:
          - {id: claude-code, route: claude-code, model: %[1]q, wire: anthropic-messages, displayName: Claude Code, contextWindow: 200000}
          - {id: %[2]q, route: %[2]q, model: %[3]q, wire: openai-chat, displayName: Keyed, contextWindow: 100000}
- id: sharing
  name: host.sharing
  merge: {kinds: {model-request: {enabled: true, endpoint: %[4]q}}}
`, claudeModel, keyed, keyedModel, baseURL, keyRef)
}
