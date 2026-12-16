package device

import (
	"baiz/internal/downloads"
	"baiz/internal/host"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SDKRunner keeps long package operations separate from bounded ADB probes.
type SDKRunner interface {
	RunSDK(context.Context, string, []string, []string, string, io.Writer) error
}
type ExecSDKRunner struct{}

type sdkOutput struct {
	mu       sync.Mutex
	buffer   *boundedOutput
	progress ProgressFunc
	stage    string
	last     time.Time
}

func (w *sdkOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, e := w.buffer.Write(p)
	if w.progress != nil && time.Since(w.last) > time.Second {
		data := w.buffer.Bytes()
		if len(data) > 8192 {
			data = data[len(data)-8192:]
		}
		w.progress(SDKProgress{Stage: w.stage, Log: diagnostic(data)})
		w.last = time.Now()
	}
	return n, e
}

func (ExecSDKRunner) RunSDK(ctx context.Context, binary string, args, env []string, input string, output io.Writer) error {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, strings.NewReader(input), output, output
	cmd.WaitDelay = time.Second
	err := host.Run(cmd)
	// The SDK manager shim may hand work to a child (or daemon) that inherits
	// the output pipe and outlives the command. os/exec then reports
	// ErrWaitDelay even though the command exited successfully; callers still
	// verify the installed files, so do not turn that into a failure.
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}

type SDKStatus struct {
	Root          string `json:"root"`
	Host          string `json:"host"`
	ABI           string `json:"abi"`
	Supported     bool   `json:"supported"`
	CommandTools  bool   `json:"command_tools"`
	PlatformTools bool   `json:"platform_tools"`
	Emulator      bool   `json:"emulator"`
	Java          bool   `json:"java"`
	Ready         bool   `json:"ready"`
}
type SystemImage struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	API        int    `json:"api"`
	APIVersion string `json:"api_version,omitempty"`
	Variant    string `json:"variant"`
	ABI        string `json:"abi"`
	Installed  bool   `json:"installed"`
	Compatible bool   `json:"compatible"`
}
type SDKProgress struct {
	Stage string `json:"stage"`
	Bytes int64  `json:"bytes"`
	Total int64  `json:"total"`
	Log   string `json:"log,omitempty"`
}
type ProgressFunc func(SDKProgress)
type SDKOperation struct {
	Action         string `json:"action"`
	Name           string `json:"name,omitempty"`
	NewName        string `json:"new_name,omitempty"`
	Image          string `json:"image,omitempty"`
	AcceptLicenses bool   `json:"accept_licenses"`
}

func sdkExecutable(path string) bool { return host.Executable(path) }
func (m *Manager) sdkRoot() string {
	if m.options.SDKRoot != "" {
		p, _ := filepath.Abs(m.options.SDKRoot)
		return p
	}
	for _, key := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if p := os.Getenv(key); p != "" {
			p, _ = filepath.Abs(p)
			return p
		}
	}
	for _, p := range []string{m.options.EmulatorBinary, m.options.ADBBinary} {
		if filepath.IsAbs(p) && (filepath.Base(filepath.Dir(p)) == "emulator" || filepath.Base(filepath.Dir(p)) == "platform-tools") {
			return filepath.Dir(filepath.Dir(p))
		}
	}
	home, _ := os.UserHomeDir()
	return host.SDKDefaultRoot(runtime.GOOS, home, os.Getenv("LOCALAPPDATA"))
}
func (m *Manager) sdkTool(name string) string {
	root := m.sdkRoot()
	preferred := host.FindExecutable(filepath.Join(root, "cmdline-tools", "latest", "bin"), name)
	if preferred != "" {
		return preferred
	}
	paths, _ := filepath.Glob(filepath.Join(root, "cmdline-tools", "*", "bin"))
	// A deterministic fallback for SDKs that keep only versioned tools.
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	for _, p := range paths {
		if path := host.FindExecutable(p, name); path != "" {
			return path
		}
	}
	return ""
}
func (m *Manager) SDKStatus() SDKStatus {
	abi := "x86_64"
	if runtime.GOARCH == "arm64" {
		abi = "arm64-v8a"
	}
	s := SDKStatus{Root: m.sdkRoot(), Host: runtime.GOOS + "/" + runtime.GOARCH, ABI: abi, Supported: (runtime.GOOS == "darwin" && (runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64")) || ((runtime.GOOS == "linux" || runtime.GOOS == "windows") && runtime.GOARCH == "amd64")}
	s.CommandTools = m.sdkTool("sdkmanager") != "" && m.sdkTool("avdmanager") != ""
	s.PlatformTools = host.FindExecutable(filepath.Join(s.Root, "platform-tools"), "adb") != ""
	s.Emulator = host.FindExecutable(filepath.Join(s.Root, "emulator"), "emulator") != ""
	javaHome := m.sdkJavaHome()
	s.Java = javaHome != "" && host.FindExecutable(filepath.Join(javaHome, "bin"), "java") != ""
	s.Ready = s.CommandTools && s.PlatformTools && s.Emulator && s.Java
	return s
}
func (m *Manager) sdkJavaHome() string {
	m.javaOnce.Do(func() {
		m.javaHome = m.options.JavaHome
		if m.javaHome == "" && m.options.JavaHomeResolver != nil {
			m.javaHome = m.options.JavaHomeResolver()
		}
		if m.javaHome == "" {
			m.javaHome = os.Getenv("JAVA_HOME")
		}
	})
	return m.javaHome
}
func (m *Manager) sdkEnv() []string {
	env := []string{}
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		if key != "JAVA_HOME" && key != "ANDROID_HOME" && key != "ANDROID_SDK_ROOT" && key != "REPO_OS_OVERRIDE" && key != "SDK_TEST_BASE_URL" {
			env = append(env, v)
		}
	}
	env = append(env, "ANDROID_HOME="+m.sdkRoot(), "ANDROID_SDK_ROOT="+m.sdkRoot())
	if javaHome := m.sdkJavaHome(); javaHome != "" {
		env = append(env, "JAVA_HOME="+javaHome)
	}
	return env
}
func (m *Manager) sdkCommand(ctx context.Context, tool string, args []string, input string, progress ProgressFunc, stage string) ([]byte, error) {
	binary := m.sdkTool(tool)
	if binary == "" {
		return nil, failure(503, "请先安装 Android 模拟器环境（缺少 "+tool+"）")
	}
	if !m.SDKStatus().Java {
		return nil, failure(503, "未找到可用 JDK；请安装 JDK 17 或更新版本，或配置 JAVA_HOME 后重启 Baiz")
	}
	runner := m.options.SDKRunner
	if runner == nil {
		runner = ExecSDKRunner{}
	}
	output := &boundedOutput{limit: 4 << 20}
	// Diagnostic text is bounded; it is not parsed as a successful result.
	if progress != nil {
		progress(SDKProgress{Stage: stage})
	}
	var policyErr error
	ctx, policyErr = m.downloadContext(ctx)
	if policyErr != nil {
		return nil, policyErr
	}
	policy, hasPolicy := downloads.FromContext(ctx)
	run := func(attempt context.Context, source string) error {
		env := m.sdkEnv()
		// An explicit official value also overrides Java's sdk.test.base.url
		// property; clearing the inherited env alone would not do that.
		if tool == "sdkmanager" && hasPolicy {
			env = append(env, "SDK_TEST_BASE_URL="+source)
		}
		output = &boundedOutput{limit: 4 << 20}
		return runner.RunSDK(attempt, binary, args, env, input, &sdkOutput{buffer: output, progress: progress, stage: stage})
	}
	var err error
	if tool == "sdkmanager" && hasPolicy && policy.Mode == downloads.Mirror {
		if progress != nil {
			progress(SDKProgress{Stage: stage + "（国内镜像源）"})
		}
		budget := 90 * time.Second
		for _, arg := range args {
			if arg == "--list" {
				budget = 12 * time.Second
			}
		}
		attempt, stop := context.WithTimeout(ctx, budget)
		err = run(attempt, downloads.AndroidMirror)
		stop()
		text := strings.ToLower(string(output.Bytes()))
		catalogFailed := strings.Contains(text, "failed to") || strings.Contains(text, "could not fetch") || strings.Contains(text, "sslhandshakeexception") || strings.Contains(text, "failed to find")
		for _, arg := range args {
			if arg == "--list" {
				compatible := false
				for _, image := range parseSDKImages(output.Bytes(), m.SDKStatus().ABI) {
					compatible = compatible || image.Compatible
				}
				catalogFailed = catalogFailed || !compatible
			}
		}
		if (err != nil || catalogFailed) && ctx.Err() == nil {
			if progress != nil {
				progress(SDKProgress{Stage: "国内镜像缺失或不可用，回退官方源", Log: diagnostic(output.Bytes())})
			}
			err = run(ctx, downloads.AndroidOfficial)
		}
	} else {
		err = run(ctx, downloads.AndroidOfficial)
	}
	if progress != nil {
		progress(SDKProgress{Stage: stage, Log: diagnostic(output.Bytes())})
	}
	if err != nil {
		return output.Bytes(), commandFailure(stage, output.Bytes(), err)
	}

	return output.Bytes(), nil
}

var imagePattern = regexp.MustCompile(`^system-images;android-([0-9]{2}(?:\.[0-9]+)?)(?:-ext[0-9]+)?;(default|google_apis(?:_[a-z0-9]+)*|aosp_atd);(arm64-v8a|x86_64)$`)

func parseImage(id, name, version string, installed bool, abi string) (SystemImage, bool) {
	parts := imagePattern.FindStringSubmatch(id)
	if parts == nil {
		return SystemImage{}, false
	}
	api, _ := strconv.Atoi(strings.Split(parts[1], ".")[0])
	return SystemImage{ID: id, Name: name, Version: version, API: api, APIVersion: strings.TrimPrefix(strings.Split(id, ";")[1], "android-"), Variant: parts[2], ABI: parts[3], Installed: installed, Compatible: parts[3] == abi}, true
}
func (m *Manager) installedImages() map[string]SystemImage {
	result := map[string]SystemImage{}
	paths, _ := filepath.Glob(filepath.Join(m.sdkRoot(), "system-images", "*", "*", "*", "source.properties"))
	for _, p := range paths {
		if info, err := os.Stat(filepath.Join(filepath.Dir(p), "system.img")); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info, err := os.Stat(filepath.Join(filepath.Dir(p), "package.xml")); err != nil || !info.Mode().IsRegular() {
			continue
		}
		rel, _ := filepath.Rel(m.sdkRoot(), filepath.Dir(p))
		id := strings.ReplaceAll(filepath.ToSlash(rel), "/", ";")
		data, e := os.ReadFile(p)
		if e != nil {
			continue
		}
		version, name := "", ""
		for _, line := range strings.Split(string(data), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "Pkg.Revision":
				version = strings.TrimSpace(v)
			case "Pkg.Desc":
				name = strings.TrimSpace(v)
			}
		}
		if image, ok := parseImage(id, name, version, true, m.SDKStatus().ABI); ok {
			result[id] = image
		}
	}
	return result
}
func (m *Manager) Images(parent context.Context, remote bool) ([]SystemImage, error) {
	var policyErr error
	parent, policyErr = m.downloadContext(parent)
	if policyErr != nil {
		return nil, policyErr
	}

	ctx, cancel := m.operationContext(parent, 75*time.Second)
	defer cancel()
	images := m.installedImages()
	if remote {
		if err := m.loadRemoteImages(ctx, images); err != nil {
			return nil, err
		}
	}

	result := make([]SystemImage, 0, len(images))
	for _, v := range images {
		result = append(result, v)
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.Installed != b.Installed {
			return a.Installed
		}
		if a.Compatible != b.Compatible {
			return a.Compatible
		}
		if ta, tb := imageSuitabilityTier(a), imageSuitabilityTier(b); ta != tb {
			return ta < tb
		}
		if a.API != b.API {
			return a.API > b.API
		}
		if (a.Variant == "google_apis") != (b.Variant == "google_apis") {
			return a.Variant == "google_apis"
		}
		return a.ID < b.ID
	})
	return result, nil
}

// imageSuitabilityTier ranks images that support both `adb root` and automatic
// system CA bind-mounting (API 26–33 standard 4KB AOSP / Google APIs) ahead of
// newer APEX-CA releases, experimental 16KB page-size kernels, and Play Store
// production builds that refuse `adb root`.
func imageSuitabilityTier(image SystemImage) int {
	if strings.Contains(image.Variant, "playstore") {
		return 4
	}
	if strings.Contains(image.Variant, "ps16k") {
		return 3
	}
	standard := image.Variant == "google_apis" || image.Variant == "default"
	if standard && image.API >= 26 && image.API <= 33 {
		return 0
	}
	if standard {
		return 1
	}
	return 2
}

func ValidateSDKOperation(op SDKOperation) error {
	switch op.Action {
	case "install_tools":
		if !op.AcceptLicenses {
			return failure(400, "请先阅读并同意 Android SDK 许可协议")
		}
	case "install_image":
		if !op.AcceptLicenses {
			return failure(400, "请先阅读并同意所选镜像的许可协议")
		}
		if !imagePattern.MatchString(op.Image) {
			return failure(400, "不支持的系统镜像 ID")
		}
	case "create", "rename", "delete":
		if !avdPattern.MatchString(op.Name) {
			return failure(400, "AVD 名称只允许 1–64 位字母、数字、下划线、点和短横线，且不能以短横线或点开头")
		}
		if op.Action == "create" && !imagePattern.MatchString(op.Image) {
			return failure(400, "请选择已安装的系统镜像")
		}
		if op.Action == "rename" && (!avdPattern.MatchString(op.NewName) || strings.EqualFold(op.Name, op.NewName)) {
			return failure(400, "请输入不同的新 AVD 名称")
		}
	default:
		return failure(400, "未知模拟器操作")
	}
	return nil
}
func (m *Manager) RunSDKOperation(parent context.Context, op SDKOperation, progress ProgressFunc) error {
	var policyErr error
	parent, policyErr = m.downloadContext(parent)
	if policyErr != nil {
		return policyErr
	}

	if err := ValidateSDKOperation(op); err != nil {
		return err
	}
	ctx, cancel := m.operationContext(parent, 45*time.Minute)
	defer cancel()
	if !m.SDKStatus().Supported {
		return failure(400, "一键安装支持 macOS ARM/Intel、Windows x64 与 Linux x86_64")
	}
	if op.Action == "install_tools" {
		return m.EnsureEmulatorEnvironment(ctx, progress)
	}
	if op.Action == "install_image" {
		image, _ := parseImage(op.Image, "", "", false, m.SDKStatus().ABI)
		if !image.Compatible {
			return failure(400, "请选择与本机 CPU 架构匹配的系统镜像")
		}
		_, err := m.sdkCommand(ctx, "sdkmanager", []string{"--sdk_root=" + m.sdkRoot(), "--channel=0", op.Image}, strings.Repeat("y\n", 100), progress, "下载并安装系统镜像")
		if err == nil {
			if _, ok := m.installedImages()[op.Image]; !ok {
				return failure(502, "安装命令结束，但未找到完整的系统镜像")
			}
		}
		return err
	}
	return m.mutateAVD(ctx, op, progress)
}

func (m *Manager) mutateAVD(ctx context.Context, op SDKOperation, progress ProgressFunc) error {
	release, err := acquire(ctx, &m.avdLocks, "\x00manage")
	if err != nil {
		return err
	}
	defer release()
	emulator, err := m.resolve("emulator")
	if err != nil {
		return err
	}
	out, err := m.run(ctx, emulator, "-list-avds")
	if err != nil {
		return commandFailure("读取 AVD 列表", out, err)
	}
	exists, dest := false, false
	for _, n := range parseAVDNames(out) {
		exists = exists || strings.EqualFold(n, op.Name)
		dest = dest || strings.EqualFold(n, op.NewName)
	}
	if op.Action == "create" && exists {
		return failure(409, "同名 AVD 已存在，不会覆盖")
	}
	if op.Action != "create" && !exists {
		return failure(404, "本地不存在此 AVD")
	}
	if op.Action == "rename" && dest {
		return failure(409, "新名称已存在，不会覆盖")
	}
	if op.Action != "create" {
		if err = m.assertAVDStopped(ctx, op.Name); err != nil {
			return err
		}
	}
	args := []string{}
	input := ""
	stage := ""
	switch op.Action {
	case "create":
		image, ok := m.installedImages()[op.Image]
		if !ok {
			return failure(400, "请先下载所选系统镜像")
		}
		if !image.Compatible {
			return failure(400, "系统镜像与本机 CPU 架构不匹配")
		}
		args = []string{"create", "avd", "-n", op.Name, "-k", op.Image}
		input = "no\n"
		stage = "创建 AVD"
	case "rename":
		args = []string{"move", "avd", "-n", op.Name, "-r", op.NewName}
		stage = "重命名 AVD"
	case "delete":
		args = []string{"delete", "avd", "-n", op.Name}
		stage = "删除 AVD"
	}
	_, err = m.sdkCommand(ctx, "avdmanager", args, input, progress, stage)
	if err == nil {
		out, checkErr := m.run(ctx, emulator, "-list-avds")
		if checkErr != nil {
			return commandFailure("核验 AVD 操作结果", out, checkErr)
		}
		oldExists, newExists := false, false
		for _, n := range parseAVDNames(out) {
			oldExists = oldExists || strings.EqualFold(n, op.Name)
			newExists = newExists || strings.EqualFold(n, op.NewName)
		}
		if (op.Action == "create" && !oldExists) || (op.Action == "delete" && oldExists) || (op.Action == "rename" && (oldExists || !newExists)) {
			return failure(502, "AVD 管理命令结束，但实际列表与预期不符；请刷新核对本机状态")
		}
		m.mu.Lock()
		delete(m.launches, op.Name)
		m.mu.Unlock()
	}
	return err
}
func (m *Manager) assertAVDStopped(ctx context.Context, name string) error {
	m.mu.Lock()
	launching := m.launches[name].Launching
	m.mu.Unlock()
	if launching {
		return failure(409, "AVD 正在启动，请关闭后再修改")
	}
	adb, err := m.resolve("adb")
	if err != nil {
		return err
	}
	out, err := m.run(ctx, adb, "devices", "-l")
	if err != nil {
		return commandFailure("核验 AVD 运行状态", out, err)
	}
	for _, d := range parseDevices(out) {
		if !strings.HasPrefix(d.Serial, "emulator-") {
			continue
		}
		if d.State != "online" {
			return failure(409, "存在状态未知的模拟器，请先关闭或恢复连接后再修改 AVD")
		}
		n := m.avdName(ctx, adb, d.Serial)
		if n == "" {
			return failure(409, "无法识别正在运行的模拟器，请先关闭后再修改 AVD")
		}
		if strings.EqualFold(n, name) {
			return failure(409, "请先关闭该模拟器，再重命名或删除")
		}
	}
	// ADB may disappear during boot/shutdown. Emulator locks provide a second check.
	home, _ := os.UserHomeDir()
	avdHome := os.Getenv("ANDROID_AVD_HOME")
	if avdHome == "" {
		userHome := os.Getenv("ANDROID_USER_HOME")
		if userHome == "" {
			userHome = filepath.Join(home, ".android")
		}
		avdHome = filepath.Join(userHome, "avd")
	}
	path := filepath.Join(avdHome, name+".avd")
	if data, e := os.ReadFile(filepath.Join(avdHome, name+".ini")); e == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if p, ok := strings.CutPrefix(line, "path="); ok && filepath.IsAbs(strings.TrimSpace(p)) {
				path = strings.TrimSpace(p)
			}
		}
	}
	locks, e := filepath.Glob(filepath.Join(path, "*.lock"))
	if e != nil {
		return e
	}
	if len(locks) > 0 {
		return failure(409, "AVD 仍有运行锁，请先关闭模拟器；异常退出后请核实并清理残留锁")
	}
	return nil
}
