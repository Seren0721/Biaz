package device

import (
	"baiz/internal/host"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// boundedOutput drains all command output while retaining only a bounded diagnostic tail.
type boundedOutput struct {
	mu    sync.Mutex
	b     []byte
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	length := len(p)
	if length >= b.limit {
		b.b = append(b.b[:0], p[length-b.limit:]...)
	} else {
		if len(b.b)+length > b.limit {
			b.b = append(b.b[:0], b.b[len(b.b)+length-b.limit:]...)
		}
		b.b = append(b.b, p...)
	}
	return length, nil
}
func (b *boundedOutput) Bytes() []byte { b.mu.Lock(); defer b.mu.Unlock(); return bytes.Clone(b.b) }

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	return (ExecRunner{}).RunOutput(ctx, binary, 128<<10, args...)
}

// RunOutput is used for the bounded screenshot envelope streamed over ADB.
func (ExecRunner) RunOutput(ctx context.Context, binary string, limit int, args ...string) ([]byte, error) {
	output := &boundedOutput{limit: limit}
	diagnostics := &boundedOutput{limit: 128 << 10}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdout = output
	// ADB can print daemon diagnostics while returning a structured response.
	// Mixing the streams can corrupt a UI screenshot envelope or package list.
	cmd.Stderr = diagnostics
	cmd.WaitDelay = time.Second
	err := host.RunServiceClient(cmd)
	if err != nil {
		if tail := diagnostics.Bytes(); len(tail) > 0 {
			output.Write([]byte("\n"))
			output.Write(tail)
		}
	}
	return output.Bytes(), err
}

type detachedProcess struct{ done chan error }

func (p *detachedProcess) Done() <-chan error { return p.done }

type envLauncher interface {
	StartEnv([]string, string, ...string) (Process, error)
}

func startLauncher(launcher Launcher, env []string, binary string, args ...string) (Process, error) {
	if len(env) > 0 {
		if withEnv, ok := launcher.(envLauncher); ok {
			return withEnv.StartEnv(env, binary, args...)
		}
	}
	return launcher.Start(binary, args...)
}

type ExecLauncher struct{}

func (l ExecLauncher) Start(binary string, args ...string) (Process, error) {
	return l.StartEnv(nil, binary, args...)
}

func (ExecLauncher) StartEnv(env []string, binary string, args ...string) (Process, error) {
	output := &boundedOutput{limit: 32 << 10}
	cmd := exec.Command(binary, args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.Stdout = output
	cmd.Stderr = output
	host.Detach(cmd)
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &detachedProcess{done: make(chan error, 1)}
	go func() {
		err := cmd.Wait()
		if err != nil {
			err = formatEmulatorExitError(err, output.Bytes(), runtime.GOOS, runtime.GOARCH, probeLinuxKVM)
		}
		p.done <- err
		close(p.done)
	}()
	return p, nil
}

func probeLinuxKVM() error {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err == nil {
		_ = f.Close()
	}
	return err
}

func formatEmulatorExitError(waitErr error, raw []byte, goos, goarch string, kvmProbe func() error) error {
	detail := diagnostic(raw)
	hints := emulatorExitHints(raw, goos, goarch, kvmProbe)
	prefix := fmt.Errorf("模拟器进程退出: %w", waitErr)
	if len(hints) > 0 {
		prefix = fmt.Errorf("模拟器进程退出: %w（%s）", waitErr, strings.Join(hints, "；"))
	}
	if detail == "" {
		return prefix
	}
	return fmt.Errorf("%w；%s", prefix, detail)
}

func emulatorExitHints(raw []byte, goos, goarch string, kvmProbe func() error) []string {
	lower := strings.ToLower(strings.ToValidUTF8(string(raw), ""))
	hints := []string{}
	add := func(msg string) {
		for _, existing := range hints {
			if existing == msg {
				return
			}
		}
		hints = append(hints, msg)
	}
	kvmLog := strings.Contains(lower, "/dev/kvm") ||
		strings.Contains(lower, "requires hardware acceleration") ||
		strings.Contains(lower, "kvm is not installed") ||
		strings.Contains(lower, "vmx or svm") ||
		strings.Contains(lower, "cpu acceleration status")
	if kvmLog {
		add("KVM/硬件虚拟化不可用，请开启嵌套虚拟化或检查 /dev/kvm 挂载与 kvm 组权限")
	} else if goos == "linux" && goarch == "amd64" && kvmProbe != nil {
		if err := kvmProbe(); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				add("Linux x86_64 模拟器依赖 KVM（未检测到 /dev/kvm，请检查云服务器/虚拟机嵌套虚拟化或容器 --device /dev/kvm）")
			} else if errors.Is(err, os.ErrPermission) {
				add("当前运行用户无 /dev/kvm 读写权限，请将用户加入 kvm 组或调整 /dev/kvm 权限")
			}
		}
	}
	if strings.Contains(lower, "qt.qpa") ||
		strings.Contains(lower, "could not connect to display") ||
		strings.Contains(lower, "could not load the qt platform plugin") ||
		strings.Contains(lower, "error while loading shared libraries") ||
		strings.Contains(lower, "cannot open shared object file") ||
		strings.Contains(lower, "libxcb") ||
		strings.Contains(lower, "libpulse") ||
		strings.Contains(lower, "libnss3") {
		add("图形界面或 Linux 系统依赖库初始化失败（无桌面环境请清空无效 DISPLAY 以启用无窗口模式，或安装 libxcb-cursor0 / libnss3 / libpulse0 / mesa-vulkan-drivers）")
	}
	if strings.Contains(lower, "running multiple emulators with the same avd") || strings.Contains(lower, ".lock") {
		add("检测到该 AVD 存在未释放的运行锁，请结束残留 emulator/qemu 进程并清理 .avd/*.lock")
	}
	if strings.Contains(lower, "broken avd system path") || strings.Contains(lower, "cannot find system image") {
		add("未找到 AVD 对应的系统镜像目录，请检查 ANDROID_SDK_ROOT 或重新下载系统镜像")
	}
	if strings.Contains(lower, "ps16k") {
		add("当前 AVD 使用 16KB 页大小实验镜像（ps16k），建议改用 Android 13（API 33）标准 Google APIs 镜像")
	}
	return hints
}
func resolveTool(tool, configured string) (string, error) {
	if configured != "" {
		if binary, err := exec.LookPath(configured); err == nil {
			return binary, nil
		}
		_, err := exec.LookPath(configured)
		return "", fmt.Errorf("配置的 %s 程序不可执行: %w", tool, err)
	}
	if binary, err := exec.LookPath(tool); err == nil {
		return binary, nil
	}
	home, _ := os.UserHomeDir()
	sdkRoots := append(host.AndroidSDKRoots(), filepath.Join(home, "Library", "Android", "sdk"), filepath.Join(home, "Android", "Sdk"))
	component := "platform-tools"
	if tool == "emulator" {
		component = "emulator"
	}
	for _, root := range sdkRoots {
		if root == "" {
			continue
		}
		if path := host.FindExecutable(filepath.Join(root, component), tool); path != "" {
			return path, nil
		}
	}
	variable := "BAIZ_ADB_BIN"
	if tool == "emulator" {
		variable = "BAIZ_EMULATOR_BIN"
	}
	return "", fmt.Errorf("未找到 %s；请安装 Android SDK 并配置 %s 或 ANDROID_HOME", tool, variable)
}
func diagnostic(output []byte) string {
	value := strings.Join(strings.Fields(strings.ToValidUTF8(string(output), "")), " ")
	runes := []rune(value)
	if len(runes) > 900 {
		return string(runes[:300]) + " … " + string(runes[len(runes)-600:])
	}
	return value
}
