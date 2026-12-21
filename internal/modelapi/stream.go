package modelapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

func (c *Client) Stream(ctx context.Context, input map[string]any, delta func(string) error) (map[string]any, error) {
	result, _, err := c.StreamWithDiagnostics(ctx, input, delta)
	return result, err
}

const (
	streamMaxAttempts      = 5
	streamMaxRetryAfter    = 45 * time.Second
	streamTotalRetryBudget = 90 * time.Second
)

var (
	streamBackoffBase = []time.Duration{
		1 * time.Second,
		3 * time.Second,
		8 * time.Second,
		20 * time.Second,
	}
	streamRetrySleep  = defaultRetrySleep
	streamRetryJitter = defaultRetryJitter
)

func defaultRetrySleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func defaultRetryJitter(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0
	}
	return time.Duration(binary.LittleEndian.Uint64(buf[:]) % uint64(maxJitter))
}

func streamRetryDelay(attempt int, retryAfter time.Duration, jitter func(time.Duration) time.Duration) (time.Duration, bool) {
	if retryAfter > streamMaxRetryAfter {
		return 0, false
	}
	idx := attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(streamBackoffBase) {
		idx = len(streamBackoffBase) - 1
	}
	base := streamBackoffBase[idx]
	var delay time.Duration
	if retryAfter > base {
		delay = retryAfter
		if jitter != nil {
			delay += jitter(500 * time.Millisecond)
		}
	} else {
		delay = base
		if jitter != nil {
			delay += jitter(base / 4)
		}
	}
	return delay, true
}

// StreamWithDiagnostics also returns the observed transport metadata for
// diagnosing rejected tool arguments without adding fields to the response.
// Transient upstream errors (429/408/5xx/529/connection resets before any
// output) are retried with jittered exponential backoff while keeping the exact
// request payload intact so upstream prefix KV caches remain warm.
func (c *Client) StreamWithDiagnostics(ctx context.Context, input map[string]any, delta func(string) error) (map[string]any, ToolCallDiagnostics, error) {
	var waited time.Duration
	for attempt := 1; attempt <= streamMaxAttempts; attempt++ {
		var info ToolCallDiagnostics
		result, err := c.streamOnce(ctx, input, delta, &info)
		if err == nil {
			return result, info, nil
		}
		if c.Config.ObserveError != nil {
			c.Config.ObserveError(diagnostic(err, "stream", newID("request"), attempt))
		}
		var api *APIError
		if !errors.As(err, &api) || !api.Retryable {
			return nil, info, err
		}
		if attempt == streamMaxAttempts {
			api.RetriesExhausted = true
			return nil, info, err
		}
		delay, ok := streamRetryDelay(attempt, api.RetryAfter, streamRetryJitter)
		if !ok || waited+delay > streamTotalRetryBudget {
			api.RetriesExhausted = true
			return nil, info, err
		}
		waited += delay
		if sleepErr := streamRetrySleep(ctx, delay); sleepErr != nil {
			return nil, info, sleepErr
		}
	}
	return nil, ToolCallDiagnostics{}, fmt.Errorf("retry exhausted")
}
func (c *Client) streamOnce(ctx context.Context, input map[string]any, delta func(string) error, info *ToolCallDiagnostics) (map[string]any, error) {
	defs, err := requestTools(input)
	if err != nil {
		return nil, err
	}
	format := Format(c.Config.Format)
	body := cloneMap(input)
	path := "/responses"
	if format != Responses {
		body, err = c.chatRequest(input, defs)
		path = "/chat/completions"
		if err != nil {
			return nil, err
		}
		if format == Anthropic {
			body, err = anthropicRequest(body, defs)
			path = "/messages"
			if err != nil {
				return nil, err
			}
			c.applyAnthropicCaching(body)
		}
	}
	body["model"] = c.Config.Model
	body["stream"] = true
	if format == Chat {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", BaseURL(c.Config.BaseURL)+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if format == Anthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if EffectiveAuth(c.Config.AuthMode, format) == "x-api-key" {
		req.Header.Set("x-api-key", c.Config.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.Config.Token)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Model completions are side-effect free, so a transport failure
		// before any output is observed can be replayed.
		if os.IsTimeout(err) {
			return nil, &APIError{Phase: "transport", Code: "request_timeout", Message: "等待模型服务响应超时", Retryable: true}
		}
		return nil, &APIError{Phase: "transport", Code: "transport_error", Message: "模型连接失败，结果未知", Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, httpError(resp.StatusCode, resp.Header, raw, c.Config.Token, c.Config.BaseURL)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw, err = io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err != nil || len(raw) > 8<<20 {
			return nil, fmt.Errorf("provider body too large or unreadable")
		}
		var result map[string]any
		if err = json.Unmarshal(raw, &result); err != nil {
			return nil, err
		}
		if format != Responses {
			result, err = c.normalizeUpstream(result, defs, info)
		} else {
			result = responsesWithoutReasoningText(result)
		}
		if err == nil && delta != nil {
			err = delta(Text(result))
		}
		return result, err
	}
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 32<<20))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	usage := map[string]any{}
	calls := map[int]map[string]any{}
	argumentFragments := map[int]int{}
	lastCallIdx := 0
	blocks := map[int]map[string]any{}
	args := map[int]string{}
	text, stop := "", ""
	complete := false
	var final map[string]any
	var data []string
	emit := func(t string) error {
		text += t
		if delta != nil && t != "" {
			return delta(t)
		}
		return nil
	}
	process := func(line string) error {
		if line == "[DONE]" {
			complete = stop != ""
			return nil
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			return err
		}
		if v["error"] != nil || str(v["type"]) == "error" || str(v["type"]) == "response.failed" {
			return &APIError{Phase: "stream", Code: "stream_failed", Message: "模型流返回失败"}
		}
		if format == Responses {
			switch str(v["type"]) {
			case "response.output_text.delta":
				return emit(str(v["delta"]))
			case "response.completed", "response.incomplete":
				final = responsesWithoutReasoningText(object(v["response"]))
				complete = true
			}
			return nil
		}
		if format == Chat {
			if u, ok := v["usage"].(map[string]any); ok {
				usage = u
			}
			for _, ch := range array(v["choices"]) {
				choice := object(ch)
				d := object(choice["delta"])
				if err := emit(str(d["content"])); err != nil {
					return err
				}
				if str(choice["finish_reason"]) != "" {
					stop = str(choice["finish_reason"])
				}
				toolDeltaList := array(d["tool_calls"])
				for pos, cv := range toolDeltaList {
					call := object(cv)
					idx := pos
					if _, hasIndex := call["index"]; hasIndex {
						idx = number(call["index"])
					} else if len(toolDeltaList) == 1 && str(call["id"]) == "" && len(calls) > 0 {
						idx = lastCallIdx
					} else if cid := str(call["id"]); cid != "" {
						for calls[idx] != nil && str(calls[idx]["id"]) != "" && str(calls[idx]["id"]) != cid {
							idx++
						}
					}
					lastCallIdx = idx
					if calls[idx] == nil {
						calls[idx] = map[string]any{"id": "", "function": map[string]any{"name": "", "arguments": ""}}
					}
					target := calls[idx]
					if cid := str(call["id"]); cid != "" && str(target["id"]) != cid {
						if str(target["id"]) == "" {
							target["id"] = cid
						} else {
							target["id"] = str(target["id"]) + cid
						}
					}
					fn := object(call["function"])
					if _, ok := fn["arguments"].(string); ok {
						argumentFragments[idx]++
					}
					tfn := object(target["function"])
					tfn["name"] = str(tfn["name"]) + str(fn["name"])
					tfn["arguments"] = str(tfn["arguments"]) + str(fn["arguments"])
				}
			}
			return nil
		}
		index := number(v["index"])
		switch str(v["type"]) {
		case "message_start":
			for k, u := range object(object(v["message"])["usage"]) {
				usage[k] = u
			}
		case "content_block_start":
			block := object(v["content_block"])
			if str(block["type"]) == "thinking" {
				block["_baiz_visible_thinking"] = str(block["thinking"]) != ""
				delete(block, "thinking")
			}
			blocks[index] = block
		case "content_block_delta":
			d := object(v["delta"])
			block := blocks[index]
			if block == nil {
				return fmt.Errorf("delta before content block")
			}
			switch str(d["type"]) {
			case "text_delta":
				block["text"] = str(block["text"]) + str(d["text"])
				return emit(str(d["text"]))
			case "input_json_delta":
				args[index] += str(d["partial_json"])
			case "thinking_delta":
				if str(d["thinking"]) != "" {
					block["_baiz_visible_thinking"] = true
				}
			case "signature_delta":
				block["signature"] = str(block["signature"]) + str(d["signature"])
			}
		case "content_block_stop":
			if args[index] != "" {
				var a any
				if err := json.Unmarshal([]byte(args[index]), &a); err != nil {
					return err
				}
				blocks[index]["input"] = a
			}
		case "message_delta":
			stop = str(object(v["delta"])["stop_reason"])
			for k, u := range object(v["usage"]) {
				usage[k] = u
			}
		case "message_stop":
			complete = true
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) > 0 {
				if err = process(strings.Join(data, "\n")); err != nil {
					return nil, err
				}
				data = nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err = scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if os.IsTimeout(err) {
			return nil, &APIError{Phase: "stream", Code: "request_timeout", Message: "等待模型流响应超时", Retryable: !complete && text == "" && len(calls) == 0 && len(args) == 0}
		}
		// A transport reset before anything was emitted is replayable as-is:
		// no text, reasoning or tool calls were observed, so no output can be
		// duplicated. Partial output keeps the raw error to avoid duplicates.
		if ctx.Err() == nil && !complete && text == "" && len(calls) == 0 && len(args) == 0 {
			return nil, &APIError{Phase: "stream", Code: "transport_reset", Message: "模型连接在输出任何内容前中断，重试请求", Retryable: true}
		}
		return nil, err
	}
	if len(data) > 0 {
		if err = process(strings.Join(data, "\n")); err != nil {
			return nil, err
		}
	}
	if !complete {
		return nil, &APIError{Phase: "stream", Code: "stream_interrupted", Message: "模型流未收到完整结束事件；未执行残缺工具调用"}
	}
	if format == Responses {
		return final, nil
	}
	up := map[string]any{"usage": usage}
	indices := []int{}
	if format == Chat {
		for k := range calls {
			indices = append(indices, k)
		}
		sort.Ints(indices)
		list := []any{}
		for _, k := range indices {
			list = append(list, calls[k])
			info.argumentFragments = append(info.argumentFragments, argumentFragments[k])
		}
		up["choices"] = []any{map[string]any{"finish_reason": stop, "message": map[string]any{"content": text, "tool_calls": list}}}
	} else {
		for k := range blocks {
			indices = append(indices, k)
		}
		sort.Ints(indices)
		list := []any{}
		for _, k := range indices {
			list = append(list, blocks[k])
		}
		up["content"] = list
		up["stop_reason"] = stop
	}
	return c.normalizeUpstream(up, defs, info)
}
