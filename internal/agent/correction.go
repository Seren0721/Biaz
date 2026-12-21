package agent

import (
	"baiz/internal/modelapi"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"baiz/internal/agent/contract"
)

const maxModelCorrections = 2

// Exhaustion is recoverable by the task owner; it does not erase the session.
type CorrectionExhaustedError struct{ Detail string }

func (e *CorrectionExhaustedError) Error() string {
	return "模型响应经有界自校正仍无有效进展，已保留会话等待恢复：" + e.Detail
}

func responseProblem(response contract.Response, noTools bool) error {
	if response.Incomplete {
		return fmt.Errorf("provider output incomplete; no tools dispatched")
	}
	if response.Text == "" && len(response.Calls) == 0 {
		return fmt.Errorf("provider returned empty response")
	}
	if noTools && len(response.Calls) > 0 {
		return fmt.Errorf("this role has no tool capabilities; return the requested result without tool calls")
	}
	for i, native := range response.Native {
		if !json.Valid(native) {
			return fmt.Errorf("invalid native response block %d; no tools dispatched", i+1)
		}
	}
	seen := map[string]bool{}
	for i, call := range response.Calls {
		if !identifier.MatchString(call.ID) || seen[call.ID] || !json.Valid(call.Arguments) {
			return fmt.Errorf("invalid tool batch at item %d (%s): IDs must be unique safe identifiers and arguments must be valid JSON", i+1, call.Name)
		}
		seen[call.ID] = true
	}
	return nil
}

func (e *engine) rejectResponse(response contract.Response, cause error, attempt int, hint string) error {
	// Malformed RawMessage cannot be JSON marshalled. Preserve it as a string,
	// without ever inserting the invalid calls into the provider tool protocol.
	data := rejectedResponseData(response)
	data["attempt"], data["error"] = attempt, cause.Error()
	if attempt > maxModelCorrections {
		if err := e.store.Commit(&e.state, "model.response_rejected", data); err != nil {
			return err
		}
		return &CorrectionExhaustedError{Detail: cause.Error()}
	}
	message := fmt.Sprintf("宿主响应自校正（%d/%d）：%s。此响应中的工具均未派发、未执行；请修正后继续，不要声称这些动作已完成。工具调用需完整且合法的JSON参数及唯一调用ID；若已完成请返回完整结果。", attempt, maxModelCorrections, cause.Error())
	if hint != "" {
		message = fmt.Sprintf("宿主响应自校正（%d/%d）：%s。%s此响应中的工具均未派发、未执行；请修正后继续，不要声称这些动作已完成。", attempt, maxModelCorrections, cause.Error(), hint)
	}
	if e.spec.NoTools {
		message = fmt.Sprintf("宿主响应自校正（%d/%d）：%s。本角色没有工具权限。请只返回请求的文本结果，不要生成工具调用。", attempt, maxModelCorrections, cause.Error())
	}
	e.state.Messages = append(e.state.Messages, contract.Message{Role: "user", Text: message})
	if err := e.store.Commit(&e.state, "model.response_rejected", data); err != nil {
		return err
	}
	if e.cb.Event != nil {
		if err := e.cb.Event("self_correction", strings.TrimSpace(message)); err != nil {
			return err
		}
	}
	return e.phase("building_context")
}

// rejectFinal records an unrecoverable response without adding another
// correction prompt; the task owner resumes once the model is reconfigured.
func (e *engine) rejectFinal(response contract.Response, cause error, attempt int) error {
	data := rejectedResponseData(response)
	data["attempt"], data["error"] = attempt, cause.Error()
	if err := e.store.Commit(&e.state, "model.response_rejected", data); err != nil {
		return err
	}
	return &CorrectionExhaustedError{Detail: cause.Error()}
}

func rejectedResponseData(response contract.Response) map[string]any {
	calls := []map[string]string{}
	for _, call := range response.Calls {
		calls = append(calls, map[string]string{"id": call.ID, "name": call.Name, "arguments": string(call.Arguments)})
	}
	native := []string{}
	for _, raw := range response.Native {
		native = append(native, string(raw))
	}
	return map[string]any{"text": response.Text, "calls": calls, "native": native, "incomplete": response.Incomplete, "usage": response.Usage}
}

func recoverableModelResponseError(err error) bool {
	var api *modelapi.APIError
	if errors.As(err, &api) {
		if api.RetriesExhausted {
			return false
		}
		return api.RetryAfter <= 3*time.Second && (api.Retryable || api.Phase == "stream")
	}
	var network net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &network) && network.Timeout())
}

// An external write may have succeeded before its transport failed. Preserve
// the dispatch marker and require outcome reconciliation before any replay.
type UnknownToolOutcomeError struct {
	Detail string
	Cause  error
}

func (e *UnknownToolOutcomeError) Error() string {
	if e.Cause != nil {
		return e.Detail + ": " + e.Cause.Error()
	}
	return e.Detail
}
func (e *UnknownToolOutcomeError) Unwrap() error { return e.Cause }
