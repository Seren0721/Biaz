package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"baiz/internal/agent"
	"baiz/internal/device"
	"baiz/internal/guard"
	"baiz/internal/host"
)

const unpackJobTimeout = 90 * time.Minute

const unpackRoleFallback = `你是 Android 脱壳执行员。只处理宿主分配给本次脱壳作业的模拟器和任务目录；不修改原始样本，不声称全量覆盖，无法恢复的部分如实记录。`

func unpackAgentPolicy() string {
	return `
## 脱壳执行规则
- 先判断业务代码是否真的在 dex：Xamarin（assemblies/ + libmonodroid.so）、Flutter（libflutter.so + flutter_assets）、React Native（index.android.bundle + Hermes/JSC）的业务不在 dex，记录载体并停止脱壳，不得伪造 dex 产物。
- 宿主已执行零注入内存 dump 并修复 header。你的首要职责是验证覆盖面：用 jadx 多个 dex 一起反编译，再用业务特有的接口 path、类名、字段名等锚点 grep 产物，确认目标类存在；缺类时记录具体锚点与缺口，不把“没看到”当作“不存在”。
- 覆盖不足且宿主提供了 Frida（FRIDA_ADDRESS 非空）时，才用 frida-dexdump spawn 模式补充；新 dump 写入 unpacked/dex/，不得覆盖宿主产出的 classes*.dex。Frida 被反调试杀死时记录 logcat 证据并回到零注入产物，不把注入失败当作任务失败。
- 只操作本次分配的模拟器 serial；禁止 pkill -f（会杀死当前 shell），需要停止进程时用 am force-stop 或按 pid kill。不要安装脱壳产物到设备，不要重打包，不要修改原包与宿主产物。
- 报告覆盖率：区分已恢复与未恢复（如 VMP/抽取壳的方法体），在 facts 中如实写明。
- 完成前写 facts JSON 到宿主指定路径；最终回复必须是单个 JSON 对象。`
}

func (rt *RuntimeIntegration) runUnpackTask(parent context.Context, taskID, stateID string) {
	ctx, cancel := context.WithTimeout(parent, unpackJobTimeout)
	defer cancel()
	fail := func(err error) {
		if err == nil {
			return
		}
		rt.finishUnpackFailure(taskID, stateID, err, errors.Is(ctx.Err(), context.Canceled) && parent.Err() != context.DeadlineExceeded)
	}
	t, err := rt.store.Task(taskID)
	if err != nil {
		fail(err)
		return
	}
	if t.Unpack == nil || t.Unpack.ID != stateID {
		return
	}
	if err = rt.unpackStage(taskID, stateID, "provisioning", "准备脱壳模拟器"); err != nil {
		return
	}
	serial, err := rt.provisionUnpackDevice(ctx, t, stateID)
	if err != nil {
		fail(err)
		return
	}
	lab, err := rt.devices.manager.AcquireLab(ctx, serial)
	if err != nil {
		fail(fmt.Errorf("获取模拟器租约失败：%w", err))
		return
	}
	defer lab.Close()
	// Reload after provisioning so EmulatorSerial/DeviceSerial are current.
	if t, err = rt.store.Task(taskID); err != nil {
		fail(err)
		return
	}
	if err = rt.unpackStage(taskID, stateID, "running", "零注入导出内存 DEX"); err != nil {
		return
	}
	hostDex, dumpErr := rt.prepareZeroInjection(ctx, taskID, stateID, t, lab)
	if dumpErr != nil {
		if ctx.Err() != nil {
			fail(dumpErr)
			return
		}
		rt.unpackLog(taskID, stateID, UnpackLog{Source: "host", Level: "warn", Title: "零注入不可用", Detail: dumpErr.Error()})
		rt.unpackEvent(taskID, "unpack_stage", "零注入不可用："+dumpErr.Error())
	}
	fridaAddress, fridaClient, fridaVersion := "", "", ""
	if hostDex == 0 {
		address, client, version, ferr := rt.installUnpackFrida(ctx, taskID, stateID, lab)
		if ferr != nil {
			rt.unpackLog(taskID, stateID, UnpackLog{Source: "host", Level: "warn", Title: "Frida 回退不可用", Detail: ferr.Error()})
			rt.unpackEvent(taskID, "unpack_stage", "Frida 回退不可用："+ferr.Error())
		} else {
			fridaAddress, fridaClient, fridaVersion = address, client, version
			rt.unpackLog(taskID, stateID, UnpackLog{Source: "host", Level: "success", Title: "Frida 服务已就绪", Detail: fmt.Sprintf("Frida %s，回退通道可用", version)})
			rt.unpackEvent(taskID, "unpack_stage", "Frida 服务已就绪，回退通道可用")
		}
	}
	rt.unpackStage(taskID, stateID, "running", "运行脱壳 Agent：验证覆盖面与事实")
	output, agentErr := rt.runUnpackAgent(ctx, t, stateID, serial, fridaAddress, fridaClient, fridaVersion)
	if agentErr != nil && ctx.Err() != nil {
		fail(agentErr)
		return
	}
	if err = rt.unpackStage(taskID, stateID, "verifying", "校验脱壳产物并登记样本"); err != nil {
		return
	}
	result, err := rt.finalizeUnpack(ctx, taskID, stateID, t, output, agentErr, hostDex)
	if err != nil {
		fail(err)
		return
	}
	if ctx.Err() != nil {
		fail(ctx.Err())
		return
	}
	rt.completeUnpack(taskID, stateID, result)
}

func (rt *RuntimeIntegration) runUnpackAgent(ctx context.Context, t Task, stateID, serial, fridaAddress, fridaClient, fridaVersion string) (string, error) {
	if rt.unpackRun == nil {
		return "", errors.New("脱壳 Agent 运行器未配置")
	}
	root, err := rt.store.taskDirectory(t)
	if err != nil {
		return "", err
	}
	prepTask := t
	prepTask.DeviceSerial = serial
	source, secrets, err := rt.prepare(prepTask, "reverse", "", nil)
	if err != nil {
		return "", err
	}
	bundle := runtimeForModule(t, "reverse")
	if bundle == nil {
		return "", errors.New("缺少脱壳 Agent 模型配置")
	}
	var role RuntimeItem
	err = rt.store.transaction(func(tx *sql.Tx) error {
		var e error
		role, e = get[RuntimeItem](tx, "runtime_agents", "runtime_agents:"+unpackAgentID)
		if e == errNotFound {
			role = RuntimeItem{ID: unpackAgentID, Name: "Android 脱壳执行员", Content: unpackRoleFallback}
			return nil
		}
		return e
	})
	if err != nil {
		return "", err
	}
	sessionID := id("unpack_run")
	if err = rt.updateUnpack(t.ID, stateID, func(task *Task, s *UnpackState) {
		s.SessionID = sessionID
		appendUnpackLog(s, UnpackLog{Source: "host", Level: "info", Title: "已启动脱壳 Agent 会话", Detail: "正在校验 DEX 覆盖面、反编译并核对业务锚点"})
	}); err != nil {
		return "", err
	}
	factsPath := filepath.Join(root, "unpacked", "unpack-facts.json")
	dumpPath := filepath.Join(root, "unpacked", "host-dump.json")
	samplePath := ""
	if ids := taskSampleIDs(t); len(ids) > 0 {
		if sample, e := rt.store.taskSample(t.ID, ids[0]); e == nil {
			if path, e := rt.store.sampleFile(sample); e == nil {
				samplePath = path
			}
		}
	}
	spec := source
	spec.RoleID = unpackAgentID
	spec.ThreadID, spec.ParentID = sessionID, ""
	spec.StatusOnCancel = func() string { return "interrupted" }
	spec.NoTools, spec.MaxDepth = false, -1
	spec.Workspace, spec.TaskID = root, t.ID
	spec.System = role.Content + unpackAgentPolicy() + capabilityPolicy(bundle, false) + rawInformationPolicy() + taskGuardPolicy(bundle, effectiveGuardPolicy(t))
	spec.Env = host.SetEnv(spec.Env, "ANDROID_SERIAL", serial)
	spec.Env = append(spec.Env,
		"BAIZ_UNPACK_SERIAL="+serial,
		"BAIZ_UNPACK_DIR="+filepath.Join(root, "unpacked"),
		"BAIZ_UNPACK_DEX_DIR="+filepath.Join(root, "unpacked", "dex"),
		"BAIZ_UNPACK_FACTS="+factsPath,
		"BAIZ_UNPACK_HOST_DUMP="+dumpPath,
		"BAIZ_UNPACK_SAMPLE="+samplePath,
	)
	if fridaAddress != "" {
		spec.Env = append(spec.Env, "FRIDA_ADDRESS="+fridaAddress, "FRIDA_CLIENT="+fridaClient, "FRIDA_VERSION="+fridaVersion)
	}
	spec.Prompt = fmt.Sprintf(`宿主已完成模拟器准备和零注入内存扫描。
- 原始 APK（只读）：%s
- 宿主修复后的 DEX 目录：%s
- 宿主扫描记录：%s
- 设备 serial：%s（ANDROID_SERIAL 已绑定）
- Frida：%t（地址 %q，客户端 %q）

请按角色规则执行：
1. 列出 DEX 目录并逐个校验 header（magic dex\n03x、file_size 与 checksum）；用 jadx 一起反编译到 %s/jadx（可用 shell 直接调用 jadx 或宿主 decompile 工具），确认能否正常出代码。
2. 用业务锚点（本 App 特有的接口路径、类名、方法名、字符串常量）在反编译产物和 DEX 字符串中核对目标业务类是否存在，记录命中的锚点与缺失的锚点。
3. 仅当宿主产物为空或覆盖明显不足、且 Frida 可用时，用 frida-dexdump（spawn 模式）补充；新文件写入 %s，命名 frida-<序号>.dex，不覆盖 classes*.dex。Frida 被反调试杀死时记录 logcat 证据并继续用现有产物。
4. 将结论写入 %s（JSON：packer、carrier、method=zero_injection|frida_dexdump|not_required|unknown、verification{jads:bool,business_anchors,notes}、anti_analysis、coverage{restored,gaps}）。不得臆造验证结论或声称全量恢复。
5. 最终回复单个 JSON：{"ok":true,"dex_count":N,"class_count":N,"method":"...","notes":"..."}。`,
		samplePath, filepath.Join(root, "unpacked", "dex"), dumpPath, serial, fridaAddress != "", fridaAddress, fridaClient,
		root, filepath.Join(root, "unpacked", "dex"), factsPath)
	callbacks := agent.Callbacks{
		Usage: func(sid string, u agent.TokenUsage) error {
			return rt.store.recordTokenUsage(t.ID, sid, tokenCounters(u), "unpack")
		},
		Operation: func(op agent.OperationObservation) error {
			rt.recordUnpackAgentOperation(t.ID, stateID, op, secrets)
			return rt.recordNativeOperation(t, RuntimeRun{ID: stateID, TaskID: t.ID, ProjectID: t.ProjectID, Module: "unpack"}, op, secrets)
		},
		Event: func(kind, message string) error {
			rt.recordUnpackAgentEvent(t.ID, stateID, kind, message, secrets)
			return nil
		},
	}
	if !spec.GuardDisabled {
		var providerToken string
		if err = rt.store.transaction(func(tx *sql.Tx) error {
			var e error
			providerToken, e = rt.store.currentProviderToken(tx, bundle.Provider)
			return e
		}); err != nil {
			return "", err
		}
		judge := guard.NewResponsesJudge(guard.JudgeConfig{ObserveUsage: func(response map[string]any) { rt.store.recordAuxiliaryUsage(t.ID, response) }, AuthMode: bundle.Provider.AuthMode, APIFormat: bundle.Provider.APIFormat, BaseURL: bundle.Provider.BaseURL, Model: bundle.Provider.Model, Token: providerToken})
		audit := newTaskGuard(ctx, rt, t, QueueEntry{Module: "reverse"}, stateID, root, secrets, judge)
		callbacks.Approve = audit.approve
		callbacks.BeforeTool = audit.beforeTool
	}
	output, err := rt.unpackRun(ctx, spec, callbacks)
	_ = workspaceWrite(root, filepath.Join("artifacts", "unpack-agent", stateID, "output.txt"), []byte(output))
	return output, err
}

func unpackInlinePreview(text string, limit int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(clean)
	if len(runes) <= limit {
		return clean
	}
	return string(runes[:limit]) + "…"
}

func unpackToolLabel(op agent.OperationObservation) string {
	if op.Type == "commandExecution" || op.Tool == "shell" {
		return "执行命令"
	}
	if op.Type == "fileChange" {
		return "写入工作区文件"
	}
	labels := map[string]string{
		"workspace_read":   "读取文件",
		"workspace_write":  "写入文件",
		"workspace_edit":   "修改文件",
		"workspace_list":   "列出目录",
		"workspace_search": "搜索代码",
		"skill_read":       "读取技能",
		"decompile":        "反编译样本",
	}
	if name, ok := labels[op.Tool]; ok {
		return name
	}
	if op.Tool != "" {
		return "调用 " + op.Tool
	}
	return "执行操作"
}

func unpackOperationSummary(op agent.OperationObservation, secrets *secretSet) string {
	redact := func(s string) string {
		if secrets != nil {
			s = secrets.redact(s)
		}
		return unpackInlinePreview(s, 180)
	}
	if strings.TrimSpace(op.Command) != "" {
		return redact(op.Command)
	}
	if len(op.Arguments) > 0 {
		var args map[string]any
		if json.Unmarshal(op.Arguments, &args) == nil {
			for _, key := range []string{"command", "cmd", "path", "pattern", "query", "target", "id"} {
				if val, ok := args[key].(string); ok && strings.TrimSpace(val) != "" {
					return redact(val)
				}
			}
		}
	}
	return ""
}

func (rt *RuntimeIntegration) recordUnpackAgentOperation(taskID, stateID string, op agent.OperationObservation, secrets *secretSet) {
	label := unpackToolLabel(op)
	detail := unpackOperationSummary(op, secrets)
	logID := ""
	if op.ID != "" {
		logID = "op-" + op.ID
	}
	if op.Phase == "completed" {
		level := "success"
		title := label + "完成"
		if op.Status == "failed" || op.Status == "cancelled" {
			level = "warn"
			title = label + "失败"
			if len(op.Error) > 0 && string(op.Error) != "null" {
				var errText string
				if json.Unmarshal(op.Error, &errText) == nil && strings.TrimSpace(errText) != "" {
					if detail != "" {
						detail += " · " + unpackInlinePreview(errText, 100)
					} else {
						detail = unpackInlinePreview(errText, 160)
					}
				}
			}
		}
		_ = rt.updateUnpack(taskID, stateID, func(t *Task, s *UnpackState) {
			s.Stage = "脱壳 Agent · 分析结果并规划下一步"
			appendUnpackLog(s, UnpackLog{ID: logID, Source: "agent", Level: level, Title: title, Detail: detail})
		})
		return
	}
	stage := "脱壳 Agent · " + label
	if detail != "" {
		stage += "：" + unpackInlinePreview(detail, 72)
	}
	_ = rt.updateUnpack(taskID, stateID, func(t *Task, s *UnpackState) {
		s.Stage = stage
		appendUnpackLog(s, UnpackLog{ID: logID, Source: "agent", Level: "info", Title: label, Detail: detail})
	})
}

func (rt *RuntimeIntegration) recordUnpackAgentEvent(taskID, stateID, kind, message string, secrets *secretSet) {
	text := strings.TrimSpace(message)
	if text == "" {
		return
	}
	if secrets != nil {
		text = secrets.redact(text)
	}
	switch kind {
	case "self_correction":
		rt.unpackLog(taskID, stateID, UnpackLog{Source: "agent", Level: "warn", Title: "脱壳 Agent 自动纠偏", Detail: unpackInlinePreview(text, 180)})
	case "agentMessage":
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(text, "```json"), "```"))
		if strings.HasPrefix(trimmed, "{") {
			return
		}
		rt.unpackLog(taskID, stateID, UnpackLog{Source: "agent", Level: "info", Title: "脱壳 Agent 说明", Detail: unpackInlinePreview(text, 180)})
	}
}

func (rt *RuntimeIntegration) installUnpackFrida(ctx context.Context, taskID, stateID string, lab *device.Lab) (string, string, string, error) {
	frida := host.FindExecutable(managedFridaBin(), "frida")
	if frida == "" {
		if found, lookErr := host.LookPath("frida"); lookErr == nil {
			frida = found
		}
	}
	if frida == "" {
		return "", "", "", errors.New("宿主缺少 Frida CLI")
	}
	dexDump := host.FindExecutable(managedFridaBin(), "frida-dexdump")
	if dexDump == "" {
		if found, lookErr := host.LookPath("frida-dexdump"); lookErr == nil {
			dexDump = found
		}
	}
	if dexDump == "" {
		return "", "", "", errors.New("宿主缺少 frida-dexdump")
	}
	versionCtx, versionCancel := context.WithTimeout(ctx, 10*time.Second)
	out, err := host.Output(exec.CommandContext(versionCtx, frida, "--version"))
	versionCancel()
	version := strings.TrimSpace(string(out))
	if err != nil || !fridaReleaseVersion.MatchString(version) {
		return "", "", "", errors.New("无法核对宿主 Frida 版本")
	}
	abi, err := lab.Command(ctx, "shell", "getprop", "ro.product.cpu.abi")
	if err != nil {
		return "", "", "", errors.New("无法读取模拟器 ABI")
	}
	arch, err := device.FridaArchitecture(strings.TrimSpace(string(abi)))
	if err != nil {
		return "", "", "", err
	}
	rt.unpackDevice(ctx, taskID, stateID, "", "", "", "准备 Frida Server（"+version+" / "+arch+"）")
	path, err := rt.fridaBinary(ctx, version, arch)
	if err != nil {
		return "", "", "", err
	}
	sum, err := fridaFileHash(path, arch)
	if err != nil {
		return "", "", "", err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", "", err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	lease, err := device.PlanFrida(version, sum, port)
	if err != nil {
		return "", "", "", err
	}
	if err = lab.InstallFrida(ctx, lease, path); err != nil {
		return "", "", "", err
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), frida, version, nil
}

// taskSample loads one sample through the current task context.
func (s *Store) taskSample(taskID, sampleID string) (Sample, error) {
	var sample Sample
	err := s.transaction(func(tx *sql.Tx) error {
		t, e := get[Task](tx, "task", taskID)
		if e != nil {
			return e
		}
		if !containsString(taskSampleIDs(t), sampleID) {
			return bad("样本不属于当前任务")
		}
		sample, e = get[Sample](tx, "sample", sampleID)
		return e
	})
	return sample, err
}

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
