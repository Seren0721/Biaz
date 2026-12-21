package modelapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func sseOKResponse(req *http.Request) *http.Response {
	body := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"recovered\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n"
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func stubRetryClock(t *testing.T, jitter time.Duration) *[]time.Duration {
	t.Helper()
	origSleep, origJitter := streamRetrySleep, streamRetryJitter
	var delays []time.Duration
	streamRetrySleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		delays = append(delays, d)
		return nil
	}
	streamRetryJitter = func(maxJitter time.Duration) time.Duration {
		if jitter > maxJitter {
			return maxJitter
		}
		return jitter
	}
	t.Cleanup(func() {
		streamRetrySleep = origSleep
		streamRetryJitter = origJitter
	})
	return &delays
}

func TestStreamRetriesWithExponentialBackoffAcrossTransientStatuses(t *testing.T) {
	delays := stubRetryClock(t, 0)
	statuses := []int{429, 502, 529, 408}
	calls := 0
	client := New(Config{
		BaseURL: "https://provider.invalid/v1",
		Model:   "fixture",
		Format:  Responses,
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls <= len(statuses) {
				return &http.Response{
					StatusCode: statuses[calls-1],
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"busy"}}`)),
					Request:    r,
				}, nil
			}
			return sseOKResponse(r), nil
		})},
	})
	out, err := client.Stream(context.Background(), map[string]any{"input": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	if err != nil || Text(out) != "recovered" || calls != 5 {
		t.Fatalf("expected recovery on attempt 5, calls=%d text=%q err=%v", calls, Text(out), err)
	}
	want := []time.Duration{1 * time.Second, 3 * time.Second, 8 * time.Second, 20 * time.Second}
	if len(*delays) != len(want) {
		t.Fatalf("delays=%v, want=%v", *delays, want)
	}
	for i := range want {
		if (*delays)[i] != want[i] {
			t.Fatalf("delay[%d]=%v, want=%v", i, (*delays)[i], want[i])
		}
	}
}

func TestStreamRespectsModerateRetryAfterAndCapsExcessiveRetryAfter(t *testing.T) {
	delays := stubRetryClock(t, 100*time.Millisecond)
	calls := 0
	client := New(Config{
		BaseURL: "https://provider.invalid/v1",
		Model:   "fixture",
		Format:  Responses,
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{
					StatusCode: 429,
					Header:     http.Header{"Retry-After": []string{"15"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded"}}`)),
					Request:    r,
				}, nil
			}
			return sseOKResponse(r), nil
		})},
	})
	out, err := client.Stream(context.Background(), map[string]any{"input": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	if err != nil || Text(out) != "recovered" || calls != 2 {
		t.Fatalf("expected Retry-After=15s to be honored, calls=%d err=%v", calls, err)
	}
	if len(*delays) != 1 || (*delays)[0] != 15*time.Second+100*time.Millisecond {
		t.Fatalf("unexpected Retry-After delay: %v", *delays)
	}

	// Retry-After > 45s fails fast without waiting and marks RetriesExhausted.
	*delays = nil
	longCalls := 0
	longClient := New(Config{
		BaseURL: "https://provider.invalid/v1",
		Model:   "fixture",
		Format:  Responses,
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			longCalls++
			return &http.Response{
				StatusCode: 429,
				Header:     http.Header{"Retry-After": []string{"120"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded"}}`)),
				Request:    r,
			}, nil
		})},
	})
	_, err = longClient.Stream(context.Background(), map[string]any{"input": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	var api *APIError
	if !errors.As(err, &api) || !api.RetriesExhausted || longCalls != 1 || len(*delays) != 0 {
		t.Fatalf("excessive Retry-After should abort fast: calls=%d delays=%v err=%v", longCalls, *delays, err)
	}
}

func TestStreamEnforcesCumulativeRetryBudgetAndNonRetryableFastFail(t *testing.T) {
	delays := stubRetryClock(t, 0)
	calls := 0
	client := New(Config{
		BaseURL: "https://provider.invalid/v1",
		Model:   "fixture",
		Format:  Responses,
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: 429,
				Header:     http.Header{"Retry-After": []string{"40"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded"}}`)),
				Request:    r,
			}, nil
		})},
	})
	_, err := client.Stream(context.Background(), map[string]any{"input": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	var api *APIError
	// 40s + 40s = 80s <= 90s budget; 3rd wait would reach 120s > 90s -> stops after 3 attempts (2 waits).
	if !errors.As(err, &api) || !api.RetriesExhausted || calls != 3 || len(*delays) != 2 {
		t.Fatalf("cumulative retry budget not enforced: calls=%d delays=%v err=%v", calls, *delays, err)
	}

	// Quota exceeded is never retried.
	*delays = nil
	quotaCalls := 0
	quotaClient := New(Config{
		BaseURL: "https://provider.invalid/v1",
		Model:   "fixture",
		Format:  Responses,
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			quotaCalls++
			return &http.Response{
				StatusCode: 429,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"insufficient_quota"}}`)),
				Request:    r,
			}, nil
		})},
	})
	_, err = quotaClient.Stream(context.Background(), map[string]any{"input": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	if !errors.As(err, &api) || api.Retryable || quotaCalls != 1 || len(*delays) != 0 {
		t.Fatalf("quota error must not be retried: calls=%d delays=%v err=%v", quotaCalls, *delays, err)
	}
}

func TestStreamRetryCancelsImmediatelyOnContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	origSleep := streamRetrySleep
	streamRetrySleep = func(c context.Context, _ time.Duration) error {
		cancel()
		return c.Err()
	}
	t.Cleanup(func() { streamRetrySleep = origSleep })

	calls := 0
	client := New(Config{
		BaseURL: "https://provider.invalid/v1",
		Model:   "fixture",
		Format:  Responses,
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
		})},
	})
	_, err := client.Stream(ctx, map[string]any{"input": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("expected immediate cancellation during retry sleep: calls=%d err=%v", calls, err)
	}
}
