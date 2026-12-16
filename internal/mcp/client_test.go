package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStdioMCPCrashHelper(t *testing.T) {
	if os.Getenv("BAIZ_TEST_MCP_CRASH_HELPER") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "Fatal MCP startup error: missing API_TOKEN")
	os.Exit(2)
}

func TestStdioLifecycleAndCancellation(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := Attach(a, a, func() { a.Close(); b.Close() })
	defer c.Close()
	go func() {
		scan := bufio.NewScanner(b)
		encoder := json.NewEncoder(b)
		for scan.Scan() {
			var v map[string]any
			json.Unmarshal(scan.Bytes(), &v)
			if v["method"] == "initialize" {
				encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": v["id"], "result": map[string]any{"capabilities": map[string]any{}}})
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := c.Init(ctx); err != nil {
		t.Fatal(err)
	}
	callctx, stop := context.WithCancel(ctx)
	go func() { time.Sleep(10 * time.Millisecond); stop() }()
	if _, err := c.Call(callctx, "tools/call", map[string]any{}); err == nil {
		t.Fatal("cancelled MCP succeeded")
	}
}

type mcpRoundTripFunc func(*http.Request) (*http.Response, error)

func (f mcpRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPSSEReconstructsMultilineEventsAndIgnoresKeepalives(t *testing.T) {
	c := HTTP("http://mcp.example.test/sse", "secret")
	c.http = &http.Client{Transport: mcpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		sse := strings.Join([]string{
			": keepalive comment",
			"event: ping",
			"data: not-json-ping",
			"",
			"event: message",
			`data: {"jsonrpc":"2.0","id":1,`,
			`data: "result":{"tools":[{"name":"demo"}]}}`,
			"",
			"data: [DONE]",
			"",
		}, "\n")
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sse)),
			Request:    r,
		}, nil
	})}
	raw, err := c.Call(context.Background(), "tools/list", map[string]any{})
	if err != nil || !strings.Contains(string(raw), `"demo"`) {
		t.Fatalf("expected multiline SSE response, got raw=%s err=%v", raw, err)
	}
}

func TestStdioStartupCrashIncludesStderrDiagnostic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env := append(os.Environ(), "BAIZ_TEST_MCP_CRASH_HELPER=1")
	c, err := Stdio(ctx, os.Args[0], []string{"-test.run=^TestStdioMCPCrashHelper$"}, env, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Init(ctx)
	if err == nil || !strings.Contains(err.Error(), "missing API_TOKEN") {
		t.Fatalf("expected stderr diagnostic in MCP failure, got %v", err)
	}
}
