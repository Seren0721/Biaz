package mcp

import (
	"baiz/internal/host"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type stderrBuffer struct {
	mu    sync.Mutex
	b     []byte
	limit int
}

func (s *stderrBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	if n >= s.limit {
		s.b = append(s.b[:0], p[n-s.limit:]...)
	} else {
		if len(s.b)+n > s.limit {
			s.b = append(s.b[:0], s.b[len(s.b)+n-s.limit:]...)
		}
		s.b = append(s.b, p...)
	}
	return n, nil
}

func (s *stderrBuffer) Summary() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	raw := string(s.b)
	s.mu.Unlock()
	text := strings.Join(strings.Fields(strings.ToValidUTF8(raw, "")), " ")
	runes := []rune(text)
	if len(runes) > 600 {
		return "…" + string(runes[len(runes)-600:])
	}
	return text
}

type Client struct {
	mu                  sync.Mutex
	next                int
	input               io.WriteCloser
	scan                *bufio.Scanner
	stderr              *stderrBuffer
	close               func()
	url, token, session string
	http                *http.Client
}

func Attach(in io.WriteCloser, out io.Reader, close func()) *Client {
	s := bufio.NewScanner(out)
	s.Buffer(make([]byte, 65536), 16<<20)
	return &Client{input: in, scan: s, close: close}
}
func Stdio(ctx context.Context, command string, args, env []string, cwd string) (*Client, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.WaitDelay = time.Second
	stderr := &stderrBuffer{limit: 4096}
	cmd.Stderr = stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	process, err := host.Start(cmd)
	if err != nil {
		return nil, err
	}
	var once sync.Once
	client := Attach(in, out, func() { once.Do(func() { in.Close(); process.Kill(); process.Wait() }) })
	client.stderr = stderr
	return client, nil
}
func HTTP(url, token string) *Client {
	return &Client{url: url, token: token, http: &http.Client{Timeout: 2 * time.Minute}}
}
func (c *Client) Close() {
	if c.close != nil {
		c.close()
	}
}
func (c *Client) Init(ctx context.Context) error {
	_, err := c.Call(ctx, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "baiz", "version": "0.1.0"}})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.exchange(ctx, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, false)
	return err
}
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	return c.exchange(ctx, map[string]any{"jsonrpc": "2.0", "id": c.next, "method": method, "params": params}, true)
}
func (c *Client) exchange(ctx context.Context, v map[string]any, response bool) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	id := v["id"]
	decode := func(b []byte) (json.RawMessage, bool, error) {
		var packet struct {
			ID     any             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int
				Message string
			} `json:"error"`
		}
		if err := json.Unmarshal(b, &packet); err != nil {
			return nil, false, err
		}
		if fmt.Sprint(packet.ID) != fmt.Sprint(id) {
			return nil, false, nil
		}
		if packet.Error != nil {
			return nil, true, fmt.Errorf("MCP error %d: %s", packet.Error.Code, packet.Error.Message)
		}
		return packet.Result, true, nil
	}
	if c.url != "" {
		req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-03-26")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if c.session != "" {
			req.Header.Set("Mcp-Session-Id", c.session)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("MCP transport failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("MCP HTTP %d", resp.StatusCode)
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			c.session = sid
		}
		if !response {
			return nil, nil
		}
		if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			s := bufio.NewScanner(io.LimitReader(resp.Body, 16<<20))
			s.Buffer(make([]byte, 65536), 8<<20)
			var dataLines []string
			eventType := ""
			flushEvent := func() (json.RawMessage, bool, error) {
				if len(dataLines) == 0 {
					eventType = ""
					return nil, false, nil
				}
				payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
				kind := eventType
				dataLines = nil
				eventType = ""
				if payload == "" || payload == "[DONE]" || kind == "ping" {
					return nil, false, nil
				}
				return decode([]byte(payload))
			}
			for s.Scan() {
				line := s.Text()
				if line == "" {
					r, ok, e := flushEvent()
					if ok || e != nil {
						return r, e
					}
					continue
				}
				if strings.HasPrefix(line, ":") {
					continue
				}
				if after, found := strings.CutPrefix(line, "event:"); found {
					eventType = strings.TrimSpace(after)
					continue
				}
				if after, found := strings.CutPrefix(line, "data:"); found {
					dataLines = append(dataLines, strings.TrimPrefix(after, " "))
				}
			}
			if err := s.Err(); err != nil {
				return nil, err
			}
			if r, ok, e := flushEvent(); ok || e != nil {
				return r, e
			}
			return nil, fmt.Errorf("MCP stream ended without result")
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
		if err != nil || len(b) > 16<<20 {
			return nil, fmt.Errorf("MCP output too large")
		}
		r, ok, err := decode(b)
		if err == nil && !ok {
			err = fmt.Errorf("MCP response id mismatch")
		}
		return r, err
	}
	if _, err = c.input.Write(append(raw, '\n')); err != nil {
		if detail := c.stderr.Summary(); detail != "" {
			return nil, fmt.Errorf("%w (%s)", err, detail)
		}
		return nil, err
	}
	if !response {
		return nil, nil
	}
	type result struct {
		raw json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		for c.scan.Scan() {
			r, ok, err := decode(c.scan.Bytes())
			if ok || err != nil {
				done <- result{r, err}
				return
			}
		}
		err := c.scan.Err()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		if detail := c.stderr.Summary(); detail != "" {
			err = fmt.Errorf("%w (%s)", err, detail)
		}
		done <- result{nil, err}
	}()
	select {
	case r := <-done:
		return r.raw, r.err
	case <-ctx.Done():
		c.Close()
		<-done
		return nil, ctx.Err()
	}
}
