package platform

import (
	"baiz/internal/host"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var (
	managedToolsRoot       atomic.Value
	androidSDKRootOverride atomic.Value
)

// SetManagedToolsRoot points tool discovery at the per-workspace directory
// where Baiz installs host tools. It is set when a runtime integration opens.
func SetManagedToolsRoot(root string) {
	root = strings.TrimSpace(root)
	if root == "" {
		managedToolsRoot.Store("")
		return
	}
	managedToolsRoot.Store(filepath.Clean(root))
}

func ManagedToolsRoot() string {
	root, _ := managedToolsRoot.Load().(string)
	return root
}

// SetAndroidSDKRoot lets tool discovery follow the --android-sdk-root flag
// instead of only consulting environment variables and default locations.
func SetAndroidSDKRoot(root string) {
	androidSDKRootOverride.Store(strings.TrimSpace(root))
}

func managedToolBin() string {
	root := ManagedToolsRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, "bin")
}

// toolSearchPath puts Baiz-managed tools, Android SDK tool directories,
// user-configured custom tool directories, and common host tool directories on
// the agent PATH so shell commands resolve the same executables as detection.
func toolSearchPath() string {
	parts := []string{}
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		key := toolPathKey(filepath.Clean(dir))
		if seen[key] {
			return
		}
		seen[key] = true
		parts = append(parts, dir)
	}
	if bin := managedFridaBin(); bin != "" {
		add(bin)
	}
	if binary := managedUV(); binary != "" {
		add(filepath.Dir(binary))
	}
	if bin := managedToolBin(); bin != "" {
		add(bin)
	}
	for _, root := range androidSDKRoots() {
		if root == "" {
			continue
		}
		for _, name := range []string{"platform-tools", "emulator"} {
			dir := filepath.Join(root, name)
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				add(dir)
			}
		}
	}
	if buildDirs := androidBuildToolDirs(); len(buildDirs) > 0 {
		add(buildDirs[0])
	}
	if apkanalyzer := findApkanalyzer(); apkanalyzer != "" {
		add(filepath.Dir(apkanalyzer))
	}
	for _, dir := range expandCustomToolPaths(CustomToolPaths()).binDirs {
		add(dir)
	}
	if path := os.Getenv("PATH"); path != "" {
		for _, item := range filepath.SplitList(path) {
			add(item)
		}
	}
	for _, dir := range commonHostToolDirs() {
		add(dir)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

func androidSDKRoots() []string {
	roots := []string{}
	if override, _ := androidSDKRootOverride.Load().(string); override != "" {
		roots = append(roots, override)
	}
	if custom := expandCustomToolPaths(CustomToolPaths()).sdkRoots; len(custom) > 0 {
		roots = append(roots, custom...)
	}
	return append(roots, host.AndroidSDKRoots()...)
}

type ToolStatus struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path,omitempty"`
	Available  bool   `json:"available"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

// Toolchain is a startup snapshot of the local reverse-engineering tools.
// It reports CLI readiness and repairs an invalid JAVA_HOME for child
// processes; host environment is never forwarded wholesale.
type Toolchain struct {
	JavaHome string       `json:"java_home,omitempty"`
	UV       string       `json:"uv,omitempty"`
	Tools    []ToolStatus `json:"tools"`
}

func (t Toolchain) JadxCLIPath() string {
	for _, tool := range t.Tools {
		if tool.ID == "jadx" && tool.Available {
			return tool.Path
		}
	}
	return ""
}
func (t Toolchain) JadxCLIReady() bool { return t.JavaHome != "" && t.JadxCLIPath() != "" }

func DetectToolchain() Toolchain {
	tc := Toolchain{JavaHome: detectJavaHome()}
	tc.UV = detectUV()
	tc.Tools = detectCLITools(tc.JavaHome)
	return tc
}

func executableFile(path string) bool { return host.Executable(path) }
func commandOutput(timeout time.Duration, name string, args ...string) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, _ := host.CombinedOutput(exec.CommandContext(ctx, name, args...))
	return out
}

func detectJavaHome() string {
	var candidates []string
	if v := strings.TrimSpace(os.Getenv("JAVA_HOME")); v != "" {
		candidates = append(candidates, v)
	}
	if custom := expandCustomToolPaths(CustomToolPaths()).javaHomes; len(custom) > 0 {
		candidates = append(candidates, custom...)
	}
	for _, line := range strings.Split(string(commandOutput(5*time.Second, "java", "-XshowSettings:properties", "-version")), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "java.home = ") {
			candidates = append(candidates, strings.TrimSpace(strings.TrimPrefix(line, "java.home = ")))
		}
	}
	if v := strings.TrimSpace(string(commandOutput(5*time.Second, "/usr/libexec/java_home"))); v != "" && !strings.ContainsAny(v, "\n") {
		candidates = append(candidates, v)
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates,
			"/opt/homebrew/opt/openjdk",
			"/usr/local/opt/openjdk",
			"/Applications/Android Studio.app/Contents/jbr/Contents/Home",
		)
	}
	if runtime.GOOS == "windows" {
		candidates = append(candidates, windowsJDKCandidates()...)
	}
	return firstJavaHome(candidates)
}

func windowsJDKCandidates() []string {
	roots := []string{}
	for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		roots = append(roots, filepath.Join(base, "Android", "Android Studio", "jbr"))
		for _, vendor := range []string{"Java", "Eclipse Adoptium", "Microsoft", "Zulu", "BellSoft"} {
			vendorDir := filepath.Join(base, vendor)
			entries, err := os.ReadDir(vendorDir)
			if err != nil {
				continue
			}
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				if entry.IsDir() {
					names = append(names, entry.Name())
				}
			}
			sort.Sort(sort.Reverse(sort.StringSlice(names)))
			for _, name := range names {
				roots = append(roots, filepath.Join(vendorDir, name))
			}
		}
	}
	return roots
}

func firstJavaHome(candidates []string) string {
	for _, candidate := range candidates {
		home := filepath.Clean(candidate)
		if home != "." && host.FindExecutable(filepath.Join(home, "bin"), "java") != "" {
			return home
		}
	}
	return ""
}

func detectUV() string {
	if path := managedUV(); path != "" {
		return path
	}
	if path, e := exec.LookPath("uv"); e == nil {
		return path
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return ""
	}
	path := host.FindExecutable(filepath.Join(home, ".local", "bin"), "uv")
	if executableFile(path) {
		return path
	}
	return ""
}

// withJAVAHome puts a validated JDK first on PATH. An invalid host JAVA_HOME
// is replaced rather than forwarded.
func withJAVAHome(env []string, javaHome string) []string {
	if javaHome == "" {
		return env
	}
	bin := filepath.Join(javaHome, "bin")
	out := make([]string, 0, len(env)+1)
	pathSeen := false
	for _, item := range env {
		if strings.HasPrefix(item, "PATH=") {
			out = append(out, "PATH="+bin+string(os.PathListSeparator)+strings.TrimPrefix(item, "PATH="))
			pathSeen = true
			continue
		}
		if strings.HasPrefix(item, "JAVA_HOME=") {
			continue
		}
		out = append(out, item)
	}
	if !pathSeen {
		out = append(out, "PATH="+bin)
	}
	return append(out, "JAVA_HOME="+javaHome)
}

func detectCLITools(javaHome string) []ToolStatus {
	tools := []ToolStatus{
		{ID: "jadx", Name: "jadx"},
		{ID: "apktool", Name: "apktool"},
		{ID: "dexdump", Name: "dexdump"}, {ID: "strings", Name: "strings"},
		{ID: "frida", Name: "frida"},
		{ID: "sqlmap", Name: "sqlmap"},
		{ID: "nuclei", Name: "nuclei"},
		{ID: "adb", Name: "adb"},
		{ID: "aapt", Name: "aapt"}, {ID: "aapt2", Name: "aapt2"}, {ID: "apksigner", Name: "apksigner"}, {ID: "apkanalyzer", Name: "apkanalyzer"},
	}
	managed := managedToolBin()
	customBins := expandCustomToolPaths(CustomToolPaths()).binDirs
	commonBins := commonHostToolDirs()
	findInDirs := func(dirs []string, name string) string {
		for _, dir := range dirs {
			if candidate := host.FindExecutable(dir, name); candidate != "" {
				return candidate
			}
		}
		return ""
	}
	for i := range tools {
		if tools[i].ID == "frida" {
			if bin := managedFridaBin(); bin != "" {
				if path := host.FindExecutable(bin, "frida"); path != "" && host.FindExecutable(bin, "frida-ps") != "" {
					tools[i].Path, tools[i].Available = path, true
					continue
				}
			}
		}
		if managed != "" {
			if candidate := host.FindExecutable(managed, tools[i].ID); candidate != "" {
				tools[i].Path, tools[i].Available = candidate, true
				continue
			}
		}
		switch tools[i].ID {
		case "aapt", "aapt2", "apksigner", "dexdump":
			if candidate := findAndroidBuildTool(tools[i].ID); candidate != "" {
				tools[i].Path, tools[i].Available = candidate, true
				continue
			}
		case "adb":
			if candidate := findAndroidPlatformTool("adb"); candidate != "" {
				tools[i].Path, tools[i].Available = candidate, true
				continue
			}
		case "apkanalyzer":
			if candidate := findApkanalyzer(); candidate != "" {
				tools[i].Path, tools[i].Available = candidate, true
				continue
			}
		}
		if candidate := findInDirs(customBins, tools[i].ID); candidate != "" {
			tools[i].Path, tools[i].Available = candidate, true
			continue
		}
		if path, e := exec.LookPath(tools[i].ID); e == nil {
			if absolute, e := filepath.Abs(path); e == nil {
				path = absolute
			}
			tools[i].Path, tools[i].Available = path, true
			continue
		}
		if candidate := findInDirs(commonBins, tools[i].ID); candidate != "" {
			tools[i].Path, tools[i].Available = candidate, true
		}
	}
	for i := range tools {
		if tools[i].ID == "frida" && tools[i].Available && host.FindExecutable(filepath.Dir(tools[i].Path), "frida-ps") == "" {
			tools[i].Available = false
		}
	}
	java := ToolStatus{ID: "java", Name: "java"}
	if javaHome != "" {
		java.Path, java.Available = host.FindExecutable(filepath.Join(javaHome, "bin"), "java"), true
	} else if path, e := exec.LookPath("java"); e == nil {
		if absolute, e := filepath.Abs(path); e == nil {
			path = absolute
		}
		java.Path, java.Available = path, true
	}
	return append(tools, java)
}

func androidBuildToolDirs() []string {
	dirs := []string{}
	for _, root := range androidSDKRoots() {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, "build-tools"))
		if err != nil {
			continue
		}
		versions := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() {
				versions = append(versions, entry.Name())
			}
		}
		sort.Slice(versions, func(i, j int) bool {
			a, b := strings.Split(versions[i], "."), strings.Split(versions[j], ".")
			for k := 0; k < min(len(a), len(b)); k++ {
				x, _ := strconv.Atoi(a[k])
				y, _ := strconv.Atoi(b[k])
				if x != y {
					return x > y
				}
			}
			return versions[i] > versions[j]
		})
		for _, version := range versions {
			dirs = append(dirs, filepath.Join(root, "build-tools", version))
		}
	}
	return dirs
}

// findAndroidBuildTool scans every installed build-tools version, not only the
// newest aapt2 directory, so mixed installs keep dexdump usable.
func findAndroidBuildTool(name string) string {
	for _, dir := range androidBuildToolDirs() {
		if path := host.FindExecutable(dir, name); path != "" {
			return path
		}
	}
	return ""
}

// findAndroidPlatformTool locates ADB inside an installed SDK so detection
// does not require platform-tools to be on the host PATH.
func findAndroidPlatformTool(name string) string {
	for _, root := range androidSDKRoots() {
		if root == "" {
			continue
		}
		if path := host.FindExecutable(filepath.Join(root, "platform-tools"), name); path != "" {
			return path
		}
	}
	return ""
}

func findApkanalyzer() string {
	for _, root := range androidSDKRoots() {
		if root == "" {
			continue
		}
		dirs := []string{filepath.Join(root, "cmdline-tools", "latest", "bin")}
		entries, err := os.ReadDir(filepath.Join(root, "cmdline-tools"))
		if err == nil {
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				if entry.IsDir() && entry.Name() != "latest" {
					names = append(names, entry.Name())
				}
			}
			sort.Sort(sort.Reverse(sort.StringSlice(names)))
			for _, name := range names {
				dirs = append(dirs, filepath.Join(root, "cmdline-tools", name, "bin"))
			}
		}
		for _, dir := range dirs {
			if path := host.FindExecutable(dir, "apkanalyzer"); path != "" {
				return path
			}
		}
	}
	return ""
}

func detectAndroidTools() (string, string) {
	candidates := androidSDKRoots()
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, filepath.Join(home, "Library", "Android", "sdk"))
	}
	candidates = append(candidates, filepath.Join(home, "Android", "Sdk"))
	for _, root := range candidates {
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			continue
		}
		entries, _ := os.ReadDir(filepath.Join(root, "build-tools"))
		versions := []string{}
		for _, entry := range entries {
			if entry.IsDir() && host.FindExecutable(filepath.Join(root, "build-tools", entry.Name()), "aapt2") != "" {
				versions = append(versions, entry.Name())
			}
		}
		sort.Slice(versions, func(i, j int) bool {
			a, b := strings.Split(versions[i], "."), strings.Split(versions[j], ".")
			for k := 0; k < min(len(a), len(b)); k++ {
				x, _ := strconv.Atoi(a[k])
				y, _ := strconv.Atoi(b[k])
				if x != y {
					return x > y
				}
			}
			return versions[i] > versions[j]
		})
		if len(versions) > 0 {
			return root, filepath.Join(root, "build-tools", versions[0])
		}
		return root, ""
	}
	return "", ""
}
