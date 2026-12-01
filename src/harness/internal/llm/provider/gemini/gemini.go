// Package gemini is the keyed Gemini API route (DH-D-LLM-4): the wire/gemini
// codec posted to BaseURL + "/models/<model>:streamGenerateContent?alt=sse"
// through the shared model transport, with the API key, resolved per attempt
// from the secret store by reference, sent only as the x-goog-api-key header
// (never the ?key= query the API also accepts, so the key stays out of URLs and
// their logs). The route id, base URL, key reference and model list are
// configuration.
//
// Status: fake-tested only (service:loopback-http); no request of this package
// has reached a real vendor endpoint.
package gemini

import (
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/gemini"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// RouteID is the default route id.
const RouteID vocab.RouteID = "gemini"

// BaseURL is the default API root.
const BaseURL = "https://generativelanguage.googleapis.com/v1beta"

// KeyRef is the default reference of the API key (env GEMINI_API_KEY).
var KeyRef = secret.MustParse("secret://gemini/api-key")

// Endpoint is the streaming endpoint of model under base.
func Endpoint(base, model string) string {
	return strings.TrimSuffix(base, "/") + "/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse"
}

// Classify classifies an error body with the API's table, labelled.
func Classify(status int, h http.Header, body []byte) *vocab.Failure {
	f := gemini.ErrorFailure(status, h, body)
	f.Message = "gemini: " + f.Message
	return f
}

// Wire is the protocol half of the route.
var Wire = keyed.Wire{
	Name:     "gemini",
	Protocol: llm.WireGemini,
	Endpoint: Endpoint,
	Auth:     func(h http.Header, key string) { h.Set("x-goog-api-key", key) },
	Header:   http.Header{"Content-Type": {"application/json"}, "Accept": {"text/event-stream"}},
	Encode: func(req session.Request, model string, cfg vocab.CallConfig) ([]byte, []string, error) {
		enc, err := gemini.Encode(req, model, cfg)
		return enc.Body, enc.Diagnostics, err
	},
	Decode: func(body io.Reader, classify transport.Classifier) iter.Seq2[vocab.Chunk, error] {
		return gemini.Decode(body, gemini.ErrorClassifier(classify))
	},
	Classify: Classify,
}

// Route is the keyed Gemini route over cfg; a zero ID, BaseURL or Key is
// RouteID, BaseURL or KeyRef.
func Route(cfg keyed.Config) (llm.Route, error) {
	if cfg.ID == "" {
		cfg.ID = RouteID
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = BaseURL
	}
	if cfg.Key.IsZero() {
		cfg.Key = KeyRef
	}
	return keyed.Route(Wire, cfg)
}
