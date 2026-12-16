package device

import (
	"baiz/internal/host"
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

func parseAVDNames(output []byte) []string {
	result := []string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(output), "\n") {
		name := strings.TrimSpace(line)
		if avdPattern.MatchString(name) && !seen[name] {
			result = append(result, name)
			seen[name] = true
		}
	}
	return result
}
func (m *Manager) avdName(ctx context.Context, binary, serial string) string {
	for _, property := range []string{"ro.boot.qemu.avd_name", "ro.kernel.qemu.avd_name"} {
		output, err := m.adb(ctx, binary, serial, "shell", "getprop", property)
		name := strings.TrimSpace(string(output))
		if err == nil && avdPattern.MatchString(name) {
			return name
		}
	}
	output, err := m.adb(ctx, binary, serial, "emu", "avd", "name")
	if err == nil {
		for _, line := range strings.Split(string(output), "\n") {
			name := strings.TrimSpace(line)
			if !strings.EqualFold(name, "OK") && avdPattern.MatchString(name) {
				return name
			}
		}
	}
	return ""
}
func (m *Manager) runningAVDs(ctx context.Context, binary string) (map[string]LocalEmulator, error) {
	result := map[string]LocalEmulator{}
	output, err := m.run(ctx, binary, "devices", "-l")
	if err != nil {
		return result, commandFailure("发现正在运行的模拟器", output, err)
	}
	for _, d := range parseDevices(output) {
		if !strings.HasPrefix(d.Serial, "emulator-") || d.State != "online" {
			continue
		}
		if name := m.avdName(ctx, binary, d.Serial); name != "" {
			result[name] = LocalEmulator{Name: name, Running: true, Serial: d.Serial, State: d.State}
		}
	}
	return result, nil
}
func (m *Manager) LocalEmulators(parent context.Context) LocalEmulators {
	ctx, cancel := m.operationContext(parent, m.options.InventoryTimeout)
	defer cancel()
	result := LocalEmulators{Emulators: []LocalEmulator{}}
	binary, err := m.resolve("emulator")
	if err != nil {
		result.Error = err.Error()
		return result
	}
	output, err := m.run(ctx, binary, "-list-avds")
	if err != nil {
		result.Error = commandFailure("列举本地 AVD", output, err).Error()
		return result
	}
	result.Available = true
	running := map[string]LocalEmulator{}
	adb, err := m.resolve("adb")
	if err != nil {
		result.Error = "无法确认 AVD 运行状态：" + err.Error()
	} else if running, err = m.runningAVDs(ctx, adb); err != nil {
		result.Error = err.Error()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range parseAVDNames(output) {
		item := LocalEmulator{Name: name}
		if existing, ok := running[name]; ok {
			item = existing
		}
		if state, ok := m.launches[name]; ok {
			item.Launching = state.Launching
			item.Error = state.Error
		}
		result.Emulators = append(result.Emulators, item)
	}
	return result
}
func (m *Manager) Launch(parent context.Context, name string) (LaunchResult, error) {
	name = strings.TrimSpace(name)
	m.mu.Lock()
	alreadyClosed := m.closed
	m.mu.Unlock()
	if alreadyClosed {
		return LaunchResult{}, failure(503, "设备服务已关闭")
	}
	if !avdPattern.MatchString(name) {
		return LaunchResult{}, failure(400, "AVD 名称只允许 1–64 位字母、数字、下划线、点和短横线，且不能以短横线或点开头")
	}
	ctx, cancel := m.operationContext(parent, m.options.InventoryTimeout)
	defer cancel()
	globalRelease, err := acquire(ctx, &m.avdLocks, "\x00manage")
	if err != nil {
		return LaunchResult{}, err
	}
	defer globalRelease()
	release, err := acquire(ctx, &m.avdLocks, name)
	if err != nil {
		return LaunchResult{}, commandFailure("等待 AVD 启动操作", nil, err)
	}
	defer release()
	m.mu.Lock()
	closed := m.closed
	state := m.launches[name]
	m.mu.Unlock()
	if closed {
		return LaunchResult{}, failure(503, "设备服务已关闭")
	}
	if state.Launching {
		return LaunchResult{Name: name, Status: "starting"}, nil
	}
	binary, err := m.resolve("emulator")
	if err != nil {
		return LaunchResult{}, err
	}
	output, err := m.run(ctx, binary, "-list-avds")
	if err != nil {
		return LaunchResult{}, commandFailure("列举本地 AVD", output, err)
	}
	exists := false
	for _, candidate := range parseAVDNames(output) {
		if candidate == name {
			exists = true
			break
		}
	}
	if !exists {
		return LaunchResult{}, failure(404, "本地不存在此 AVD；请先在 Android SDK 中创建镜像")
	}
	adb, err := m.resolve("adb")
	if err != nil {
		return LaunchResult{}, err
	}
	running, err := m.runningAVDs(ctx, adb)
	if err != nil {
		return LaunchResult{}, err
	}
	if running[name].Running {
		return LaunchResult{Name: name, Status: "running"}, nil
	}
	if err = ctx.Err(); err != nil {
		return LaunchResult{}, commandFailure("启动 AVD", nil, err)
	}
	// Start and Add are protected from Close, so no background registry operation outlives Close.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return LaunchResult{}, failure(503, "设备服务已关闭")
	}
	launchArgs := emulatorLaunchArgs(runtime.GOOS, os.Getenv, name)
	process, err := startLauncher(m.options.Launcher, m.emulatorEnv(), binary, launchArgs...)
	if err != nil {
		m.launches[name] = launchState{Error: err.Error()}
		m.mu.Unlock()
		return LaunchResult{}, failure(502, "启动模拟器进程失败："+err.Error())
	}
	m.launches[name] = launchState{Launching: true}
	m.wg.Add(1)
	m.mu.Unlock()
	go m.awaitLaunch(name, process)
	return LaunchResult{Name: name, Status: "starting"}, nil
}
func emulatorLaunchArgs(goos string, getenv func(string) string, name string) []string {
	args := []string{"-avd", name}
	if goos == "linux" && strings.TrimSpace(getenv("DISPLAY")) == "" && strings.TrimSpace(getenv("WAYLAND_DISPLAY")) == "" {
		args = append(args, "-no-window", "-no-audio", "-no-boot-anim")
	}
	return args
}

func (m *Manager) emulatorEnv() []string {
	root := strings.TrimSpace(m.sdkRoot())
	if root == "" {
		return nil
	}
	env := host.SetEnv(os.Environ(), "ANDROID_HOME", root)
	env = host.SetEnv(env, "ANDROID_SDK_ROOT", root)
	return env
}

func (m *Manager) setLaunchResult(name string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := launchState{}
	if err != nil {
		state.Error = err.Error()
	}
	m.launches[name] = state
}
func (m *Manager) awaitLaunch(name string, process Process) {
	defer m.wg.Done()
	ctx, cancel := m.operationContext(m.ctx, m.options.LaunchTimeout)
	defer cancel()
	ticker := time.NewTicker(m.options.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if m.ctx.Err() == nil {
				m.setLaunchResult(name, fmt.Errorf("等待 AVD 上线超时；请检查 Android SDK、镜像和模拟器窗口"))
			} else {
				m.setLaunchResult(name, nil)
			}
			return
		case err, ok := <-process.Done():
			if !ok || err == nil {
				err = fmt.Errorf("模拟器进程在设备上线前退出；请检查镜像与 SDK 配置")
			}
			m.setLaunchResult(name, err)
			return
		case <-ticker.C:
			adb, err := m.resolve("adb")
			if err != nil {
				m.setLaunchResult(name, err)
				return
			}
			running, err := m.runningAVDs(ctx, adb)
			if err == nil && running[name].Running {
				m.setLaunchResult(name, nil)
				return
			}
		}
	}
}
