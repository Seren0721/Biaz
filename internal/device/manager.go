package device

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"baiz/internal/localtime"
)

var serialPattern = regexp.MustCompile(`^[A-Za-z0-9\[][A-Za-z0-9._:\[\]-]{0,127}$`)
var avdPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
var uidPattern = regexp.MustCompile(`^uid=([0-9]+)(?:\(|\s|$)`)

type launchState struct {
	Launching bool
	Error     string
}
type Manager struct {
	registry           Registry
	options            Options
	ctx                context.Context
	cancel             context.CancelFunc
	deviceLocks        sync.Map
	avdLocks           sync.Map
	mu                 sync.Mutex
	launches           map[string]launchState
	closed             bool
	wg                 sync.WaitGroup
	javaOnce           sync.Once
	javaHome           string
	mumuMu             sync.RWMutex
	mumuNames          map[string]string
	mumuDiscoveryLocks sync.Map
}

func NewManager(registry Registry, options Options) *Manager {
	if options.Runner == nil {
		options.Runner = ExecRunner{}
	}
	if options.Launcher == nil {
		options.Launcher = ExecLauncher{}
	}
	if options.Resolver == nil {
		options.Resolver = resolveTool
	}
	if options.CommandTimeout <= 0 || options.CommandTimeout > 10*time.Second {
		options.CommandTimeout = 5 * time.Second
	}
	if options.InventoryTimeout <= 0 || options.InventoryTimeout > 30*time.Second {
		options.InventoryTimeout = 15 * time.Second
	}
	if options.RootTimeout <= 0 || options.RootTimeout > 75*time.Second {
		options.RootTimeout = 75 * time.Second
	}
	if options.CaptureIdleTimeout <= 0 {
		options.CaptureIdleTimeout = 2 * time.Minute
	}
	if options.PollInterval <= 0 {
		options.PollInterval = 750 * time.Millisecond
	}
	if options.LaunchTimeout <= 0 {
		options.LaunchTimeout = 3 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{registry: registry, options: options, ctx: ctx, cancel: cancel, launches: map[string]launchState{}}
}
func (m *Manager) Close() error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		m.cancel()
	}
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}
func (m *Manager) operationContext(parent context.Context, timeout time.Duration) (context.Context, func()) {
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	stop := context.AfterFunc(m.ctx, cancel)
	if m.ctx.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}
func acquire(ctx context.Context, locks *sync.Map, key string) (func(), error) {
	value, _ := locks.LoadOrStore(key, make(chan struct{}, 1))
	gate := value.(chan struct{})
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (m *Manager) resolve(tool string) (string, error) {
	configured := m.options.ADBBinary
	if tool == "emulator" {
		configured = m.options.EmulatorBinary
	}
	if configured == "" {
		component := "platform-tools"
		if tool == "emulator" {
			component = "emulator"
		}
		candidate := filepath.Join(m.sdkRoot(), component, tool)
		if m.options.SDKRoot != "" || sdkExecutable(candidate) {
			configured = candidate
		}
	}
	binary, err := m.options.Resolver(tool, configured)
	if err != nil {
		return "", failure(503, err.Error())
	}
	return binary, nil
}
func (m *Manager) run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, m.options.CommandTimeout)
	defer cancel()
	output, err := m.options.Runner.Run(callCtx, binary, args...)
	if callCtx.Err() != nil {
		return output, callCtx.Err()
	}
	return output, err
}
func (m *Manager) adb(ctx context.Context, binary, serial string, args ...string) ([]byte, error) {
	return m.run(ctx, binary, append([]string{"-s", serial}, args...)...)
}
func commandFailure(action string, output []byte, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return failure(504, action+"超时或请求已取消")
	}
	message := action + "失败"
	if err != nil {
		message += ": " + err.Error()
	}
	if detail := diagnostic(output); detail != "" {
		message += "；" + detail
	}
	return failure(502, message)
}
func registeredMap(records []Device) map[string]Device {
	result := map[string]Device{}
	for _, d := range records {
		d.Registered = true
		result[d.Serial] = d
	}
	return result
}
func parseDevices(output []byte) []Device {
	result := []Device{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !serialPattern.MatchString(fields[0]) || seen[fields[0]] {
			continue
		}
		state := ""
		switch fields[1] {
		case "device":
			state = "online"
		case "offline":
			state = "offline"
		case "unauthorized":
			state = "unauthorized"
		case "recovery", "bootloader", "sideload", "no":
			state = "unknown"
		default:
			continue
		}
		d := Device{Serial: fields[0], Platform: "android", State: state, RootStatus: "unknown"}
		for _, field := range fields[2:] {
			if value, ok := strings.CutPrefix(field, "model:"); ok {
				d.Model = strings.ReplaceAll(value, "_", " ")
			}
		}
		result = append(result, d)
		seen[d.Serial] = true
		if len(result) >= 64 {
			break
		}
	}
	return result
}
func parseProperties(output []byte) map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		if key, value, ok := strings.Cut(line, "]: ["); ok {
			result[strings.TrimPrefix(key, "[")] = strings.TrimSuffix(strings.TrimSpace(value), "]")
		}
	}
	return result
}
func identity(output []byte) string {
	match := uidPattern.FindStringSubmatch(strings.TrimSpace(string(output)))
	if len(match) != 2 {
		return "unknown"
	}
	uid, err := strconv.ParseUint(match[1], 10, 32)
	if err != nil {
		return "unknown"
	}
	if uid == 0 {
		return "root"
	}
	return "shell"
}
func (m *Manager) probe(ctx context.Context, binary string, d Device) (Device, error) {
	if d.State != "online" {
		d.RootStatus = "unknown"
		return d, nil
	}
	output, err := m.adb(ctx, binary, d.Serial, "shell", "getprop")
	if err != nil {
		return d, commandFailure("读取设备属性", output, err)
	}
	props := parseProperties(output)
	if props["ro.product.model"] != "" {
		d.Model = props["ro.product.model"]
	}
	d.AndroidVersion = props["ro.build.version.release"]
	d.SDKLevel = props["ro.build.version.sdk"]
	d.ABI = props["ro.product.cpu.abi"]
	d.Emulator = props["ro.kernel.qemu"] == "1" || props["ro.boot.qemu"] == "1"
	d.DeviceName = props["ro.product.marketname"]
	if d.DeviceName == "" {
		d.DeviceName = d.Model
	}
	if d.Emulator {
		name := props["ro.boot.qemu.avd_name"]
		if !avdPattern.MatchString(name) {
			name = props["ro.kernel.qemu.avd_name"]
		}
		if !avdPattern.MatchString(name) {
			name = m.avdName(ctx, binary, d.Serial)
		}
		if name != "" {
			d.AVDName = name
		}
	} else {
		d.AVDName = ""
	}
	output, err = m.adb(ctx, binary, d.Serial, "shell", "id")
	if err != nil {
		return d, commandFailure("读取 adbd 身份", output, err)
	}
	d.RootStatus = identity(output)
	return d, nil
}
func (m *Manager) Inventory(parent context.Context) (Inventory, error) {
	ctx, cancel := m.operationContext(parent, m.options.InventoryTimeout)
	defer cancel()
	inventory := Inventory{Devices: []Device{}, UpdatedAt: localtime.Stamp()}
	records, err := m.registry.List(ctx)
	if err != nil {
		return inventory, err
	}
	registered := registeredMap(records)
	binary, err := m.resolve("adb")
	if err != nil {
		inventory.ADBError = err.Error()
		for _, d := range records {
			d.State = "unknown"
			d.RootStatus = "unknown"
			d.Registered = true
			inventory.Devices = append(inventory.Devices, d)
		}
		return inventory, nil
	}
	output, err := m.run(ctx, binary, "devices", "-l")
	if err != nil {
		inventory.ADBError = commandFailure("ADB 设备发现", output, err).Error()
		for _, d := range records {
			d.State = "unknown"
			d.RootStatus = "unknown"
			d.Registered = true
			inventory.Devices = append(inventory.Devices, d)
		}
		return inventory, nil
	}
	inventory.ADBAvailable = true
	for _, current := range parseDevices(output) {
		if stored, ok := registered[current.Serial]; ok {
			current.Registered = true
			current.Name = stored.Name
			current.AVDName = stored.AVDName
			current.DeviceName = stored.DeviceName
			if current.Model == "" {
				current.Model = stored.Model
			}
			current.AndroidVersion = stored.AndroidVersion
			current.SDKLevel = stored.SDKLevel
			current.ABI = stored.ABI
			current.Emulator = stored.Emulator
			current.Provider = stored.Provider
			current.InstanceName = stored.InstanceName
			delete(registered, current.Serial)
		}
		if ctx.Err() == nil {
			current, err = m.probe(ctx, binary, current)
			if err != nil {
				inventory.ADBError = err.Error()
			}
		}
		if name, ok := m.mumuMetadata(current.Serial); ok {
			current.Provider = "mumu"
			current.InstanceName = name
		}
		inventory.Devices = append(inventory.Devices, current)
	}
	for _, d := range registered {
		d.State = "offline"
		d.RootStatus = "unknown"
		inventory.Devices = append(inventory.Devices, d)
	}
	sort.SliceStable(inventory.Devices, func(i, j int) bool { return inventory.Devices[i].Serial < inventory.Devices[j].Serial })
	return inventory, nil
}
func (m *Manager) Register(parent context.Context, serial string) (Device, error) {
	if !serialPattern.MatchString(serial) {
		return Device{}, failure(400, "设备 serial 格式无效")
	}
	ctx, cancel := m.operationContext(parent, m.options.InventoryTimeout)
	defer cancel()
	release, err := acquire(ctx, &m.deviceLocks, serial)
	if err != nil {
		return Device{}, commandFailure("等待设备操作", nil, err)
	}
	defer release()
	binary, err := m.resolve("adb")
	if err != nil {
		return Device{}, err
	}
	output, err := m.run(ctx, binary, "devices", "-l")
	if err != nil {
		return Device{}, commandFailure("ADB 设备发现", output, err)
	}
	records, err := m.registry.List(ctx)
	if err != nil {
		return Device{}, err
	}
	for _, d := range parseDevices(output) {
		if d.Serial == serial {
			if d.State != "online" {
				return Device{}, failure(409, "设备必须在线并已完成调试授权后才能注册")
			}
			if previous, ok := registeredMap(records)[serial]; ok {
				d.Name = previous.Name
			}

			d, err = m.probe(ctx, binary, d)
			if err != nil {
				return Device{}, err
			}
			d.Registered = true
			if previous, ok := registeredMap(records)[serial]; ok {
				d.Provider, d.InstanceName = previous.Provider, previous.InstanceName
			}
			if name, ok := m.mumuMetadata(serial); ok {
				d.Provider, d.InstanceName = "mumu", name
			}
			if err = m.registry.Save(ctx, d); err != nil {
				return Device{}, err
			}
			return d, nil
		}
	}
	return Device{}, failure(404, "ADB 未发现此设备，请先刷新设备列表")
}

// Unregister changes only registry metadata and never issues ADB operations.
// A transactional Detach registry fences and parks its work without releasing
// existing leases; legacy registries retain the original lease protection.
func (m *Manager) Unregister(ctx context.Context, serial string) error {
	if !serialPattern.MatchString(serial) {
		return failure(400, "设备 serial 格式无效")
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	// A transactional registry can fence new work while preserving live leases.
	if registry, ok := m.registry.(interface {
		Detach(context.Context, string) error
	}); ok {
		return registry.Detach(ctx, serial)
	}
	value, _ := m.deviceLocks.LoadOrStore(serial, make(chan struct{}, 1))
	gate := value.(chan struct{})
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	default:
		return failure(409, "设备正在执行操作，请结束后再取消注册")
	}
	registry, ok := m.registry.(interface {
		Delete(context.Context, string) error
	})
	if !ok {
		return failure(501, "设备注册库不支持删除")
	}
	return registry.Delete(ctx, serial)
}

// ListPackages returns third-party package names for an online registered device. It is a
// short read-only command, so it does not take the device lease used by root/capture flows.
func (m *Manager) ListPackages(parent context.Context, serial string) ([]string, error) {
	if !serialPattern.MatchString(serial) {
		return nil, failure(400, "设备 serial 格式无效")
	}
	ctx, cancel := m.operationContext(parent, 15*time.Second)
	defer cancel()
	records, err := m.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := registeredMap(records)[serial]; !ok {
		return nil, failure(403, "请先登记设备，再获取应用列表")
	}
	binary, err := m.resolve("adb")
	if err != nil {
		return nil, err
	}
	state, err := m.adb(ctx, binary, serial, "get-state")
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			return nil, commandFailure("读取设备在线状态", state, err)
		}
		return nil, failure(409, "设备不在线或未授权，无法获取应用列表："+diagnostic(state))
	}
	if strings.TrimSpace(string(state)) != "device" {
		return nil, failure(409, "设备不在线或未授权，无法获取应用列表")
	}
	output, err := m.adb(ctx, binary, serial, "shell", "pm", "list", "packages", "-3")
	if err != nil {
		return nil, commandFailure("读取第三方应用列表", output, err)
	}
	seen := map[string]bool{}
	packages := []string{}
	for _, line := range strings.Split(string(output), "\n") {
		name := strings.TrimPrefix(strings.TrimSpace(line), "package:")
		if name == "" || !packagePattern.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		packages = append(packages, name)
		if len(packages) > 512 {
			return nil, failure(502, "设备返回的应用列表异常庞大，已中止解析")
		}
	}
	sort.Strings(packages)
	return packages, nil
}

func (m *Manager) SetRoot(parent context.Context, serial string, unroot bool) (Device, error) {
	if !serialPattern.MatchString(serial) {
		return Device{}, failure(400, "设备 serial 格式无效")
	}
	ctx, cancel := m.operationContext(parent, m.options.RootTimeout)
	defer cancel()
	release, err := acquire(ctx, &m.deviceLocks, serial)
	if err != nil {
		return Device{}, commandFailure("等待设备 Root 操作", nil, err)
	}
	defer release()
	return m.setRoot(ctx, serial, unroot)
}

// setRoot requires the caller to hold the serial lock (SetRoot or a Lab lease).
func (m *Manager) setRoot(ctx context.Context, serial string, unroot bool) (Device, error) {
	records, err := m.registry.List(ctx)
	if err != nil {
		return Device{}, err
	}
	current, ok := registeredMap(records)[serial]
	if !ok {
		return Device{}, failure(403, "请先显式注册设备，再切换模拟器 Root")
	}
	binary, err := m.resolve("adb")
	if err != nil {
		return Device{}, err
	}
	output, err := m.adb(ctx, binary, serial, "get-state")
	if err != nil || strings.TrimSpace(string(output)) != "device" {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			return Device{}, commandFailure("读取设备在线状态", output, err)
		}
		detail := diagnostic(output)
		if err != nil {
			detail += "；" + err.Error()
		}
		return Device{}, failure(409, "设备必须在线且已授权，当前无法操作："+detail)
	}
	// A serial prefix or stale registry flag is insufficient: check the live emulator property before every root/unroot call.
	output, err = m.adb(ctx, binary, serial, "shell", "getprop", "ro.kernel.qemu")
	if err != nil {
		return Device{}, commandFailure("核验模拟器属性", output, err)
	}
	if strings.TrimSpace(string(output)) != "1" {
		return Device{}, failure(403, "仅现场确认的 Android 模拟器支持 Root；真实手机拒绝此操作")
	}
	output, err = m.adb(ctx, binary, serial, "shell", "id")
	if err != nil {
		return Device{}, commandFailure("读取 adbd 身份", output, err)
	}
	status := identity(output)
	if status == "unknown" {
		return Device{}, failure(502, "无法识别真实 adbd uid，未执行 Root 切换")
	}
	desired := "root"
	action := "root"
	if unroot {
		desired = "shell"
		action = "unroot"
	}
	saveCurrent := func() (Device, error) {
		current.Platform = "android"
		current.State = "online"
		current.Emulator = true
		current.Registered = true
		current.RootStatus = desired
		var err error
		if updater, ok := m.registry.(interface {
			Update(context.Context, Device) error
		}); ok {
			err = updater.Update(ctx, current)
		} else {
			err = m.registry.Save(ctx, current)
		}
		if err != nil {
			return Device{}, err
		}
		return current, nil
	}
	if status == desired {
		return saveCurrent()
	}
	output, err = m.adb(ctx, binary, serial, action)
	if err != nil {
		return Device{}, commandFailure("adb "+action, output, err)
	}
	message := strings.ToLower(string(output))
	if strings.Contains(message, "cannot run as root") || strings.Contains(message, "production builds") || strings.Contains(message, "cannot restart") {
		return Device{}, failure(502, "adb "+action+" 被当前镜像拒绝："+diagnostic(output))
	}
	for {
		output, stateErr := m.adb(ctx, binary, serial, "get-state")
		if stateErr == nil && strings.TrimSpace(string(output)) == "device" {
			idOutput, idErr := m.adb(ctx, binary, serial, "shell", "id")
			if idErr == nil && identity(idOutput) == desired {
				return saveCurrent()
			}
		}
		timer := time.NewTimer(m.options.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Device{}, failure(504, fmt.Sprintf("等待 adbd 以 %s 身份重启超时或操作已取消；未确认成功，请刷新后重试", desired))
		case <-timer.C:
		}
	}
}
