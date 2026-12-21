package platform

import (
	"baiz/internal/host"
	"context"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"baiz/internal/device"
)

func (d *runtimeDevice) prepareRoot() error {
	out, err := d.lab.Command(d.ctx, "shell", "id", "-u")
	if err != nil {
		return fmt.Errorf("无法核对设备调试身份")
	}
	uid := strings.TrimSpace(string(out))
	if uid == "0" {
		d.update(func(s *DeviceCaptureState) { s.Root = "root" })
		return nil
	}
	if uid != "2000" {
		return fmt.Errorf("设备调试身份未知，未修改环境")
	}
	if env, e := d.rt.store.deviceEnvironment(d.t.DeviceSerial); e == nil && env.Status != "not_prepared" && !env.Config.AutoRoot {
		d.update(func(s *DeviceCaptureState) { s.Root = "shell" })
		return nil
	}
	d.update(func(s *DeviceCaptureState) { s.Root = "shell" })
	if !d.lab.Emulator {
		return nil
	}
	d.journal.RootOriginal = "shell"
	if err = d.rt.journal(d.lab.Serial, &d.journal); err != nil {
		return err
	}
	d.update(func(s *DeviceCaptureState) { s.Root = "preparing" })
	if err = d.lab.SetRoot(d.ctx, false); err != nil {
		return fmt.Errorf("模拟器自动 Root 失败：%w", err)
	}
	d.update(func(s *DeviceCaptureState) { s.Root = "root" })
	return nil
}

func (d *runtimeDevice) waitPrepared(ctx context.Context) error {
	select {
	case <-d.prepared:
	case <-ctx.Done():
		return ctx.Err()
	}
	state := d.status()
	if state.Preparation == "blocked" {
		return fmt.Errorf("设备环境自动准备未完成：%s", state.Error)
	}
	return nil
}

func (d *runtimeDevice) waitCapture() error {
	deadline := time.NewTimer(90 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		s := d.status()
		if s.Status == "ready" {
			return nil
		}
		if s.Status == "blocked" || s.Status == "interrupted" {
			return fmt.Errorf("设备采集准备失败：%s", s.Error)
		}
		select {
		case <-d.ctx.Done():
			return d.ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("等待设备采集就绪超时（%s）；请检查 VPN 授权与 CA 信任：%s", s.Status, capturePreparationError(s))
		case <-ticker.C:
		}
	}
}

type runtimeFridaArtifact struct{ Path, Version, SHA256, Client string }

func (d *runtimeDevice) preparationStage(stage string) {
	d.update(func(s *DeviceCaptureState) { s.PreparationStage = stage })
}

func (d *runtimeDevice) preloadDebugger() error {
	frida := ""
	for _, tool := range d.rt.Toolchain().Tools {
		if tool.ID == "frida" && tool.Available {
			frida = tool.Path
			break
		}
	}
	var err error
	if frida == "" {
		frida, err = exec.LookPath("frida")
	}
	if err != nil || frida == "" {
		return fmt.Errorf("宿主缺少 Frida CLI，动态调试未启用")
	}
	job, cancel := context.WithTimeout(d.ctx, 5*time.Second)
	out, err := host.Output(exec.CommandContext(job, frida, "--version"))
	cancel()
	version := strings.TrimSpace(string(out))
	if err != nil || !fridaReleaseVersion.MatchString(version) {
		return fmt.Errorf("无法核对宿主 Frida 版本")
	}
	abi, err := d.lab.Command(d.ctx, "shell", "getprop", "ro.product.cpu.abi")
	if err != nil {
		return fmt.Errorf("无法核对设备 ABI")
	}
	arch, err := device.FridaArchitecture(string(abi))
	if err != nil {
		return err
	}
	// Bound total Frida download wait so unreachable networks degrade quickly
	// instead of holding device preparation hostage.
	job, cancel = context.WithTimeout(d.ctx, 90*time.Second)
	defer cancel()
	path, err := d.rt.fridaBinary(job, version, arch)
	if err != nil {
		return err
	}
	sum, err := fridaFileHash(path, arch)
	if err != nil {
		return err
	}
	d.fridaArtifact = &runtimeFridaArtifact{Path: path, Version: version, SHA256: sum, Client: frida}
	return nil
}

func (d *runtimeDevice) installDebugger() error {
	if d.fridaArtifact == nil {
		return fmt.Errorf("Frida 资源未准备完成")
	}
	// A rooted physical device keeps adbd at uid 2000 and reaches root through
	// su, so only the shared probe can decide whether the server can start.
	if !d.lab.RootAvailable(d.ctx) {
		return fmt.Errorf("Frida 动态调试需要可用的 Root 权限：模拟器需开启自动 Root，已 Root 真机需在设备上允许 su 授权")
	}
	job, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	lease, err := device.PlanFrida(d.fridaArtifact.Version, d.fridaArtifact.SHA256, port)
	if err != nil {
		return err
	}
	d.journal.Frida = lease
	if err = d.rt.journal(d.lab.Serial, &d.journal); err != nil {
		return err
	}
	if err = d.lab.InstallFrida(job, lease, d.fridaArtifact.Path); err != nil {
		return err
	}
	d.fridaAddress = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	d.update(func(s *DeviceCaptureState) {
		s.Debugger = "starting"
		s.DebuggerAddress = d.fridaAddress
		s.DebuggerClient = d.fridaArtifact.Client
		s.DebuggerVersion = d.fridaArtifact.Version
	})
	return nil
}

// Protocol readiness is checked with the same installed client family; a TCP
// forward or --version alone cannot establish Frida capability.
func (d *runtimeDevice) checkDebugger(ctx context.Context) error {
	if d.fridaArtifact == nil || d.fridaAddress == "" {
		return fmt.Errorf("Frida连接尚未建立")
	}
	client := host.FindExecutable(filepath.Dir(d.fridaArtifact.Client), "frida-ps")
	if client == "" {
		client = filepath.Join(filepath.Dir(d.fridaArtifact.Client), "frida-ps")
	}
	job, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// frida-tools ends frida-ps with a "press Enter" prompt; at EOF its wait for
	// cancellation crashes with exit 1 after the process table was already printed.
	command := exec.CommandContext(job, client, "-H", d.fridaAddress)
	command.Stdin = strings.NewReader("\n")
	out, err := host.CombinedOutput(command)
	text := string(out)
	if err != nil || fridaConnectionFailed(text) || !strings.Contains(text, "PID") {
		return fmt.Errorf("Frida协议自检失败，进程枚举不可用；检查客户端/服务端版本、转发与服务日志")
	}
	d.update(func(s *DeviceCaptureState) { s.DebuggerCheckedAt = now(); s.DebugError = "" })
	return nil
}

func (d *runtimeDevice) debuggerBlocked(err error) {
	d.update(func(s *DeviceCaptureState) {
		s.Debugger = "blocked"
		s.DebugError = err.Error()
		s.Hook = "blocked"
		s.HookError = "Frida能力不可用"
		s.Preparation = "degraded"
	})
}

func (d *runtimeDevice) prepareDebugger() error {
	d.debugMu.Lock()
	defer d.debugMu.Unlock()
	if d.fridaArtifact == nil {
		if d.preloadErr != nil {
			d.debuggerBlocked(d.preloadErr)
			return d.preloadErr
		}
		d.preparationStage("debugger_resource")
		if err := d.preloadDebugger(); err != nil {
			d.debuggerBlocked(err)
			return err
		}
	}
	d.preparationStage("debugger")
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		if d.journal.Frida == nil {
			if last = d.installDebugger(); last != nil {
				d.debuggerBlocked(last)
				return last
			}
		}
		// The owned server may take a moment to begin accepting its protocol.
		for retry := 0; retry < 3; retry++ {
			last = d.checkDebugger(d.ctx)
			if last == nil {
				return nil
			}
			select {
			case <-d.ctx.Done():
				return d.ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
		d.debuggerBlocked(last)
		if attempt == 0 {
			d.mu.Lock()
			cancel, done := d.hookCancel, d.hookDone
			d.mu.Unlock()
			if cancel != nil {
				cancel()
				if done != nil {
					select {
					case <-done:
					case <-d.ctx.Done():
						return d.ctx.Err()
					}
				}
			}
			job, cancel := context.WithTimeout(d.ctx, 10*time.Second)
			err := d.lab.RestoreFrida(job, d.journal.Frida)
			cancel()
			if err != nil {
				d.debuggerBlocked(err)
				return err
			}
			d.journal.Frida = nil
			d.fridaAddress = ""
			if err = d.rt.journal(d.lab.Serial, &d.journal); err != nil {
				d.debuggerBlocked(err)
				return err
			}
		}
	}
	return last
}

func (d *runtimeDevice) prepareRuntime() error {
	d.preparationStage("capture")
	if err := d.waitCapture(); err != nil {
		return err
	}
	d.update(func(s *DeviceCaptureState) { s.VPN = "ready" })
	if d.t.Discovery != nil {
		d.update(func(s *DeviceCaptureState) { s.Preparation, s.PreparationStage = "ready", "ready" })
		return nil
	}
	d.preparationStage("ui")
	uiErr := d.prepareUI()
	if uiErr != nil {
		d.update(func(s *DeviceCaptureState) { s.UI = "blocked"; s.UIError = uiErr.Error() })
	}
	if d.loginOnly {
		d.update(func(s *DeviceCaptureState) {
			s.Debugger, s.Hook = "not_requested", "not_requested"
			s.Preparation, s.PreparationStage = "ready", "ready"
			if uiErr != nil {
				s.Preparation = "degraded"
			}
		})
		return nil
	}
	debugErr := d.prepareDebugger()
	if debugErr != nil {
		d.update(func(s *DeviceCaptureState) {
			s.Debugger = "blocked"
			s.DebugError = debugErr.Error()
			s.Hook = "blocked"
			s.HookError = "动态调试环境未就绪"
		})
		if !d.localAppReady() {
			d.waitLocalAppReady(5 * time.Second)
		}
		if err := d.appStart(); err != nil {
			return err
		}
		d.update(func(s *DeviceCaptureState) { s.Preparation = "degraded"; s.PreparationStage = "ready" })
		return nil
	}
	d.preparationStage("hook")
	if err := d.hook(); err != nil {
		return err
	}
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		s := d.status()
		if s.Hook == "ready" {
			d.update(func(s *DeviceCaptureState) {
				s.Preparation = "ready"
				s.PreparationStage = "ready"
				if uiErr != nil {
					s.Preparation = "degraded"
				}
			})
			return nil
		}
		if s.Hook == "blocked" || s.Hook == "unsupported" {
			if err := d.appStart(); err != nil {
				return err
			}
			d.update(func(s *DeviceCaptureState) { s.Preparation = "degraded"; s.PreparationStage = "ready" })
			return nil
		}
		select {
		case <-d.ctx.Done():
			return d.ctx.Err()
		case <-timer.C:
			d.update(func(s *DeviceCaptureState) {
				s.Preparation = "degraded"
				s.PreparationStage = "ready"
				s.HookError = "Hook 尚未确认就绪，观察覆盖有限"
			})
			return d.appStart()
		case <-ticker.C:
		}
	}
}

func (d *runtimeDevice) waitLocalAppReady(timeout time.Duration) bool {
	if d.localAppReady() {
		return true
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		if d.localAppReady() {
			return true
		}
		select {
		case <-d.ctx.Done():
			return false
		case <-deadline.C:
			return d.localAppReady()
		case <-ticker.C:
		}
	}
}

func capturePreparationError(s DeviceCaptureState) string {
	if s.HTTPS.TrustError != "" {
		return s.HTTPS.TrustError
	}
	if s.Error != "" {
		return s.Error
	}
	return s.HTTPS.Error
}
