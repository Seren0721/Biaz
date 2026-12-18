package platform

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const validationModule = "validation"
const validationAgentID = "dynamic-validator"

type ValidationCandidate struct {
	FindingID   string                 `json:"finding_id"`
	SourceKind  string                 `json:"source_kind,omitempty"`
	SourceID    string                 `json:"source_id,omitempty"`
	SourceIDs   []string               `json:"source_ids,omitempty"`
	Title       string                 `json:"title"`
	Module      string                 `json:"module"`
	Severity    string                 `json:"severity"`
	Priority    int                    `json:"priority"`
	Status      string                 `json:"status"`
	Detail      string                 `json:"detail,omitempty"`
	AttemptID   string                 `json:"attempt_id,omitempty"`
	EvidenceIDs []string               `json:"evidence_ids"`
	UpdatedAt   string                 `json:"updated_at,omitempty"`
	Hypothesis  *CombinationHypothesis `json:"hypothesis,omitempty"`
}
type ValidationStage struct {
	Status            string                `json:"status"`
	AgentReady        bool                  `json:"agent_ready"`
	Candidates        []ValidationCandidate `json:"candidates"`
	EnvironmentStatus string                `json:"environment_status,omitempty"`
	EnvironmentError  string                `json:"environment_error,omitempty"`
	CleanupStatus     string                `json:"cleanup_status,omitempty"`
	RunID             string                `json:"run_id,omitempty"`
	Summary           string                `json:"summary,omitempty"`
	QueuedAt          string                `json:"queued_at,omitempty"`
	StartedAt         string                `json:"started_at,omitempty"`
	CompletedAt       string                `json:"completed_at,omitempty"`
	LoginGate         *ValidationLoginGate  `json:"login_gate,omitempty"`
}

func initializeValidationTask(tx *sql.Tx, t *Task, selection ExecutionSelection) error {
	selection.ClientAgentID = ""
	selection.AgentID = ""
	ready := false
	role, e := get[RuntimeItem](tx, "runtime_agents", "runtime_agents:"+validationAgentID)
	if e != nil && e != errNotFound {
		return e
	}
	if e == nil && role.Enabled && !agentSubagentOnly(role) {
		selection.AgentID = role.ID
		ready = true
	}
	b, e := runtimeSnapshot(tx, selection)
	if e != nil {
		return e
	}
	if !ready {
		b.Warnings = append(b.Warnings, "专属动态验证 Agent 未安装或已停用；验证阶段将记录阻塞，不会自动启用角色")
	}
	t.ValidationRuntime = b
	t.Validation = &ValidationStage{Status: "pending", AgentReady: ready, Candidates: []ValidationCandidate{}}
	deps := []string{}
	for _, m := range selectedModules(*t) {
		deps = append(deps, executionPrefix(*t, m)+"_dynamic")
	}
	n := node(t.ID, "validation_dynamic", "动态验证 · 自动追加阶段", "dynamic", deps...)
	n.Module = validationModule
	for i := range t.Nodes {
		if t.Nodes[i].Kind == "report" {
			t.Nodes[i].DependsOn = []string{n.ID}
		}
	}
	// Keep the report at the end of the graph.
	index := len(t.Nodes)
	if index > 0 && t.Nodes[index-1].Kind == "report" {
		index--
	}
	t.Nodes = append(t.Nodes, Node{})
	copy(t.Nodes[index+1:], t.Nodes[index:])
	t.Nodes[index] = n
	return nil
}

func mainModulesDone(t Task) bool {
	for _, m := range selectedModules(t) {
		if !moduleDone(t, m) {
			return false
		}
	}
	return true
}
func queueModules(t Task) []string {
	modules := selectedModules(t)
	if t.Validation != nil && mainModulesDone(t) {
		modules = append(modules, validationModule)
	}
	return modules
}
func validationCandidatePlan(t Task) []ValidationCandidate {
	result := []ValidationCandidate{}
	weights := map[string]int{"critical": 5, "high": 4, "medium": 3, "low": 2, "info": 1}
	for _, f := range t.Findings {
		if f.Verdict == "verified_dynamic" || f.Verdict == "verified_simulation" || f.Verdict == "not_reproduced" {
			continue
		}
		result = append(result, ValidationCandidate{FindingID: f.ID, SourceKind: "finding", SourceID: f.ID, Title: f.Title, Module: f.Module, Severity: f.Severity, Priority: weights[f.Severity], Status: "pending", EvidenceIDs: []string{}, Hypothesis: f.Hypothesis})
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Priority > result[j].Priority })
	return result
}

// Research is a verification input, not an accepted vulnerability. Read only
// scoped, non-secret metadata: large values and encrypted credentials stay in
// intel_get and never enter the scheduler's handoff or a new worker's prompt.
func validationResearchPlan(tx *sql.Tx, t Task) ([]ValidationCandidate, error) {
	rows, err := tx.Query(`SELECT id,coalesce(json_extract(body,'$.name'),''),
		coalesce(json_extract(body,'$.research.source_severity'),'info'),
		json_object('name',json_extract(body,'$.name'),'value',json_extract(body,'$.value'),
		'type',json_extract(body,'$.type'),'asset',json_extract(body,'$.asset'),'version',json_extract(body,'$.version'),
		'details',json_extract(body,'$.details'),'research',json_extract(body,'$.research'))
		FROM intelligence WHERE json_extract(body,'$.project_id')=? AND json_extract(body,'$.task_id')=?
		AND (ciphertext IS NULL OR length(ciphertext)=0)
		AND (json_extract(body,'$.research.kind') IN ('weak_signal','capability')
		 OR json_extract(body,'$.research.closure') IN ('open','needs_evidence')
		 OR instr(coalesce(json_extract(body,'$.notes'),'')||coalesce(json_extract(body,'$.value'),''),'未闭合')>0
		 OR (json_extract(body,'$.type')='filter_rule' AND length(coalesce(json_extract(body,'$.details.next_validation'),''))>0))
		AND coalesce(json_extract(body,'$.research.closure'),'open') NOT IN ('closed','excluded')
		AND coalesce(json_extract(body,'$.research.truth'),'unknown') != 'false'
		ORDER BY rowid`, t.ProjectID, t.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ValidationCandidate{}
	duplicates := map[string]int{}
	weights := map[string]int{"critical": 5, "high": 4, "medium": 3, "low": 2, "info": 1}
	for rows.Next() {
		var id, title, severity, fingerprint string
		if err := rows.Scan(&id, &title, &severity, &fingerprint); err != nil {
			return nil, err
		}
		var probe struct {
			Name    string          `json:"name"`
			Value   string          `json:"value"`
			Details json.RawMessage `json:"details"`
		}
		if json.Unmarshal([]byte(fingerprint), &probe) == nil {
			var details IntelDetails
			_ = json.Unmarshal(probe.Details, &details)
			if placeholderIntelFields(probe.Name, probe.Value, &details) {
				// No substance to verify; queueing it would only create a
				// candidate no hypothesis can ever cite.
				continue
			}
		}
		if strings.TrimSpace(title) == "" {
			title = "研究线索 · " + id
		}
		if weights[severity] == 0 {
			severity = "info"
		}
		// Conservative grouping: all fact/binding/value/details fields must be
		// identical. Similar titles or a shared failed probe cannot merge routes.
		var canonical any
		if json.Unmarshal([]byte(fingerprint), &canonical) == nil {
			if raw, e := json.Marshal(canonical); e == nil {
				fingerprint = string(raw)
			}
		}
		h := sha256.Sum256([]byte(fingerprint))
		key := hex.EncodeToString(h[:])
		if index, ok := duplicates[key]; ok {
			result[index].SourceIDs = append(result[index].SourceIDs, id)
			continue
		}
		duplicates[key] = len(result)
		result = append(result, ValidationCandidate{FindingID: id, SourceKind: "intelligence", SourceID: id, Title: title, Module: validationModule, Severity: severity, Priority: weights[severity], Status: "pending", EvidenceIDs: []string{}})
		result[len(result)-1].SourceIDs = []string{id}
	}
	return result, rows.Err()
}
func appendValidationQueueTx(tx *sql.Tx, t *Task) error {
	if t.Validation == nil || !mainModulesDone(*t) || moduleDone(*t, validationModule) {
		return nil
	}
	key := t.ID + "_" + validationModule
	previous, e := get[QueueEntry](tx, moduleQueueKind, key)
	if e != nil && e != errNotFound {
		return e
	}
	if previous.Status == "queued" || previous.Status == "running" {
		return nil
	}
	if t.Validation.Candidates == nil || t.Validation.Status == "pending" {
		t.Validation.Candidates = validationCandidatePlan(*t)
		research, err := validationResearchPlan(tx, *t)
		if err != nil {
			return err
		}
		t.Validation.Candidates = append(t.Validation.Candidates, research...)
		for i, c := range t.Validation.Candidates {
			t.Validation.Candidates[i].Hypothesis = hypothesisForCandidateTx(tx, *t, c)
		}
		// Shared questions are also explicit pending work, even without an
		// intel row. They must not disappear because findings was empty.
		boards, err := boardEntriesTx(tx, t.ID)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, c := range t.Validation.Candidates {
			seen[c.FindingID] = true
		}
		for _, b := range boards {
			if (b.Status == "open" || b.Status == "needs_evidence" || b.Status == "claimed") && (b.Kind == "hypothesis" || b.Kind == "question") && !seen[b.ID] && !strings.HasPrefix(b.Key, "rework/") {
				if b.Hypothesis != nil && seen[b.Hypothesis.SourceID] {
					continue
				}
				t.Validation.Candidates = append(t.Validation.Candidates, ValidationCandidate{FindingID: b.ID, SourceID: b.ID, SourceKind: "blackboard", Title: b.Title, Module: validationModule, Severity: "info", Priority: 1, Status: "pending", EvidenceIDs: b.EvidenceIDs, Hypothesis: b.Hypothesis})
			}
		}
		sort.SliceStable(t.Validation.Candidates, func(i, j int) bool { return t.Validation.Candidates[i].Priority > t.Validation.Candidates[j].Priority })
	}
	if e = enqueueModuleTx(tx, t, validationModule); e != nil {
		return e
	}
	t.Validation.Status = "queued"
	t.Validation.QueuedAt = now()
	event(t, "validation", fmt.Sprintf("主模块已结束，自动追加动态验证阶段：%d 个未验证候选，按严重度优先。", len(t.Validation.Candidates)))
	return nil
}

func validationTerminal(status string) bool {
	return slices.Contains([]string{"reproduced", "not_reproduced", "blocked", "unverified"}, status)
}

// Host messages and prompts use Chinese status names; stored records keep the
// machine enum values the tools accept.
func validationStatusLabel(status string) string {
	switch status {
	case "pending":
		return "待处理"
	case "running":
		return "进行中"
	case "needs_evidence":
		return "待补证"
	case "reproduced":
		return "已复现"
	case "not_reproduced":
		return "未复现"
	case "blocked":
		return "阻塞"
	case "unverified":
		return "未验证"
	case "completed":
		return "已完成"
	case "failed":
		return "失败"
	case "waiting_user":
		return "等待用户"
	case "paused":
		return "已暂停"
	case "cancelled":
		return "已取消"
	}
	return status
}

func emptyIntelCandidateTx(tx *sql.Tx, c ValidationCandidate) bool {
	if c.SourceKind != "intelligence" || c.SourceID == "" {
		return false
	}
	var raw, ciphertext []byte
	if err := tx.QueryRow("SELECT body,ciphertext FROM intelligence WHERE id=?", c.SourceID).Scan(&raw, &ciphertext); err != nil {
		return false
	}
	// Encrypted records deliberately omit their original fields from metadata.
	// Missing plaintext metadata is not proof of an empty observation.
	if len(ciphertext) > 0 {
		return false
	}
	var body struct {
		Name    string          `json:"name"`
		Value   string          `json:"value"`
		Details json.RawMessage `json:"details"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return false
	}
	var details IntelDetails
	_ = json.Unmarshal(body.Details, &details)
	return placeholderIntelFields(body.Name, body.Value, &details)
}

func finishValidationStage(tx *sql.Tx, t *Task, runID, summary string) error {
	if t.Validation == nil {
		return bad("缺少动态验证阶段")
	}
	if mobileValidation(*t) {
		healed := []string{}
		for i := range t.Validation.Candidates {
			c := &t.Validation.Candidates[i]
			if validationTerminal(c.Status) || len(hypothesisMissing(c.Hypothesis)) == 0 {
				continue
			}
			// An empty intelligence placeholder has no fact any link could cite,
			// so no hypothesis can ever complete. Close it instead of parking
			// the whole stage on an unverifiable bookkeeping row.
			if !emptyIntelCandidateTx(tx, *c) {
				return &needsEvidenceError{Detail: c.Title + " 组合假设未齐备"}
			}
			c.Status = "blocked"
			c.Detail = "宿主自动收敛：该情报为空占位（无名称/内容/证据），不构成可验证假设"
			healed = append(healed, c.Title)
		}
		if len(healed) > 0 {
			event(t, "validation", "空占位情报已自动标记为阻塞："+strings.Join(healed, "、"))
		}
	}
	for _, c := range t.Validation.Candidates {
		if c.Status == "needs_evidence" {
			return &needsEvidenceError{Detail: c.Detail}
		}
	}
	blocked := false
	pending := []string{}
	for _, c := range t.Validation.Candidates {
		if c.Status == "needs_evidence" {
			return &needsEvidenceError{Detail: c.Detail}
		}
		if !validationTerminal(c.Status) {
			pending = append(pending, c.FindingID+"（"+validationStatusLabel(c.Status)+"）")
		}
		blocked = blocked || c.Status == "blocked"
	}
	if len(pending) > 0 {
		listed := pending
		if len(listed) > 20 {
			listed = listed[:20]
		}
		more := ""
		if len(listed) < len(pending) {
			more = fmt.Sprintf(" 等共 %d 条", len(pending))
		}
		// An incomplete stage is a recoverable evidence gap, not a failed task:
		// park it so the host's resume path can hand the pending list back.
		return &needsEvidenceError{Detail: fmt.Sprintf("动态验证未提交全部候选的逐项结果：%s%s；请先调用 validation_status 获取完整清单，再对每项 validation_begin→validation_record", strings.Join(listed, "、"), more)}
	}
	t.Validation.Status = "completed"
	if blocked {
		t.Validation.Status = "blocked"
	}
	t.Validation.RunID = runID
	t.Validation.Summary = summary
	t.Validation.CompletedAt = now()
	return nil
}

func validationPolicy() string {
	return `

## 专属动态验证阶段
这是主模块结束后自动追加的验证阶段。读取 validation-context.json 和 task-context.json，按 validation_status 返回的优先级复现候选。先调用 validation_setup，建立选定 APK 与设备采集通道；不要修改其他设备或自行覆盖 App 数据。随后每个候选先 validation_begin，再实际验证，最后 validation_record。所有候选必须提交逐项结果，缺少条件写阻塞结论（工具入参 blocked），不得用“已执行”代替漏洞成立。
同时读取 handoff/validation/context.json 给出的上游结果、失败记录和材料目录；findings 为空不表示没有研究线索。source_kind=intelligence 的候选是待核实研究观察，先 intel_get(source_id) 获取具体断点，沿实际代码与设备观察补齐最小验证；finding_id 是工具兼容键，也可指向情报 ID。“已复现”仅表示该候选描述的局部现象重现，不自动成为业务漏洞，也不自动修改研究 truth。缺账号只阻塞依赖登录态的步骤；入口、容器加载和无敏感数据的能力对照仍可独立验证。动态阶段不重新做全量侦察与反编译。source_ids 是宿主按全部事实字段精确去重后的原情报引用，逐条来源仍可追溯；不同路由/版本/账号/状态不得因同一页面失败而合并或套用结论。页面未见桥时，应先检查实际容器、初始化时序、debugger_client 和 browser/forward 等尚未覆盖入口，保留具体断点。
每项已复现或未复现结论（工具入参 reproduced / not_reproduced）必须引用当前尝试之后实际产生的流量 ID 或 command 观察 ID。原始命令与流量均由宿主记录，不能编造引用。复现结果仍需证据复核，不自动授予业务 verified_dynamic。使用最小只读证明与自有测试对象；弱信号只入情报，不新增无关业务 findings。
App 不信任任务 CA、证书固定、QUIC 或忽略代理时如实记录覆盖缺口；密文隧道不是解密 HTTP。禁止删除用户数据、强制重装降级、改业务状态或绕过平台拦截。环境设置与恢复只使用平台受控工具。
环境受阻早停护栏：若某候选依赖当前实验室无法提供的外部条件（如公网可控后缀域/第三方域名解析、缺失测试账号或不可恢复的 Frida/Root 能力），最多尝试 2 种不同的可控路径/投递方式；一旦连续 2 次均未在探针收到任何目标页面请求（req.log 无命中），必须立即恢复临时 hosts/iptables 等改动并调用 validation_record(status="blocked") 记录具体缺失条件，严禁连续十余轮反复折腾 /etc/hosts、iptables 或自写 DNS 脚本空烧 Token。
最终仍输出 summary/steps/dynamic_validation/findings JSON，findings 保持空数组；逐项结果以 validation_record 的宿主记录为准。压缩后先用 validation_status 找回已完成和待做项，恢复不重放已完成验证。
` + validationEvidencePolicy()
}
