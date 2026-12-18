package platform

import (
	"baiz/internal/traffic"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// A custom page need not emit the built-in JSAPI callback protocol. This receipt
// proves a local reproduction, not exploitability: impact is reviewed separately.
// Every reference is persisted on the attempt so report/archive paths retain it.
type ValidationProof struct {
	PageEvidenceID          string   `json:"page_evidence_id,omitempty"` // Resolved by host, never trusted from input.
	Kind                    string   `json:"kind"`
	ProbeID                 string   `json:"probe_id"`
	CaseID                  string   `json:"case_id"`
	DeliveryEvidenceID      string   `json:"delivery_evidence_id"`
	RequestEvidenceID       string   `json:"request_evidence_id"`
	ConfirmationEvidenceIDs []string `json:"confirmation_evidence_ids"`
	ReceivedValue           string   `json:"received_value"`
	ConfirmationValue       string   `json:"confirmation_value,omitempty"`
}

func sameCustomPageReceipt(old, next *ValidationProof) bool {
	return old != nil && next != nil && old.Kind == "custom_page" && next.Kind == old.Kind &&
		len(old.ConfirmationEvidenceIDs) == 0 && old.ConfirmationValue == "" &&
		old.ProbeID == next.ProbeID && old.CaseID == next.CaseID &&
		old.DeliveryEvidenceID == next.DeliveryEvidenceID && old.RequestEvidenceID == next.RequestEvidenceID && old.ReceivedValue == next.ReceivedValue
}

func (s *Store) checkCustomPageProof(tx *sql.Tx, t Task, a ValidationAttempt, refs []string, proof *ValidationProof, partial ...bool) error {
	allowPartial := len(partial) > 0 && partial[0]
	if proof.Kind != "custom_page" || len(proof.ReceivedValue) < 8 || len(proof.ReceivedValue) > 10000 || len(proof.ConfirmationEvidenceIDs) > 8 || len(proof.ConfirmationValue) > 1000 || len(proof.ConfirmationEvidenceIDs) == 0 && (!allowPartial || proof.ConfirmationValue != "") {
		return bad("custom_page需8–10000字节received_value；已复现需1–8条独立核对证据，普通加载/标记不能证明影响")
	}
	for _, ref := range append([]string{proof.DeliveryEvidenceID, proof.RequestEvidenceID}, proof.ConfirmationEvidenceIDs...) {
		if ref == "" || !slices.Contains(refs, ref) {
			return bad("custom_page全部引用必须同时写入evidence_ids，供宿主归档")
		}
	}
	p, err := get[ProbeRecord](tx, "probe_server", proof.ProbeID)
	if err != nil {
		return bad("custom_page缺少宿主探针记录")
	}
	if p.ProjectID != t.ProjectID || p.TaskID != t.ID || p.RunID != a.RunID || p.AttemptID != a.ID || p.HarmToken == "" {
		return bad("custom_page探针不属于当前任务/运行/尝试")
	}
	var pc *ProbeCase
	for i := range p.Cases {
		if p.Cases[i].ID == proof.CaseID {
			pc = &p.Cases[i]
			break
		}
	}
	if pc == nil || pc.HTML == "" || !strings.Contains(pc.HTML, "__BAIZ_HARM_TOKEN__") || (strings.Contains(proof.ReceivedValue, p.HarmToken) || strings.Contains(p.HarmToken, proof.ReceivedValue)) {
		return bad("custom_page须绑定含__BAIZ_HARM_TOKEN__占位符的自定义用例，received_value不能仅为标记")
	}
	var deliveryAt string
	action, err := get[uiAction](tx, "device_ui_action", proof.DeliveryEvidenceID)
	if err == nil {
		if action.TaskID != t.ID || action.ProjectID != t.ProjectID || action.RunID != a.RunID || action.Status != "completed" || action.Action != "open_url" || action.ProbeID != p.ID || action.URL != pc.URL || !executionTimeAtOrAfter(action.CreatedAt, a.StartedAt) {
			return bad("custom_page缺本次尝试的受控open_url投递；补投递证据，不重做无关候选")
		}
		observed, obsErr := goalDeliveryObservedTx(tx, t, action)
		if obsErr != nil {
			return obsErr
		}
		if !observed {
			return bad("custom_page投递后未观察到同用例页面加载")
		}
		deliveryAt = action.CreatedAt
	} else if err == errNotFound {
		at, ok := customPageCommandDelivery(t, a, *pc, proof.DeliveryEvidenceID)
		if !ok {
			return bad("custom_page缺本次尝试的受控open_url或深链am start投递；补投递证据，不重做无关候选")
		}
		deliveryAt = at
	} else {
		return err
	}
	received, err := get[ProbeEvent](tx, "probe_event", proof.RequestEvidenceID)
	if err != nil || received.ProjectID != t.ProjectID || received.TaskID != t.ID || received.RunID != a.RunID || received.AttemptID != a.ID || received.ProbeID != p.ID || received.Kind != "page_request" || received.Proof != "server_observed" || !executionTimeAtOrAfter(received.CreatedAt, deliveryAt) || !strings.Contains(received.Data, p.HarmToken) || !strings.Contains(received.Data, proof.ReceivedValue) {
		return bad("custom_page缺受控端真实接收：须同探针、投递后、包含宿主harm_token和实际数据；仅page_loaded/canary不合格")
	}
	proof.PageEvidenceID = ""
	err = tx.QueryRow(`SELECT id FROM records WHERE kind='probe_event' AND json_extract(body,'$.project_id')=? AND json_extract(body,'$.task_id')=? AND json_extract(body,'$.run_id')=? AND json_extract(body,'$.attempt_id')=? AND json_extract(body,'$.probe_id')=? AND json_extract(body,'$.case_id')=? AND json_extract(body,'$.kind')='page_loaded' AND json_extract(body,'$.proof')='server_observed' AND json_extract(body,'$.created_at')>=? AND json_extract(body,'$.created_at')<=? ORDER BY rowid LIMIT 1`, t.ProjectID, t.ID, a.RunID, a.ID, p.ID, pc.ID, deliveryAt, received.CreatedAt).Scan(&proof.PageEvidenceID)
	if err == sql.ErrNoRows {
		return bad("custom_page缺投递后、接收前的同用例page_loaded；不能以裸请求冒充页面执行")
	}
	if err != nil {
		return err
	}
	if received.CaseID != pc.ID && !(received.CaseID == "" && len(p.Cases) == 1) {
		return bad("custom_page接收无法归属到指定用例；多用例请回传到对应case URL")
	}
	if len(proof.ConfirmationEvidenceIDs) == 0 {
		// A delivery and receiver observation is useful but cannot establish
		// where the value came from, whether it is a credential, or its impact.
		return nil
	}
	if err := checkWorkRefs(tx, t, a.RunID, a.StartedAt, proof.ConfirmationEvidenceIDs, true); err != nil {
		return err
	}
	confirmedValue := proof.ConfirmationValue
	if confirmedValue == "" {
		confirmedValue = proof.ReceivedValue
	}
	// An identity endpoint need not echo its credential: bind the received
	// credential to its actual request and the identity value to its response.
	// Probe/UI events cannot confirm their own attribution.
	for _, ref := range proof.ConfirmationEvidenceIDs {
		if ref == proof.RequestEvidenceID || ref == proof.DeliveryEvidenceID {
			continue
		}
		for _, command := range t.Commands {
			if command.ID == ref && command.ExitCode != nil && *command.ExitCode == 0 && executionTimeAtOrAfter(command.CreatedAt, received.CreatedAt) && strings.Contains(command.Command+"\n"+command.Output, proof.ReceivedValue) && strings.Contains(command.Output, confirmedValue) {
				return nil
			}
		}
		var sealed []byte
		err := tx.QueryRow("SELECT sealed FROM traffic WHERE id=? AND project_id=? AND task_id=? AND run_id=?", ref, t.ProjectID, t.ID, a.RunID).Scan(&sealed)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		n := s.aead.NonceSize()
		if len(sealed) < n {
			return bad("独立核对流量记录损坏")
		}
		raw, err := s.aead.Open(nil, sealed[:n], sealed[n:], []byte(ref+":"+t.ProjectID+":"+t.ID+":"+a.RunID))
		if err != nil {
			return bad("独立核对流量解密失败")
		}
		var exchange traffic.Exchange
		if err := json.Unmarshal(raw, &exchange); err != nil {
			return err
		}
		responseText := trafficMessage(exchange.Response).Text
		requestText := exchange.URL + "\n" + trafficMessage(exchange.Request).Text
		if decoded, err := url.QueryUnescape(exchange.URL); err == nil {
			requestText += "\n" + decoded
		}
		for _, values := range exchange.Request.Headers {
			requestText += "\n" + strings.Join(values, "\n")
		}
		sameValue := strings.Contains(responseText, proof.ReceivedValue)
		if proof.ConfirmationValue != "" {
			sameValue = strings.Contains(requestText, proof.ReceivedValue) && strings.Contains(responseText, confirmedValue)
		}
		if exchange.Status >= 200 && exchange.Status < 300 && !exchange.Request.Truncated && !exchange.Response.Truncated && executionTimeAtOrAfter(exchange.StartedAt, received.CreatedAt) && sameValue {
			return nil
		}
	}
	return bad("custom_page缺独立数据/身份核对：提供同一received_value的成功命令/HTTP证据；身份接口可用confirmation_value绑定请求凭证与响应身份，页面回传不能自证影响")
}

// customPageCommandDelivery recognizes a real deep-link / Intent launch via
// `am start` carrying the probe case's exact URL (raw or query-encoded) as a
// valid controlled delivery when paired with subsequent server-observed
// page_loaded and harm_token page_request events.
func customPageCommandDelivery(t Task, a ValidationAttempt, pc ProbeCase, deliveryID string) (string, bool) {
	if deliveryID == "" || pc.URL == "" {
		return "", false
	}
	encoded := url.QueryEscape(pc.URL)
	for _, cmd := range t.Commands {
		if cmd.ID != deliveryID || cmd.RunID != a.RunID || cmd.ExitCode == nil || *cmd.ExitCode != 0 || !executionTimeAtOrAfter(cmd.CreatedAt, a.StartedAt) {
			continue
		}
		lower := strings.ToLower(cmd.Command)
		if !strings.Contains(lower, "am start") {
			continue
		}
		if strings.Contains(cmd.Command, pc.URL) || strings.Contains(cmd.Command, encoded) {
			return cmd.CreatedAt, true
		}
	}
	return "", false
}

// This host policy also reaches historical task snapshots without rewriting
// their goal or user-customized roles and skills.
func validationEvidencePolicy() string {
	return `
## 当前宿主证据契约（优先于历史模板的探针格式与矩阵要求）
- 已复现是局部结果，漏洞还须met影响条目、exploitable语义与同链宿主原始证据核对。结构化影响独立确认并固化，不等待其他覆盖完成；其他候选及当前目标要求的覆盖继续处理，不冒充任务完成。
- 阳性引用真正证明该结论的完整用例；必需对照在cases中设required:true，不依赖的附加探索不阻塞阳性。阴性仍须完整对照与回调，超时不是门禁拒绝。
- host+path子串门禁用hypothesis.gate_rule={input:"host_path",match:"substring"或"unanchored_regex",base_domains:[实际白名单基域]}；同一调用契约的label与裸域必须是独立用例。只校验host、完整锚定或旧记录缺结构字段不强套路径矩阵；描述关键词不决定硬门禁。环境真实缺失时写blocked及解除条件，不强迫改unverified或未复现。
- 自定义HTML可写__BAIZ_HARM_TOKEN__，宿主服务时替换为本探针harm_token。自定义页面阳性用validation_record的proof:{kind:"custom_page",probe_id,case_id,delivery_evidence_id,request_evidence_id,confirmation_evidence_ids,received_value,confirmation_value?}。proof中明确列出的投递、接收及核对引用由宿主补入evidence_ids，并逐项校验；不得编造或跨尝试引用。须本attempt已完成的受控open_url投递或携带用例URL的深链am start命令投递、其后同用例page_loaded、含harm_token和真实received_value的server_observed page_request，再有接收后的独立成功命令或完整HTTP响应作归属核对。身份接口不回显凭证时，confirmation_value填自有账号身份值，宿主核对请求确实使用received_value且成功响应包含confirmation_value；账号归属还须与本任务自有基线对照。多用例回传到对应case URL以保留case_id。普通GET/canary/加载、标记本身或页面自证不合格；receipt只登记reproduced，不自动证明利用或提升漏洞。
- 暂无独立核对时可对同一投递、加载和接收提交status=unverified与proof（不填confirmation_evidence_ids和confirmation_value）；宿主保存收据和原始引用，不认定凭证性质或漏洞影响。当前运行内取得独立核对后，可对同一attempt再次提交reproduced和原proof，追加核对证据，无需重复投递。其他运行不能冒用该尝试。
- 收尾复用当前目标下已有证明，不为“本轮必须performed”重复测试。coverage_target=features才声明功能全量覆盖，endpoints声明接口全量覆盖；相关必需覆盖仍须完成。具体缺口必须写条目/用例/证据ID和最小补证动作。
`
}

func validationProofEvidenceID(attemptID string) string { return "evidence_proof_" + attemptID }
