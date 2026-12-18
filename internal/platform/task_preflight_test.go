package platform

import (
	"baiz/internal/agent/contract"
	"baiz/internal/device"
	"baiz/internal/traffic"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestTaskPreflightAndBatchCorrectionEfficiency(t *testing.T) {
	s := testStore(t)
	project := testProject(t, s)
	task := runtimeTask(t, s, project)
	rt := NewRuntimeIntegration(s, "fake")
	defer rt.Close()

	report, err := rt.TaskPreflight(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if report.TaskID != task.ID || len(report.Items) == 0 {
		t.Fatalf("unexpected preflight report: %+v", report)
	}
	hasProvider := false
	for _, item := range report.Items {
		if item.ID == "provider" && item.Status == "ready" {
			hasProvider = true
		}
	}
	if !hasProvider {
		t.Fatalf("expected ready provider preflight item, got %+v", report.Items)
	}

	// Batch traffic_ids error reporting lists every invalid reference in one pass.
	run := RuntimeRun{ID: "run-batch-refs", ProjectID: project.ID, TaskID: task.ID, Module: "backend", Output: `{"summary":"s","steps":[],"dynamic_validation":{"status":"blocked","detail":"d"},"findings":[],"traffic_ids":["missing_one","missing_two","missing_three"]}`}
	_, err = rt.processRuntimeResult(context.Background(), task, QueueEntry{ID: task.ID + "_backend", TaskID: task.ID, Module: "backend"}, run, nil, false)
	if err == nil || !strings.Contains(err.Error(), "missing_one") || !strings.Contains(err.Error(), "missing_two") || !strings.Contains(err.Error(), "missing_three") {
		t.Fatalf("expected all missing traffic_ids reported in a single pass, got %v", err)
	}

	// Omitted goal_hash heals automatically when the task goal was never revised,
	// while still rejecting a non-empty mismatched hash.
	h := newHostFixture(t)
	tk, q := h.t, h.q
	tk.DeviceCapture = &DeviceCaptureState{UICompleted: 1}
	tk.Validation = &ValidationStage{Status: "completed", Candidates: []ValidationCandidate{{FindingID: "cand-1", Status: "reproduced", Severity: "high", Title: "confirmed", EvidenceIDs: []string{"command-fixture"}}}}
	omittedHashReview := GoalReview{
		GoalHash: "",
		Status:   "achieved",
		Summary:  "目标未变更且证据齐备",
		Criteria: []GoalCriterion{{Requirement: tk.Goal, Status: "met", Detail: "verified", EvidenceIDs: []string{"command-fixture"}, Kind: "impact", Outcome: "exploitable", ImpactCategory: "account_takeover"}},
	}
	if err := h.rt.store.transaction(func(tx *sql.Tx) error {
		if e := save(tx, "device_ui_action", "preflight-ui", uiAction{ID: "preflight-ui", TaskID: tk.ID, ProjectID: tk.ProjectID, RunID: h.run.ID, Action: "tap", Status: "completed", BeforeID: "b", AfterID: "a"}); e != nil {
			return e
		}
		return applyGoalReviewTx(tx, &tk, &q, h.run, &omittedHashReview, "performed")
	}); err != nil {
		t.Fatal(err)
	}
	if tk.GoalReview == nil || tk.GoalReview.Status != "achieved" || len(tk.Findings) != 1 || tk.Findings[0].Verdict != "verified_dynamic" {
		t.Fatalf("expected omitted goal_hash on unrevised goal to heal without extra round: review=%+v findings=%+v", tk.GoalReview, tk.Findings)
	}
}

func TestSideQuestionSnapshotCompactionShrinksOversizedHistory(t *testing.T) {
	req := contract.Request{
		System: strings.Repeat("S", 8000),
		Tools:  []contract.Tool{{Name: "shell"}, {Name: "intel_list"}},
	}
	req.Messages = append(req.Messages, contract.Message{Role: "user", Text: "初始任务目标 BRIEF-KEY"})
	for i := 0; i < 30; i++ {
		req.Messages = append(req.Messages,
			contract.Message{Role: "assistant", Calls: []contract.Call{{ID: "c", Name: "shell", Arguments: json.RawMessage("{}")}}},
			contract.Message{Role: "tool", CallID: "c", Text: strings.Repeat("x", 4000)},
		)
	}
	req.Messages = append(req.Messages, contract.Message{Role: "assistant", Text: "最近进展 RECENT-KEY"})

	compacted := compactSideQuestionSnapshot(req)
	if len(compacted.Tools) != 0 {
		t.Fatalf("expected tools stripped for no-tools side question, got %d", len(compacted.Tools))
	}
	if len(compacted.System) > 3100 {
		t.Fatalf("expected system prompt compacted, got %d bytes", len(compacted.System))
	}
	raw, _ := json.Marshal(compacted)
	if !strings.Contains(string(raw), "BRIEF-KEY") || !strings.Contains(string(raw), "RECENT-KEY") {
		t.Fatalf("expected initial brief and recent conclusion preserved: %s", string(raw))
	}
	for _, m := range compacted.Messages {
		if m.Role == "tool" || len(m.Calls) > 0 {
			t.Fatalf("expected flattened history with zero tool calls/roles, got %+v", m)
		}
	}
	if len(raw) >= 35000 {
		t.Fatalf("expected dramatic token/byte reduction, got %d bytes", len(raw))
	}
}

func TestBlockedGoalReviewDoesNotStrandClosingGhostCandidate(t *testing.T) {
	h := newHostFixture(t)
	tk, q := h.t, h.q
	tk.Validation = &ValidationStage{
		Status:     "completed",
		Candidates: []ValidationCandidate{{FindingID: "cand-1", SourceKind: "finding", SourceID: "cand-1", Status: "blocked", Severity: "low", Title: "已有阻塞候选", AttemptID: "attempt_done_1"}},
	}
	tk.ValidationAttempts = []ValidationAttempt{{ID: "attempt_done_1", FindingID: "cand-1", Status: "blocked"}}
	closingIntel := map[string]any{
		"id":         "intel_closing_note",
		"project_id": tk.ProjectID,
		"task_id":    tk.ID,
		"type":       "filter_rule",
		"name":       "动态验证收尾备注",
		"value":      "后缀域无法解析",
		"source":     "dynamic-validator attempt_done_1",
		"details":    map[string]any{"next_validation": "需要公网可控后缀域"},
	}
	rawIntel, _ := json.Marshal(closingIntel)
	blockedReview := GoalReview{
		GoalHash: taskGoalHash(tk),
		Status:   "blocked",
		Summary:  "缺少公网可控后缀域环境，已阻塞收尾",
		Criteria: []GoalCriterion{{Requirement: tk.Goal, Status: "blocked", Detail: "缺少公网可控后缀域", EvidenceIDs: []string{"command-fixture"}}},
	}
	if err := h.rt.store.transaction(func(tx *sql.Tx) error {
		if _, e := tx.Exec(`INSERT INTO intelligence(id,body) VALUES(?,?)`, "intel_closing_note", rawIntel); e != nil {
			return e
		}
		return applyGoalReviewTx(tx, &tk, &q, h.run, &blockedReview, "blocked")
	}); err != nil {
		t.Fatal(err)
	}
	if len(tk.Validation.Candidates) != 1 || tk.Validation.Candidates[0].FindingID != "cand-1" {
		t.Fatalf("expected no stranded closing ghost pending candidate, got %+v", tk.Validation.Candidates)
	}
}

func TestReuseTaskPreflightInvalidatesLostDeviceManagedCA(t *testing.T) {
	d, runner := httpsRecoveryFixture(t)
	ca, err := traffic.NewAuthority(d.lab.Serial)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(ca.PEM())
	d.capture = &taskTraffic{config: traffic.Config{Authority: ca}}
	d.update(func(s *DeviceCaptureState) { s.HTTPS.Fingerprint = ca.Fingerprint() })
	lease := &device.CertificateLease{
		Directory:  "/data/local/tmp/baiz-ca",
		Filename:   "deadbeef.0",
		FileSHA256: hex.EncodeToString(sum[:]),
		MountID:    "999",
	}
	if err := d.rt.store.saveDeviceEnvironmentLease(deviceEnvironmentLease{Serial: d.lab.Serial, Certificate: lease}); err != nil {
		t.Fatal(err)
	}
	if err := d.rt.store.transaction(func(tx *sql.Tx) error {
		return save(tx, "task_https_preflight", "task_https_preflight:"+d.t.ID, taskHTTPSPreflight{
			TaskID:      d.t.ID,
			Serial:      d.lab.Serial,
			Fingerprint: ca.Fingerprint(),
			State:       HTTPSState{Mode: "auto", Certificate: "device_managed", Trust: "verified", Fingerprint: ca.Fingerprint()},
		})
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate rebooted emulator where /proc/self/mountinfo no longer has the tmpfs CA mount.
	origBroadcast := runner.broadcast
	_ = origBroadcast
	next := &runtimeDevice{rt: d.rt, t: d.t, lab: d.lab, capture: d.capture, ctx: context.Background(), run: RuntimeRun{ID: "after-reboot"}, relay: &traffic.DeviceRelay{}, state: DeviceCaptureState{HTTPS: HTTPSState{Mode: "auto"}}}
	reused, err := next.reuseTaskPreflight(ca.Fingerprint())
	if err != nil || reused {
		t.Fatalf("expected stale device_managed preflight to be invalidated after reboot lost CA mount, got reused=%v err=%v", reused, err)
	}
}

func TestAcceptanceGatePromotesViaHostAttemptEvidenceAndSurfacesUnmatchedHint(t *testing.T) {
	h := newHostFixture(t)
	tk, q := h.t, h.q
	tk.Evidence = append(tk.Evidence, Evidence{
		ID:      "ev_host_attempt_1",
		Module:  validationModule,
		Kind:    "validation_attempt",
		Title:   "动态验证 · 私有文件读取链",
		Content: "reproduced\n通过导出 ContentProvider 读取私有凭据\n引用：command-fixture",
	})
	tk.Validation = &ValidationStage{
		Status: "completed",
		Candidates: []ValidationCandidate{{
			FindingID:   "cand-file-read",
			Title:       "私有文件读取链",
			Severity:    "high",
			Status:      "reproduced",
			EvidenceIDs: []string{"command-fixture"},
		}},
	}
	review := GoalReview{
		GoalHash: taskGoalHash(tk),
		Status:   "achieved",
		Summary:  "已证实非 UI 私有文件读取链",
		Criteria: []GoalCriterion{{
			Requirement:    "D. 私有目录任意读取",
			Status:         "met",
			Detail:         "通过导出的 ContentProvider 直接读取自有账号文件",
			EvidenceIDs:    []string{"ev_host_attempt_1", "command-fixture"},
			Kind:           "impact",
			Outcome:        "exploitable",
			ImpactCategory: "arbitrary_file_read",
		}},
	}
	if err := h.rt.store.transaction(func(tx *sql.Tx) error {
		return applyGoalReviewTx(tx, &tk, &q, h.run, &review, "performed")
	}); err != nil {
		t.Fatal(err)
	}
	if tk.GoalReview.Status != "achieved" || len(tk.Findings) != 1 || tk.Findings[0].Verdict != "verified_dynamic" {
		t.Fatalf("expected non-UI exploit with host validation_attempt evidence to achieve & promote without UI tap: review=%+v findings=%+v", tk.GoalReview, tk.Findings)
	}

	// If an exploitable impact criterion cites an unrelated evidence ID with no
	// matching reproduced candidate, host must surface an explicit diagnostic hint.
	h2 := newHostFixture(t)
	tk2, q2 := h2.t, h2.q
	tk2.Validation = &ValidationStage{
		Status: "completed",
		Candidates: []ValidationCandidate{{
			FindingID:   "cand-other",
			Title:       "其他候选",
			Severity:    "low",
			Status:      "blocked",
			EvidenceIDs: []string{"command-fixture"},
		}},
	}
	unmatchedReview := GoalReview{
		GoalHash: taskGoalHash(tk2),
		Status:   "continue",
		Summary:  "声称存在越权",
		Criteria: []GoalCriterion{{
			Requirement:    "B. 账号接管",
			Status:         "met",
			Detail:         "声称接管但未关联已复现候选",
			EvidenceIDs:    []string{"command-fixture"},
			Kind:           "impact",
			Outcome:        "exploitable",
			ImpactCategory: "account_takeover",
		}},
		NextActions: []string{"继续核对"},
	}
	if err := h2.rt.store.transaction(func(tx *sql.Tx) error {
		return applyGoalReviewTx(tx, &tk2, &q2, h2.run, &unmatchedReview, "performed")
	}); err != nil {
		t.Fatal(err)
	}
	if len(tk2.Findings) != 0 || !strings.Contains(tk2.GoalReview.Summary, "宿主未升格提示") {
		t.Fatalf("expected explicit unpromoted hint without false promotion, got summary=%q findings=%+v", tk2.GoalReview.Summary, tk2.Findings)
	}
}

func TestAcceptanceGateAllowsDeepLinkCustomPageDelivery(t *testing.T) {
	h := newHostFixture(t)
	stamp := time.Now().UTC()
	ts := func(n int) string { return stamp.Add(time.Duration(n) * time.Millisecond).Format(time.RFC3339Nano) }
	caseURL := "http://127.0.0.1:12345/probe/case/deeplink"
	a := ValidationAttempt{ID: "dl-attempt", RunID: h.run.ID, FindingID: "dl-candidate", Status: "running", StartedAt: ts(0)}
	p := ProbeRecord{
		ID:        "dl-probe",
		ProjectID: h.t.ProjectID,
		TaskID:    h.t.ID,
		RunID:     a.RunID,
		AttemptID: a.ID,
		HarmToken: "unique-deeplink-harm-token",
		Cases:     []ProbeCase{{ID: "deeplink", URL: caseURL, HTML: "fetch('__BAIZ_HARM_TOKEN__')"}},
	}
	exit := 0
	deliveryCmd := CommandObservation{
		ID:        "dl-delivery-cmd",
		RunID:     a.RunID,
		Command:   `adb -s emulator-5554 shell am start -a android.intent.action.VIEW -d "demo://instant_event?url=` + url.QueryEscape(caseURL) + `"`,
		Output:    "Starting: Intent { act=android.intent.action.VIEW }",
		ExitCode:  &exit,
		CreatedAt: ts(1),
	}
	loaded := ProbeEvent{ID: "dl-loaded", ProjectID: h.t.ProjectID, TaskID: h.t.ID, RunID: a.RunID, AttemptID: a.ID, ProbeID: p.ID, CaseID: "deeplink", Kind: "page_loaded", Proof: "server_observed", CreatedAt: ts(2)}
	receipt := ProbeEvent{ID: "dl-receipt", ProjectID: h.t.ProjectID, TaskID: h.t.ID, RunID: a.RunID, AttemptID: a.ID, ProbeID: p.ID, CaseID: "deeplink", Kind: "page_request", Proof: "server_observed", Data: p.HarmToken + " real-session-cookie-value", CreatedAt: ts(3)}
	confirmCmd := CommandObservation{ID: "dl-confirm-cmd", RunID: a.RunID, Command: "curl -s https://example.test/me", Output: "verified real-session-cookie-value belongs to owned account", ExitCode: &exit, CreatedAt: ts(4)}

	h.t.ValidationAttempts = []ValidationAttempt{a}
	h.t.Validation.Candidates = []ValidationCandidate{{FindingID: a.FindingID, Title: "深链 JSB 凭证外带", Severity: "high", Status: "running", AttemptID: a.ID}}
	h.t.Commands = append(h.t.Commands, deliveryCmd, confirmCmd)
	if err := h.rt.store.transaction(func(tx *sql.Tx) error {
		for _, item := range []struct {
			kind, id string
			val      any
		}{
			{"probe_server", p.ID, p},
			{"probe_event", loaded.ID, loaded},
			{"probe_event", receipt.ID, receipt},
			{"task", h.t.ID, h.t},
		} {
			if e := save(tx, item.kind, item.id, item.val); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	proof := &ValidationProof{
		Kind:                    "custom_page",
		ProbeID:                 p.ID,
		CaseID:                  "deeplink",
		DeliveryEvidenceID:      deliveryCmd.ID,
		RequestEvidenceID:       receipt.ID,
		ConfirmationEvidenceIDs: []string{confirmCmd.ID},
		ReceivedValue:           "real-session-cookie-value",
	}
	resp := h.call(t, "/api/internal/work/validation_record", map[string]any{
		"finding_id":   a.FindingID,
		"attempt_id":   a.ID,
		"status":       "reproduced",
		"detail":       "通过深链 am start 投递探针页并完成凭证回传与归属核对",
		"evidence_ids": []string{deliveryCmd.ID, receipt.ID, confirmCmd.ID},
		"proof":        proof,
	})
	if resp.Code != 200 {
		t.Fatalf("expected deep-link am start custom_page proof accepted, got %d: %s", resp.Code, resp.Body.String())
	}
	current, err := h.rt.store.Task(h.t.ID)
	if err != nil {
		t.Fatal(err)
	}
	review := GoalReview{
		GoalHash: taskGoalHash(current),
		Status:   "achieved",
		Summary:  "深链 WebView 账号接管闭环完成",
		Criteria: []GoalCriterion{{
			Requirement:    "B. 账号接管",
			Status:         "met",
			Detail:         "深链投递并外带自有账号会话凭证",
			EvidenceIDs:    []string{receipt.ID, confirmCmd.ID},
			Kind:           "impact",
			Outcome:        "exploitable",
			ImpactCategory: "account_takeover",
		}},
	}
	q := h.q
	if err := h.rt.store.transaction(func(tx *sql.Tx) error {
		return applyGoalReviewTx(tx, &current, &q, h.run, &review, "performed")
	}); err != nil {
		t.Fatal(err)
	}
	if current.GoalReview.Status != "achieved" || len(current.Findings) != 1 || current.Findings[0].Verdict != "verified_dynamic" {
		t.Fatalf("expected deep-link custom_page exploit to achieve & promote, got review=%+v findings=%+v", current.GoalReview, current.Findings)
	}
}

func TestBlockedTaskAllowsManualFinalReportGeneration(t *testing.T) {
	s := testStore(t)
	project := testProject(t, s)
	task := runtimeTask(t, s, project)
	task.Status = "blocked"
	if err := s.transaction(func(tx *sql.Tx) error { return save(tx, "task", task.ID, task) }); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntimeIntegration(s, "fake")
	defer rt.Close()
	mux := http.NewServeMux()
	rt.registerReportGeneration(mux)

	w := call(mux, "POST", "/api/tasks/"+task.ID+"/report/generate", "{}")
	if w.Code != 200 {
		t.Fatalf("expected blocked task to allow manual formal report generation, got %d: %s", w.Code, w.Body.String())
	}
	rt.reportWG.Wait()
}
