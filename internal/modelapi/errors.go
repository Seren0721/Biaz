package modelapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"baiz/internal/localtime"
)

// Diagnostics contain controlled summaries, never upstream bodies or echoed
// prompts/credentials. Keep the HTTP status and phase even if BaizAgent hides them.
type Diagnostic struct {
	ResponseID   string `json:"response_id"`
	Operation    string `json:"operation"`
	Phase        string `json:"phase"`
	Code         string `json:"code"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	ProviderCode string `json:"provider_code,omitempty"`
	Message      string `json:"message"`
	Retryable    bool   `json:"retryable"`
	Attempt      int    `json:"attempt"`
	Time         string `json:"time"`
}
type APIError struct {
	Phase, Code, Message, ProviderCode string
	HTTPStatus                         int
	Retryable                          bool
	RetriesExhausted                   bool
	RetryAfter                         time.Duration
}

// ToolCallDiagnostics contains only transport metadata observed for this response.
// Chat SSE counts argument string deltas per call in normalized output order.
type ToolCallDiagnostics struct {
	finishReason      string
	argumentFragments []int
}

func diagnosticFinishReason(reason string) string {
	switch reason {
	case "", "stop", "length", "tool_calls", "function_call", "content_filter",
		"end_turn", "tool_use", "max_tokens", "stop_sequence", "pause_turn", "refusal":
		return reason
	default:
		return "other"
	}
}

// ValidateArguments reports one-based byte positions without logging the argument
// text or json.SyntaxError's message, which can quote bytes from that text.
func (info ToolCallDiagnostics) ValidateArguments(ordinal int, arguments string) error {
	raw := []byte(arguments)
	if json.Valid(raw) {
		return nil
	}
	reason := fmt.Sprintf("工具参数不是有效 JSON（%d 字节）", len(raw))
	var payload json.RawMessage
	var syntax *json.SyntaxError
	if errors.As(json.Unmarshal(raw, &payload), &syntax) {
		if syntax.Error() == "unexpected end of JSON input" {
			reason += fmt.Sprintf("，第 %d 字节处意外结束（EOF）", len(raw)+1)
		} else {
			reason += fmt.Sprintf("，语法错误位于第 %d 字节", syntax.Offset)
		}
	}
	if info.finishReason != "" {
		reason += "，结束原因 " + info.finishReason
	}
	if ordinal > 0 && ordinal <= len(info.argumentFragments) {
		reason += fmt.Sprintf("，参数分片数 %d", info.argumentFragments[ordinal-1])
	}
	return rejectedToolCall("invalid_tool_arguments", ordinal, reason)
}

func ToolCallError(code string, ordinal, previous, size int) *APIError {
	var reason string
	switch code {
	case "duplicate_call_id":
		reason = fmt.Sprintf("调用 ID 与本批第 %d 项重复", previous)
	case "missing_call_id":
		reason = "缺少调用 ID"
	default:
		reason = fmt.Sprintf("工具参数不是有效 JSON（%d 字节）", size)
	}
	return rejectedToolCall(code, ordinal, reason)
}

func rejectedToolCall(code string, ordinal int, reason string) *APIError {
	return &APIError{Phase: "tool_call_validation", Code: code, Message: fmt.Sprintf("[%s] 第 %d 个工具调用%s；本批未执行", code, ordinal, reason)}
}

func IsToolCallError(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.Phase == "tool_call_validation"
}

func (e *APIError) Error() string {
	msg := e.Message
	if e.HTTPStatus != 0 {
		msg += fmt.Sprintf("（HTTP %d）", e.HTTPStatus)
	}
	if e.ProviderCode != "" {
		msg += " [provider_code=" + e.ProviderCode + "]"
	}
	return msg
}

// Numeric business codes are vendor-specific; never interpret another
// provider's 1113 using Bigmodel's billing semantics.
func InterpretProviderError(baseURL string, status int, providerCode string) (code, message string, retryable, known bool) {
	u, err := url.Parse(baseURL)
	if err != nil || !strings.EqualFold(u.Hostname(), "open.bigmodel.cn") || status != 429 {
		return
	}
	known = true
	switch providerCode {
	case "1113":
		code, message = "billing_error", "智谱账户已欠费，请检查当前 API Key 所属账户余额"
	case "1302":
		code, message, retryable = "rate_limit_exceeded", "智谱账户请求速率超限，请降低请求频率", true
	case "1305":
		code, message, retryable = "server_error", "智谱模型当前访问量过大，请稍后重试", true
	case "1308", "1310":
		code, message = "quota_exceeded", "智谱套餐使用额度已达上限，请核对额度重置时间"
	case "1309", "1314":
		code, message = "subscription_expired", "智谱套餐已到期或失效，请检查套餐状态"
	case "1311", "1315":
		code, message = "permission_denied", "当前智谱套餐或 API Key 不支持此模型或接口"
	default:
		known = false
	}
	return
}

func httpError(status int, header http.Header, body []byte, secret, baseURL string) *APIError {
	e := &APIError{Phase: "http", HTTPStatus: status, Code: "upstream_http_error", Message: "模型服务拒绝请求"}
	switch status {
	case 400, 413, 422:
		e.Code = "invalid_request_error"
		e.Message = "模型请求参数或输入无效"
	case 401, 403:
		e.Code = "authentication_error"
		e.Message = "模型鉴权失败或无访问权限"
	case 404:
		e.Code = "model_not_found"
		e.Message = "模型或 API 路径不存在"
	case 408:
		e.Code = "request_timeout"
		e.Message = "模型服务请求超时"
		e.Retryable = true
	case 429:
		e.Code = "rate_limit_exceeded"
		e.Message = "模型服务限流或配额受限"
		e.Retryable = true
	case 500, 502, 503, 504:
		e.Code = "server_error"
		e.Message = "模型服务暂时不可用"
		e.Retryable = true
	case 529:
		e.Code = "overloaded_error"
		e.Message = "模型服务当前负载过高，请稍后重试"
		e.Retryable = true
	}
	var value struct {
		Error struct {
			Code    any    `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &value) == nil {
		code := fmt.Sprint(value.Error.Code)
		if value.Error.Code == nil {
			code = value.Error.Type
		}
		// Classification may inspect a vendor message, but never persists it.
		classification := strings.ToLower(code + " " + value.Error.Type)
		if category, message, retryable, known := InterpretProviderError(baseURL, status, code); known {
			e.Code, e.Message, e.Retryable = category, message, retryable
		}
		if strings.Contains(classification, "overloaded_error") || strings.Contains(classification, "server_busy") {
			e.Code = "overloaded_error"
			e.Message = "模型服务当前负载过高，请稍后重试"
			e.Retryable = true
		}
		if strings.Contains(classification, "insufficient_quota") || strings.Contains(classification, "quota_exceeded") {
			e.Code = "quota_exceeded"
			e.Message = "模型服务配额不足"
			e.Retryable = false
		}
		if status == 400 || status == 413 || status == 422 {
			message := strings.ToLower(value.Error.Message)
			if strings.Contains(classification, "context_length") || strings.Contains(message, "maximum context") || strings.Contains(message, "context length") {
				e.Code = "context_length_exceeded"
				e.Message = "模型输入超过上下文窗口"
			}
		}
		if len(code) > 0 && len(code) <= 64 && !strings.Contains(strings.ToLower(code), "sk-") && (secret == "" || !strings.Contains(code, secret)) {
			valid := true
			for _, r := range code {
				if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
					valid = false
					break
				}
			}
			if valid {
				// Unknown free-text code fields may echo prompts or other secrets.
				// Preserve known machine codes and short vendor numeric codes only.
				numeric := len(code) <= 12
				for _, r := range code {
					if r < '0' || r > '9' {
						numeric = false
					}
				}
				switch code {
				case "invalid_api_key", "authentication_error", "permission_denied", "invalid_request_error", "context_length_exceeded", "rate_limit_error", "rate_limit_exceeded", "insufficient_quota", "quota_exceeded", "server_error", "api_error", "overloaded_error", "model_not_found":
					e.ProviderCode = code
				default:
					if numeric {
						e.ProviderCode = code
					} else {
						sum := sha256.Sum256([]byte(code))
						e.ProviderCode = fmt.Sprintf("sha256:%x", sum[:6])
					}
				}
			}
		}
	}
	if seconds, err := strconv.ParseInt(header.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
		if seconds > 600 {
			seconds = 600
		}
		e.RetryAfter = time.Duration(seconds) * time.Second
	} else if until, err := http.ParseTime(header.Get("Retry-After")); err == nil {
		if wait := time.Until(until); wait > 0 {
			e.RetryAfter = wait
		}
	}
	return e
}
func diagnostic(err error, operation, id string, attempt int) Diagnostic {
	d := Diagnostic{ResponseID: id, Operation: operation, Phase: "conversion", Code: "protocol_conversion_error", Message: "模型协议转换失败", Attempt: attempt, Time: localtime.Stamp()}
	var api *APIError
	if errors.As(err, &api) {
		d.Phase, d.Code, d.HTTPStatus, d.ProviderCode, d.Message, d.Retryable = api.Phase, api.Code, api.HTTPStatus, api.ProviderCode, api.Error(), api.Retryable
	} else if errors.Is(err, context.Canceled) {
		d.Phase, d.Code, d.Message = "transport", "cancelled", "模型请求已取消"
	} else if errors.Is(err, context.DeadlineExceeded) {
		d.Phase, d.Code, d.Message = "transport", "request_timeout", "模型请求超时"
	} else {
		for _, known := range []struct{ fragment, code, message string }{
			{"服务地址无效", "configuration_error", "模型服务地址无效"},
			{"未注册工具", "unregistered_tool", "模型返回未注册工具，无法转换"},
			{"不支持输入类型", "unsupported_input", "模型兼容层不支持当前历史输入类型"},
			{"不支持工具类型", "unsupported_tool", "模型兼容层不支持当前工具类型"},
			{"不支持嵌套工具", "unsupported_tool", "模型兼容层不支持嵌套工具命名空间"},
			{"不支持该多模态", "unsupported_content", "模型兼容层不支持当前多模态输入"},
			{"工具参数", "invalid_tool_arguments", "模型工具参数格式无效"},
			{"缺少 ID", "invalid_tool_call", "模型工具调用缺少 ID"},
			{"没有返回", "empty_response", "模型没有返回预期的文本、工具调用或压缩摘要"},
			{"压缩", "compaction_error", "压缩历史或摘要无效，无法恢复"},
		} {
			if strings.Contains(err.Error(), known.fragment) {
				d.Code, d.Message = known.code, known.message
				break
			}
		}
	}
	return d
}

// Retry only explicit transient HTTP failures before any generated tool calls
// are delivered. Never replay an ambiguous timeout, conversion or tool action.
func bridgeResponse(ctx context.Context, c *Client, request map[string]any, operation, id string) (map[string]any, *Diagnostic) {
	for attempt := 1; attempt <= 3; attempt++ {
		var response map[string]any
		var err error
		if operation == "compact" {
			response, err = c.Compact(ctx, request)
		} else {
			response, err = c.Respond(ctx, request)
		}
		if err == nil {
			return response, nil
		}
		d := diagnostic(err, operation, id, attempt)
		if c.Config.ObserveError != nil {
			c.Config.ObserveError(d)
		}
		var api *APIError
		if attempt == 3 || !errors.As(err, &api) || !api.Retryable || api.RetryAfter > 3*time.Second {
			return nil, &d
		}
		delay := time.Duration(attempt) * 250 * time.Millisecond
		if api.RetryAfter > delay {
			delay = api.RetryAfter
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			d = diagnostic(ctx.Err(), operation, id, attempt)
			return nil, &d
		case <-timer.C:
		}
	}
	panic("unreachable retry state")
}
