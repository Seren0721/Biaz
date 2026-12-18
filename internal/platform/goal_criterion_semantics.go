package platform

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Optional fields preserve historical reviews. Explicit but malformed new
// fields must never silently turn back into keyword-based promotion.
func (c *GoalCriterion) UnmarshalJSON(raw []byte) error {
	type plain GoalCriterion
	var value plain
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*c = GoalCriterion(value)
	for _, name := range []string{"kind", "outcome", "impact_category", "coverage_target"} {
		if _, ok := fields[name]; ok {
			c.semanticFieldsPresent = true
		}
	}
	return nil
}

var goalImpactBaseSeverity = map[string]string{
	"code_execution":         "high",
	"account_takeover":       "high",
	"privilege_escalation":   "high",
	"authorization_bypass":   "medium",
	"privacy_disclosure":     "medium",
	"arbitrary_file_read":    "medium",
	"arbitrary_file_write":   "high",
	"information_disclosure": "low",
	"data_tampering":         "medium",
	"denial_of_service":      "medium",
}

func (c GoalCriterion) hasSemantics() bool {
	return c.semanticFieldsPresent || c.Kind != "" || c.Outcome != "" || c.ImpactCategory != "" || c.CoverageTarget != ""
}

func (c GoalCriterion) semanticError() error {
	if !c.hasSemantics() {
		return nil
	}
	if !slices.Contains([]string{"impact", "delivery", "coverage", "exclusion"}, c.Kind) {
		return fmt.Errorf("kind须为impact/delivery/coverage/exclusion")
	}
	if !slices.Contains([]string{"exploitable", "protected", "observed", "unknown", "not_applicable"}, c.Outcome) {
		return fmt.Errorf("outcome须为exploitable/protected/observed/unknown/not_applicable")
	}
	if c.CoverageTarget != "" && (!slices.Contains([]string{"endpoints", "features"}, c.CoverageTarget) || c.Kind != "coverage") {
		return fmt.Errorf("coverage_target 仅允许 coverage 条目填写 endpoints 或 features")
	}
	_, known := goalImpactBaseSeverity[c.ImpactCategory]
	if !known && c.ImpactCategory != "none" {
		return fmt.Errorf("impact_category须为受支持影响类别或none")
	}
	if c.Kind == "impact" && c.Outcome == "exploitable" && !known {
		return fmt.Errorf("可利用影响须提供具体impact_category，不能为none")
	}
	return nil
}

func (c GoalCriterion) promotionBasis() (severity, source string, eligible bool) {
	if !c.hasSemantics() {
		return "", "", false
	}
	if c.semanticError() != nil || c.Kind != "impact" || c.Outcome != "exploitable" {
		return "", "", false
	}
	return goalImpactBaseSeverity[c.ImpactCategory], "结构化影响 " + c.ImpactCategory + "（kind=impact,outcome=exploitable）", true
}

func greaterGoalSeverity(a, b string) string {
	order := []string{"info", "low", "medium", "high", "critical"}
	if slices.Index(order, b) > slices.Index(order, a) {
		return b
	}
	return a
}

const goalReviewContract = "goal_review:{goal_hash,status,summary,criteria:[{requirement,status,detail,evidence_ids,kind,outcome,impact_category,coverage_target?}],next_actions,retry_candidate_ids}"

func goalCriterionContractPolicy() string {
	return `
验收条目语义（新提交的每条criteria必须填写kind、outcome、impact_category）：
- 影响条目独立确认：宿主核验后的met影响与reproduced候选共用真实证据即可登记漏洞，不等待其他覆盖完成；任务仍按完整目标收尾。已确认链路不因收尾轮blocked或其他候选缺口重复测试。
- coverage_target：全量功能检查用features（kind=coverage）；无关功能研究不阻止具体影响目标。声明“端点/接口全量检查覆盖”时填写 endpoints（kind=coverage）；宿主按本任务归属且在授权范围内的端点与任务专属证据收据核对，未检查端点不为零则拒绝 achieved；不把项目历史检查继承成本任务。纯投递、具体漏洞证明或报告交付不要求遍历全项目；历史 review 未填此可选字段保持兼容。
- kind：impact=安全影响，delivery=投递/交付（触发链或报告材料），coverage=测试覆盖，exclusion=排除依据。
- outcome：exploitable=已证实可利用，protected=被正常保护/拦截/拒绝，observed=仅观察到交付或覆盖事实，unknown=未定，not_applicable=不适用。status仍用met/gap/blocked/not_applicable，表示该验收要求是否达成，与是否存在漏洞分开。
- impact_category：code_execution、account_takeover、privilege_escalation、authorization_bypass、privacy_disclosure、arbitrary_file_read、arbitrary_file_write、information_disclosure、data_tampering、denial_of_service；非影响或没有具体影响类别用none，可利用影响不可用none。
- 只有status=met、kind=impact、outcome=exploitable且与reproduced候选共用宿主证据才提升为漏洞。正常拦截/拒绝填protected；delivery/coverage/exclusion、protected/observed/unknown/not_applicable都不提升。读取他人订单等真实越权用authorization_bypass，不依赖描述是否含关键词。
- 分类基础等级：information_disclosure=low；authorization_bypass/privacy_disclosure/arbitrary_file_read/data_tampering/denial_of_service=medium；code_execution/account_takeover/privilege_escalation/arbitrary_file_write=high。宿主取类别基础值与贡献候选最高严重度中的较高者，并记录定级依据；严重影响在候选中如实评级。
- 没有这些字段的历史review保留原始记录，但不得依据关键词自动新增确认漏洞。UI验收承认任务App/受控浏览器的真实交互及前后快照，或open_url绑定同任务探针用例且有同运行的宿主页加载/请求证据；仅调用open_url、操作系统选择器或无关App不算。
- 面向阅读的表达简洁要求：summary 控制在 80～120 字简洁通俗中文（一句话总结论 + 已确认漏洞数 + 未测通原因），每条 criteria.detail 用 1～2 句大白话讲清“测了什么、结果如何、若受限缺什么条件”；不要在 summary/detail 正文写 blocked、findings=[]、pending_count=0、met 等英文枚举或堆砌长串内部 ID（ID 只放入 evidence_ids）。
`
}

// Keep bootstrap bounded; the full shared contract is in the system policy
// and the host-generated handoff file that the bootstrap requires reading.
func goalCriterionContractReminder() string {
	return "\ncriteria新字段：kind=impact/delivery/coverage/exclusion，outcome=exploitable/protected/observed/unknown/not_applicable，impact_category如authorization_bypass/privacy_disclosure（非影响用none）；全量覆盖填coverage_target=endpoints或features，宿主核对本任务真实检查；已核验影响可独立确认，任务仍按完整目标收尾；完整类别、定级及UI证据契约读取handoff/goal-review.json的criterion_contract。仅满足（met）+影响（impact）+可利用（exploitable）且与已复现候选共用宿主证据才提升；protected正常拦截、交付/覆盖/排除不提升。summary与detail请用简洁通俗中文（summary 80～120字内，不写blocked/findings=[]等英文枚举，不在正文堆砌内部ID）。\n"
}
