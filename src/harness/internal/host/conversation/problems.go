package conversation

import (
	"errors"
	"math"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Detail is a Problem detail key with its en and zh text; Stage 2.10 moves the
// keys into the ui/msg catalogue (M3-C-12).
type Detail struct {
	Key string
	En  string
	Zh  string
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
	vocab.CodeEmptyResponse: {"conversation.failure.empty-response", "The model returned an empty response. You can continue.", "模型返回了空响应。可以继续。"},
	vocab.CodeRateLimit:     {"conversation.failure.rate-limit", "The model is rate limited. Wait, then continue.", "模型调用受到速率限制。请稍候再继续。"},
	vocab.CodeServer:        {"conversation.failure.server", "The model provider reported a server error. You can continue.", "模型服务端出错。可以继续。"},
	vocab.CodeTimeout:       {"conversation.failure.timeout", "The model call timed out. You can continue.", "模型调用超时。可以继续。"},
	vocab.CodeTransport:     {"conversation.failure.transport", "The connection to the model failed. You can continue.", "与模型的连接失败。可以继续。"},
	vocab.CodeStreamClosed:  {"conversation.failure.stream-closed", "The model's stream closed early. You can continue.", "模型的输出流提前关闭。可以继续。"},
}

// The details of the commands' own refusals.
var (
	detailInvalid        = Detail{"conversation.invalid", "The request is not valid.", "请求无效。"}
	detailNotContinuable = Detail{"conversation.not-continuable", "There is nothing to continue.", "没有可以继续的内容。"}
	detailNotAvailable   = Detail{"conversation.not-available-yet", "Not available yet.", "暂不可用。"}
	detailSubagent       = Detail{"conversation.subagent-session", "Prompt the parent session instead.", "请改为向父会话发送提示。"}
	detailWriterHeld     = Detail{"conversation.writer-held", "Another process is writing this session.", "另一个进程正在写入此会话。"}
	detailNotFound       = Detail{"conversation.not-found", "The session does not exist.", "会话不存在。"}
	detailPreset         = Detail{"conversation.preset", "The agent preset is missing or broken.", "代理预设缺失或已损坏。"}
	detailInternal       = Detail{"conversation.internal", "Something went wrong. Reload to see the current state.", "出现错误。请重新加载以查看当前状态。"}
)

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
