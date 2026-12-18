package platform

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type GoalCriterion struct {
	CoverageTarget        string   `json:"coverage_target,omitempty"`
	Requirement           string   `json:"requirement"`
	Status                string   `json:"status"` // met, gap, blocked, not_applicable
	Detail                string   `json:"detail"`
	EvidenceIDs           []string `json:"evidence_ids"`
	Kind                  string   `json:"kind,omitempty"`
	Outcome               string   `json:"outcome,omitempty"`
	ImpactCategory        string   `json:"impact_category,omitempty"`
	semanticFieldsPresent bool
}
type GoalReview struct {
	GoalHash          string          `json:"goal_hash"`
	Status            string          `json:"status"` // achieved, continue, waiting_user, blocked
	Summary           string          `json:"summary"`
	Criteria          []GoalCriterion `json:"criteria"`
	NextActions       []string        `json:"next_actions"`
	RetryCandidateIDs []string        `json:"retry_candidate_ids,omitempty"`
	RunID             string          `json:"run_id,omitempty"`
	Round             int             `json:"round"`
	UpdatedAt         string          `json:"updated_at,omitempty"`
	ProgressKey       string          `json:"progress_key,omitempty"`
	ReviewOnly        bool            `json:"review_only,omitempty"`
	StalledRounds     int             `json:"stalled_rounds,omitempty"`
	ClosedNoWork      bool            `json:"closed_no_work,omitempty"`
}

func taskGoalHash(t Task) string { h := sha256.Sum256([]byte(t.Goal)); return hex.EncodeToString(h[:]) }

// Migrate execution-only completion without starting any scan. Existing runs,
// reports and evidence remain available when the user resumes acceptance work.
func (s *Store) recoverGoalAcceptance() error {
	return s.transaction(func(tx *sql.Tx) error {
		tasks, err := list[Task](tx, "task")
		if err != nil {
			return err
		}
		changed := false
		for _, t := range tasks {
			if t.Status == "blocked" && closedWithoutAcceptance(t) {
				key := t.ID + "_" + validationModule
				q, err := get[QueueEntry](tx, moduleQueueKind, key)
				if err != nil && err != errNotFound {
					return err
				}
				if err == nil {
					if q.Status != "blocked" && q.Status != "completed" {
						continue
					}
					q.Status, q.UpdatedAt = "completed", now()
					if err = save(tx, moduleQueueKind, key, q); err != nil {
						return err
					}
				}
				setTaskStatus(&t, "completed")
				event(&t, "closure", "执行收尾计为已完成，原验收结论、证据与报告不变。")
				if err = save(tx, "task", t.ID, t); err != nil {
					return err
				}
				changed = true
				continue
			}
			if t.Mode != "native" || t.Validation == nil || t.Status != "completed" || t.GoalReview != nil {
				continue
			}
			blocked := t.Validation.Status == "blocked"
			for _, c := range t.Validation.Candidates {
				blocked = blocked || c.Status == "blocked" || c.Status == "unverified"
			}
			state, summary := "needs_evidence", "执行已结束，历史记录尚未逐项核对完整验收目标"
			if blocked {
				state = "blocked"
				summary = "执行已结束，但历史验证存在阻塞，验收目标尚未达成"
			}
			retry := []string{}
			for _, c := range t.Validation.Candidates {
				if c.Status == "blocked" || c.Status == "unverified" {
					retry = append(retry, c.FindingID)
				}
			}
			t.GoalReview = &GoalReview{GoalHash: taskGoalHash(t), Status: "blocked", Summary: summary, NextActions: []string{"复用已有静态材料、验证尝试和证据，恢复后只补验收缺口"}, RetryCandidateIDs: retry, UpdatedAt: now()}
			for i := range t.Nodes {
				if nodeModule(t, t.Nodes[i]) == validationModule || t.Nodes[i].Kind == "report" {
					t.Nodes[i].Status = "pending"
				}
			}
			t.Validation.Status = state
			if state == "blocked" {
				t.Status = state
			} else {
				setTaskStatus(&t, state)
			}
			key := t.ID + "_" + validationModule
			q, e := get[QueueEntry](tx, moduleQueueKind, key)
			if e != nil && e != errNotFound {
				return e
			}
			if e == nil {
				q.Status = state
				q.UpdatedAt = now()
				if e = save(tx, moduleQueueKind, key, q); e != nil {
					return e
				}
			}
			event(&t, "goal_review", summary)
			if e = save(tx, "task", t.ID, t); e != nil {
				return e
			}
			changed = true
		}
		if changed {
			return bumpQueue(tx)
		}
		return nil
	})
}

// Candidate termination is only an execution boundary. This gate owns overall
// acceptance and persists the next round in the ordinary recoverable queue.
func closedWithoutAcceptance(t Task) bool {
	return t.GoalReview != nil && t.GoalReview.ClosedNoWork && t.GoalReview.Status == "blocked"
}

func applyGoalReviewTx(tx *sql.Tx, t *Task, q *QueueEntry, run RuntimeRun, proposed *GoalReview, dynamicStatus string) error {
	if t.Validation == nil {
		return nil
	}
	if q.Status == "completed" && closedWithoutAcceptance(*t) && run.ID != "" && t.GoalReview.RunID == run.ID {
		return nil
	}
	beforeMerge := len(t.Validation.Candidates)
	if err := mergeGoalCandidatesTx(tx, t); err != nil {
		return err
	}
	uiCount, err := goalUIActionsTx(tx, *t)
	if err != nil {
		return err
	}
	previous := t.GoalReview
	review := GoalReview{ReviewOnly: true, GoalHash: taskGoalHash(*t), Status: "continue", Summary: "候选处理已结束，尚需逐项核对 task-goal.md 的完整验收目标", NextActions: []string{"复用已有静态材料与证据，提交完整 goal_review；按缺口补测，不重跑已完成候选"}}
	if proposed != nil {
		review = *proposed
		review.ClosedNoWork = false
		review.ReviewOnly = false
		if strings.TrimSpace(review.GoalHash) == "" && !slices.ContainsFunc(t.Evidence, func(e Evidence) bool { return e.Kind == "goal_revision" }) {
			review.GoalHash = taskGoalHash(*t)
		}
	}
	fundamental := review.GoalHash == taskGoalHash(*t) && strings.TrimSpace(review.Summary) != "" && len(review.Summary) <= 4000 && len(review.Criteria) > 0 && len(review.Criteria) <= 64 && slices.Contains([]string{"achieved", "continue", "waiting_user", "blocked"}, review.Status) && len(review.NextActions) <= 24 && len(review.RetryCandidateIDs) <= 64
	for _, action := range review.NextActions {
		if strings.TrimSpace(action) == "" || len(action) > 2000 {
			fundamental = false
		}
	}
	// Per-criterion problems heal locally; only fundamental failures reject the
	// whole review. Rejecting wholesale made one sloppy criterion burn entire
	// rounds on structural repair loops instead of real validation work.
	dropped := 0
	downgraded := 0
	invalidRefs := []string{}
	healed := []GoalCriterion{}
	allMet := fundamental
	met := 0
	for _, c := range review.Criteria {
		if strings.TrimSpace(c.Requirement) == "" || len(c.Requirement) > 2000 || strings.TrimSpace(c.Detail) == "" || len(c.Detail) > 4000 || len(c.EvidenceIDs) > 20 || !slices.Contains([]string{"met", "gap", "blocked", "not_applicable"}, c.Status) {
			dropped++
			continue
		}
		if semanticErr := c.semanticError(); semanticErr != nil {
			if c.Status == "met" {
				downgraded++
			}
			c.Status = "gap"
			c.Detail = truncateText(c.Detail+"；平台复核：验收语义字段无效："+semanticErr.Error(), 4000)
		}
		refs := []string{}
		for _, ref := range c.EvidenceIDs {
			if taskGoalEvidenceTx(tx, *t, ref) {
				refs = append(refs, ref)
			} else if len(invalidRefs) < 8 {
				invalidRefs = append(invalidRefs, truncateText(ref, 180))
			}
		}
		if c.Status == "met" && len(refs) == 0 {
			c.Status = "gap"
			downgraded++
			c.Detail = truncateText(c.Detail+"；平台复核：met 缺少有效宿主证据ID，已降级为 gap", 4000)
		}
		c.EvidenceIDs = refs
		if c.Status == "gap" || c.Status == "blocked" {
			allMet = false
		}
		if c.Status == "met" {
			met++
		}
		healed = append(healed, c)
	}
	if fundamental && len(healed) == 0 {
		fundamental = false
	}
	valid := fundamental
	if proposed != nil && !valid {
		review.Status = "continue"
		review.ReviewOnly = true
		review.Summary = "验收核对结构、目标指纹或基础字段不完整"
		if len(invalidRefs) > 0 {
			review.Summary += "：无效证据ID " + strings.Join(invalidRefs, "、")
		}
		review.NextActions = []string{"仅本地修正goal_review：evidence_ids须用本任务真实command_/flow_/probe_event_/ui_snapshot_/ui_action_等ID，文件路径放detail；可引用历史真实观察，不需要重新启动设备或测试。读取validation_status/候选evidence_ids定位，按上述具体无效引用逐项纠正。"}
		review.Criteria = nil
		review.RetryCandidateIDs = nil
	} else if proposed != nil {
		review.Criteria = healed
		if dropped > 0 || len(invalidRefs) > 0 || downgraded > 0 {
			review.Summary = truncateText(strings.TrimSpace(review.Summary)+"；平台复核自动修正：剔除无效引用"+strconv.Itoa(len(invalidRefs))+"处、丢弃无效条目"+strconv.Itoa(dropped)+"条、met降级gap"+strconv.Itoa(downgraded)+"条", 4000)
			if len(invalidRefs) > 0 {
				review.Summary = truncateText(strings.TrimSpace(review.Summary)+"："+strings.Join(invalidRefs, "、"), 4000)
			}
		}
	}
	if review.Status == "achieved" {
		gaps := []string{}
		if !allMet || met == 0 {
			for _, criterion := range review.Criteria {
				if criterion.Status == "gap" || criterion.Status == "blocked" {
					gaps = append(gaps, "验收条目仍有缺口："+criterion.Requirement+"；"+criterion.Detail)
				}
			}
			if met == 0 {
				gaps = append(gaps, "缺少至少一项带有效宿主证据的已满足验收条目；复用既有证据提交，不要求重跑")
			}
		}
		for _, c := range t.Validation.Candidates {
			// Blocked is a terminal, host-recorded breakpoint with its attempt and
			// evidence; the goal accepts documented residual risk. Only candidates
			// never submitted or never classified still need work.
			if c.Status == "unverified" || !validationTerminal(c.Status) {
				gaps = append(gaps, "候选待补证："+c.FindingID)
			}
		}
		// Legacy reviews retain their historical full-feature gate. New reviews
		// opt into feature coverage explicitly; optional research is not a goal.
		featureCoverage := true
		explicitFeatureCoverage := false
		for _, criterion := range review.Criteria {
			if criterion.hasSemantics() {
				featureCoverage = false
			}
		}
		for _, criterion := range review.Criteria {
			if criterion.Kind == "coverage" && criterion.CoverageTarget == "features" && criterion.Status == "met" {
				featureCoverage = true
				explicitFeatureCoverage = true
			}
		}
		if explicitFeatureCoverage && len(t.Features) == 0 {
			gaps = append(gaps, "功能覆盖缺少本任务功能登记；用feature_record登记实际检查，无适用功能时给出排除依据")
		}
		if featureCoverage {
			for _, f := range t.Features {
				for _, c := range f.Checks {
					if c.Status == "blocked" || c.Status == "not_tested" {
						gaps = append(gaps, "功能覆盖缺口："+f.ID+"/"+c.Category+"；仅补此检查并用feature_record登记，不重复已确认链路")
					}
				}
			}
		}
		for _, criterion := range review.Criteria {
			if criterion.Kind == "coverage" && criterion.CoverageTarget == "endpoints" && criterion.Status == "met" {
				_, summary, err := endpointCatalogTx(tx, t.ProjectID, t.ID, "", "", 1, 0)
				if err != nil {
					return err
				}
				if summary.Total == 0 {
					gaps = append(gaps, "端点覆盖缺少本任务资产登记；没有 HTTP 接口时须写不适用（not_applicable）并给出排除依据，空清单不等于已执行检查")
				}
				if summary.Untested > 0 {
					gaps = append(gaps, "本任务端点覆盖缺口："+strconv.Itoa(summary.Untested)+" 个端点尚无匹配的真实 HTTP 检查；用 endpoint_list(scope=task,tested=false) 分页核对，不能继承项目历史结果")
				}
			}
		}
		if dynamicStatus == "blocked" && !goalHasRecordedDynamicProof(*t, review) {
			gaps = append(gaps, "本轮动态验证受阻")
		}
		if mobileValidation(*t) {
			if uiCount == 0 && !goalHasNonUIExploitProof(*t, review) && !goalHasVerifiedDeepLinkProof(*t) {
				gaps = append(gaps, "缺任务App/受控浏览器真实交互及前后观察，或绑定本任务探针且已观察页面到达的open_url投递证据")
			}
		}
		if len(gaps) > 0 {
			review.Status = "continue"
			review.Summary = truncateText("验收未通过："+strings.Join(gaps, "；"), 4000)
			review.NextActions = nil
			for _, gap := range gaps[:min(len(gaps), 24)] {
				review.NextActions = append(review.NextActions, truncateText(gap, 2000))
			}
		}
	}
	if review.Status == "continue" && len(review.NextActions) == 0 {
		review.Status = "blocked"
		review.Summary += "；未提供可执行的下一步与解除条件"
	}
	// A settled login gate means the human already gave what only they can
	// give. Re-requesting authorization is just the next round; parking again
	// would only make the user babysit resume clicks.
	if review.Status == "waiting_user" && evaluateLoginGate(*t).State == "ready" {
		review.Status = "continue"
		review.Summary = truncateText(strings.TrimSpace(review.Summary)+"；平台复核：登录门禁已确认，等待用户（waiting_user）自动转为下一轮调度（登录以外的人工条件写入 next_actions，连续无变化会自动暂停）", 4000)
	}
	// Quota claims are host-checkable ground truth: a round with zero successful
	// starts and zero recorded rejections cannot have hit a probe limit. Models
	// looping on a stale belief have fabricated corroboration logs here; surface
	// the facts and requeue the work they wrongly parked.
	quotaCorrection := proposed != nil && claimsHostLimit(review) && !probeActivityTx(tx, run.ID)
	if quotaCorrection {
		review.Status = "continue"
		review.Summary = truncateText(strings.TrimSpace(review.Summary)+"；宿主复核：本轮 probe_server_start 成功启动0次、被拒0次（无任何新 probe_server/probe_reject 记录），未观察到本轮触发探针限额的实际调用，「配额/占满」主张与宿主状态不符——历史探针URL可能随宿主重启失效，不能将502直接判为配额；不得引用历史轮错误文本或自写corroboration日志替代真实调用，下一轮必须以全新request_id实际调用 probe_server_start 并引用其原始返回", 4000)
		for i := range t.Validation.Candidates {
			c := &t.Validation.Candidates[i]
			if c.Status == "blocked" && strings.Contains(c.Detail, "配额") {
				c.Status = "pending"
				c.AttemptID = ""
				c.Detail = "配额阻塞主张经宿主复核不实；重新排队真实探针验证"
			}
		}
		review.NextActions = []string{
			"按当前 task-goal.md 实际调用 probe_server_start：全新request_id、绑定当前attempt、按任务已确认桥契约调用真实方法并记录完整回调，引用原始返回与 probe_event.data 原值作为证据",
			"若任务目标要求核对凭证，应记录真实回调与当前任务宿主受控接收证据，并与本任务已登记的账号基线作只读对照",
		}
	}
	fabricationRepeat := quotaCorrection && previous != nil && strings.Contains(previous.Summary, "「配额/占满」主张与宿主状态不符")
	if fabricationRepeat {
		review.Summary = truncateText(strings.TrimSpace(review.Summary)+"；宿主复核：连续第二轮在零探针活动下再次主张配额阻塞——这是编造证据而非真实调用，已暂停调度等待人工介入", 4000)
	}
	if valid && !review.ReviewOnly && review.Status == "continue" && len(t.Validation.Candidates) > 0 && len(validationPendingWork(*t)) == 0 {
		review.ClosedNoWork = true
		review.Status = "blocked"
		review.Summary = truncateText("执行已结束（验收未满足）：所有候选均已到终态，无待办，不再派发。"+review.Summary, 4000)
		if slices.ContainsFunc(t.ValidationAttempts, func(attempt ValidationAttempt) bool { return attempt.Status == "running" }) {
			review.Summary = truncateText("宿主记录不一致：候选均已到终态，但仍有运行中的验证记录。"+review.Summary, 4000)
		}
		if t.Validation.CompletedAt == "" {
			t.Validation.CompletedAt = now()
		}
	}
	// Blocked criteria describe unavailable prerequisites, not executable work.
	// Keep reproduced candidates and their evidence while waiting for them.
	if valid && !review.ReviewOnly && review.Status == "continue" && goalOnlyBlockedPrerequisites(*t, review) {
		review.Status = "blocked"
		review.Summary = truncateText(review.Summary+"；宿主复核：仅剩当前不可执行的验收条件，已暂停调度；已复现候选与证据保留", 4000)
	}
	// When closing the task as blocked without scheduling another validation round,
	// do not leave brand-new unattempted closing-time intel notes stranded as
	// forever-pending ghost candidates.
	if review.Status == "blocked" && len(t.Validation.Candidates) > beforeMerge {
		kept := make([]ValidationCandidate, 0, len(t.Validation.Candidates))
		kept = append(kept, t.Validation.Candidates[:beforeMerge]...)
		for _, c := range t.Validation.Candidates[beforeMerge:] {
			if c.Status != "pending" || c.AttemptID != "" {
				kept = append(kept, c)
			}
		}
		t.Validation.Candidates = kept
	}
	review.GoalHash = taskGoalHash(*t)
	review.RunID, review.UpdatedAt = run.ID, now()
	review.Round = 1
	if previous != nil {
		review.Round = previous.Round + 1
	}
	// Stable unmet work plus no new observations is a visible evidence wait,
	// never an unbounded busy loop or an implicit successful completion. Only
	// semantic content counts: re-recording a blocked candidate mints new
	// attempt/command rows without changing anything, so those counters must
	// stay out of the fingerprint.
	statuses := make([]string, 0, len(t.Validation.Candidates))
	for _, c := range t.Validation.Candidates {
		statuses = append(statuses, c.FindingID+":"+c.Status)
	}
	slices.Sort(statuses)
	var acceptedRefs []string
	for _, criterion := range review.Criteria {
		if criterion.Status == "met" {
			acceptedRefs = append(acceptedRefs, criterion.EvidenceIDs...)
		}
	}
	slices.Sort(acceptedRefs)
	raw, _ := json.Marshal(struct {
		Goal                   string
		Statuses, AcceptedRefs []string
	}{review.GoalHash, statuses, slices.Compact(acceptedRefs)})
	if review.ReviewOnly {
		raw = []byte(taskGoalHash(*t) + "/goal-contract-repair")
	}
	h := sha256.Sum256(raw)
	review.ProgressKey = hex.EncodeToString(h[:])
	review.StalledRounds = 0
	if previous != nil && previous.ProgressKey == review.ProgressKey {
		review.StalledRounds = previous.StalledRounds + 1
	}
	if review.StalledRounds >= 1 && review.Status == "continue" {
		review.Summary = truncateText("连续"+strconv.Itoa(review.StalledRounds)+"轮验收计划与观察均无变化；已暂停调度，下一轮须执行真实动态工作或按目标范围收口候选", 4000)
		if len(review.NextActions) == 0 || slices.Equal(review.NextActions, previous.NextActions) {
			blockedIDs := []string{}
			for _, c := range t.Validation.Candidates {
				if c.Status == "blocked" || c.Status == "unverified" {
					blockedIDs = append(blockedIDs, c.FindingID)
				}
			}
			slices.Sort(blockedIDs)
			if len(blockedIDs) > 4 {
				blockedIDs = blockedIDs[:4]
			}
			closure := "无"
			if len(blockedIDs) > 0 {
				closure = strings.Join(blockedIDs, "、")
			}
			review.NextActions = []string{
				"按 task-goal.md 范围收敛条款处理阻塞候选（" + closure + "）：登记静态全表排除证据与升格条件后转未复现（not_reproduced）终态；确有可达入口的补真实探针，不得再原样记为阻塞",
				"本轮必须按 task-goal.md 的实际目标产生新观察：执行 validation_begin 与真实 probe_server_start，仅调用已核对的桥方法并记录原始回调和宿主证据；只重提结构不算进度",
			}
		}
	}
	t.GoalReview = &review
	// Confirm healed impact criteria independently of unfinished coverage.
	// A malformed/stale review cannot mint a finding through this path.
	if valid && !review.ReviewOnly {
		promoteConfirmedFindings(t)
	}
	switch review.Status {
	case "achieved":
		setTaskStatus(t, "completed")
	default:
		if review.Status != "blocked" {
			for i := range t.Nodes {
				if nodeModule(*t, t.Nodes[i]) == validationModule || t.Nodes[i].Kind == "report" {
					t.Nodes[i].Status = "pending"
				}
			}
			t.Validation.CompletedAt = ""
		}
		switch review.Status {
		case "waiting_user":
			q.Status = "waiting_user"
			t.Validation.Status = "waiting_user"
			setTaskStatus(t, "waiting_user")
			t.Validation.LoginGate = &ValidationLoginGate{State: "waiting_user", Reason: review.Summary}
		case "blocked":
			q.Status = "blocked"
			t.Validation.Status = "blocked"
			setTaskStatus(t, "blocked")
			if review.ClosedNoWork {
				q.Status = "completed"
				setTaskStatus(t, "completed")
			}
		default:
			q.Status = "queued"
			q.DispatchReason = "宿主验收后重新入队"
			if review.StalledRounds >= 1 || fabricationRepeat {
				q.Status = "needs_evidence"
			}
			t.Validation.Status = q.Status
			setTaskStatus(t, q.Status)
			// Re-exposure only pays when the plan changed; a stalled round that
			// flips the same candidates again just re-mints blocked attempts.
			if review.StalledRounds == 0 {
				for i := range t.Validation.Candidates {
					c := &t.Validation.Candidates[i]
					if slices.Contains(review.RetryCandidateIDs, c.FindingID) && (c.Status == "blocked" || c.Status == "unverified") {
						c.Status = "pending"
						c.AttemptID = ""
					}
				}
			}
		}
	}
	q.UpdatedAt = now()
	event(t, "goal_review", "宿主验收核对："+review.Status+" · "+review.Summary)
	return nil
}

// The current turn can be a review-only follow-up or blocked on another route.
// Reuse only a met criterion sharing a real host reference with a reproduction.
func goalHasRecordedDynamicProof(t Task, review GoalReview) bool {
	for _, criterion := range review.Criteria {
		if criterion.Status != "met" {
			continue
		}
		for _, candidate := range t.Validation.Candidates {
			if candidate.Status == "reproduced" && sharedEvidence(candidateEvidenceSet(t, candidate), criterion.EvidenceIDs) {
				return true
			}
		}
	}
	return false
}

// goalHasNonUIExploitProof returns true when a mobile task has already proved a
// real non-UI exploitable impact (such as ContentProvider file read, exported
// Service/Broadcast RCE, or server-side authorization bypass) backed by host
// command/traffic evidence shared with a reproduced candidate, and no met
// criterion claims browser/WebView delivery.
func goalHasNonUIExploitProof(t Task, review GoalReview) bool {
	if t.Validation == nil {
		return false
	}
	for _, criterion := range review.Criteria {
		if criterion.Status == "met" && criterion.Kind == "delivery" {
			return false
		}
	}
	nonUICategories := map[string]bool{
		"code_execution":         true,
		"arbitrary_file_read":    true,
		"arbitrary_file_write":   true,
		"privilege_escalation":   true,
		"authorization_bypass":   true,
		"information_disclosure": true,
		"data_tampering":         true,
		"denial_of_service":      true,
	}
	for _, criterion := range review.Criteria {
		if criterion.Status != "met" || criterion.Kind != "impact" || criterion.Outcome != "exploitable" || !nonUICategories[criterion.ImpactCategory] {
			continue
		}
		for _, candidate := range t.Validation.Candidates {
			if candidate.Status != "reproduced" {
				continue
			}
			candRefs := candidateEvidenceSet(t, candidate)
			if !sharedEvidence(candRefs, criterion.EvidenceIDs) {
				continue
			}
			for _, ref := range criterion.EvidenceIDs {
				if slices.Contains(candRefs, ref) && (strings.HasPrefix(ref, "flow_") || slices.ContainsFunc(t.Commands, func(cmd CommandObservation) bool { return cmd.ID == ref && cmd.ExitCode != nil })) {
					return true
				}
			}
		}
	}
	return false
}

func goalHasVerifiedDeepLinkProof(t Task) bool {
	for _, attempt := range t.ValidationAttempts {
		if attempt.Status == "reproduced" && attempt.Proof != nil && attempt.Proof.Kind == "custom_page" && attempt.Proof.PageEvidenceID != "" {
			return true
		}
	}
	return false
}

// candidateEvidenceSet returns all host-owned evidence IDs attributable to a
// validation candidate, including its attempt's raw refs, custom-page proof
// receipt/refs, and the host-generated validation_attempt summary record.
func candidateEvidenceSet(t Task, c ValidationCandidate) []string {
	out := make([]string, 0, len(c.EvidenceIDs)+6)
	add := func(ref string) {
		if ref != "" && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	for _, ref := range c.EvidenceIDs {
		add(ref)
	}
	if attempt := findAttempt(&t, c.AttemptID); attempt != nil {
		for _, ref := range attempt.EvidenceIDs {
			add(ref)
		}
		if attempt.Proof != nil {
			add(validationProofEvidenceID(attempt.ID))
			add(attempt.Proof.PageEvidenceID)
			add(attempt.Proof.DeliveryEvidenceID)
			add(attempt.Proof.RequestEvidenceID)
			for _, ref := range attempt.Proof.ConfirmationEvidenceIDs {
				add(ref)
			}
		}
	}
	expectedTitle := "动态验证 · " + c.Title
	for _, ev := range t.Evidence {
		if ev.Kind != "validation_attempt" || ev.Title != expectedTitle {
			continue
		}
		for _, ref := range c.EvidenceIDs {
			if ref != "" && strings.Contains(ev.Content, ref) {
				add(ev.ID)
				break
			}
		}
	}
	return out
}

// A model cannot request another round merely to wait for an unavailable
// environment. Unfinished candidates and executable gaps must still proceed.
func goalOnlyBlockedPrerequisites(t Task, review GoalReview) bool {
	blocked := false
	for _, criterion := range review.Criteria {
		switch criterion.Status {
		case "blocked":
			blocked = true
		case "met", "not_applicable":
		default:
			return false
		}
	}
	if !blocked {
		return false
	}
	if t.Validation != nil {
		for _, candidate := range t.Validation.Candidates {
			if !validationTerminal(candidate.Status) {
				return false
			}
		}
	}
	for _, feature := range t.Features {
		for _, check := range feature.Checks {
			if check.Status == "not_tested" {
				return false
			}
		}
	}
	return true
}

// A healed met impact criterion and a reproduced candidate on the same host
// evidence can be confirmed while the task still has other work. Historical
// keyword-only reviews keep their achieved-only behavior.
func promoteConfirmedFindings(t *Task) bool {
	if t.GoalReview == nil || t.GoalReview.ReviewOnly || t.Validation == nil {
		return false
	}
	if !slices.Contains([]string{"achieved", "continue", "blocked", "waiting_user"}, t.GoalReview.Status) ||
		(t.GoalReview.GoalHash != "" && t.GoalReview.GoalHash != taskGoalHash(*t)) {
		return false
	}
	promoted := false
	unmatched := []string{}
	for _, criterion := range t.GoalReview.Criteria {
		if t.GoalReview.Status != "achieved" && !criterion.hasSemantics() {
			continue
		}
		baseSeverity, ratingSource, eligible := criterion.promotionBasis()
		if criterion.Status != "met" || !eligible {
			continue
		}
		evidence := append([]string{}, criterion.EvidenceIDs...)
		seen := map[string]bool{}
		for _, ref := range evidence {
			seen[ref] = true
		}
		contributing := []ValidationCandidate{}
		severity := baseSeverity
		highestCandidateSeverity := "info"
		for _, c := range t.Validation.Candidates {
			if c.Status != "reproduced" || !sharedEvidence(candidateEvidenceSet(*t, c), criterion.EvidenceIDs) {
				continue
			}
			if attempt := findAttempt(t, c.AttemptID); attempt != nil && attempt.Proof != nil {
				receiptID := validationProofEvidenceID(attempt.ID)
				for _, stored := range t.Evidence {
					if stored.ID == receiptID && !seen[receiptID] {
						evidence = append(evidence, receiptID)
						seen[receiptID] = true
					}
				}
			}
			contributing = append(contributing, c)
			highestCandidateSeverity = greaterGoalSeverity(highestCandidateSeverity, c.Severity)
			severity = greaterGoalSeverity(severity, c.Severity)
			for _, ref := range c.EvidenceIDs {
				if !seen[ref] {
					seen[ref] = true
					evidence = append(evidence, ref)
				}
			}
		}
		if len(contributing) == 0 {
			unmatched = append(unmatched, confirmedFindingTitle(criterion.Requirement))
			continue
		}
		rating := "定级依据：" + ratingSource + "；基础等级=" + baseSeverity + "；贡献候选最高=" + highestCandidateSeverity + "；最终等级=" + severity
		h := sha256.Sum256([]byte("goal-criterion/" + t.ID + "/" + criterion.Requirement))
		fingerprint := hex.EncodeToString(h[:12])
		marker := "验收条目指纹 " + fingerprint
		duplicate := false
		for _, f := range t.Findings {
			if f.ID == "finding_"+fingerprint || strings.Contains(f.Acceptance, marker) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		ids := make([]string, 0, len(contributing))
		causes := make([]string, 0, len(contributing))
		for _, c := range contributing {
			ids = append(ids, c.FindingID)
			causes = append(causes, "复现候选 "+c.FindingID+"（"+c.Title+"）："+c.Detail)
		}
		title := confirmedFindingTitle(criterion.Requirement)
		// The overview only treats a dynamic finding as verified when at least
		// one of its evidence ids resolves to task evidence, so the host proof
		// must be a first-class evidence record, not just a probe reference.
		proof := Evidence{ID: id("evidence"), Module: validationModule, Kind: "validation_attempt", Title: "验收动态确认 · " + title, Content: "goal_review 条目 met：" + criterion.Detail + "；原始候选：" + strings.Join(ids, "、") + "；引用：" + strings.Join(evidence, ", "), CreatedAt: now()}
		t.Evidence = append(t.Evidence, proof)
		evidence = append([]string{proof.ID}, evidence...)
		t.Findings = append(t.Findings, Finding{
			ID:                "finding_" + fingerprint,
			Module:            validationModule,
			Title:             title,
			Severity:          severity,
			Verdict:           "verified_dynamic",
			Description:       truncateText(criterion.Detail+"\n\n"+strings.Join(causes, "\n\n"), 8000),
			EvidenceIDs:       evidence,
			DynamicValidation: &DynamicValidation{Status: "verified", Detail: truncateText(criterion.Detail, 4000), EvidenceIDs: append([]string{proof.ID}, criterion.EvidenceIDs...)},
			Analysis: &FindingAnalysis{
				Cause:       truncateText(strings.Join(causes, "\n\n"), 8000),
				Impact:      truncateText(criterion.Detail, 8000),
				Remediation: "按POC链路核查页面可控入口的来源校验与参数信任边界，停止向该入口暴露账号凭证；具体修复由复核人依据实际报文确认。",
			},
			Acceptance: "宿主验收提升：goal_review 条目已 met 且与复现候选共用宿主证据；原始候选：" + strings.Join(ids, "、") + "；" + rating + "；" + marker,
		})
		event(t, "finding_promoted", "验收条目已达成且与复现候选共用证据，宿主提升为动态确认漏洞："+title+"；"+rating)
		promoted = true
	}
	hostPromoted := false
	for _, f := range t.Findings {
		if strings.HasPrefix(f.Acceptance, "宿主验收提升") {
			hostPromoted = true
			break
		}
	}
	if hostPromoted && !strings.Contains(t.GoalReview.Summary, "宿主验收复核：已将满足影响条目的已复现候选提升") {
		note := "宿主验收复核：已将满足影响条目的已复现候选提升为动态确认漏洞（见 findings），此前“findings 为空/保持空数组”仅描述验证阶段的模型输出。"
		if summary := strings.TrimRight(strings.TrimSpace(t.GoalReview.Summary), "。；;，, "); summary != "" {
			note = summary + "；" + note
		}
		t.GoalReview.Summary = truncateText(note, 4000)
	}
	if len(unmatched) > 0 && !strings.Contains(t.GoalReview.Summary, "宿主未升格提示") {
		hint := "宿主未升格提示：以下可利用影响条目未匹配到共用同一宿主证据 ID 的已复现（reproduced）候选（" + strings.Join(unmatched, "、") + "）——请核对对应候选是否已提交 validation_record(reproduced) 且在 criteria.evidence_ids 中引用相同 command_/flow_/probe_event_ ID"
		if summary := strings.TrimRight(strings.TrimSpace(t.GoalReview.Summary), "。；;，, "); summary != "" {
			t.GoalReview.Summary = truncateText(summary+"；"+hint, 4000)
		} else {
			t.GoalReview.Summary = truncateText(hint, 4000)
		}
		if t.GoalReview.Status == "continue" && len(t.GoalReview.NextActions) < 24 {
			t.GoalReview.NextActions = append(t.GoalReview.NextActions, truncateText("补齐未升格影响条目的共享证据关联："+strings.Join(unmatched, "、")+"（确保对应候选已 validation_record(reproduced) 且 criteria.evidence_ids 与候选共用同一原始证据 ID）", 2000))
		}
		event(t, "finding_promotion_unmatched", hint)
	}
	return promoted
}

func sharedEvidence(a, b []string) bool {
	for _, ref := range a {
		if slices.Contains(b, ref) {
			return true
		}
	}
	return false
}

func confirmedFindingTitle(requirement string) string {
	v := strings.TrimSpace(requirement)
	if len(v) >= 3 && v[1] == '.' && v[2] == ' ' && v[0] >= 'A' && v[0] <= 'Z' {
		v = v[3:]
	}
	if i := strings.IndexAny(v, "，；;"); i > 0 {
		v = v[:i]
	}
	return truncateText(v, 160)
}

func goalUIActionsTx(tx *sql.Tx, t Task) (int, error) {
	rows, err := tx.Query(`SELECT body FROM records WHERE kind='device_ui_action' AND json_extract(body,'$.task_id')=? AND json_extract(body,'$.project_id')=? AND json_extract(body,'$.status')='completed' AND json_extract(body,'$.action') IN ('tap','input','swipe','open_url')`, t.ID, t.ProjectID)
	if err != nil {
		return 0, err
	}
	// Close the reader before querying delivery evidence on the same transaction.
	actions := []uiAction{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			break
		}
		var action uiAction
		if err = json.Unmarshal(raw, &action); err != nil {
			break
		}
		actions = append(actions, action)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return 0, err
	}
	count := 0
	for _, action := range actions {
		if action.Action == "open_url" {
			observed, err := goalDeliveryObservedTx(tx, t, action)
			if err != nil {
				return 0, err
			}
			if observed {
				count++
			}
		} else if action.BeforeID != "" && action.AfterID != "" && goalInteractionPackage(t, action.TargetPackage) && goalInteractionPackage(t, action.BeforePackage) {
			count++
		}
	}
	return count, nil
}

// claimsHostLimit detects reviews whose blocked/continue rationale rests on a
// probe quota claim. The host can verify that claim against ground truth.
func claimsHostLimit(review GoalReview) bool {
	text := review.Summary
	for _, a := range review.NextActions {
		text += "\n" + a
	}
	for _, kw := range []string{"配额", "占满", "探针服务最多", "probe service limit", "释放或提升"} {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

// probeActivityTx reports whether this run actually touched the probe
// subsystem — a successful start or a recorded rejection. Zero activity means
// any quota claim in the review is fabricated, not observed.
func probeActivityTx(tx *sql.Tx, runID string) bool {
	var n int
	if tx.QueryRow(`SELECT count(*) FROM records WHERE kind='probe_server' AND json_extract(body,'$.run_id')=?`, runID).Scan(&n) == nil && n > 0 {
		return true
	}
	if tx.QueryRow(`SELECT count(*) FROM records WHERE kind='probe_reject' AND json_extract(body,'$.run_id')=?`, runID).Scan(&n) == nil && n > 0 {
		return true
	}
	return false
}

func mergeGoalCandidatesTx(tx *sql.Tx, t *Task) error {
	candidates := validationCandidatePlan(*t)
	research, err := validationResearchPlan(tx, *t)
	if err != nil {
		return err
	}
	candidates = append(candidates, research...)
	boards, err := boardEntriesTx(tx, t.ID)
	if err != nil {
		return err
	}
	for _, b := range boards {
		if (b.Status == "open" || b.Status == "needs_evidence") && (b.Kind == "question" || b.Kind == "hypothesis") && !strings.HasPrefix(b.Key, "rework/") {
			candidates = append(candidates, ValidationCandidate{FindingID: b.ID, SourceID: b.ID, SourceKind: "blackboard", Title: b.Title, Status: "pending", Priority: 1, Severity: "info", Module: validationModule, Hypothesis: b.Hypothesis})
		}
	}
	seen := map[string]bool{}
	for _, c := range t.Validation.Candidates {
		seen[c.FindingID] = true
		for _, ref := range c.SourceIDs {
			seen[ref] = true
		}
	}
	terminalAttempts := map[string]bool{}
	for _, attempt := range t.ValidationAttempts {
		if validationTerminal(attempt.Status) && attempt.ID != "" {
			terminalAttempts[attempt.ID] = true
		}
	}
	for _, c := range candidates {
		if seen[c.FindingID] || c.Hypothesis != nil && seen[c.Hypothesis.SourceID] {
			continue
		}
		if c.SourceKind == "intelligence" && validationClosureNoteTx(tx, c.SourceID, terminalAttempts) {
			continue
		}
		seen[c.FindingID] = true
		c.Hypothesis = hypothesisForCandidateTx(tx, *t, c)
		t.Validation.Candidates = append(t.Validation.Candidates, c)
	}
	return nil
}

// validationClosureNoteTx returns true when an intelligence record was written
// by dynamic-validator solely as a closing summary referencing already-terminal
// validation attempts (without declaring a new research weak_signal/capability).
func validationClosureNoteTx(tx *sql.Tx, intelID string, terminalAttempts map[string]bool) bool {
	if intelID == "" || len(terminalAttempts) == 0 {
		return false
	}
	var source, researchKind string
	if err := tx.QueryRow(`SELECT coalesce(json_extract(body,'$.source'),''), coalesce(json_extract(body,'$.research.kind'),'') FROM intelligence WHERE id=?`, intelID).Scan(&source, &researchKind); err != nil {
		return false
	}
	if strings.TrimSpace(researchKind) != "" || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(source)), "dynamic-validator") {
		return false
	}
	for attemptID := range terminalAttempts {
		if strings.Contains(source, attemptID) {
			return true
		}
	}
	return false
}
func taskGoalEvidenceTx(tx *sql.Tx, t Task, ref string) bool {
	for _, e := range t.Evidence {
		if e.ID == ref && e.Kind != "native" && e.Kind != "runtime_correction" && e.Kind != "codex_dynamic" && e.Kind != "validation_stage" && e.Kind != "goal_revision" && e.Kind != "json_format_repair" && e.Kind != "json_contract_recovery" {
			return true
		}
	}
	for _, c := range t.Commands {
		if c.ID == ref && c.ExitCode != nil {
			return true
		}
	}
	var n int
	if tx.QueryRow("SELECT count(*) FROM traffic WHERE id=? AND task_id=? AND project_id=?", ref, t.ID, t.ProjectID).Scan(&n) == nil && n > 0 {
		return true
	}
	if tx.QueryRow("SELECT count(*) FROM records WHERE id=? AND kind IN ('probe_event','device_ui_action','device_ui_snapshot') AND json_extract(body,'$.task_id')=? AND json_extract(body,'$.project_id')=?", ref, t.ID, t.ProjectID).Scan(&n) == nil && n > 0 {
		return true
	}
	return false
}

func goalReviewPolicy() string {
	return `
## 宿主验收目标循环
候选处理完仍须读取 task-goal.md 与 handoff/goal-review.json，逐项核对完整用户目标。最终 JSON 增加 ` + goalReviewContract + `。
` + goalCriterionContractPolicy() + `
goal_hash 使用交接文件指纹；criteria.status 为 met（满足）/gap（缺口）/blocked（阻塞）/not_applicable（不适用）；met 必须引用任务真实观察，not_applicable 写理由。evidence_ids只填宿主ID，不填文件路径；文件路径放detail。可引用本任务历史真实观察ID，不能用原始模型输出或格式修复记录代替验证证据。status 为 achieved（已达成）/continue（继续）/waiting_user（等待用户）/blocked（阻塞）。没有漏洞也可完成覆盖验收，但空候选和无Sink回调不证明目标达成。
经证据确认被排除、且任务范围内已无可执行补测的类别用 not_applicable（不适用，detail 写排除依据与升格条件）；blocked（阻塞）只用于仍存在可执行补测、但当前环境或前提不可用的验收条目，并在 next_actions 写明补测方式。已有尝试与证据的 blocked 动态候选属于已登记的断点清单，如实写明即作为交付的剩余风险，不阻止收尾；未提交终态或未验证（unverified）的候选仍必须先处理。
目标有可执行证据缺口就选继续（continue），并给出具体 next_actions；只对确需补测的阻塞（blocked）/未验证（unverified）候选填 retry_candidate_ids，已验证/排除项不重复。宿主复用线程与材料排下一轮，不重做全量反编译。补充功能覆盖可用 feature_record，双方向指定feature.module，服务端tested仍需真实明文证据。仅当登录门禁未决（未登录且未确认）才可填等待用户（waiting_user）及解除条件；登录已确认后宿主自动把 waiting_user 转为下一轮调度，登录以外的人工条件直接写进 next_actions 与解除条件即可。工具/环境不可恢复填阻塞（blocked）及恢复步骤。仅桥枚举、短等待或ADB启动不能替代实际只读调用、完整回调和业务UI/流量对照。
`
}
