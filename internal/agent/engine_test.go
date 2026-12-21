package agent

import (
	"baiz/internal/agent/contract"
	"baiz/internal/modelapi"
	"baiz/internal/storage"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type modelFunc func(context.Context, contract.Request, func(string) error) (contract.Response, error)

func (f modelFunc) Stream(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
	return f(ctx, r, d)
}
func testSpec(t *testing.T, p Provider) Spec {
	t.Helper()
	root := t.TempDir()
	return Spec{Workspace: root, Home: filepath.Join(root, ".baiz-agent"), Database: filepath.Join(root, "agent.sqlite"), ThreadID: "session_test", System: "You are a test agent", Prompt: "read input.txt", Provider: p, ContextWindow: 16000, MaxOutput: 1000, Concurrency: 1, ToolConcurrency: 2, Env: []string{"PATH=/usr/bin:/bin"}}
}
func TestNativeToolLoopPersistsAndResumes(t *testing.T) {
	step := 0
	p := modelFunc(func(ctx context.Context, r contract.Request, delta func(string) error) (contract.Response, error) {
		step++
		switch step {
		case 1:
			return contract.Response{Calls: []contract.Call{{ID: "call_1", Name: "workspace_read", Arguments: json.RawMessage(`{"path":"input.txt"}`)}}, Usage: contract.Usage{Input: 20, Output: 5, Total: 25}}, nil
		case 2:
			if last := r.Messages[len(r.Messages)-1]; last.Role != "tool" || last.CallID != "call_1" || last.Text != "local fixture" {
				t.Fatalf("tool result not paired: %#v", r.Messages)
			}
			if err := delta("verified"); err != nil {
				return contract.Response{}, err
			}
			return contract.Response{Text: "verified", Usage: contract.Usage{Input: 30, Output: 4, Total: 34}}, nil
		default:
			if len(r.Messages) < 5 {
				t.Fatal("history not restored")
			}
			return contract.Response{Text: "follow-up"}, nil
		}
	})
	s := testSpec(t, p)
	os.WriteFile(filepath.Join(s.Workspace, "input.txt"), []byte("local fixture"), 0600)
	out, err := Run(context.Background(), s, Callbacks{})
	if err != nil || out != "verified" {
		t.Fatal(out, err)
	}
	db, err := storage.Open(s.Database)
	if err != nil {
		t.Fatal(err)
	}
	state, err := db.Load(s.ThreadID)
	if err != nil || state.Phase != "completed" || state.Usage.Total != 59 {
		t.Fatal(state, err)
	}
	events, _ := db.Events(s.ThreadID, 0)
	if len(events) < 10 {
		t.Fatal("missing durable events")
	}
	db.Close()
	s.Prompt = "follow up"
	out, err = Run(context.Background(), s, Callbacks{})
	if err != nil || out != "follow-up" {
		t.Fatal(out, err)
	}
}
func TestInterruptedModelDoesNotDispatchTools(t *testing.T) {
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		d("partial")
		return contract.Response{Calls: []contract.Call{{ID: "danger", Name: "workspace_write", Arguments: json.RawMessage(`{"path":"unexpected","content":"bad"}`)}}}, errors.New("stream disconnected")
	})
	s := testSpec(t, p)
	_, err := Run(context.Background(), s, Callbacks{})
	if err == nil {
		t.Fatal("expected interruption")
	}
	if _, err = os.Stat(filepath.Join(s.Workspace, "unexpected")); !os.IsNotExist(err) {
		t.Fatal("partial model call was executed")
	}
}
func TestConcurrentSessionWriterRejectedAndCancelSettles(t *testing.T) {
	entered := make(chan struct{})
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		close(entered)
		<-ctx.Done()
		return contract.Response{}, ctx.Err()
	})
	s := testSpec(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := Run(ctx, s, Callbacks{}); done <- err }()
	<-entered
	if _, err := Run(context.Background(), s, Callbacks{}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not propagate")
	}
	db, _ := storage.Open(s.Database)
	defer db.Close()
	state, _ := db.Load(s.ThreadID)
	if state.Phase != "paused" {
		t.Fatal(state.Phase)
	}
}
func TestUnknownToolOutcomeCannotBeReplayed(t *testing.T) {
	s := testSpec(t, modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		t.Fatal("model called before reconciliation")
		return contract.Response{}, nil
	}))
	db, _ := storage.Open(s.Database)
	state := contract.State{ID: s.ThreadID, Phase: "executing_tools", Dispatching: "external_write"}
	if err := db.Commit(&state, "tool.started", nil); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Run(context.Background(), s, Callbacks{}); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
		t.Fatal(err)
	}
}
func TestChildUsesIndependentContextAndOneModelSlot(t *testing.T) {
	var parentSteps atomic.Int32
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		if r.System == "child rules" {
			if len(r.Messages) != 1 || r.Messages[0].Text != "specific child problem" {
				t.Fatal("child inherited parent history")
			}
			return contract.Response{Text: "child evidence"}, nil
		}
		if parentSteps.Add(1) == 1 {
			return contract.Response{Calls: []contract.Call{{ID: "spawn1", Name: "agent_spawn", Arguments: json.RawMessage(`{"role":"research","prompt":"specific child problem"}`)}}}, nil
		}
		return contract.Response{Text: "parent complete"}, nil
	})
	s := testSpec(t, p)
	s.Roles = []Role{{ID: "research", Name: "Research", Instructions: "child rules"}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := Run(ctx, s, Callbacks{}); err != nil {
		t.Fatal(err)
	}
}

func TestSteerDuringTextOnlyResponseIsConsumedBeforeCompletion(t *testing.T) {
	var s Spec
	steps := 0
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		steps++
		if steps == 1 {
			db, err := storage.Open(s.Database)
			if err != nil {
				return contract.Response{}, err
			}
			err = db.Enqueue("late_input", s.ThreadID, "new constraint")
			db.Close()
			if err != nil {
				return contract.Response{}, err
			}
			return contract.Response{Text: "initial answer"}, nil
		}
		if r.Messages[len(r.Messages)-1].Text != "new constraint" {
			t.Fatal("steering input lost")
		}
		return contract.Response{Text: "updated answer"}, nil
	})
	s = testSpec(t, p)
	out, err := Run(context.Background(), s, Callbacks{})
	if err != nil || steps != 2 || out != "updated answer" {
		t.Fatal(out, steps, err)
	}
}
func TestReconciledToolIsNotExecutedAgain(t *testing.T) {
	s := testSpec(t, modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		return contract.Response{Text: "recovered"}, nil
	}))
	db, _ := storage.Open(s.Database)
	state := contract.State{ID: s.ThreadID, Phase: "failed", Dispatching: "call_1", Messages: []contract.Message{{Role: "assistant", Calls: []contract.Call{{ID: "call_1", Name: "shell", Arguments: json.RawMessage(`{"command":"touch must-not-run"}`)}}}}, Pending: []contract.Call{{ID: "call_1", Name: "shell"}}}
	db.Commit(&state, "unknown", nil)
	db.Close()
	if err := Reconcile(s.Database, s.Home, s.ThreadID, "call_1", "command already finished"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), s, Callbacks{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Workspace, "must-not-run")); !os.IsNotExist(err) {
		t.Fatal("tool replayed")
	}
}

func TestSavedChildSessionCanResumeWithoutForkingHistory(t *testing.T) {
	rootSteps := 0
	childSteps := 0
	childID := ""
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		if r.System == "child rules" {
			childSteps++
			if childSteps == 2 && len(r.Messages) < 3 {
				t.Fatal("child history lost on resume")
			}
			return contract.Response{Text: "child result"}, nil
		}
		rootSteps++
		if rootSteps == 1 {
			return contract.Response{Calls: []contract.Call{{ID: "spawn1", Name: "agent_spawn", Arguments: json.RawMessage(`{"role":"r","prompt":"first problem"}`)}}}, nil
		}
		if rootSteps == 4 {
			raw, _ := json.Marshal(map[string]string{"id": childID, "prompt": "follow-up"})
			return contract.Response{Calls: []contract.Call{{ID: "resume1", Name: "agent_resume", Arguments: raw}}}, nil
		}
		return contract.Response{Text: "root result"}, nil
	})
	s := testSpec(t, p)
	s.Roles = []Role{{ID: "r", Instructions: "child rules"}}
	cb := Callbacks{Subagent: func(e SubagentEvent) error {
		if e.Kind == "started" {
			childID = e.ThreadID
		}
		return nil
	}}
	if _, err := Run(context.Background(), s, cb); err != nil {
		t.Fatal(err)
	}
	if rootSteps != 3 || childSteps != 1 {
		t.Fatal(rootSteps, childSteps)
	}
	s.Prompt = "resume child"
	if _, err := Run(context.Background(), s, cb); err != nil {
		t.Fatal(err)
	}
	if childSteps != 2 {
		t.Fatal("child not resumed", childSteps)
	}
}

func TestIdleSessionReleasesItsWriterAndCanResume(t *testing.T) {
	s := testSpec(t, modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		<-ctx.Done()
		return contract.Response{}, ctx.Err()
	}))
	// Only the intentionally idle run needs an accelerated watchdog. The
	// resume checks writer release, independent of scheduler or disk speed.
	idle := s
	idle.IdleTimeout = 25 * time.Millisecond
	_, err := Run(context.Background(), idle, Callbacks{})
	if err == nil || !strings.Contains(err.Error(), "闲置") {
		t.Fatal(err)
	}
	s.Provider = modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		return contract.Response{Text: "resumed"}, nil
	})
	out, err := Run(context.Background(), s, Callbacks{})
	if err != nil || out != "resumed" {
		t.Fatal(out, err)
	}
}
func TestCompletedChildrenDoNotConsumeActiveQuota(t *testing.T) {
	children := map[string]*child{}
	for i := 0; i < 100; i++ {
		done := make(chan struct{})
		close(done)
		children[fmt.Sprint(i)] = &child{done: done}
	}
	if activeChildCount(children) != 0 {
		t.Fatal("historical sessions consumed runtime slots")
	}
}

func TestToollessRoleCannotExecuteModelReturnedCommands(t *testing.T) {
	s := testSpec(t, modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
		return contract.Response{Calls: []contract.Call{{ID: "forbidden", Name: "workspace_write", Arguments: json.RawMessage(`{"path":"forbidden.txt","content":"bad"}`)}}}, nil
	}))
	s.NoTools = true
	if _, err := Run(context.Background(), s, Callbacks{}); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Workspace, "forbidden.txt")); !os.IsNotExist(err) {
		t.Fatal("tool-less role executed a command")
	}
}

func TestIncompleteOutputEscalatesOnceWithoutDispatch(t *testing.T) {
	var limits []int
	steps := 0
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		steps++
		limits = append(limits, r.MaxOutput)
		switch steps {
		case 1:
			return contract.Response{Calls: []contract.Call{{ID: "truncated", Name: "workspace_write", Arguments: json.RawMessage(`{"path":"truncated.txt","content":"bad"}`)}}, Incomplete: true, Usage: contract.Usage{Output: 1000, Reasoning: 990}}, nil
		case 2:
			for _, message := range r.Messages {
				if strings.Contains(message.Text, "上限提高到 2000") {
					return contract.Response{Text: "recovered"}, nil
				}
			}
			t.Fatal("escalation hint missing")
		}
		return contract.Response{}, errors.New("unexpected extra call")
	})
	s := testSpec(t, p)
	out, err := Run(context.Background(), s, Callbacks{})
	if err != nil || out != "recovered" || steps != 2 || fmt.Sprint(limits) != "[1000 2000]" {
		t.Fatal(out, steps, limits, err)
	}
	if _, err = os.Stat(filepath.Join(s.Workspace, "truncated.txt")); !os.IsNotExist(err) {
		t.Fatal("truncated tool batch was executed")
	}
}

func TestRepeatedIncompleteOutputStopsWithActionableError(t *testing.T) {
	calls := 0
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		calls++
		return contract.Response{Incomplete: true, Usage: contract.Usage{Output: int64(r.MaxOutput), Reasoning: int64(r.MaxOutput) - 3}}, nil
	})
	s := testSpec(t, p)
	_, err := Run(context.Background(), s, Callbacks{})
	var exhausted *CorrectionExhaustedError
	if calls != 2 || !errors.As(err, &exhausted) || !strings.Contains(err.Error(), "max_output_tokens") {
		t.Fatal(calls, err)
	}
}

func TestIncompleteOutputWithoutExplicitLimitStopsImmediately(t *testing.T) {
	calls := 0
	p := modelFunc(func(ctx context.Context, r contract.Request, d func(string) error) (contract.Response, error) {
		calls++
		if r.MaxOutput != 0 {
			t.Fatalf("provider received max output %d while the task left it unset", r.MaxOutput)
		}
		return contract.Response{Text: "partial", Incomplete: true, Usage: contract.Usage{Output: 8192, Reasoning: 8189}}, nil
	})
	s := testSpec(t, p)
	s.MaxOutput = 0
	text, err := Run(context.Background(), s, Callbacks{})
	var exhausted *CorrectionExhaustedError
	if calls != 1 || !errors.As(err, &exhausted) || !strings.Contains(err.Error(), "未指定（服务端决定）") || text != "partial" {
		t.Fatal(calls, text, err)
	}
}

func TestToolCallFormatFeedback(t *testing.T) {
	for _, tc := range []struct {
		name                string
		noTools, persistent bool
		wantCalls           int
	}{{"corrected", true, false, 2}, {"exhausted", true, true, 3}, {"operational", false, true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			spec := testSpec(t, modelFunc(func(_ context.Context, req contract.Request, _ func(string) error) (contract.Response, error) {
				calls++
				if calls > 1 {
					found := false
					for _, message := range req.Messages {
						if strings.Contains(message.Text, "duplicate_call_id") && strings.Contains(message.Text, "只返回请求的文本结果") {
							found = true
						}
					}
					if !found || len(req.Tools) != 0 {
						t.Fatal("expected tool-free correction feedback")
					}
				}
				if calls == 1 || tc.persistent {
					return contract.Response{}, modelapi.ToolCallError("duplicate_call_id", 2, 1, 0)
				}
				return contract.Response{Text: "报告完成"}, nil
			}))
			spec.NoTools = tc.noTools
			text, err := Run(context.Background(), spec, Callbacks{})
			var exhausted *CorrectionExhaustedError
			if calls != tc.wantCalls || (!tc.persistent && (err != nil || text != "报告完成")) || (tc.persistent && tc.noTools && !errors.As(err, &exhausted)) || (!tc.noTools && !modelapi.IsToolCallError(err)) {
				t.Fatalf("calls=%d text=%q err=%v", calls, text, err)
			}
		})
	}
}

func TestRejectedInputPersistsInterruptedTurn(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
		wantCalls       int
	}{
		{"budget", "recent context exceeds input budget", 0},
		{"arguments", "invalid_tool_arguments", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			spec := testSpec(t, modelFunc(func(context.Context, contract.Request, func(string) error) (contract.Response, error) {
				calls++
				return contract.Response{}, modelapi.ToolCallError("invalid_tool_arguments", 1, 0, 9)
			}))
			if tc.name == "budget" {
				spec.Snapshot = &contract.Request{Messages: []contract.Message{{Role: "user", Text: "prior input"}}}
				spec.Prompt = strings.Repeat("x", spec.ContextWindow*2)
			}
			_, runErr := Run(context.Background(), spec, Callbacks{})
			if calls != tc.wantCalls || runErr == nil || !strings.Contains(runErr.Error(), tc.wantError) {
				t.Fatalf("provider calls=%d, error=%v", calls, runErr)
			}
			db, err := storage.Open(spec.Database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			state, err := db.Load(spec.ThreadID)
			if err != nil || state.Phase != "interrupted" || state.Error != runErr.Error() {
				t.Fatalf("phase=%q error=%q load=%v", state.Phase, state.Error, err)
			}
			events, err := db.Events(spec.ThreadID, 0)
			if err != nil || len(events) == 0 {
				t.Fatal("missing turn events", err)
			}
			last := events[len(events)-1]
			var stopped struct{ Phase, Error string }
			if last.Kind != "turn.stopped" || json.Unmarshal(last.Data, &stopped) != nil || stopped.Phase != state.Phase || stopped.Error != state.Error {
				t.Fatalf("unexpected final event %s: %s", last.Kind, last.Data)
			}
		})
	}
}

func TestEngineRecoversFromOversizedParallelToolBatchViaRecentToolArchiving(t *testing.T) {
	modelCalls := 0
	spec := testSpec(t, modelFunc(func(_ context.Context, r contract.Request, _ func(string) error) (contract.Response, error) {
		modelCalls++
		// Compaction request uses the summarization system prompt.
		if strings.Contains(r.System, "Summarize task data faithfully") {
			return contract.Response{Text: "已汇总历史检查，继续下一步。", Usage: contract.Usage{Total: 20}}, nil
		}
		return contract.Response{Text: "恢复成功并继续执行。", Usage: contract.Usage{Total: 30}}, nil
	}))
	spec.ContextWindow = 20000
	spec.MaxOutput = 1000
	// Seed history with a prior turn plus a giant 4-tool parallel batch whose
	// combined tool outputs alone exceed the 20k local window.
	spec.Snapshot = &contract.Request{
		Messages: []contract.Message{
			{Role: "user", Text: "analyze app"},
			{Role: "assistant", Calls: []contract.Call{{ID: "c1", Name: "workspace_read"}, {ID: "c2", Name: "workspace_read"}, {ID: "c3", Name: "workspace_read"}, {ID: "c4", Name: "workspace_read"}}},
			{Role: "tool", CallID: "c1", Text: strings.Repeat("A", 14000)},
			{Role: "tool", CallID: "c2", Text: strings.Repeat("B", 14000)},
			{Role: "tool", CallID: "c3", Text: strings.Repeat("C", 14000)},
			{Role: "tool", CallID: "c4", Text: strings.Repeat("D", 14000)},
		},
	}
	spec.Prompt = ""
	out, err := Run(context.Background(), spec, Callbacks{})
	if err != nil {
		t.Fatalf("expected oversized tool batch to auto-archive and recover instead of failing: %v", err)
	}
	if out != "恢复成功并继续执行。" || modelCalls < 1 {
		t.Fatalf("unexpected recovery result: out=%q calls=%d", out, modelCalls)
	}
}
