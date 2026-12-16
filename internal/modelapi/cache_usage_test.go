package modelapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestReasoningOnlyBudgetExhaustionIsIncompleteNotAnEmptyResponseFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "length", "message": map[string]any{"content": "", "reasoning_content": "reasoning-only fixture"}}}, "usage": map[string]any{"prompt_tokens": 15, "completion_tokens": 32, "completion_tokens_details": map[string]any{"reasoning_tokens": 32}}})
	}))
	defer server.Close()
	response, err := New(Config{BaseURL: server.URL, Format: Chat, Model: "fixture"}).Respond(context.Background(), map[string]any{"input": "Reply OK.", "max_output_tokens": 32})
	if err != nil || response["status"] != "incomplete" || len(array(response["output"])) != 0 || number(object(response["usage"])["total_tokens"]) != 47 {
		t.Fatal(response, err)
	}
}

func TestAdapterPreservesProviderCacheAndReasoningUsage(t *testing.T) {
	for _, test := range []struct {
		name, format                     string
		usage                            map[string]any
		input, cached, output, reasoning int
	}{
		{"chat-details", Chat, map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "prompt_tokens_details": map[string]any{"cached_tokens": 80}, "completion_tokens_details": map[string]any{"reasoning_tokens": 6}}, 100, 80, 20, 6},
		{"chat-cache-hit", Chat, map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "prompt_cache_hit_tokens": 70}, 100, 70, 20, 0},
		{"anthropic", Anthropic, map[string]any{"input_tokens": 10, "cache_read_input_tokens": 70, "cache_creation_input_tokens": 20, "output_tokens": 12}, 100, 70, 12, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := map[string]any{"usage": test.usage}
				if test.format == Chat {
					body["choices"] = []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": "observed"}}}
				} else {
					body["stop_reason"] = "end_turn"
					body["content"] = []any{map[string]any{"type": "text", "text": "observed"}}
				}
				json.NewEncoder(w).Encode(body)
			}))
			defer server.Close()
			response, err := New(Config{BaseURL: server.URL, Model: "local", Format: test.format}).Respond(context.Background(), map[string]any{"input": "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			u := object(response["usage"])
			if number(u["input_tokens"]) != test.input || number(u["output_tokens"]) != test.output || number(u["total_tokens"]) != test.input+test.output || number(object(u["input_tokens_details"])["cached_tokens"]) != test.cached || number(object(u["output_tokens_details"])["reasoning_tokens"]) != test.reasoning {
				t.Fatal(u)
			}
		})
	}
}

func TestDiscoveryOrderKeepsToolsAndHistoryPrefixStable(t *testing.T) {
	definition := func(name string) any {
		return map[string]any{"type": "function", "name": name, "description": "fixed", "parameters": map[string]any{"type": "object"}}
	}
	a, err := tools([]any{definition("z"), definition("a")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := tools([]any{definition("a"), definition("z")})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatal("tool discovery order changed cacheable prefix")
	}
	c := New(Config{Model: "local"})
	before := []any{map[string]any{"type": "message", "role": "user", "content": "stable task"}, map[string]any{"type": "function_call", "name": "a", "call_id": "call-stable", "arguments": "{}"}, map[string]any{"type": "function_call_output", "call_id": "call-stable", "output": "stable evidence"}}
	r1, e := c.chatRequest(map[string]any{"instructions": "stable policy", "input": before}, a)
	if e != nil {
		t.Fatal(e)
	}
	after := append(append([]any{}, before...), map[string]any{"type": "message", "role": "user", "content": "new observation"})
	r2, e := c.chatRequest(map[string]any{"instructions": "stable policy", "input": after}, b)
	if e != nil {
		t.Fatal(e)
	}
	messages := array(r1["messages"])
	if !reflect.DeepEqual(r1["tools"], r2["tools"]) || !reflect.DeepEqual(messages, array(r2["messages"])[:len(messages)]) {
		t.Fatal("new observation rewrote prior prompt prefix")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStreamAnthropicOfficialAddsEphemeralCacheControlOnlyOnOfficialHost(t *testing.T) {
	for _, tc := range []struct {
		baseURL   string
		wantCache bool
	}{
		{"https://api.anthropic.com/v1", true},
		{"https://gateway.example.test/v1", false},
	} {
		var sent map[string]any
		httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			_ = json.NewDecoder(r.Body).Decode(&sent)
			sse := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
				"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
				"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n"
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		})}
		c := New(Config{BaseURL: tc.baseURL, Model: "claude-test", Token: "k", Format: Anthropic, Client: httpClient})
		if _, err := c.Stream(context.Background(), map[string]any{"input": "hi"}, nil); err != nil {
			t.Fatal(tc.baseURL, err)
		}
		_, hasCache := sent["cache_control"]
		if hasCache != tc.wantCache {
			t.Fatalf("%s: cache_control present=%v, want %v (sent=%v)", tc.baseURL, hasCache, tc.wantCache, sent)
		}
	}
}

func TestStreamAndRespondDoNotMutateCallerInputMap(t *testing.T) {
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	c := New(Config{BaseURL: "https://api.example.test/v1", Model: "gpt-test", Token: "k", Format: Responses, Client: httpClient})
	input := map[string]any{"input": "hi"}
	if _, err := c.Stream(context.Background(), input, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Respond(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if _, mutatedModel := input["model"]; mutatedModel {
		t.Fatalf("caller input map was mutated with model: %v", input)
	}
	if _, mutatedStream := input["stream"]; mutatedStream {
		t.Fatalf("caller input map was mutated with stream: %v", input)
	}
}

func TestChatStreamSeparatesUnindexedToolCallsAndDeduplicatesEchoedID(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"id":"call_1","function":{"name":"first","arguments":"{\"a\":1}"}},{"id":"call_2","function":{"name":"second","arguments":"{\"b\":"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"id":"call_2","function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
		"",
	}, "\n\n")
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
	})}
	c := New(Config{BaseURL: "https://api.example.test/v1", Model: "chat-test", Token: "k", Format: Chat, Client: httpClient})
	defs := []any{
		map[string]any{"type": "function", "name": "first", "parameters": map[string]any{"type": "object"}},
		map[string]any{"type": "function", "name": "second", "parameters": map[string]any{"type": "object"}},
	}
	resp, err := c.Stream(context.Background(), map[string]any{"input": "go", "tools": defs}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := array(resp["output"])
	if len(out) != 2 {
		t.Fatalf("expected 2 tool calls, got %+v", out)
	}
	c0, c1 := object(out[0]), object(out[1])
	if str(c0["call_id"]) != "call_1" || str(c0["name"]) != "first" || str(c0["arguments"]) != `{"a":1}` {
		t.Fatalf("unexpected first call: %+v", c0)
	}
	if str(c1["call_id"]) != "call_2" || str(c1["name"]) != "second" || str(c1["arguments"]) != `{"b":2}` {
		t.Fatalf("unexpected second call: %+v", c1)
	}
}
