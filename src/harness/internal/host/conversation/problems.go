package conversation

import (
	"errors"
	"math"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Detail is a Problem detail key with its en and zh text, drawn from the ui/msg
// catalogue (M3-C-12).
type Detail struct {
	Key string
	En  string
	Zh  string
}

// detailOf is key's Detail in the catalogue.
func detailOf(key msg.Key) Detail {
	return Detail{Key: string(key), En: msg.T(ui.Req{Lang: "en"}, key), Zh: msg.T(ui.Req{Lang: "zh"}, key)}
}

// Text is d in lang ("zh", else en).
func (d Detail) Text(lang string) string {
	if lang == "zh" {
		return d.Zh
	}
	return d.En
}

// Mapping is what a command error answers: a Problem's status, code (one of
// web.Codes, "" for a status-only answer) and detail.
type Mapping struct {
	Status int
	Code   string
	Detail Detail
	// RetryAfter is the seconds a 429 or 503 carries.
	RetryAfter int
}

// failureDetails are the details of the six continuable failure codes.
var failureDetails = map[vocab.Code]Detail{
	vocab.CodeEmptyResponse: detailOf(msg.ConversationFailureEmptyResponse),
	vocab.CodeRateLimit:     detailOf(msg.ConversationFailureRateLimit),
	vocab.CodeServer:        detailOf(msg.ConversationFailureServer),
	vocab.CodeTimeout:       detailOf(msg.ConversationFailureTimeout),
	vocab.CodeTransport:     detailOf(msg.ConversationFailureTransport),
	vocab.CodeStreamClosed:  detailOf(msg.ConversationFailureStreamClosed),
}

// The details of the commands' own refusals.
var (
	detailInvalid        = detailOf(msg.ConversationInvalid)
	detailNotContinuable = detailOf(msg.ConversationNotContinuable)
	detailNotAvailable   = detailOf(msg.ConversationNotAvailableYet)
	detailSubagent       = detailOf(msg.ConversationSubagentSession)
	detailWriterHeld     = detailOf(msg.ConversationWriterHeld)
	detailNotFound       = detailOf(msg.ConversationNotFound)
	detailPreset         = detailOf(msg.ConversationPreset)
	detailInternal       = detailOf(msg.ConversationInternal)
)

// UnknownModel is the detail of a model request naming id, which the model
// catalogue does not hold exactly (H-5): the text names the id.
func UnknownModel(id string) Detail {
	k := msg.ConversationUnknownModel
	return Detail{Key: string(k), En: msg.T(ui.Req{Lang: "en"}, k, id), Zh: msg.T(ui.Req{Lang: "zh"}, k, id)}
}

// NotAvailable is the detail drawn for what H-5 and H-6 hold open: a model of
// another provider and skill completions.
func NotAvailable() Detail { return detailNotAvailable }

// Map is the answer to a command error (architecture.md sec. 5.3). A model call
// that failed with a continuable code is 429 (rate limit) or 503, retryable; a
// writer held elsewhere is 409 session/writer-held; a duplicate is no error and
// never reaches here.
func Map(err error) Mapping {
	if f, ok := errors.AsType[*vocab.Failure](err); ok {
		if d, ok := failureDetails[f.Code]; ok {
			status := http.StatusServiceUnavailable
			if f.Code == vocab.CodeRateLimit {
				status = http.StatusTooManyRequests
			}
			return Mapping{Status: status, Detail: d, RetryAfter: max(1, int(math.Ceil(f.RetryAfter.Seconds())))}
		}
	}
	if u, ok := errors.AsType[*llm.UnknownRouteError](err); ok {
		return Mapping{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: UnknownModel(string(u.ID))}
	}
	switch {
	case errors.Is(err, ErrInvalid):
		return Mapping{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: detailInvalid}
	case errors.Is(err, ErrModelUnavailable):
		return Mapping{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: detailNotAvailable}
	case errors.Is(err, ErrNotContinuable):
		return Mapping{Status: http.StatusConflict, Detail: detailNotContinuable}
	case errors.Is(err, ErrSubagent):
		return Mapping{Status: http.StatusConflict, Detail: detailSubagent}
	case errors.Is(err, store.ErrOwned):
		return Mapping{Status: http.StatusConflict, Code: web.CodeWriterHeld, Detail: detailWriterHeld}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, agent.ErrNotFound):
		return Mapping{Status: http.StatusNotFound, Detail: detailNotFound}
	case errors.Is(err, agentpreset.ErrNotFound), errors.Is(err, agentpreset.ErrInvalid):
		return Mapping{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: detailPreset}
	}
	return Mapping{Status: http.StatusInternalServerError, Code: web.CodeInternal, Detail: detailInternal}
}

// ProblemOf is err's Problem with its detail in lang.
func ProblemOf(err error, lang string) *web.Problem {
	m := Map(err)
	return &web.Problem{Status: m.Status, Code: m.Code, Detail: m.Detail.Text(lang), RetryAfter: m.RetryAfter}
}
