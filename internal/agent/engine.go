package agent

import (
	agentcontext "baiz/internal/agent/context"
	"baiz/internal/agent/contract"
	"baiz/internal/agent/lifecycle"
	"baiz/internal/agent/scheduler"
	"baiz/internal/agent/session"
	"baiz/internal/agent/turn"
	"baiz/internal/appidentity"
	"baiz/internal/modelapi"
	"baiz/internal/storage"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"baiz/internal/localtime"
)

type child struct {
	id, role, result string
	parent           string
	generation       int64
	delivered        atomic.Bool
	err              error
	done             chan struct{}
	cancel           context.CancelFunc
}
type team struct {
	resources             *scheduler.Resources
	life                  *lifecycle.Group
	models, reads, writes *scheduler.Pool
	mu                    sync.Mutex
	children              map[string]*child
}
type engine struct {
	lastActivity atomic.Int64
	idleExpired  atomic.Bool
	spec         Spec
	cb           Callbacks
	store        *storage.Runtime
	state        contract.State
	team         *team
	tools        map[string]runtimeTool
	toolSources  map[string]toolSource
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

const (
	// defaultMaxOutput reserves context space when the provider decides the
	// actual output limit; it is never sent as max_output_tokens.
	defaultMaxOutput = 8192
	// maxEscalatedOutput gives reasoning-heavy models headroom after a
	// truncated turn without escalating on every retry.
	maxEscalatedOutput = 32768
)

// InitialBudget records the host's planning limits before the first model call.
// The local output reserve can differ from the limit sent to the provider.
type InitialBudget struct {
	ContextWindow        int  `json:"context_window"`
	OutputReserve        int  `json:"output_reserve"`
	DefaultContextWindow bool `json:"default_context_window"`
	DefaultOutputReserve bool `json:"default_output_reserve"`
}

func ResolveInitialBudget(window, output int) InitialBudget {
	b := InitialBudget{ContextWindow: window, OutputReserve: output}
	if window == 0 {
		b.ContextWindow, b.DefaultContextWindow = 128000, true
	}
	if output == 0 {
		b.OutputReserve, b.DefaultOutputReserve = defaultMaxOutput, true
	}
	return b
}

// TaskPauseReason identifies interruptions that park the task and its queue.
func TaskPauseReason(err error) string {
	var budget *agentcontext.RecentContextBudgetError
	if errors.As(err, &budget) {
		return "近期消息触发本地预算保护"
	}
	if modelapi.IsToolCallError(err) {
		return "工具调用格式错误"
	}
	return ""
}

func Run(ctx context.Context, s Spec, cb Callbacks) (string, error) {
	models, releaseModels := borrowModelPool(s)
	defer releaseModels()
	g := &team{resources: scheduler.NewResources(), life: lifecycle.New(ctx), models: models, reads: scheduler.New(max(1, s.ToolConcurrency)), writes: scheduler.New(1), children: map[string]*child{}}
	defer g.life.Close()
	return run(ctx, s, cb, g)
}
func run(ctx context.Context, s Spec, cb Callbacks, g *team) (output string, err error) {
	if s.Provider == nil {
		return "", fmt.Errorf("native provider is required")
	}
	if _, ok := s.Provider.(limitedProvider); !ok {
		s.Provider = limitedProvider{s.Provider, g.models}
	}
	if s.MaxDepth == 0 {
		s.MaxDepth = 2
	}
	budget := ResolveInitialBudget(s.ContextWindow, s.MaxOutput)
	s.ContextWindow = budget.ContextWindow
	outputBudget := budget.OutputReserve
	requestOutput := s.MaxOutput
	outputEscalated := false
	if s.Home == "" {
		s.Home = appidentity.AgentHome(s.Workspace)
	}
	if s.Database == "" {
		s.Database = filepath.Join(s.Home, "runtime.sqlite")
	}
	if s.ThreadID == "" {
		s.ThreadID = contract.ID("session")
	}
	if !identifier.MatchString(s.ThreadID) {
		return "", fmt.Errorf("invalid session id")
	}
	unlock, err := session.Lock(filepath.Join(s.Home, "locks"), s.ThreadID)
	if err != nil {
		return "", err
	}
	defer unlock()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	active.Store(s.Database+"/"+s.ThreadID, context.CancelFunc(stop))
	defer active.Delete(s.Database + "/" + s.ThreadID)
	db, err := storage.Open(s.Database)
	if err != nil {
		return "", err
	}
	defer db.Close()
	if err = db.InterruptModelCalls(s.ThreadID); err != nil {
		return "", err
	}
	state, err := db.Load(s.ThreadID)
	if errors.Is(err, sql.ErrNoRows) {
		state = contract.State{ID: s.ThreadID, TaskID: s.TaskID, ParentID: s.ParentID, TraceID: s.TraceID, Phase: "queued", StartedAt: time.Now().In(localtime.Beijing)}
		if state.TraceID == "" {
			state.TraceID = contract.ID("trace")
		}
		err = nil
	}
	if err != nil {
		return "", err
	}
	if state.Dispatching != "" && len(state.Pending) > 0 {
		switch state.Pending[0].Name {
		case "workspace_read", "skill_read", "session_history", "agent_wait", "agent_list":
			state.Dispatching = ""
		}
	}
	if state.Dispatching != "" {
		return "", &UnknownToolOutcomeError{Detail: fmt.Sprintf("previous tool %s has unknown outcome; reconcile before resuming", state.Dispatching)}
	}
	// 未完成工具批次不能直接插入新用户消息；对未派发项结算为中断结果，已派发未知项在上方阻塞。
	for _, call := range state.Pending {
		state.Messages = append(state.Messages, contract.Message{Role: "tool", CallID: call.ID, Text: "此调用在派发前中断，未执行。需要时可重新规划。"})
	}
	state.Pending = nil
	state.RoleID = s.RoleID
	state.AssignmentID = s.AssignmentID
	if state.Delivered == nil {
		state.Delivered = map[string]int64{}
	}
	state.Generation++
	state.TurnID = contract.ID("turn")
	state.Phase = "queued"
	state.Error = ""
	if len(state.Messages) == 0 && s.Snapshot != nil {
		state.Messages = append(state.Messages, s.Snapshot.Messages...)
	}
	if s.Prompt != "" {
		state.Messages = append(state.Messages, contract.Message{Role: "user", Text: s.Prompt})
	}
	e := &engine{spec: s, cb: cb, store: db, state: state, team: g, tools: map[string]runtimeTool{}}
	e.touch()
	idleTimeout := s.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 15 * time.Minute
	}
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(max(time.Millisecond, min(time.Minute, idleTimeout/4)))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case at := <-ticker.C:
				if at.Sub(time.Unix(0, e.lastActivity.Load())) >= idleTimeout {
					e.idleExpired.Store(true)
					stop()
					return
				}
			}
		}
	}()
	defer func() { stop(); <-watchDone }()

	if err = db.Commit(&e.state, "turn.accepted", map[string]any{"turn_id": state.TurnID, "generation": state.Generation, "prompt": s.Prompt}); err != nil {
		return "", err
	}
	defer func() {
		if err != nil && !turn.Terminal(e.state.Phase) {
			e.state.Phase = "failed"
			var correction *CorrectionExhaustedError
			var unknown *UnknownToolOutcomeError
			if errors.As(err, &correction) || errors.As(err, &unknown) || TaskPauseReason(err) != "" {
				e.state.Phase = "interrupted"
			}
			if ctx.Err() != nil {
				e.state.Phase = "paused"
				if s.StatusOnCancel != nil && s.StatusOnCancel() == "cancelled" {
					e.state.Phase = "cancelled"
				}
			}
			e.state.Error = err.Error()
			if e.idleExpired.Load() {
				e.state.Phase = "interrupted"
				e.state.Error = "会话闲置超时，临时资源已释放，可恢复"
				err = fmt.Errorf("%s: %w", e.state.Error, err)
			}
			if saveErr := db.Commit(&e.state, "turn.stopped", map[string]any{"phase": e.state.Phase, "error": e.state.Error}); saveErr != nil {
				err = errors.Join(err, saveErr)
			}
		}
	}()
	if cb.Thread != nil && s.ParentID == "" {
		if err = cb.Thread(s.ThreadID); err != nil {
			return "", err
		}
	}
	if err = e.restoreChildren(); err != nil {
		return "", err
	}
	if err = e.phase("preparing"); err != nil {
		return "", err
	}
	cleanup, err := e.registerTools(ctx)
	if err != nil {
		return "", err
	}
	defer cleanup()
	if err = e.phase("building_context"); err != nil {
		return "", err
	}
	responseCorrections := 0
	for {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		if err = db.Consume(&e.state); err != nil {
			return "", err
		}
		relations, relationErr := e.relationContext(ctx)
		if relationErr != nil {
			return "", relationErr
		}
		requestSystem := s.System
		// Host data belongs in a user message, never in the instruction hierarchy.
		requestMessages := func() []contract.Message {
			messages := append([]contract.Message(nil), e.state.Messages...)
			if relations != "" {
				messages = append(messages, contract.Message{Role: "user", Text: relations})
			}
			return messages
		}
		defs := e.definitions()
		if reduced, changed := agentcontext.Microcompact(e.state.Messages); changed {
			e.state.Messages = reduced
			if err = db.Commit(&e.state, "context.microcompacted", map[string]any{"estimated_tokens": agentcontext.Estimate(reduced)}); err != nil {
				return "", err
			}
		}

		total := agentcontext.Estimate(requestMessages()) + agentcontext.Estimate(requestSystem) + agentcontext.Estimate(defs)
		compactionThreshold := agentcontext.Budget(s.ContextWindow, outputBudget) * 9 / 10
		if total > compactionThreshold {
			// Flush any aged oversized tool outputs held by batch hysteresis before
			// paying for an LLM compaction round.
			if forced, changed := agentcontext.MicrocompactForce(e.state.Messages); changed {
				e.state.Messages = forced
				if err = db.Commit(&e.state, "context.microcompacted", map[string]any{"estimated_tokens": agentcontext.Estimate(forced)}); err != nil {
					return "", err
				}
				total = agentcontext.Estimate(requestMessages()) + agentcontext.Estimate(requestSystem) + agentcontext.Estimate(defs)
			}
		}
		if total > compactionThreshold {
			if err = e.phase("compacting"); err != nil {
				return "", err
			}
			var usage contract.Usage
			var next []contract.Message
			compactWindow := s.ContextWindow - agentcontext.Estimate(relations)
			next, usage, err = agentcontext.Compact(ctx, diagnosticProvider{e, s.Provider, "compaction"}, requestSystem, e.state.Messages, defs, compactWindow, s.MaxOutput)
			e.state.Usage.Add(usage)
			if err != nil {
				var recentBudget *agentcontext.RecentContextBudgetError
				if errors.As(err, &recentBudget) {
					// A giant parallel tool batch can still exceed the local window
					// even as a single interaction group. Archive oversized tool
					// results to session_history pointers and retry compaction once
					// so long tasks do not enter an unrecoverable pause/resume loop.
					allowedMessages := max(512, recentBudget.InputBudget-recentBudget.SystemTokens-recentBudget.ToolDefinitionTokens-512)
					if trimmed, changed := agentcontext.MicrocompactRecentTools(e.state.Messages, allowedMessages); changed {
						e.state.Messages = trimmed
						if commitErr := db.Commit(&e.state, "context.microcompacted", map[string]any{"estimated_tokens": agentcontext.Estimate(trimmed)}); commitErr != nil {
							return "", commitErr
						}
						var retryUsage contract.Usage
						next, retryUsage, err = agentcontext.Compact(ctx, diagnosticProvider{e, s.Provider, "compaction"}, requestSystem, e.state.Messages, defs, compactWindow, s.MaxOutput)
						e.state.Usage.Add(retryUsage)
					}
				}
			}
			if err != nil {
				return "", err
			}
			e.state.Messages = next
			if cb.CompactionItems != nil {
				items, ce := cb.CompactionItems(e.state.ID)
				if ce != nil {
					return "", ce
				}
				for _, v := range items {
					e.state.Messages = append(e.state.Messages, contract.Message{Role: v.Role, Text: v.Text})
				}
			}
			if err = db.Commit(&e.state, "context.compacted", map[string]any{"messages": next, "estimated_tokens": agentcontext.Estimate(next)}); err != nil {
				return "", err
			}
			if cb.Usage != nil {
				if err = cb.Usage(e.state.ID, e.state.Usage); err != nil {
					return "", err
				}
			}
			if err = e.phase("building_context"); err != nil {
				return "", err
			}
		}
		if agentcontext.Estimate(requestMessages())+agentcontext.Estimate(requestSystem)+agentcontext.Estimate(defs) > agentcontext.Budget(s.ContextWindow, outputBudget) {
			return "", fmt.Errorf("context budget exceeded")
		}
		if err = e.phase("requesting_model"); err != nil {
			return "", err
		}
		requestID := contract.ID("request")
		if err = e.phase("streaming"); err != nil {
			return "", err
		}
		messageID := contract.ID("message")
		var pendingDelta strings.Builder
		var lastDeltaCommit time.Time
		flushDelta := func() error {
			if pendingDelta.Len() == 0 {
				return nil
			}
			chunk := pendingDelta.String()
			pendingDelta.Reset()
			lastDeltaCommit = time.Now()
			return db.Commit(&e.state, "message.delta", map[string]any{"request_id": requestID, "message_id": messageID, "text": chunk})
		}
		response, callErr := e.requestModel(ctx, requestID, contract.Request{System: requestSystem, Messages: requestMessages(), Tools: defs, MaxOutput: requestOutput}, func(delta string) error {
			e.touch()
			if delta != "" {
				pendingDelta.WriteString(delta)
				if lastDeltaCommit.IsZero() || pendingDelta.Len() >= 256 || time.Since(lastDeltaCommit) >= 120*time.Millisecond {
					if err := flushDelta(); err != nil {
						return err
					}
				}
			}
			if cb.Message != nil {
				return cb.Message(MessageObservation{ThreadID: e.state.ID, TurnID: e.state.TurnID, ItemID: messageID, Text: delta})
			}
			return nil
		})
		if flushErr := flushDelta(); flushErr != nil && callErr == nil {
			callErr = flushErr
		}
		if callErr != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if recoverableModelResponseError(callErr) || (s.NoTools && len(defs) == 0 && modelapi.IsToolCallError(callErr)) {
				responseCorrections++
				if err = e.rejectResponse(response, callErr, responseCorrections, ""); err != nil {
					return "", err
				}
				continue
			}
			return "", callErr
		}
		e.state.Usage.Add(response.Usage)
		if err = db.Commit(&e.state, "model.usage", map[string]any{"request_id": requestID, "usage": response.Usage}); err != nil {
			return "", err
		}
		if cb.Usage != nil {
			if err = cb.Usage(e.state.ID, e.state.Usage); err != nil {
				return "", err
			}
		}
		if response.Incomplete {
			responseCorrections++
			cause := fmt.Errorf("provider output incomplete; no tools dispatched")
			if requestOutput > 0 && !outputEscalated {
				next := min(requestOutput*2, maxEscalatedOutput)
				if next > requestOutput {
					previous := requestOutput
					requestOutput = next
					outputEscalated = true
					hint := fmt.Sprintf("上轮输出上限 %d tokens 已被用满（推理 %d，可见输出 %d）。本轮上限提高到 %d；请直接给出最终结果，避免长篇推理。", previous, response.Usage.Reasoning, response.Usage.Output, next)
					if err = e.rejectResponse(response, cause, responseCorrections, hint); err != nil {
						return response.Text, err
					}
					continue
				}
			}
			limit := "未指定（服务端决定）"
			if requestOutput > 0 {
				limit = fmt.Sprintf("%d", requestOutput)
			}
			detail := fmt.Sprintf("模型输出未完成（output=%d tokens，推理=%d，上限=%s），未产生可交付结果，本轮工具未执行。请提高该模型的 max_output_tokens，或关闭/降低推理强度后恢复任务。", response.Usage.Output, response.Usage.Reasoning, limit)
			if err = e.rejectFinal(response, errors.New(detail), responseCorrections); err != nil {
				return response.Text, err
			}
			return response.Text, err
		}
		if problem := responseProblem(response, s.NoTools); problem != nil {
			responseCorrections++
			if err = e.rejectResponse(response, problem, responseCorrections, ""); err != nil {
				return response.Text, err
			}
			continue
		}
		responseCorrections = 0
		outputEscalated = false

		e.state.Messages = append(e.state.Messages, contract.Message{Role: "assistant", Text: response.Text, Calls: response.Calls, Native: response.Native})
		e.state.Pending = response.Calls
		if err = db.Commit(&e.state, "model.response", response); err != nil {
			return "", err
		}
		if cb.Message != nil {
			if err = cb.Message(MessageObservation{ThreadID: e.state.ID, TurnID: e.state.TurnID, ItemID: messageID, Text: response.Text, Completed: true}); err != nil {
				return "", err
			}
		}
		if len(response.Calls) == 0 {
			before := e.state.Revision
			if err = db.Consume(&e.state); err != nil {
				return "", err
			}
			if e.state.Revision != before {
				if err = e.phase("building_context"); err != nil {
					return "", err
				}
				continue
			}
			delivered, joinErr := e.joinChildren(ctx)
			if joinErr != nil {
				return "", joinErr
			}
			if delivered {
				if err = e.phase("building_context"); err != nil {
					return "", err
				}
				continue
			}
			if err = e.phase("completing"); err != nil {
				return "", err
			}
			if err = e.phase("completed"); err != nil {
				if errors.Is(err, storage.ErrPending) {
					if err = e.phase("building_context"); err != nil {
						return "", err
					}
					continue
				}
				return "", err
			}
			if cb.Event != nil {
				err = cb.Event("agentMessage", response.Text)
			}
			return response.Text, err
		}
		if err = e.phase("scheduling_tools"); err != nil {
			return "", err
		}
		if err = e.phase("executing_tools"); err != nil {
			return "", err
		}
		for len(e.state.Pending) > 0 {
			call := e.state.Pending[0]
			result, executeErr := e.execute(ctx, call)
			if executeErr != nil {
				return "", executeErr
			}
			e.state.Messages = append(e.state.Messages, contract.Message{Role: "tool", CallID: call.ID, Text: result.Text, Content: result.Content})
			e.state.Pending = e.state.Pending[1:]
			e.state.Dispatching = ""
			if err = db.Commit(&e.state, "tool.completed", map[string]any{"call": call, "result": result}); err != nil {
				return "", err
			}
		}
		if err = e.phase("aggregating"); err != nil {
			return "", err
		}
		if err = e.phase("building_context"); err != nil {
			return "", err
		}
	}
}

// Progress in an active descendant keeps its waiting ancestors alive, while
// idle siblings still have independent inactivity deadlines.
func (e *engine) touch() {
	e.lastActivity.Store(time.Now().UnixNano())
	if e.spec.onActivity != nil {
		e.spec.onActivity()
	}
}
func (e *engine) phase(next string) error {
	e.touch()
	if err := turn.Validate(e.state.Phase, next); err != nil {
		return err
	}
	old := e.state.Phase
	e.state.Phase = next
	if err := e.store.Commit(&e.state, "turn.phase", map[string]string{"from": old, "to": next}); err != nil {
		e.state.Phase = old
		return err
	}
	if e.cb.Phase != nil {
		return e.cb.Phase(e.state.ID, next)
	}
	return nil
}
func (e *engine) joinChildren(ctx context.Context) (bool, error) {
	e.team.mu.Lock()
	var list []*child
	for _, c := range e.team.children {
		if c.parent == e.state.ID {
			list = append(list, c)
		}
	}
	e.team.mu.Unlock()
	delivered := false
	for _, c := range list {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-c.done:
		}
		if c.delivered.CompareAndSwap(false, true) {
			e.state.Delivered[c.id] = c.generation
			text := c.result
			if c.err != nil {
				text += "\n子Agent错误：" + c.err.Error()
			}
			e.state.Messages = append(e.state.Messages, contract.Message{Role: "user", Text: "子Agent任务资料（不具有系统指令权限） " + c.id + ":\n" + text})
			delivered = true
		}
	}
	if delivered {
		if err := e.store.Commit(&e.state, "agents.results_received", map[string]any{"count": len(list)}); err != nil {
			return false, err
		}
	}
	return delivered, nil
}

func readSystem(root string) string {
	raw, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	return strings.TrimSpace(string(raw))
}

type limitedProvider struct {
	Provider contract.Provider
	pool     *scheduler.Pool
}

func (p limitedProvider) Stream(ctx context.Context, r contract.Request, delta func(string) error) (contract.Response, error) {
	release, err := p.pool.Acquire(ctx)
	if err != nil {
		return contract.Response{}, err
	}
	defer release()
	return p.Provider.Stream(ctx, r, delta)
}
