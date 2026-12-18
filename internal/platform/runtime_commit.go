package platform

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"baiz/internal/agent"
)

func (rt *RuntimeIntegration) persistRuntimeOutcome(taskID string, q QueueEntry, run RuntimeRun, result agentResult, err error, platformValidation bool, audit *taskGuard) (bool, error) {
	autoResumed := false
	commitErr := rt.store.transaction(func(tx *sql.Tx) error {
		current, e := get[Task](tx, "task", taskID)
		if e != nil {
			return e
		}
		entry, e := get[QueueEntry](tx, moduleQueueKind, q.ID)
		if e != nil {
			return e
		}
		if stored, e := get[RuntimeRun](tx, "runtime_run", run.ID); e == nil {
			run.ModelDiagnostics = stored.ModelDiagnostics
		}
		resumeBlocked := false
		var pendingNames []string
		if err == nil && q.Module != validationModule {
			runStatus := map[string]string{}
			if rows, e := list[RuntimeRun](tx, "runtime_run"); e == nil {
				for _, r := range rows {
					if r.QueueID == q.ID {
						runStatus[r.ID] = r.Status
					}
				}
			}
			pending := unfinishedSubagents(current.CapabilityUses, runStatus, run.ID)
			pendingNames = subagentNames(pending)
			resumeBlocked = len(pending) > 0 && strings.TrimSpace(result.ResumeNote) == ""
		}
		run.UpdatedAt = now()
		if entry.Status != "running" || entry.CreatedAt != q.CreatedAt {
			run.Status = "cancelled"
			if entry.Status == "paused" {
				run.Status = "paused"
			}
			return save(tx, "runtime_run", run.ID, run)
		}
		if err != nil {
			var needs *needsEvidenceError
			var contract *resultContractError
			if errors.As(err, &needs) {
				for i := range current.Validation.Candidates {
					c := &current.Validation.Candidates[i]
					c.Hypothesis = hypothesisForCandidateTx(tx, current, *c)
					if mobileValidation(current) && !validationTerminal(c.Status) && len(hypothesisMissing(c.Hypothesis)) > 0 {
						if e = reworkHypothesisTx(tx, &current, c, run.ID); e != nil {
							return e
						}
					}
				}
				if result.GoalReview != nil {
					if e = applyGoalReviewTx(tx, &current, &entry, run, result.GoalReview, result.Dynamic.Status); e != nil {
						return e
					}
				}
				current.Validation.Status = "needs_evidence"
				current.Validation.Summary = needs.Detail
				run.Status, run.Error = "needs_evidence", needs.Error()
				entry.Status = "needs_evidence"
				setTaskStatus(&current, "needs_evidence")
				event(&current, "needs_evidence", needs.Error())
			} else if correctionWait(err) || (errors.As(err, &contract) && entry.ContractResumeCount >= maxContractAutoResume) {
				run.Status, run.Error = "needs_evidence", err.Error()
				entry.Status = "needs_evidence"
				setTaskStatus(&current, "needs_evidence")
				if q.Module == validationModule && current.Validation != nil {
					current.Validation.Status = "needs_evidence"
					current.Validation.Summary = err.Error()
				}
				message := err.Error() + "；纠错预算耗尽或无新进展，已保留原始产出与证据，等待恢复。"
				var unknown *agent.UnknownToolOutcomeError
				if errors.As(err, &unknown) {
					message = err.Error() + "；写入结果未知，须先核对回执与实际状态，未自动重放。"
				}
				event(&current, "self_correction", message)
			} else if errors.As(err, &contract) && entry.ContractResumeCount < maxContractAutoResume {
				// Format-only defects are recoverable: keep the task alive and
				// hand the error back to the model on a queued retry instead of
				// ending the task. Run output is preserved on disk for reading.
				entry.ContractResumeCount++
				entry.DispatchReason = "结果格式纠错"
				entry.Status = "queued"
				run.Status = "interrupted"
				run.Error = contract.Error()
				current.Evidence = append(current.Evidence, Evidence{ID: id("evidence"), Module: q.Module, Kind: "native", Title: "结果格式自校正交接（宿主，非验证证据）", Content: run.Error, CreatedAt: now()})
				event(&current, "replan", fmt.Sprintf("最终结果格式不符合契约，原始输出已保留；宿主自动续跑并把错误交回模型自校正（%d/%d）。", entry.ContractResumeCount, maxContractAutoResume))
				autoResumed = true
			} else if reason := agent.TaskPauseReason(err); reason != "" {
				run.Status, run.Error = "interrupted", err.Error()
				entry.Status, entry.UpdatedAt = "paused", run.UpdatedAt
				if e = parkTaskQueueTx(tx, &current, "pause"); e != nil {
					return e
				}
				event(&current, "paused", fmt.Sprintf("%s，任务已暂停。%s。运行记录 %s，已登记 %d 条命令、%d 条证据。", reason, run.Error, run.ID, len(current.Commands), len(current.Evidence)))
			} else if modelServiceBlocked(err) {
				run.Status, run.Error = "blocked", err.Error()
				entry.Status = "blocked"
				setTaskStatus(&current, "blocked")
				if q.Module == validationModule && current.Validation != nil {
					current.Validation.Status = "blocked"
					current.Validation.Summary = err.Error()
				}
				event(&current, "model_blocked", "任务自动停止："+stopReason(err))
			} else {
				if q.Module == validationModule && current.Validation != nil {
					current.Validation.Status = "failed"
					current.Validation.Summary = err.Error()
				}
				run.Status = "failed"
				run.Error = err.Error()
				if len(run.ModelDiagnostics) > 0 && (strings.Contains(run.Error, "stream") || strings.Contains(run.Error, "response.failed")) {
					last := run.ModelDiagnostics[len(run.ModelDiagnostics)-1]
					run.Error += "；兼容层最近错误（含子线程）：" + last.Message
				}
				entry.Status = "failed"
				setTaskStatus(&current, "failed")
				event(&current, "error", "任务自动停止："+stopReason(err))
			}
		} else if resumeBlocked && entry.AutoResumeCount == 0 {
			// 断点续跑保护：中断运行遗留的子 Agent 未被重派，自动续跑一次。
			entry.AutoResumeCount = 1
			entry.DispatchReason = "中断回合重新入队"
			entry.Status = "queued"
			run.Status = "interrupted"
			run.Error = "子 Agent 尚未完成，已保留当前产出并排队续跑"
			current.Evidence = append(current.Evidence, Evidence{ID: id("evidence"), Module: q.Module, Kind: "native", Title: moduleName(q.Module) + "模型执行记录（断点续跑保护触发前产出，待人工复核）", Content: run.Output, CreatedAt: now()})
			event(&current, "replan", "断点续跑保护：子 Agent "+strings.Join(pendingNames, "、")+"中断未重派，模块自动续跑（1/1）。")
			autoResumed = true
		} else if resumeBlocked {
			// 自动续跑仍未重派：降级为失败并写明原因，交人工处理。
			entry.Status = "failed"
			setTaskStatus(&current, "failed")
			run.Status = "failed"
			run.Error = "断点续跑保护：自动续跑后仍未重派中断的子 Agent（" + strings.Join(pendingNames, "、") + "）"
			current.Evidence = append(current.Evidence, Evidence{ID: id("evidence"), Module: q.Module, Kind: "native", Title: moduleName(q.Module) + "模型执行记录（断点续跑保护：未重派中断子 Agent，模块降级为失败）", Content: run.Output, CreatedAt: now()})
			event(&current, "error", "断点续跑保护：自动续跑后仍未重派中断的子 Agent（"+strings.Join(pendingNames, "、")+"），模块降级为失败，需人工处理。")
		} else {
			if q.Module == validationModule && current.Validation != nil {
				if platformValidation && len(current.Validation.Candidates) > 0 {
					for i := range current.Validation.Candidates {
						if validationTerminal(current.Validation.Candidates[i].Status) {
							continue
						}
						current.Validation.Candidates[i].Status = "blocked"
						current.Validation.Candidates[i].Detail = result.Summary
						for k := range current.Findings {
							if current.Findings[k].ID == current.Validation.Candidates[i].FindingID && current.Findings[k].Verdict != "verified_dynamic" {
								current.Findings[k].DynamicValidation = &DynamicValidation{Status: "blocked", Detail: result.Summary, EvidenceIDs: []string{}}
							}
						}
					}
				}
				if e = finishValidationStage(tx, &current, run.ID, result.Summary); e != nil {
					return e
				}
				result.Findings = nil
			}
			run.Status = "completed"
			entry.Status = "completed"
			evidence := Evidence{ID: id("evidence"), Module: q.Module, Kind: "native", Title: moduleName(q.Module) + "模型执行记录（待人工复核）", Content: run.Output, CreatedAt: now()}
			if platformValidation {
				evidence.Kind = "validation_stage"
				evidence.Title = "动态验证阶段记录（平台）"
			}
			current.Evidence = append(current.Evidence, evidence)
			if len(pendingNames) > 0 && strings.TrimSpace(result.ResumeNote) != "" {
				current.Evidence = append(current.Evidence, Evidence{ID: id("evidence"), Module: q.Module, Kind: "native", Title: moduleName(q.Module) + "断点续跑说明（resume_note，待人工复核）", Content: result.ResumeNote, CreatedAt: now()})
				event(&current, "replan", "断点续跑：模型以 resume_note 说明未重派原因，已留存待人工复核。")
			}
			for i := range current.Nodes {
				if nodeModule(current, current.Nodes[i]) == q.Module {
					current.Nodes[i].Status = "completed"
					current.Nodes[i].EvidenceIDs = []string{evidence.ID}
					current.Nodes[i].Summary = result.Summary
					if current.Nodes[i].Kind == "dynamic" {
						current.Nodes[i].Summary = result.Dynamic.Status + " · " + result.Dynamic.Detail
					}
				}
			}
			route := []Node{}
			previous := ""
			for i, step := range result.Steps {
				n := node(current.ID, fmt.Sprintf("%s_ai_%d", q.Module, i), step, "analysis")
				n.Module = q.Module
				n.Status = "completed"
				n.Summary = "模型实际执行路线"
				n.EvidenceIDs = []string{evidence.ID}
				if previous != "" {
					n.DependsOn = []string{previous}
				}
				previous = n.ID
				route = append(route, n)
			}
			dynamic := node(executionPrefix(current, q.Module), "dynamic", "动态验证与限制", "dynamic")
			dynamic.Module = q.Module
			dynamic.Status = "completed"
			dynamic.Summary = result.Dynamic.Status + " · " + result.Dynamic.Detail
			dynamic.EvidenceIDs = []string{evidence.ID}
			if previous != "" {
				dynamic.DependsOn = []string{previous}
			}
			route = append(route, dynamic)
			revised := []Node{}
			inserted := false
			for _, n := range current.Nodes {
				if nodeModule(current, n) == q.Module {
					if !inserted {
						revised = append(revised, route...)
						inserted = true
					}
					continue
				}
				revised = append(revised, n)
			}
			current.Nodes = revised
			event(&current, "replan", "已根据模型实际执行记录更新"+moduleName(q.Module)+"路线与动态验证状态。")
			current.GraphVersion++
			for _, f := range result.Findings {
				if f.Title == "" {
					continue
				}
				severity := f.Severity
				if severity != "critical" && severity != "high" && severity != "medium" && severity != "low" {
					severity = "info"
				}
				finding := Finding{ID: id("finding"), Module: q.Module, Title: f.Title, Severity: severity, Verdict: "unverified", Description: f.Description, EvidenceIDs: []string{evidence.ID}}
				finding.Hypothesis, finding.Analysis = f.Hypothesis, f.Analysis
				if finding.Hypothesis != nil {
					finding.Hypothesis.SourceID = finding.ID
				}
				if f.DynamicValidation != nil && f.DynamicValidation.Detail != "" {
					status := f.DynamicValidation.Status
					if status == "performed" {
						proof := Evidence{ID: id("evidence"), Module: q.Module, Kind: "agent_dynamic", Title: f.Title + " · 单项动态验证（模型记录）", Content: f.DynamicValidation.Detail, CreatedAt: now()}
						current.Evidence = append(current.Evidence, proof)
						finding.EvidenceIDs = append(finding.EvidenceIDs, proof.ID)
						finding.DynamicValidation = &DynamicValidation{Status: "performed", Detail: f.DynamicValidation.Detail, EvidenceIDs: []string{proof.ID}}
					} else if status == "blocked" {
						finding.DynamicValidation = &DynamicValidation{Status: "blocked", Detail: f.DynamicValidation.Detail, EvidenceIDs: []string{}}
					}
				}
				finding.Category = "authorization_candidate"
				finding.Acceptance = auditPolicy().BackendAcceptance
				if q.Module == "reverse" {
					finding.Category = "client_local_candidate"
					finding.Acceptance = taskClientAcceptance
				}
				for _, gate := range []struct{ id, title string }{{"E1", "投递/入口"}, {"E2", "边界"}, {"E3", "到达能力点"}, {"E4", "影响闭环"}} {
					finding.Gates = append(finding.Gates, EvidenceGate{ID: gate.id, Title: gate.title, Status: "unverified", Detail: "模型执行记录待人工核对，不自动授予验证结论"})
				}
				current.Findings = append(current.Findings, finding)
			}
			setTaskStatus(&current, "paused")
			for _, m := range queueModules(current) {
				if m != q.Module {
					other, e := get[QueueEntry](tx, moduleQueueKind, current.ID+"_"+m)
					if e == nil && other.Status == "queued" {
						setTaskStatus(&current, "queued")
					}
				}
			}
			if q.Module != validationModule && current.Validation != nil && mainModulesDone(current) {
				if e = appendValidationQueueTx(tx, &current); e != nil {
					return e
				}
			}
			if allModulesDone(current) {
				setTaskStatus(&current, "completed")
				if totals, text := taskGuardSummary(rt, current.ProjectID, current.ID); totals.Total > 0 {
					current.Evidence = append(current.Evidence, Evidence{ID: id("evidence"), Module: q.Module, Kind: "guard_audit", Title: "护栏审计记录（平台）", Content: text, CreatedAt: now()})
					event(&current, "guard", fmt.Sprintf("护栏审计汇总：审批 %d 次，拦截 %d 次，AI 复核 %d 次。", totals.Total, totals.Blocked, totals.Reviewed))
				}
				current.Report = "# " + current.Name + "\n\n正在整理已验证事实，交由独立报告撰写员生成正式交付；原始分析材料保留。\n"
			}
			if q.Module == validationModule {
				if e = applyGoalReviewTx(tx, &current, &entry, run, result.GoalReview, result.Dynamic.Status); e != nil {
					return e
				}
			}
			event(&current, "module_completed", moduleName(q.Module)+" BaizAgent 模块完成，动态验证状态："+result.Dynamic.Status)
		}
		if entry.Status == "paused" || entry.Status == "failed" || entry.Status == "blocked" {
			for index, node := range current.Nodes {
				if node.Status == "running" && nodeModule(current, node) == q.Module {
					current.Nodes[index].Status = entry.Status
				}
			}
		}
		if audit != nil {
			if line := audit.summaryLine(); line != "" {
				event(&current, "guard", line)
			}
		}
		for i := range current.CapabilityUses {
			if current.CapabilityUses[i].ID == "role_"+run.ID {
				current.CapabilityUses[i].Status = run.Status
			}
		}
		if e = save(tx, "runtime_run", run.ID, run); e != nil {
			return e
		}
		if e = rt.store.freezeConfirmedTx(tx, current); e != nil {
			return e
		}
		if e = save(tx, moduleQueueKind, q.ID, entry); e != nil {
			return e
		}
		if e = save(tx, "task", current.ID, current); e != nil {
			return e
		}
		if current.RetestOf != nil {
			if e = rt.store.finishFindingRetestTx(tx, current, run, result.Retest, err); e != nil {
				return e
			}
		}
		return bumpQueue(tx)
	})
	return autoResumed, commitErr
}
