package agent

import (
	"baiz/internal/agent/tool"
	"baiz/internal/modelapi"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"baiz/internal/agent/contract"
	"baiz/internal/storage"
)

func TestMalformedModelBatchIsReturnedForCorrectionBeforeAnyDispatch(t *testing.T) {
	calls := 0
	spec := testSpec(t, modelFunc(func(ctx context.Context, request contract.Request, delta func(string) error) (contract.Response, error) {
		calls++
		if calls == 1 {
			return contract.Response{Calls: []contract.Call{
				{ID: "valid-first", Name: "workspace_write", Arguments: json.RawMessage(`{"path":"must-not-exist","content":"never dispatch"}`)},
				{ID: "bad-second", Name: "workspace_write", Arguments: json.RawMessage(`{"path":`)},
			}}, nil
		}
		if calls != 2 {
			t.Fatal("unexpected correction loop", calls)
		}
		last := request.Messages[len(request.Messages)-1]
		if last.Role != "user" || !strings.Contains(last.Text, "invalid tool batch") || !strings.Contains(last.Text, "未派发") {
			t.Fatal("precise failure not sent back", last)
		}
		return contract.Response{Text: "corrected"}, nil
	}))
	out, err := Run(context.Background(), spec, Callbacks{})
	if err != nil || out != "corrected" || calls != 2 {
		t.Fatal(out, err, calls)
	}
	if _, err := os.Stat(filepath.Join(spec.Workspace, "must-not-exist")); !os.IsNotExist(err) {
		t.Fatal("part of rejected batch executed")
	}
	db, err := storage.Open(spec.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	events, err := db.Events(spec.ThreadID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if strings.Contains(string(event.Data), "bad-second") {
			found = true
		}
	}
	if !found {
		t.Fatal("rejected raw batch not preserved")
	}
}

func TestModelCorrectionBudgetParksAndCanResume(t *testing.T) {
	calls := 0
	spec := testSpec(t, modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		calls++
		return contract.Response{}, nil
	}))
	_, err := Run(context.Background(), spec, Callbacks{})
	var exhausted *CorrectionExhaustedError
	if !errors.As(err, &exhausted) || calls != maxModelCorrections+1 {
		t.Fatal("unbounded or missing correction", calls, err)
	}
	db, err := storage.Open(spec.Database)
	if err != nil {
		t.Fatal(err)
	}
	state, err := db.Load(spec.ThreadID)
	db.Close()
	if err != nil || state.Phase != "interrupted" || state.Dispatching != "" {
		t.Fatal(state, err)
	}
	spec.Provider = modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		return contract.Response{Text: "resumed"}, nil
	})
	out, err := Run(context.Background(), spec, Callbacks{})
	if err != nil || out != "resumed" {
		t.Fatal(out, err)
	}
}

func TestIncompleteResponseNeverDispatchesItsCalls(t *testing.T) {
	calls := 0
	spec := testSpec(t, modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		calls++
		if calls == 1 {
			return contract.Response{Incomplete: true, Calls: []contract.Call{{ID: "partial", Name: "workspace_write", Arguments: json.RawMessage(`{"path":"partial","content":"not executed"}`)}}}, nil
		}
		return contract.Response{Text: "complete"}, nil
	}))
	if _, err := Run(context.Background(), spec, Callbacks{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(spec.Workspace, "partial")); !os.IsNotExist(err) {
		t.Fatal("incomplete response executed")
	}
}

func TestTransientModelErrorIsFeedbackButLongRateLimitIsNotBusyRetried(t *testing.T) {
	for _, long := range []bool{false, true} {
		t.Run(fmt.Sprint(long), func(t *testing.T) {
			calls := 0
			spec := testSpec(t, modelFunc(func(ctx context.Context, req contract.Request, delta func(string) error) (contract.Response, error) {
				calls++
				if calls == 1 {
					if long {
						return contract.Response{}, &modelapi.APIError{Phase: "http", Retryable: true, RetryAfter: time.Minute, HTTPStatus: 429, Message: "synthetic long throttle"}
					}
					return contract.Response{}, io.ErrUnexpectedEOF
				}
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text, "unexpected EOF") {
					t.Fatal("stream error missing from feedback")
				}
				return contract.Response{Text: "recovered"}, nil
			}))
			out, err := Run(context.Background(), spec, Callbacks{})
			if long {
				if err == nil || calls != 1 {
					t.Fatal("long throttle busy retried", calls, err)
				}
			} else if err != nil || out != "recovered" || calls != 2 {
				t.Fatal(out, calls, err)
			}
		})
	}
	// Already-exhausted modelapi retries must not be multiplied by self-correction.
	if recoverableModelResponseError(&modelapi.APIError{Phase: "http", HTTPStatus: 503, Retryable: true, RetriesExhausted: true}) {
		t.Fatal("exhausted modelapi retries should not trigger another self-correction loop")
	}
}

func TestReadOnlyMCPFailureIsReturnedButUnknownWriteRemainsUnreplayed(t *testing.T) {
	for _, read := range []bool{false, true} {
		t.Run(fmt.Sprint(read), func(t *testing.T) {
			spec := testSpec(t, nil)
			spec.GuardDisabled = true
			db, err := storage.Open(spec.Database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			call := contract.Call{ID: "call", Name: "external__operation", Arguments: json.RawMessage(`{}`)}
			e := &engine{spec: spec, store: db, state: contract.State{ID: spec.ThreadID, Phase: "executing_tools", Pending: []contract.Call{call}}, tools: map[string]runtimeTool{}}
			e.tools[call.Name] = runtimeTool{control: true, definition: contract.Tool{Name: call.Name, Schema: tool.Object(map[string]any{}), ReadOnly: read}, run: func(context.Context, contract.Call) (contract.ToolResult, error) {
				return contract.ToolResult{}, io.EOF
			}}
			result, err := e.execute(context.Background(), call)
			if read {
				if err != nil || !result.Error || !strings.Contains(result.Text, "EOF") {
					t.Fatal(result, err)
				}
			} else {
				var unknown *UnknownToolOutcomeError
				if !errors.As(err, &unknown) || e.state.Dispatching != call.ID {
					t.Fatal("unknown write cleared or replayed", err, e.state)
				}
			}
		})
	}
}

func TestCancellationDuringCorrectionDoesNotCallModelAgain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	spec := testSpec(t, modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		calls++
		return contract.Response{}, nil
	}))
	_, err := Run(ctx, spec, Callbacks{Event: func(kind, text string) error {
		if kind == "self_correction" {
			cancel()
		}
		return nil
	}})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("cancelled correction continued", calls, err)
	}
}
