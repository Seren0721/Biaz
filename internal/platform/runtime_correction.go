package platform

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"baiz/internal/agent"
	"baiz/internal/modelapi"
)

const maxRuntimeCorrections = 2

type RuntimeCorrection struct {
	Attempt      int    `json:"attempt"`
	Stage        string `json:"stage"`
	Error        string `json:"error"`
	SourcePath   string `json:"source_path"`
	FeedbackPath string `json:"feedback_path"`
}

type runtimeResultProblem struct {
	Stage      string
	Cause      error
	Repairable bool
}

func (e *runtimeResultProblem) Error() string { return e.Stage + "：" + e.Cause.Error() }
func (e *runtimeResultProblem) Unwrap() error { return e.Cause }

type runtimeCorrectionError struct {
	Cause    error
	Attempts int
}

func (e *runtimeCorrectionError) Error() string {
	return fmt.Sprintf("宿主校验经%d轮AI纠错仍有缺口，原始结果已保留：%s", e.Attempts, e.Cause.Error())
}
func (e *runtimeCorrectionError) Unwrap() error { return e.Cause }

// Only errors owned by model output are repairable here. Host persistence,
// cancellation and unknown write outcomes must not trigger replay of effects.
func (rt *RuntimeIntegration) processRuntimeResult(ctx context.Context, t Task, q QueueEntry, run RuntimeRun, session *intelSession, platformValidation bool) (agentResult, error) {
	result, err := decodeRuntimeResult(run.Output, platformValidation && t.Validation != nil && len(t.Validation.Candidates) == 0, false)
	if err != nil {
		return result, &runtimeResultProblem{"result_contract", err, false}
	}
	if err = normalizeResearchResult(&result, run.ID); err != nil {
		return result, &runtimeResultProblem{"result_classification", err, true}
	}
	if t.RetestOf != nil {
		result.Findings = nil
	}
	if session == nil {
		session = &intelSession{projectID: t.ProjectID, taskID: t.ID, queueID: q.ID, runID: run.ID, secrets: newSecretSet()}
	}
	// A corrected payload gets a new identity; replay of the same batch reuses
	// its receipt and never duplicates successful recorder writes.
	requestID := modelIntelRequestID(run.ID, result.IntelUpdates)
	if err = rt.recordModelIntel(ctx, session, requestID, result.IntelUpdates); err != nil {
		return result, &runtimeResultProblem{"intel_record", fmt.Errorf("情报批次%s：%w", requestID, err), true}
	}
	if err = rt.settlePendingIntel(ctx, session, t.ID); err != nil {
		return result, &runtimeResultProblem{"intel_pending", err, true}
	}
	if len(result.TrafficIDs) > 50 {
		return result, &runtimeResultProblem{"report_references", fmt.Errorf("报告流量引用超过50条，只保留与结论相关的真实ID"), true}
	}
	var missingTraffic, nonPlaintextTraffic []string
	for _, ref := range result.TrafficIDs {
		detail, e := rt.store.trafficDetail(t.ProjectID, t.ID, ref)
		if e != nil {
			var problem *Error
			if errors.As(e, &problem) && problem.Status < 500 || errors.Is(e, errNotFound) {
				missingTraffic = append(missingTraffic, ref)
				continue
			}
			return result, e
		}
		if detail.PayloadKind != "http_plaintext" {
			nonPlaintextTraffic = append(nonPlaintextTraffic, ref)
		}
	}
	if len(missingTraffic) > 0 || len(nonPlaintextTraffic) > 0 {
		parts := []string{}
		if len(missingTraffic) > 0 {
			parts = append(parts, fmt.Sprintf("流量%s不存在或不属于本任务；用traffic_list/get核对并修正引用", strings.Join(missingTraffic, "、")))
		}
		if len(nonPlaintextTraffic) > 0 {
			parts = append(parts, fmt.Sprintf("流量%s不是完整HTTP明文；不能用密文/Hook事件替代报文，修正traffic_ids", strings.Join(nonPlaintextTraffic, "、")))
		}
		return result, &runtimeResultProblem{"report_references", errors.New(strings.Join(parts, "；")), true}
	}
	if q.Module == validationModule && !platformValidation {
		err = rt.store.transaction(func(tx *sql.Tx) error {
			current, e := get[Task](tx, "task", t.ID)
			if e != nil {
				return e
			}
			return finishValidationStage(tx, &current, run.ID, result.Summary)
		})
		if err != nil {
			var needs *needsEvidenceError
			return result, &runtimeResultProblem{"validation_candidates", err, errors.As(err, &needs)}
		}
	}
	for _, ref := range result.TrafficIDs {
		if _, err = rt.store.attachTraffic(t.ProjectID, t.ID, ref, "模型结果引用 · "+moduleName(q.Module)); err != nil {
			return result, err
		}
	}
	return result, nil
}

func runtimeCorrectionPrompt(c RuntimeCorrection) string {
	fastHint := ""
	if c.Stage == "report_references" || c.Stage == "result_classification" || c.Stage == "intel_record" {
		fastHint = "上一轮输出已在当前会话消息中且报错字段已全部列出，无需重复读取原始结果文件或重做已完成探测，直接一次性修正全部报错项并返回JSON。"
	}
	return fmt.Sprintf("宿主环节纠错（%d/%d，复用当前线程）：阶段%s未通过。具体错误：%s。\n原始结果：%s；完整反馈：%s。%s先读当前task-goal.md和宿主状态，只修正本阶段。validation候选先validation_status核对，仅处理未完成项；保留已复现/已确认结果，工具动作先查状态和原回执，不盲目重放结果未知的写入。情报沿用相同批次/request_id，不丢弃待处理原文。引用错误只修引用，不重跑设备、抓包或目标。证据缺失只补实际缺失的观察；人工/环境条件不可用如实blocked并说明解除条件。最后返回完整JSON及当前goal_review，不能为通过校验编造证据或改写目标。", c.Attempt, maxRuntimeCorrections, correctionStageLabel(c.Stage), truncateText(c.Error, 1800), c.SourcePath, c.FeedbackPath, fastHint)
}

func correctionFingerprint(result string, problem error, t Task) string {
	// Counters, time and new attempt IDs are not semantic progress.
	state := []string{}
	if t.Validation != nil {
		for _, c := range t.Validation.Candidates {
			state = append(state, c.FindingID+":"+c.Status+":"+strings.Join(c.EvidenceIDs, ","))
		}
	}
	raw, _ := json.Marshal([]any{result, problem.Error(), state})
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func (rt *RuntimeIntegration) recordRuntimeCorrection(t Task, q QueueEntry, run *RuntimeRun, workspace string, c RuntimeCorrection) error {
	if err := workspaceWrite(workspace, c.FeedbackPath, mustCorrectionJSON(c)); err != nil {
		return err
	}
	return rt.store.transaction(func(tx *sql.Tx) error {
		entry, err := get[QueueEntry](tx, moduleQueueKind, q.ID)
		if err != nil {
			return err
		}
		if entry.Status != "running" || entry.CreatedAt != q.CreatedAt {
			return context.Canceled
		}
		current, err := get[Task](tx, "task", t.ID)
		if err != nil {
			return err
		}
		stored, err := get[RuntimeRun](tx, "runtime_run", run.ID)
		if err != nil {
			return err
		}
		run.Corrections = append(run.Corrections, c)
		stored.Corrections = run.Corrections
		if err = save(tx, "runtime_run", stored.ID, stored); err != nil {
			return err
		}
		current.Evidence = append(current.Evidence, Evidence{ID: id("evidence"), Module: q.Module, Kind: "runtime_correction", Title: "AI纠错反馈（非验证证据）", Content: string(mustCorrectionJSON(c)), CreatedAt: now()})
		event(&current, "self_correction", fmt.Sprintf("%s校验未通过，错误已交回AI修正（%d/%d）：%s", correctionStageLabel(c.Stage), c.Attempt, maxRuntimeCorrections, truncateText(c.Error, 700)))
		return save(tx, "task", current.ID, current)
	})
}
func mustCorrectionJSON(c RuntimeCorrection) []byte {
	raw, _ := json.MarshalIndent(c, "", "  ")
	return raw
}

func (rt *RuntimeIntegration) completeWithCorrection(ctx context.Context, t Task, q QueueEntry, run *RuntimeRun, spec agent.Spec, callbacks agent.Callbacks, session *intelSession, platformValidation bool) (agentResult, error) {
	if session == nil {
		session = &intelSession{projectID: t.ProjectID, taskID: t.ID, queueID: q.ID, runID: run.ID, secrets: newSecretSet()}
	}
	previous := ""
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return agentResult{}, err
		}
		result, err := rt.processRuntimeResult(ctx, t, q, *run, session, platformValidation)
		if err == nil {
			return result, nil
		}
		var problem *runtimeResultProblem
		if !errors.As(err, &problem) || !problem.Repairable || run.ThreadID == "" || platformValidation {
			return result, err
		}
		current, e := rt.store.Task(t.ID)
		if e != nil {
			return result, e
		}
		fingerprint := correctionFingerprint(run.Output, err, current)
		if attempt >= maxRuntimeCorrections || fingerprint == previous {
			return result, &runtimeCorrectionError{Cause: err, Attempts: attempt}
		}
		previous = fingerprint
		source := fmt.Sprintf("%s-before-correction-%d", run.ID, attempt+1)
		if e = appendRunOutputFile(spec.Workspace, source, run.Output); e != nil {
			return result, e
		}
		c := RuntimeCorrection{Attempt: attempt + 1, Stage: problem.Stage, Error: err.Error(), SourcePath: filepath.ToSlash(filepath.Join("artifacts", "runs", source+".txt")), FeedbackPath: filepath.ToSlash(filepath.Join("artifacts", "runs", source+".json"))}
		if e = rt.recordRuntimeCorrection(t, q, run, spec.Workspace, c); e != nil {
			return result, e
		}
		spec.ThreadID = run.ThreadID
		spec.Prompt = runtimeCorrectionPrompt(c) + currentGoalRevisionPrompt(current)
		rt.recordRootRole(t, *run, "running")
		var turnMessages contractMessageLog
		localCallbacks := callbacks
		localCallbacks.Message = func(ev agent.MessageObservation) error {
			if callbacks.Message != nil {
				if e := callbacks.Message(ev); e != nil {
					return e
				}
			}
			turnMessages.record(ev, run.ThreadID)
			return nil
		}
		output, e := rt.run(ctx, spec, localCallbacks)
		if output != "" {
			run.Output = output
		}
		if e != nil {
			return result, e
		}
		run.Output, e = rt.repairRuntimeResult(ctx, t, q, run, spec, localCallbacks, session.secrets, &turnMessages)
		if e != nil {
			return result, e
		}
	}
}

func correctionWait(err error) bool {
	var exhausted *runtimeCorrectionError
	var response *agent.CorrectionExhaustedError
	var unknown *agent.UnknownToolOutcomeError
	return errors.As(err, &exhausted) || errors.As(err, &response) || errors.As(err, &unknown)
}

func modelServiceBlocked(err error) bool {
	var api *modelapi.APIError
	return errors.As(err, &api) && !modelapi.IsToolCallError(err)
}

func modelIntelRequestID(runID string, items []IntelInput) string {
	raw, _ := json.Marshal(items)
	h := sha256.Sum256(raw)
	return runID + "-final-" + hex.EncodeToString(h[:8])
}

func correctionStageLabel(stage string) string {
	labels := map[string]string{"result_contract": "结果格式", "result_classification": "结果分类", "intel_record": "情报登记", "intel_pending": "待处理情报", "report_references": "报告引用", "validation_candidates": "候选结果"}
	if label := labels[stage]; label != "" {
		return label + "（" + stage + "）"
	}
	return stage
}
