package platform

import (
	"baiz/internal/device"
	"baiz/internal/host"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"baiz/internal/localtime"
)

type taskHTTPSPreflight struct {
	TaskID         string     `json:"task_id"`
	Serial         string     `json:"serial"`
	Fingerprint    string     `json:"fingerprint"`
	RunID          string     `json:"run_id"`
	CheckedAt      string     `json:"checked_at"`
	CertificateRef string     `json:"certificate_ref,omitempty"`
	State          HTTPSState `json:"state"`
}

func (s *Store) taskPreflight(taskID, serial, fingerprint string) (*taskHTTPSPreflight, error) {
	var v taskHTTPSPreflight
	err := s.transaction(func(tx *sql.Tx) error {
		var err error
		v, err = get[taskHTTPSPreflight](tx, "task_https_preflight", "task_https_preflight:"+taskID)
		return err
	})
	if err == errNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if v.Serial != serial || v.Fingerprint != fingerprint {
		return nil, nil
	}
	return &v, nil
}
func (d *runtimeDevice) reuseTaskPreflight(fingerprint string) (bool, error) {
	cached, err := d.rt.store.taskPreflight(d.t.ID, d.lab.Serial, fingerprint)
	if err != nil || cached == nil {
		return false, err
	}
	// A failed or unconfirmed probe is not a stable device property: replaying
	// it would make one transient handshake failure permanent for the task.
	// Re-plan and probe again instead of reusing the cached verdict.
	if cached.State.Trust != "verified" && cached.State.Trust != "manual_declared" {
		return false, nil
	}
	// Manually configured trust can disappear outside Baiz (for example after a
	// reboot of a hand-configured device), so confirm it again rather than
	// reporting a trust state that no longer exists.
	if cached.State.Trust == "verified" && cached.State.Certificate == "manual_required" {
		return false, nil
	}
	// Device-managed system CAs live on an in-memory tmpfs mount that vanishes
	// when an emulator cold-reboots. Never blindly reuse a stale verified verdict
	// when a baseline certificate lease exists on disk but is no longer mounted.
	if cached.CertificateRef == "" && cached.State.Certificate == "device_managed" && d.capture != nil && d.capture.config.Authority != nil {
		if baseline, bErr := d.rt.store.deviceEnvironmentLease(d.lab.Serial); bErr == nil && baseline.Certificate != nil {
			present, cErr := d.lab.CertificateInstalled(d.ctx, baseline.Certificate, d.capture.config.Authority.PEM())
			if cErr != nil || !present {
				return false, nil
			}
		}
	}
	if cached.CertificateRef != "" {
		var raw string
		err = d.rt.store.transaction(func(tx *sql.Tx) error {
			var e error
			raw, e = d.rt.store.runtimeSecret(tx, cached.CertificateRef)
			return e
		})
		if err != nil {
			return false, err
		}
		var lease device.CertificateLease
		if err = json.Unmarshal([]byte(raw), &lease); err != nil {
			return false, err
		}
		d.journal.Certificate = &lease
		if err = d.rt.journal(d.lab.Serial, &d.journal); err != nil {
			return false, err
		}
		if err = d.lab.InstallCertificate(d.ctx, &lease, d.capture.config.Authority.PEM()); err != nil {
			return false, err
		}
		// Installing may mount under a new mount ID (for example after a
		// reboot); persist it so cleanup verifies the mount it actually owns.
		d.journal.Certificate = &lease
		if err = d.rt.journal(d.lab.Serial, &d.journal); err != nil {
			return false, err
		}
	}
	state := cached.State
	state.PreflightReused = true
	state.CheckedAt = cached.CheckedAt
	state.Decrypted = 0
	state.Failures = 0
	state.PreparationBlocked = 0
	state.Decryption = "awaiting_app"
	if state.Trust != "verified" && state.Trust != "manual_declared" {
		state.Decryption = "blocked"
	}
	d.update(func(s *DeviceCaptureState) { s.HTTPS = state })
	d.relay.MITM.Store(state.Trust == "verified" || state.Trust == "manual_declared")
	return true, nil
}
func (d *runtimeDevice) saveTaskPreflight() error {
	state := d.status().HTTPS
	checked := localtime.Stamp()
	state.CheckedAt = checked
	d.update(func(s *DeviceCaptureState) { s.HTTPS.CheckedAt = checked })
	v := taskHTTPSPreflight{TaskID: d.t.ID, Serial: d.lab.Serial, Fingerprint: state.Fingerprint, RunID: d.run.ID, CheckedAt: checked, State: state}
	return d.rt.store.transaction(func(tx *sql.Tx) error {
		if d.journal.Certificate != nil {
			raw, err := json.Marshal(d.journal.Certificate)
			if err != nil {
				return err
			}
			ref, err := d.rt.store.putRuntimeSecret(tx, string(raw))
			if err != nil {
				return err
			}
			v.CertificateRef = ref
		}
		return save(tx, "task_https_preflight", "task_https_preflight:"+v.TaskID, v)
	})
}
func (d *runtimeDevice) prepareTrustProbe() error {
	probe, err := d.relay.StartTrustProbe()
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.probe = probe
	d.mu.Unlock()
	port := fmt.Sprint(probe.Port)
	d.journal.ProbeRemote = "tcp:" + port
	d.journal.ProbeLocal = "tcp:" + port
	if err = d.rt.journal(d.lab.Serial, &d.journal); err != nil {
		probe.Close()
		return err
	}
	if _, err = d.lab.Command(d.ctx, "reverse", "--no-rebind", d.journal.ProbeRemote, d.journal.ProbeLocal); err != nil {
		probe.Close()
		return fmt.Errorf("证书探测端口映射失败: %w", err)
	}
	d.journal.ProbeEstablished = true
	return nil
}

// The trust-check listener and its owned reverse mapping are temporary, not part of the device CA baseline.
func (d *runtimeDevice) releaseTrustProbe() {
	if d.prepared == nil {
		return
	}
	<-d.prepared
	d.uiMu.Lock()
	defer d.uiMu.Unlock()
	d.mu.Lock()
	probe := d.probe
	if d.tlsBusy || probe == nil {
		d.mu.Unlock()
		return
	}
	d.probe = nil
	d.mu.Unlock()
	probe.Close()
	if !d.journal.ProbeEstablished || d.lab == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := d.lab.Command(ctx, "reverse", "--list")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[len(fields)-2] == d.journal.ProbeRemote && fields[len(fields)-1] == d.journal.ProbeLocal {
			if _, err = d.lab.Command(ctx, "reverse", "--remove", d.journal.ProbeRemote); err != nil {
				return
			}
			break
		}
	}
	d.journal.ProbeEstablished = false
	d.journal.ProbeRemote = ""
	d.journal.ProbeLocal = ""
	_ = d.rt.journal(d.lab.Serial, &d.journal)
}

type TaskPreflightItem struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"` // ready, warning, blocked
	Detail string `json:"detail"`
}

type TaskPreflightReport struct {
	TaskID         string              `json:"task_id"`
	Serial         string              `json:"serial,omitempty"`
	DeviceOnline   bool                `json:"device_online"`
	DeviceRequired bool                `json:"device_required"`
	Ready          bool                `json:"ready"`
	Blocking       bool                `json:"blocking"`
	HasWarnings    bool                `json:"has_warnings"`
	Summary        string              `json:"summary"`
	Items          []TaskPreflightItem `json:"items"`
	CheckedAt      string              `json:"checked_at"`
}

func (rt *RuntimeIntegration) TaskPreflight(parent context.Context, taskID string) (TaskPreflightReport, error) {
	t, err := rt.store.Task(taskID)
	if err != nil {
		return TaskPreflightReport{}, err
	}
	report := TaskPreflightReport{
		TaskID:         t.ID,
		Serial:         strings.TrimSpace(t.DeviceSerial),
		DeviceRequired: t.Module != "backend" || t.DeviceTraffic || len(taskSampleIDs(t)) > 0 || strings.TrimSpace(t.DeviceSerial) != "",
		Items:          []TaskPreflightItem{},
		CheckedAt:      localtime.Stamp(),
	}
	add := func(id, label, status, detail string) {
		report.Items = append(report.Items, TaskPreflightItem{ID: id, Label: label, Status: status, Detail: detail})
		if status == "blocked" {
			report.Blocking = true
		}
		if status == "warning" {
			report.HasWarnings = true
		}
	}

	// 1. Model & API credential readiness
	missingModules := []string{}
	for _, mod := range selectedModules(t) {
		bundle := runtimeForModule(t, mod)
		if bundle == nil || strings.TrimSpace(bundle.Provider.Model) == "" || strings.TrimSpace(bundle.Provider.BaseURL) == "" {
			missingModules = append(missingModules, moduleName(mod))
			continue
		}
		var token string
		tokenErr := rt.store.transaction(func(tx *sql.Tx) error {
			var e error
			token, e = rt.store.currentProviderToken(tx, bundle.Provider)
			return e
		})
		if tokenErr != nil || strings.TrimSpace(token) == "" {
			missingModules = append(missingModules, moduleName(mod))
		}
	}
	if len(missingModules) > 0 {
		add("provider", "模型连接配置", "blocked", "缺少可用模型或 API Key（"+strings.Join(missingModules, "、")+"），请先到设置页完善服务商凭证")
	} else if b := runtimeForModule(t, t.Module); b != nil {
		add("provider", "模型连接配置", "ready", b.Provider.Name+" / "+b.Provider.Model+" 凭证已就绪")
	} else {
		add("provider", "模型连接配置", "ready", "模型与服务商凭证已就绪")
	}

	// 2. Device connection & ADB online status
	if !report.DeviceRequired && report.Serial == "" {
		add("device", "执行设备连接", "ready", "纯服务端接口任务，无需绑定本地 Android 设备")
	} else if report.Serial == "" {
		status := "warning"
		if t.DeviceTraffic {
			status = "blocked"
		}
		add("device", "执行设备连接", status, "尚未绑定执行设备；不绑定设备时仅能进行离线静态分析，动态抓包与实测验证将受阻")
	} else if rt.devices == nil || rt.devices.manager == nil {
		add("device", "执行设备连接", "blocked", "设备管理服务未启用，无法连接 "+report.Serial)
	} else {
		checkCtx, cancel := context.WithTimeout(parent, 3*time.Second)
		inv, invErr := rt.devices.manager.Inventory(checkCtx)
		cancel()
		if invErr != nil {
			add("device", "执行设备连接", "blocked", "读取 ADB 设备列表失败："+invErr.Error())
		} else if !inv.ADBAvailable {
			add("device", "执行设备连接", "blocked", "本机 ADB 不可用："+firstText(inv.ADBError, "请先在设备管理页安装或配置 Android SDK"))
		} else {
			var found *device.Device
			for i := range inv.Devices {
				if inv.Devices[i].Serial == report.Serial {
					found = &inv.Devices[i]
					break
				}
			}
			if found == nil || !found.Registered {
				add("device", "执行设备连接", "blocked", "设备 "+report.Serial+" 未注册或未连接，请先启动模拟器/连接真机并在设备页完成注册")
			} else if found.State != "online" {
				add("device", "执行设备连接", "blocked", fmt.Sprintf("设备 %s 当前状态为 %s（未在线），请先确认模拟器已开机或已在设备上允许 USB 调试授权", report.Serial, found.State))
			} else {
				report.DeviceOnline = true
				label := firstText(found.Name, found.DeviceName, found.Model, found.Serial)
				ver := firstText(found.AndroidVersion, "未知版本")
				sdk := firstText(found.SDKLevel, "?")
				add("device", "执行设备连接", "ready", fmt.Sprintf("%s 在线（Android %s · API %s）", label, ver, sdk))

				// 3. Traffic capture, CA, residual global proxy & VPN readiness
				env, _ := rt.store.deviceEnvironment(report.Serial)
				sdkLevel, _ := strconv.Atoi(strings.TrimSpace(found.SDKLevel))
				caLiveMissing := false
				residualProxy := ""
				liveCtx, liveCancel := context.WithTimeout(parent, 2*time.Second)
				if lab, labErr := rt.devices.manager.AcquireLab(liveCtx, report.Serial); labErr == nil {
					if rawProxy, pErr := lab.Command(liveCtx, "shell", "settings", "get", "global", "http_proxy"); pErr == nil {
						v := strings.TrimSpace(string(rawProxy))
						if v != "" && v != "null" && v != ":0" {
							residualProxy = v
						}
					}
					if env.Status == "ready" && env.Certificate == "installed_system" && t.HTTPSMode != "opaque" && env.Config.HTTPSMode != "opaque" && sdkLevel <= 33 {
						if baseline, bErr := rt.store.deviceEnvironmentLease(report.Serial); bErr == nil && baseline.Certificate != nil {
							if authority, aErr := rt.store.deviceAuthority(report.Serial); aErr == nil && authority != nil {
								if present, cErr := lab.CertificateInstalled(liveCtx, baseline.Certificate, authority.PEM()); cErr == nil && !present {
									caLiveMissing = true
								}
							}
						}
					}
					lab.Close()
				}
				liveCancel()
				if residualProxy != "" {
					proxyStatus := "blocked"
					if t.HTTPSMode == "opaque" || env.Config.HTTPSMode == "opaque" {
						proxyStatus = "warning"
					}
					add("proxy", "系统全局代理冲突", proxyStatus, fmt.Sprintf("检测到设备存在残留系统全局代理（%s），会与 Baiz 托管 VPN 抓包冲突导致 App 断网；请先执行 adb -s %s shell settings put global http_proxy :0 清除后再启动", residualProxy, report.Serial))
				}
				if t.HTTPSMode == "opaque" || env.Config.HTTPSMode == "opaque" {
					add("capture", "抓包与证书环境", "ready", "当前设为仅记录 TLS 密文模式，无需挂载系统 CA")
				} else if env.Error != "" && (env.Status == "failed" || env.Status == "blocked") {
					add("capture", "抓包与证书环境", "warning", "设备采集环境上次准备异常："+env.Error+"；建议先点击「一键准备设备环境」修复后再启动，避免 Agent 空跑排障")
				} else if sdkLevel > 33 {
					add("capture", "抓包与证书环境", "warning", fmt.Sprintf("当前设备为 Android API %d（>33），系统 APEX 证书分区不支持自动注入系统 CA；建议改用 API 33 模拟器，或在设备页手动配置 CA / 切换密文模式", sdkLevel))
				} else if caLiveMissing {
					add("capture", "抓包与证书环境", "warning", "检测到模拟器重启后系统 CA 挂载已失效；建议点击「一键准备设备环境」重新挂载（直接启动时宿主也会自动补挂并重验握手）")
				} else if env.Status == "ready" {
					add("capture", "抓包与证书环境", "ready", "设备助手、CA 证书与 VPN 采集授权均已就绪")
				} else {
					add("capture", "抓包与证书环境", "warning", "设备采集环境尚未预热；建议先点「一键准备设备环境」完成首次助手与 VPN 握手确认")
				}

				// 4. Frida dynamic debugging readiness (for client/both tasks)
				if t.Module != "backend" {
					fridaAvailable := false
					fridaPath := ""
					for _, tool := range rt.Toolchain().Tools {
						if tool.ID == "frida" && tool.Available {
							fridaAvailable = true
							fridaPath = tool.Path
							break
						}
					}
					rootReady := found.RootStatus == "root" || (found.Emulator && env.Config.AutoRoot)
					if !fridaAvailable {
						add("frida", "Frida 动态调试", "warning", "宿主尚未安装 Frida CLI，动态 Hook 将自动降级停用（可在设置页一键安装 Frida）")
					} else if !rootReady {
						add("frida", "Frida 动态调试", "warning", "当前设备未开启 Root（真机需允许 su 授权，模拟器需勾选自动 Root），Frida 动态调试将受限")
					} else {
						fridaVersion := ""
						if fridaPath != "" {
							vCtx, vCancel := context.WithTimeout(parent, 1500*time.Millisecond)
							if out, vErr := host.Output(exec.CommandContext(vCtx, fridaPath, "--version")); vErr == nil {
								if v := strings.TrimSpace(string(out)); fridaReleaseVersion.MatchString(v) {
									fridaVersion = v
								}
							}
							vCancel()
						}
						fridaArch, archErr := device.FridaArchitecture(found.ABI)
						if fridaVersion != "" && archErr == nil {
							if rt.fridaServerCached(fridaVersion, fridaArch) {
								add("frida", "Frida 动态调试", "ready", fmt.Sprintf("宿主 Frida CLI（%s）、本地 %s frida-server 缓存与设备 Root 均已就绪", fridaVersion, fridaArch))
							} else {
								add("frida", "Frida 动态调试", "warning", fmt.Sprintf("宿主 Frida CLI（%s）与设备 Root 已就绪，但本地尚未缓存 %s 架构 frida-server；启动时需联网下载，若访问 GitHub 超时会导致动态 Hook 不可用（可在设置页配置下载代理或镜像）", fridaVersion, fridaArch))
							}
						} else {
							add("frida", "Frida 动态调试", "ready", "宿主 Frida CLI 与设备 Root 调试条件已就绪")
						}
					}
				}
			}
		}
	}

	report.Ready = !report.Blocking && !report.HasWarnings
	switch {
	case report.Blocking:
		report.Summary = "存在阻塞项，直接启动会导致设备采集或任务失败，建议先处理后再启动。"
	case report.HasWarnings:
		report.Summary = "基础连接可用，但部分动态抓包或调试条件未完全就绪；可先一键准备环境，或按降级模式启动。"
	default:
		report.Summary = "模型、设备连接与动态采集前置条件均已就绪，可直接启动任务。"
	}
	return report, nil
}
