package agentcontext

import (
	"baiz/internal/agent/contract"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type summarizer struct {
	calls    int
	fail     bool
	window   int
	response *contract.Response
	script   []contract.Response
	limits   []int
}

func (p *summarizer) Stream(ctx context.Context, r contract.Request, _ func(string) error) (contract.Response, error) {
	p.calls++
	p.limits = append(p.limits, r.MaxOutput)
	if Estimate(r.Messages) > Budget(p.window, r.MaxOutput) {
		return contract.Response{}, fmt.Errorf("request itself exceeds context")
	}
	if p.fail {
		return contract.Response{}, fmt.Errorf("provider unavailable")
	}
	if len(p.script) > 0 {
		return p.script[min(p.calls-1, len(p.script)-1)], nil
	}
	if p.response != nil {
		return *p.response, nil
	}
	return contract.Response{Text: "目标与证据 evidence_1；已完成读取；下一步核对证据。", Usage: contract.Usage{Total: 10}}, nil
}
func TestReasoningOnlySummaryAtOutputLimit(t *testing.T) {
	messages := make([]contract.Message, 48)
	for index := range messages {
		messages[index] = contract.Message{Role: "user", Text: strings.Repeat("x", 640)}
	}
	response := contract.Response{Incomplete: true, Usage: contract.Usage{Output: 2048, Reasoning: 2046}}
	provider := &summarizer{window: 16000, response: &response}
	result, usage, err := Compact(context.Background(), provider, "rules", messages, nil, 16000, 2048)
	if result != nil || usage != response.Usage || err == nil || !strings.Contains(err.Error(), "output budget exhausted without summary text (input=0 output=2048 limit=2048 reasoning=2046 incomplete=true)") {
		t.Fatalf("unexpected compaction result: usage=%+v err=%v", usage, err)
	}
	if provider.calls != 1 {
		t.Fatalf("expected no retry when output cap leaves no headroom, calls=%d", provider.calls)
	}
}
func TestSummaryRetriesWithEscalatedLimitWhenReasoningExhaustsBudget(t *testing.T) {
	messages := make([]contract.Message, 48)
	for index := range messages {
		messages[index] = contract.Message{Role: "user", Text: strings.Repeat("x", 640)}
	}
	script := []contract.Response{
		{Incomplete: true, Usage: contract.Usage{Output: 1771, Reasoning: 1770}},
		{Text: "目标与证据 evidence_1；已完成读取；下一步核对证据。", Usage: contract.Usage{Total: 10}},
	}
	provider := &summarizer{window: 16000, script: script}
	out, _, err := Compact(context.Background(), provider, "rules", messages, nil, 16000, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.limits) < 2 || provider.limits[1] <= provider.limits[0] {
		t.Fatalf("expected escalated retry limit, limits=%v", provider.limits)
	}
	if len(out) == 0 || !strings.Contains(out[0].Text, "历史任务资料摘要") || out[len(out)-1].Text != messages[len(messages)-1].Text {
		t.Fatalf("unexpected compacted output: %d messages", len(out))
	}
}
func TestTruncatedSummaryAcceptedWhenEscalationExhausted(t *testing.T) {
	messages := make([]contract.Message, 48)
	for index := range messages {
		messages[index] = contract.Message{Role: "user", Text: strings.Repeat("x", 640)}
	}
	// Output cap equals the initial limit, so escalation has nowhere to go;
	// only the last user message carries a distinguishing tail.
	messages[len(messages)-1].Text = strings.Repeat("x", 632) + "latest"
	script := []contract.Response{
		{Text: strings.Repeat("目标推进。", 100) + "被截断的尾巴", Incomplete: true, Usage: contract.Usage{Output: 2000, Reasoning: 1300}},
	}
	provider := &summarizer{window: 16000, script: script}
	out, _, err := Compact(context.Background(), provider, "rules", messages, nil, 16000, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out[0].Text, "摘要因输出上限截断") || strings.Contains(out[0].Text, "被截断的尾巴") {
		t.Fatalf("truncated summary not trimmed or marker missing: %q", out[0].Text[:80])
	}
	if out[len(out)-1].Text != messages[len(messages)-1].Text {
		t.Fatal("recent suffix lost")
	}
}
func TestUnsetCompactionOutputRequestsGenerationHeadroom(t *testing.T) {
	messages := make([]contract.Message, 24)
	for index := range messages {
		messages[index] = contract.Message{Role: "user", Text: strings.Repeat("x", 12000)}
	}
	provider := &summarizer{window: 128000}
	out, _, err := Compact(context.Background(), provider, "rules", messages, nil, 128000, 0)
	if err != nil {
		t.Fatal(err)
	}
	// An unset cap must not suppress escalation: the planning reserve stays
	// 8192 while the summarizer may request more room for reasoning.
	if len(provider.limits) == 0 || provider.limits[0] <= defaultCompactionReserve || provider.limits[0] > maxCompactionGeneration {
		t.Fatalf("expected generation headroom above the planning reserve, limits=%v", provider.limits)
	}
	if len(out) == 0 || !strings.Contains(out[0].Text, "历史任务资料摘要") {
		t.Fatalf("unexpected compacted output: %d messages", len(out))
	}
}
func TestCompactionIsBoundedPreservesPairsAndOriginal(t *testing.T) {
	messages := []contract.Message{{Role: "user", Text: "original objective"}}
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("call_%d", i)
		messages = append(messages, contract.Message{Role: "assistant", Calls: []contract.Call{{ID: id, Name: "read"}}}, contract.Message{Role: "tool", CallID: id, Text: strings.Repeat("x", 600)})
	}
	messages = append(messages, contract.Message{Role: "user", Text: "latest constraint"})
	p := &summarizer{window: 6000}
	out, usage, err := Compact(context.Background(), p, "rules", messages, nil, 6000, 500)
	if err != nil {
		t.Fatal(err)
	}
	if p.calls < 2 || usage.Total != int64(p.calls*10) {
		t.Fatal(p.calls, usage)
	}
	if out[len(out)-1].Text != "latest constraint" || messages[0].Text != "original objective" {
		t.Fatal("lost input or mutated original")
	}
	for i, m := range out {
		if m.Role == "tool" && (i == 0 || len(out[i-1].Calls) == 0) {
			t.Fatal("orphan result")
		}
	}
}
func TestCompactionFailureLeavesOriginalUntouched(t *testing.T) {
	messages := []contract.Message{{Role: "user", Text: strings.Repeat("a", 6000)}}
	for i := 0; i < 12; i++ {
		messages = append(messages, contract.Message{Role: "user", Text: "small"})
	}
	p := &summarizer{window: 4000, fail: true}
	_, _, err := Compact(context.Background(), p, "rules", messages, nil, 4000, 500)
	if err == nil || len(messages[0].Text) != 6000 {
		t.Fatal(err)
	}
}

func TestRecentContextBudgetCountsSentToolContentOnly(t *testing.T) {
	const sensitive = "private-fixture-value"
	body := sensitive + strings.Repeat("a", 28*1024)
	parts := []any{
		map[string]any{"type": "input_text", "text": body},
		map[string]any{"type": "input_image", "image_url": "data:image/png;base64,AAAA"},
	}
	messages := []contract.Message{
		{Role: "user", Text: strings.Repeat("archive ", 800)},
		{Role: "assistant", Calls: []contract.Call{{ID: "mixed", Name: "read"}, {ID: "plain", Name: "read"}}},
		{Role: "tool", CallID: "mixed", Text: body, Content: parts},
		{Role: "tool", CallID: "plain", Text: "text-only result"},
	}
	tools := []contract.Tool{{Name: "read"}}
	// The provider sends Content over Text for tool results, so only Content counts.
	sentOnly := []contract.Message{messages[0], messages[1], {Role: "tool", CallID: "mixed", Content: parts}, messages[3]}
	if Estimate(messages) != Estimate(sentOnly) {
		t.Fatal("estimate must exclude the unused tool text")
	}

	// The archive exceeds the budget, but the recent results fit: the prefix is
	// summarized and the recent results stay intact.
	p := &summarizer{window: 29000}
	out, _, err := Compact(context.Background(), p, sensitive, messages, tools, p.window, 1000)
	if err != nil || p.calls != 1 || len(out) != 4 || !strings.Contains(out[0].Text, "历史任务资料摘要") || out[2].Text != body {
		t.Fatalf("fitting recent results must be summarized around, calls=%d, err=%v", p.calls, err)
	}

	// Nothing can shrink the recent results themselves.
	p = &summarizer{window: 20000}
	_, _, err = Compact(context.Background(), p, sensitive, messages, tools, p.window, 1000)
	var diagnostic *RecentContextBudgetError
	if !errors.As(err, &diagnostic) || p.calls != 0 || diagnostic.RecentTokens != Estimate(messages[1:]) {
		t.Fatalf("expected a local budget diagnostic, provider calls=%d, err=%v", p.calls, err)
	}
	budget := Budget(p.window, 1000) * 9 / 10
	over := diagnostic.SystemTokens + diagnostic.ToolDefinitionTokens + 256 + diagnostic.RecentTokens - budget
	message := err.Error()
	if diagnostic.InputBudget != budget || over <= 0 || !strings.Contains(message, fmt.Sprintf("超出 %d", over)) || strings.Contains(message, sensitive) {
		t.Fatal("incorrect or non-numeric budget diagnostic")
	}
}

func TestMicrocompactKeepsRecentResultsAndPairIDs(t *testing.T) {
	var messages []contract.Message
	for i := 0; i < 8; i++ {
		messages = append(messages, contract.Message{Role: "tool", CallID: fmt.Sprint(i), Text: strings.Repeat("x", 5000)})
	}
	out, changed := Microcompact(messages)
	if !changed || len(out[7].Text) != 5000 || out[0].CallID != "0" || len(messages[0].Text) != 5000 {
		t.Fatal("retention invariant")
	}
}

func TestMicrocompactBatchHysteresisPreservesPrefixCacheUntilThreshold(t *testing.T) {
	var messages []contract.Message
	// 7 tool outputs of 5KB -> 2 aged outside the 5-recent window (10KB < 16KB and count 2 < 3).
	for i := 0; i < 7; i++ {
		messages = append(messages, contract.Message{Role: "tool", CallID: fmt.Sprint(i), Text: strings.Repeat("a", 5000)})
	}
	if _, changed := Microcompact(messages); changed {
		t.Fatal("expected prefix KV-cache preserved before batch hysteresis threshold")
	}
	// Adding the 8th 5KB tool output pushes aged count to 3 -> batch archives 0, 1, 2 at once.
	messages = append(messages, contract.Message{Role: "tool", CallID: "7", Text: strings.Repeat("a", 5000)})
	archived, changed := Microcompact(messages)
	if !changed {
		t.Fatal("expected batch archive once 3 aged oversized results accumulate")
	}
	for i := 0; i < 3; i++ {
		if !strings.Contains(archived[i].Text, "工具结果已归档") {
			t.Fatalf("expected item %d archived, got len=%d", i, len(archived[i].Text))
		}
	}
	// Next turn with 1 new tool output must NOT mutate history again (100% prefix cache hit).
	nextTurn := append(append([]contract.Message(nil), archived...), contract.Message{Role: "tool", CallID: "8", Text: strings.Repeat("a", 5000)})
	if _, changedAgain := Microcompact(nextTurn); changedAgain {
		t.Fatal("expected next turn after batch freeze to keep prefix intact")
	}
}

func TestCompactPreservesLargeParallelToolBatch(t *testing.T) {
	messages := []contract.Message{{Role: "user", Text: "analyze large apk"}}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("old_%d", i)
		messages = append(messages,
			contract.Message{Role: "assistant", Calls: []contract.Call{{ID: id, Name: "read"}}},
			contract.Message{Role: "tool", CallID: id, Text: strings.Repeat("o", 1200)},
		)
	}
	// Final assistant turn issues 10 parallel tool calls (> 8 trailing messages).
	calls := make([]contract.Call, 10)
	for i := range calls {
		calls[i] = contract.Call{ID: fmt.Sprintf("batch_%d", i), Name: "read"}
	}
	messages = append(messages, contract.Message{Role: "assistant", Calls: calls})
	for _, c := range calls {
		messages = append(messages, contract.Message{Role: "tool", CallID: c.ID, Text: strings.Repeat("b", 400)})
	}
	p := &summarizer{window: 10000}
	out, _, err := Compact(context.Background(), p, "rules", messages, nil, 10000, 1000)
	if err != nil {
		t.Fatalf("large parallel tool batch should compact older history instead of failing: %v", err)
	}
	if len(out) != 1+1+len(calls) || !strings.Contains(out[0].Text, "历史任务资料摘要") || len(out[1].Calls) != len(calls) {
		t.Fatalf("unexpected compacted batch layout: len=%d", len(out))
	}
}

func TestCompactShrinksTrailingWindowWhenEightMessagesExceedBudget(t *testing.T) {
	// Construct 6 interaction groups where keeping the last 8 messages exceeds the
	// local budget, while stepping forward to keep the latest group succeeds.
	messages := []contract.Message{{Role: "user", Text: "objective"}}
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("g_%d", i)
		size := 6000
		if i == 5 {
			size = 1000
		}
		messages = append(messages,
			contract.Message{Role: "assistant", Calls: []contract.Call{{ID: id, Name: "read"}}},
			contract.Message{Role: "tool", CallID: id, Text: strings.Repeat("d", size)},
		)
	}
	p := &summarizer{window: 12000}
	out, _, err := Compact(context.Background(), p, "rules", messages, nil, 12000, 1000)
	if err != nil {
		t.Fatalf("expected Compact to shrink trailing suffix across group boundaries, got %v", err)
	}
	if len(out) < 3 || !strings.Contains(out[0].Text, "历史任务资料摘要") || out[len(out)-1].CallID != "g_5" {
		t.Fatalf("unexpected output after shrinking suffix: len=%d last=%+v", len(out), out[len(out)-1])
	}
}

func TestMicrocompactForceAndRecentToolsFallback(t *testing.T) {
	// 7 tool outputs of 5KB: hysteresis skips normal Microcompact, but Force archives aged items.
	messages := []contract.Message{{Role: "user", Text: "objective"}}
	for i := 0; i < 7; i++ {
		messages = append(messages, contract.Message{Role: "tool", CallID: fmt.Sprintf("t_%d", i), Text: strings.Repeat("x", 5000)})
	}
	if _, changed := Microcompact(messages); changed {
		t.Fatal("expected normal Microcompact to hold under hysteresis")
	}
	forced, changed := MicrocompactForce(messages)
	if !changed || !strings.Contains(forced[1].Text, "工具结果已归档") || len(forced[len(forced)-1].Text) != 5000 {
		t.Fatalf("MicrocompactForce failed to flush aged items while keeping recent 5")
	}
	trimmed, changed := MicrocompactRecentTools(forced, 4000)
	if !changed || Estimate(trimmed) > 4000 {
		t.Fatalf("MicrocompactRecentTools did not shrink below target: changed=%v est=%d", changed, Estimate(trimmed))
	}
	if trimmed[0].Text != "objective" {
		t.Fatal("non-tool message was altered")
	}
}
