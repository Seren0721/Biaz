package device

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Lab owns the same serial lock as root and resource capture until Close.
// Journal persistence is the caller's responsibility and must precede mutations.
type Lab struct {
	Emulator       bool
	manager        *Manager
	binary, Serial string
	release        func()
	rootMu         sync.Mutex
	rootProbeLocks sync.Map
	rootGranted    bool
	rootDirect     bool
}

func (m *Manager) AcquireLab(ctx context.Context, serial string) (*Lab, error) {
	if !serialPattern.MatchString(serial) {
		return nil, failure(400, "设备 serial 无效")
	}
	release, e := acquire(ctx, &m.deviceLocks, serial)
	if e != nil {
		return nil, e
	}
	retained := false
	defer func() {
		if !retained {
			release()
		}
	}()
	records, e := m.registry.List(ctx)
	if e != nil {
		return nil, e
	}
	if _, ok := registeredMap(records)[serial]; !ok {
		return nil, failure(404, "设备未登记")
	}
	binary, e := m.resolve("adb")
	if e != nil {
		return nil, e
	}
	retained = true
	l := &Lab{manager: m, binary: binary, Serial: serial, release: release}
	out, e := l.Command(ctx, "get-state")
	if e != nil || strings.TrimSpace(string(out)) != "device" {
		l.Close()
		return nil, failure(409, "设备不在线")
	}
	if out, e := l.Command(ctx, "shell", "getprop", "ro.kernel.qemu"); e == nil {
		l.Emulator = strings.TrimSpace(string(out)) == "1"
	}
	return l, nil
}

// Describe reads the build properties and adbd identity a report cites for the
// test device. It changes nothing on the device.
func (l *Lab) Describe(ctx context.Context) (Device, error) {
	return l.manager.probe(ctx, l.binary, Device{Serial: l.Serial, Platform: "android", State: "online"})
}

func (l *Lab) Close() {
	if l.release != nil {
		l.release()
		l.release = nil
	}
}
func (l *Lab) Command(ctx context.Context, args ...string) ([]byte, error) {
	c, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	return l.manager.options.Runner.Run(c, l.binary, append([]string{"-s", l.Serial}, args...)...)
}

func (l *Lab) commandOutput(ctx context.Context, limit int, args ...string) ([]byte, error) {
	c, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	full := append([]string{"-s", l.Serial}, args...)
	if runner, ok := l.manager.options.Runner.(interface {
		RunOutput(context.Context, string, int, ...string) ([]byte, error)
	}); ok {
		return runner.RunOutput(c, l.binary, limit, full...)
	}
	return l.manager.options.Runner.Run(c, l.binary, full...)
}

// RootAvailable reports whether root commands can run on this device. Rooted
// test emulators run adbd as uid 0 directly; a rooted physical device is
// reached through su, which may show a superuser prompt. Grants are cached so
// repeated planning does not ask again; denials are retried on the next call.
func (l *Lab) RootAvailable(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	l.rootMu.Lock()
	granted := l.rootGranted
	l.rootMu.Unlock()
	if granted {
		return true
	}
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	release, err := acquire(probe, &l.rootProbeLocks, "root")
	if err != nil {
		return false
	}
	defer release()
	l.rootMu.Lock()
	granted = l.rootGranted
	l.rootMu.Unlock()
	if granted {
		return true
	}
	// Some third-party emulators expose root adbd without QEMU properties or su.
	out, err := l.Command(probe, "shell", "id", "-u")
	if err == nil && probe.Err() == nil && strings.TrimSpace(string(out)) == "0" {
		l.rootMu.Lock()
		l.rootGranted = true
		l.rootDirect = true
		l.rootMu.Unlock()
		return true
	}
	if l.Emulator || probe.Err() != nil {
		return false
	}
	out, err = l.Command(probe, "shell", "su", "-c", "id -u")
	if err != nil || probe.Err() != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "0" {
			l.rootMu.Lock()
			l.rootGranted = true
			l.rootMu.Unlock()
			return true
		}
	}
	return false
}

// privileged runs one fixed command as root: through adbd on a rooted test
// emulator, or through su on a rooted physical device. Callers must only pass
// constant commands and paths already validated by lease patterns.
func (l *Lab) privileged(ctx context.Context, command string, args ...string) ([]byte, error) {
	l.rootMu.Lock()
	direct := l.rootDirect
	l.rootMu.Unlock()
	if l.Emulator || direct {
		return l.Command(ctx, append([]string{"shell", command}, args...)...)
	}
	return l.Command(ctx, "shell", "su", "-c", strings.Join(append([]string{command}, args...), " "))
}

// privilegedScript executes a script already pushed to the device as root.
func (l *Lab) privilegedScript(ctx context.Context, path string) ([]byte, error) {
	l.rootMu.Lock()
	direct := l.rootDirect
	l.rootMu.Unlock()
	if l.Emulator || direct {
		return l.Command(ctx, "shell", "sh", path)
	}
	return l.Command(ctx, "shell", "su", "-c", "sh "+path)
}

var apkDevicePath = regexp.MustCompile(`^/data/app/[A-Za-z0-9_./=+~-]+\.apk$`)

func (l *Lab) EnsureAPK(ctx context.Context, path string) (string, error) {
	return l.EnsureAPKWithInstall(ctx, path, true)
}

func (l *Lab) EnsureAPKWithInstall(ctx context.Context, path string, allowInstall bool) (string, error) {
	return l.EnsureSampleAPK(ctx, path, "", allowInstall)
}

func (l *Lab) EnsureSampleAPK(ctx context.Context, path, expectedSHA256 string, allowInstall bool) (string, error) {
	staging, e := os.MkdirTemp("", "baiz-install-*")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(staging)
	input, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer input.Close()
	staged := filepath.Join(staging, "sample.apk")
	file, e := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", e
	}
	hasher := sha256.New()
	_, e = io.Copy(io.MultiWriter(file, hasher), input)
	closeErr := file.Close()
	if e != nil {
		return "", e
	}
	if closeErr != nil {
		return "", closeErr
	}
	if expectedSHA256 != "" && !strings.EqualFold(hex.EncodeToString(hasher.Sum(nil)), expectedSHA256) {
		return "", fmt.Errorf("安装输入与样本库 SHA-256 不一致，未操作设备 App")
	}
	pkg, e := APKPackage(staged)
	if e != nil {
		return "", e
	}
	path = staged
	sum := hasher.Sum(nil)
	out, e := l.Command(ctx, "shell", "pm", "path", pkg)
	if e == nil && strings.Contains(string(out), "package:") {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) == 1 {
			devicePath := strings.TrimPrefix(strings.TrimSpace(lines[0]), "package:")
			if !apkDevicePath.MatchString(devicePath) {
				return "", fmt.Errorf("无法核对已安装样本路径")
			}
			out, e = l.Command(ctx, "shell", "sha256sum", devicePath)
			fields := strings.Fields(string(out))
			if e == nil && len(fields) > 0 && fields[0] == hex.EncodeToString(sum) {
				return pkg, nil
			}
		}
		// The selected library sample is authoritative, including downgrades.
		// Replace in place; never uninstall or clear the App's existing data.
		out, e = l.Command(ctx, "install", "-r", "-d", path)
		if e != nil || !strings.Contains(string(out), "Success") {
			return "", fmt.Errorf("按样本库覆盖安装 %s 失败（未卸载或清除数据）：%s", pkg, diagnostic(out))
		}
		out, e = l.Command(ctx, "shell", "pm", "path", pkg)
		lines = strings.Split(strings.TrimSpace(string(out)), "\n")
		if e != nil || len(lines) != 1 {
			return "", fmt.Errorf("覆盖安装后无法确认 %s 的样本版本", pkg)
		}
		devicePath := strings.TrimPrefix(strings.TrimSpace(lines[0]), "package:")
		if !apkDevicePath.MatchString(devicePath) {
			return "", fmt.Errorf("覆盖安装后样本路径无效")
		}
		out, e = l.Command(ctx, "shell", "sha256sum", devicePath)
		fields := strings.Fields(string(out))
		if e != nil || len(fields) == 0 || fields[0] != hex.EncodeToString(sum) {
			return "", fmt.Errorf("覆盖安装后 %s 与样本库内容不一致，停止本次设备测试", pkg)
		}
		return pkg, nil
	}
	if !allowInstall {
		return "", fmt.Errorf("用户选择不安装 APK，设备尚未存在匹配样本；仅继续无需安装的分析")
	}
	out, e = l.Command(ctx, "install", path)
	if e != nil || !strings.Contains(string(out), "Success") {
		return "", fmt.Errorf("安装样本 %s 失败", pkg)
	}
	return pkg, nil
}
