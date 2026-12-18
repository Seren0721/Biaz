package platform

import (
	"baiz/internal/appidentity"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Like AppXScan's stage context, this is an index of durable inputs. Large
// evidence, complete requests and previous results are files, not prompt copies.
type runtimeHandoff struct {
	DeviceChanges      string               `json:"device_changes_path"`
	IntelligenceGuide  string               `json:"intelligence_guide_path"`
	RuntimeCredentials string               `json:"runtime_credentials_path"`
	Version            int                  `json:"version"`
	TaskID             string               `json:"task_id"`
	Module             string               `json:"module"`
	PendingValidation  string               `json:"pending_validation_path"`
	GoalReviewPath     string               `json:"goal_review_path"`
	Goal               string               `json:"goal_path"`
	History            string               `json:"history_path"`
	Findings           string               `json:"finding_catalog_path"`
	Research           string               `json:"research_catalog_path"`
	Coverage           string               `json:"coverage_path"`
	Workers            string               `json:"worker_catalog_path"`
	Endpoints          string               `json:"endpoints_path"`
	Assignments        string               `json:"assignment_catalog_path"`
	Resume             string               `json:"resume_path"`
	Checkpoint         string               `json:"checkpoint_path"`
	Output             string               `json:"output_directory"`
	ReportOutput       string               `json:"report_output_directory"`
	Reports            string               `json:"report_catalog_path"`
	SharedMaterials    []string             `json:"shared_material_directories"`
	RunCatalog         string               `json:"run_catalog_path"`
	EarlierRuns        int                  `json:"earlier_run_count,omitempty"`
	Runs               []runtimeHandoffRun  `json:"upstream_runs"`
	Resources          []runtimeHandoffRole `json:"resources"`
	DeepLinks          []deepLinkCatalog    `json:"deeplink_catalogs,omitempty"`
	CurrentRun         string               `json:"current_run_id,omitempty"`
	ConversationIndex  string               `json:"conversation_index,omitempty"`
	SampleFacts        string               `json:"sample_facts_path"`
	Blackboard         string               `json:"blackboard_path"`
}

type runtimeHandoffRun struct {
	ID       string `json:"id"`
	Module   string `json:"module"`
	Status   string `json:"status"`
	ThreadID string `json:"thread_id,omitempty"`
	Error    string `json:"error,omitempty"`
	Output   string `json:"output_path"`
}

type runtimeHandoffRole struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Path string `json:"path"`
}

func handoffDirectory(module string) string { return filepath.Join("handoff", module) }

func (rt *RuntimeIntegration) prepareHandoff(workspace string, t Task, module string, b *RuntimeBundle) error {
	root := handoffDirectory(module)
	h := runtimeHandoff{Version: 1, RuntimeCredentials: "runtime-credentials.json", TaskID: t.ID, Module: module, Goal: "task-goal.md", GoalReviewPath: "handoff/goal-review.json", History: "task-history.json",
		Findings: filepath.Join(root, "findings.json"), Research: filepath.Join(root, "research.json"), Coverage: filepath.Join(root, "coverage.json"),
		Workers: filepath.Join(root, "workers.json"), Resume: filepath.Join(root, "resume.md"), Checkpoint: filepath.Join(root, "checkpoint.md"),
		Output: filepath.Join("artifacts", module), SharedMaterials: []string{"artifacts/decompile", "captures", "evidence", "artifacts/runs", "artifacts/conversations"},
		RunCatalog: filepath.Join(root, "runs.json"), Runs: []runtimeHandoffRun{}, Resources: []runtimeHandoffRole{}}
	var research []ValidationCandidate
	var assignments []agentAssignment
	var samples []Sample
	runStatus := map[string]string{}
	h.PendingValidation = filepath.Join(root, "pending-validation.json")
	h.Assignments = filepath.Join(root, "assignments.json")
	h.Blackboard = "handoff/blackboard.json"
	if err := rt.mirrorBlackboard(t); err != nil {
		return err
	}
	err := rt.store.transaction(func(tx *sql.Tx) error {
		var err error
		research, err = validationResearchPlan(tx, t)
		if err != nil {
			return err
		}
		assignments, err = taskAssignmentsTx(tx, t.ID)
		if err != nil {
			return err
		}
		for _, sampleID := range analysisSampleIDs(t) {
			sample, err := get[Sample](tx, "sample", sampleID)
			if err != nil {
				return err
			}
			samples = append(samples, sample)
		}
		// Do not decode every run's multi-megabyte output just to pass its path.
		rows, err := tx.Query(`SELECT id,coalesce(json_extract(body,'$.module'),''),
			coalesce(json_extract(body,'$.status'),''),coalesce(json_extract(body,'$.thread_id'),''),
			coalesce(json_extract(body,'$.error'),'') FROM records WHERE kind='runtime_run'
			AND json_extract(body,'$.task_id')=? ORDER BY rowid`, t.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r runtimeHandoffRun
			if err = rows.Scan(&r.ID, &r.Module, &r.Status, &r.ThreadID, &r.Error); err != nil {
				return err
			}
			if !safeStorageID(r.ID) {
				return bad("交接记录标识无效")
			}
			r.Output = filepath.Join("artifacts", "runs", r.ID+".txt")
			if r.Module == module {
				runStatus[r.ID] = r.Status
				if r.Status == "running" {
					h.CurrentRun = r.ID
					h.ConversationIndex = filepath.Join("artifacts", "conversations", r.ID, "index.jsonl")
				}
			}
			if r.Status != "running" {
				h.Runs = append(h.Runs, r)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	reportRun := h.CurrentRun
	if reportRun == "" {
		reportRun = "draft"
	}
	h.ReportOutput = runReportDirectory(module, reportRun)
	h.SampleFacts = "sample-facts.json"
	if _, err = rt.prepareSampleFacts(workspace, t, samples); err != nil {
		return err
	}
	h.Reports = filepath.Join(root, "reports.json")
	h.DeviceChanges = filepath.Join(root, "device-changes.json")
	changes := []taskDeviceChange{}
	if err = rt.store.transaction(func(tx *sql.Tx) error {
		all, e := list[taskDeviceChange](tx, "task_device_change")
		if e != nil {
			return e
		}
		for _, change := range all {
			if change.TaskID == t.ID {
				changes = append(changes, change)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	rawChanges, _ := json.MarshalIndent(changes, "", "  ")
	if err = workspaceWrite(workspace, h.DeviceChanges, rawChanges); err != nil {
		return err
	}
	h.IntelligenceGuide = intelGuidePath
	h.Endpoints = filepath.Join(root, "endpoints.json")
	var endpointItems []EndpointRecord
	var endpointSummary EndpointSummary
	err = rt.store.transaction(func(tx *sql.Tx) error {
		endpointItems, endpointSummary, err = endpointTaskHandoffTx(tx, t.ProjectID, t.ID)
		return err
	})
	if err != nil {
		return err
	}
	if _, err = workspaceDir(workspace, h.ReportOutput); err != nil {
		return err
	}
	for _, sample := range samples {
		h.DeepLinks = append(h.DeepLinks, indexPreparedDeepLinks(workspace, sample))
	}
	runCatalog, err := json.MarshalIndent(h.Runs, "", "  ")
	if err != nil {
		return err
	}
	if err = workspaceWrite(workspace, h.RunCatalog, runCatalog); err != nil {
		return err
	}
	if len(h.Runs) > 12 {
		h.EarlierRuns = len(h.Runs) - 12
		h.Runs = append([]runtimeHandoffRun(nil), h.Runs[h.EarlierRuns:]...)
	}
	for i := range h.Runs {
		h.Runs[i].Error = truncateText(h.Runs[i].Error, 500)
	}
	for _, role := range b.Subagents {
		h.Resources = append(h.Resources, runtimeHandoffRole{ID: role.ID, Kind: "agent", Path: filepath.Join(appidentity.AgentDirectory(workspace), "agents", role.ID+".toml")})
	}
	for _, skill := range b.Skills {
		h.Resources = append(h.Resources, runtimeHandoffRole{ID: skill.ID, Kind: "skill", Path: filepath.Join(".agents", "skills", skill.ID, "SKILL.md")})
	}
	for _, v := range []struct {
		path string
		data any
	}{{h.PendingValidation, validationPendingWork(t)}, {h.Findings, t.Findings}, {h.Research, research}, {h.Coverage, t.Features}, {h.Workers, t.CapabilityUses}, {h.Assignments, assignments}, {h.Reports, t.ReportFiles}, {h.Endpoints, map[string]any{"items": endpointItems, "summary": endpointSummary}}, {filepath.Join(root, "context.json"), h}} {
		raw, err := json.MarshalIndent(v.data, "", "  ")
		if err != nil {
			return err
		}
		if err = workspaceWrite(workspace, v.path, raw); err != nil {
			return err
		}
	}
	resume := "没有遗留的未完成子 Agent。先核对 checkpoint.md 与已有产物，只执行剩余工作。\n"
	if pending := unfinishedSubagents(t.CapabilityUses, runStatus, h.CurrentRun); len(pending) > 0 {
		resume = resumeGateSection(pending, "完整状态与失败原因见 context.json.upstream_runs")
	}
	if module == validationModule {
		resume += "\n## 收尾判定\ncriteria 的阻塞（blocked）或缺口（gap）结论会驳回已达成（achieved）：经证据排除、任务范围内已无可执行补测的类别写不适用（not_applicable，detail 写排除依据与升格条件）；阻塞（blocked）仅用于仍有可执行补测的条目。已有尝试与证据的阻塞候选是断点，不阻止收尾；未提交终态的候选仍须逐项处理。\n"
		resume += goalCriterionContractPolicy()
		resume += validationResumeText(t, h.Runs)
	} else {
		for i := len(h.Runs) - 1; i >= 0; i-- {
			if h.Runs[i].Error != "" && h.Runs[i].Status != "completed" {
				resume += "\n上轮中断原因：" + truncateText(h.Runs[i].Error, 500) + "\n本轮先按该错误纠正输出，再继续剩余工作。\n"
				break
			}
		}
	}
	resume += endpointResumeText(module, endpointItems, endpointSummary)
	if err = workspaceWrite(workspace, h.Resume, []byte(resume)); err != nil {
		return err
	}
	goalData, _ := json.MarshalIndent(map[string]any{"goal_hash": taskGoalHash(t), "goal_path": "task-goal.md", "previous_review": t.GoalReview, "policy": "逐项核对完整目标，候选结束后仍未达成则按证据缺口继续；需要人工条件明确等待", "criterion_contract": goalCriterionContractPolicy()}, "", "  ")
	if err = workspaceWrite(workspace, "handoff/goal-review.json", goalData); err != nil {
		return err
	}
	if err = workspaceWrite(workspace, h.Goal, []byte(t.Goal)); err != nil {
		return err
	}
	if _, err = workspaceDir(workspace, h.Output); err != nil {
		return err
	}
	// Preserve the worker's checkpoint across retries, including an empty one.
	fileRoot, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer fileRoot.Close()
	checkpoint, err := fileRoot.OpenFile(h.Checkpoint, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(checkpoint, "# %s 检查点\n\n当前上下文：%s/context.json。\n已完成：以产物和宿主观察为准。\n下一步：读取输入清单，核对证据与剩余断点。\n", moduleName(module), filepath.ToSlash(root))
	closeErr := checkpoint.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// A resumed validation thread keeps its earlier conversation and does not
// re-read resume.md, so the host's pending-candidate truth and the previous
// failure must travel with the message the model actually sees. The first
// validation run of a task reads the handoff files on a fresh thread.
func (rt *RuntimeIntegration) validationResumePrompt(t Task) string {
	if t.Validation == nil {
		return ""
	}
	var runs []runtimeHandoffRun
	err := rt.store.transaction(func(tx *sql.Tx) error {
		rows, e := tx.Query(`SELECT id,coalesce(json_extract(body,'$.module'),''),
			coalesce(json_extract(body,'$.status'),''),coalesce(json_extract(body,'$.thread_id'),''),
			coalesce(json_extract(body,'$.error'),'') FROM records WHERE kind='runtime_run'
			AND json_extract(body,'$.task_id')=? ORDER BY rowid`, t.ID)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var r runtimeHandoffRun
			if e = rows.Scan(&r.ID, &r.Module, &r.Status, &r.ThreadID, &r.Error); e != nil {
				return e
			}
			if r.Status != "running" {
				runs = append(runs, r)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return ""
	}
	previous := false
	for _, r := range runs {
		previous = previous || r.Module == validationModule
	}
	if !previous {
		return ""
	}
	return validationResumeText(t, runs)
}

// The worker's own checkpoint may claim "all candidates are terminal" while
// the host still has pending rows; the resume file carries host truth so a
// resumed run cannot finish on a stale self-report.
func validationResumeText(t Task, runs []runtimeHandoffRun) string {
	pending := validationPendingWork(t)
	if len(pending) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## 宿主真值：尚未终态的验证候选（%d 条）\n", len(pending))
	b.WriteString("checkpoint.md 中自报的 pending_count 或“全部终态”不能作为收尾依据；以下清单直接取自宿主记录。\n")
	for _, item := range pending {
		status, _ := item["status"].(string)
		fmt.Fprintf(&b, "- %v · %v（%v）\n", item["finding_id"], item["title"], validationStatusLabel(status))
	}
	b.WriteString("本轮必须先调用 validation_status 核对，再对清单逐项 validation_begin → validation_record 提交终态；清单清空前不得收尾。\n")
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Error != "" && (runs[i].Status == "failed" || runs[i].Status == "interrupted" || runs[i].Status == "needs_evidence") {
			fmt.Fprintf(&b, "上轮失败原因：%s\n", runs[i].Error)
			break
		}
	}
	return b.String()
}

// endpointResumeText carries host-computed endpoint coverage into the resume
// file, so a backend run cannot declare the interface surface complete on a
// self-built matrix that skipped registered-but-untested endpoints.
func endpointResumeText(module string, items []EndpointRecord, summary EndpointSummary) string {
	if module != "backend" || summary.Untested == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## 宿主真值：端点覆盖（共 %d，已测 %d，未测 %d）\n", summary.Total, summary.Tested, summary.Untested)
	b.WriteString("仅统计本任务归属且仍在项目授权范围内的端点；已测须有匹配同一方法、主机、路径的本任务真实 HTTP 证据，不继承其他任务的检查结果。流量自动登记；用 endpoint_list({scope:\"task\",tested:\"false\",limit:500,offset:0}) 按 next_offset 分页直到 null，逐项补测或明确限制；完整本任务清单在 endpoints.json，项目历史仅供参考。\n")
	shown := 0
	for _, rec := range items {
		if rec.TestedAt != "" {
			continue
		}
		if shown >= 20 {
			b.WriteString("- …（其余未测端点用 endpoint_list 拉取）\n")
			break
		}
		fmt.Fprintf(&b, "- %s %s%s（来源 %s）\n", rec.Method, rec.Host, rec.Path, rec.Source)
		shown++
	}
	return b.String()
}

func runtimeBootstrapPrompt(module string) string {
	text := fmt.Sprintf(`执行当前 %s 模块。先读 AGENTS.md、task-guard-policy.json、task-context.json、task-goal.md、handoff/goal-review.json、handoff/%s/context.json、handoff/%s/resume.md 与 intelligence/README.md、knowledge/README.md；完整验收要求在 task-goal.md，不得省略。
沿清单读取相关的实际代码、上游结果和失败记录；checkpoint.md 记录已完成、证据路径、未验证断点和下一步（保持简短，不复制原始日志）。复用共享材料和原线程，只执行剩余工作。为专家传递具体问题、授权边界、输入路径、独立输出路径与需返回的断点，fork_context:false；不转发整段历史。
最终输出 JSON 对象：{"summary":"实际结果与限制","steps":["实际步骤"],"dynamic_validation":{"status":"performed（已执行）或 blocked（受阻）","detail":"实际观察、证据或具体阻塞"},"findings":[{"title":"业务候选","severity":"high/medium/low/info","description":"证据及前提，保留原始信息与凭证"}]}。弱信号用 intel_submit 或 weak_signals 登记，不能因未满足最终验收而丢弃可继续核实的线索。每项 findings 可单独附 dynamic_validation；模块执行过验证不表示所有候选已验证。没有执行的动作不得描述为成功。`, moduleName(module), module, module)
	if module == validationModule {
		text += "\n先处理 handoff/validation/pending-validation.json，待补证（needs_evidence）也属于未完成；不要按旧13项或仅待处理数量收尾。最终JSON必须包含" + goalReviewContract + "，指纹来自handoff/goal-review.json。经证据排除且范围内无可执行补测的类别写不适用（not_applicable）并附排除依据；阻塞（blocked）只留给仍有补测方式的条目；已有尝试的阻塞候选是断点，不阻止收尾。若候选依赖公网可控后缀域、不可达外部 DNS 或不可用调试条件，最多尝试 2 种可控变体，探针持续零命中时立刻恢复临时环境并记为 blocked 收尾，严禁循环折腾 hosts/iptables 空耗回合。未明确要求生产复验时不要求另备无Root/ADB设备；只有不可执行的必需环境缺口时用阻塞停等，不反复要求继续。\n同时读取 validation-context.json；遵循 AGENTS.md 的专属动态验证阶段规则，通过 validation_status/begin/record 逐项登记结果，findings 保持空数组。"
		text += goalCriterionContractReminder()
	}
	return text + taskAcceptanceReminder()
}
