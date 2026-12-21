package platform

import (
	"baiz/internal/host"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
)

const maxCustomToolPaths = 32

type ToolPathsSettings struct {
	Directories []string `json:"directories"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

var customToolPathsStore atomic.Value

// SetCustomToolPaths updates the active process-level custom tool directories
// consulted by toolchain detection and agent shell PATH construction.
func SetCustomToolPaths(dirs []string) {
	cleaned := make([]string, 0, len(dirs))
	seen := map[string]bool{}
	for _, raw := range dirs {
		dir := normalizeToolPathInput(raw)
		if dir == "" {
			continue
		}
		key := toolPathKey(dir)
		if seen[key] {
			continue
		}
		seen[key] = true
		cleaned = append(cleaned, dir)
	}
	customToolPathsStore.Store(cleaned)
}

func CustomToolPaths() []string {
	dirs, _ := customToolPathsStore.Load().([]string)
	if len(dirs) == 0 {
		return nil
	}
	out := make([]string, len(dirs))
	copy(out, dirs)
	return out
}

func normalizeToolPathInput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && ((trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') || (trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'')) {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if trimmed == "" {
		return ""
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if trimmed == "~" {
				trimmed = home
			} else {
				trimmed = filepath.Join(home, trimmed[2:])
			}
		}
	}
	return filepath.Clean(trimmed)
}

func toolPathKey(dir string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(dir)
	}
	return dir
}

func validateCustomToolDirs(dirs []string) ([]string, error) {
	if len(dirs) > maxCustomToolPaths {
		return nil, bad("自定义工具目录最多支持 32 个")
	}
	out := make([]string, 0, len(dirs))
	seen := map[string]bool{}
	for _, raw := range dirs {
		if strings.ContainsAny(raw, "\x00\r\n") {
			return nil, bad("目录路径包含非法字符")
		}
		dir := normalizeToolPathInput(raw)
		if dir == "" {
			continue
		}
		if !filepath.IsAbs(dir) {
			return nil, bad("请输入绝对路径（例如 /opt/tools 或 D:\\Tools）：" + raw)
		}
		info, err := os.Stat(dir)
		if os.IsNotExist(err) {
			return nil, bad("目录不存在：" + dir)
		}
		if err != nil {
			return nil, bad("无法访问目录：" + dir)
		}
		if !info.IsDir() {
			return nil, bad("该路径不是文件夹：" + dir)
		}
		key := toolPathKey(dir)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, dir)
	}
	return out, nil
}

func (s *Store) ToolPathsSettings() (ToolPathsSettings, error) {
	out := ToolPathsSettings{Directories: []string{}}
	if s == nil {
		return out, nil
	}
	err := s.transaction(func(tx *sql.Tx) error {
		v, err := get[ToolPathsSettings](tx, "system_settings", "tool-paths")
		if err == errNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if v.Directories == nil {
			v.Directories = []string{}
		}
		out = v
		return nil
	})
	return out, err
}

func (s *Store) SetToolPaths(dirs []string) (ToolPathsSettings, error) {
	cleaned, err := validateCustomToolDirs(dirs)
	if err != nil {
		return ToolPathsSettings{}, err
	}
	v := ToolPathsSettings{Directories: cleaned, UpdatedAt: now()}
	err = s.transaction(func(tx *sql.Tx) error {
		return save(tx, "system_settings", "tool-paths", v)
	})
	return v, err
}

// expandedToolDirs scans each custom root and up to 2 shallow levels (root,
// root/bin, root/<child>, root/<child>/bin) so users can add one parent folder
// such as D:\Tools or /opt/tools and have jadx/apktool/Android SDK/JDK auto-discovered.
type expandedToolSearch struct {
	binDirs   []string
	sdkRoots  []string
	javaHomes []string
}

func skipShallowScanDir(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "node_modules", "__pycache__", "$recycle.bin", "system volume information", "windows", "system32":
		return true
	}
	return false
}

func looksLikeAndroidSDK(dir string) bool {
	for _, sub := range []string{"build-tools", "platform-tools", "cmdline-tools"} {
		if info, err := os.Stat(filepath.Join(dir, sub)); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func looksLikeJavaHome(dir string) bool {
	return host.FindExecutable(filepath.Join(dir, "bin"), "java") != ""
}

func expandCustomToolPaths(roots []string) expandedToolSearch {
	var res expandedToolSearch
	seenBin := map[string]bool{}
	seenSDK := map[string]bool{}
	seenJava := map[string]bool{}
	addBin := func(dir string) {
		if dir == "" {
			return
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			return
		}
		key := toolPathKey(dir)
		if seenBin[key] {
			return
		}
		seenBin[key] = true
		res.binDirs = append(res.binDirs, dir)
	}
	inspectDir := func(dir string) {
		addBin(dir)
		addBin(filepath.Join(dir, "bin"))
		if looksLikeAndroidSDK(dir) {
			key := toolPathKey(dir)
			if !seenSDK[key] {
				seenSDK[key] = true
				res.sdkRoots = append(res.sdkRoots, dir)
			}
		}
		if looksLikeJavaHome(dir) {
			key := toolPathKey(dir)
			if !seenJava[key] {
				seenJava[key] = true
				res.javaHomes = append(res.javaHomes, dir)
			}
		}
	}
	for _, root := range roots {
		root = normalizeToolPathInput(root)
		if root == "" {
			continue
		}
		inspectDir(root)
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() && !skipShallowScanDir(entry.Name()) {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		const maxChildrenPerRoot = 120
		if len(names) > maxChildrenPerRoot {
			names = names[:maxChildrenPerRoot]
		}
		for _, name := range names {
			child := filepath.Join(root, name)
			inspectDir(child)
			// One extra check for nested Android/Sdk (e.g. root/Android/Sdk).
			if strings.EqualFold(name, "android") {
				sdk := filepath.Join(child, "Sdk")
				if looksLikeAndroidSDK(sdk) {
					inspectDir(sdk)
				}
				sdkLower := filepath.Join(child, "sdk")
				if sdkLower != sdk && looksLikeAndroidSDK(sdkLower) {
					inspectDir(sdkLower)
				}
			}
		}
	}
	return res
}

// commonHostToolDirs lists standard per-OS user/package-manager tool bin folders
// that GUI-launched desktop apps often miss from their inherited PATH.
func commonHostToolDirs() []string {
	home, _ := os.UserHomeDir()
	candidates := []string{}
	switch runtime.GOOS {
	case "darwin":
		candidates = append(candidates, "/opt/homebrew/bin", "/usr/local/bin", "/opt/homebrew/opt/openjdk/bin")
		if home != "" {
			candidates = append(candidates,
				filepath.Join(home, "go", "bin"),
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, "bin"),
			)
		}
	case "windows":
		if scoop := strings.TrimSpace(os.Getenv("SCOOP")); scoop != "" {
			candidates = append(candidates, filepath.Join(scoop, "shims"))
		}
		if home != "" {
			candidates = append(candidates,
				filepath.Join(home, "scoop", "shims"),
				filepath.Join(home, "go", "bin"),
				filepath.Join(home, ".local", "bin"),
			)
		}
		if gopath := strings.TrimSpace(os.Getenv("GOPATH")); gopath != "" {
			candidates = append(candidates, filepath.Join(gopath, "bin"))
		}
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			candidates = append(candidates, filepath.Join(localAppData, "Programs", "jadx", "bin"))
		}
		if choco := strings.TrimSpace(os.Getenv("ChocolateyInstall")); choco != "" {
			candidates = append(candidates, filepath.Join(choco, "bin"))
		}
		candidates = append(candidates, `C:\ProgramData\chocolatey\bin`)
	default:
		candidates = append(candidates, "/usr/local/bin")
		if home != "" {
			candidates = append(candidates,
				filepath.Join(home, "go", "bin"),
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, "bin"),
			)
		}
	}
	existing := make([]string, 0, len(candidates))
	seen := map[string]bool{}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		key := toolPathKey(dir)
		if seen[key] {
			continue
		}
		seen[key] = true
		existing = append(existing, dir)
	}
	return existing
}

func (rt *RuntimeIntegration) registerToolPathRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/runtime/tool-paths", func(w http.ResponseWriter, r *http.Request) {
		v, err := rt.store.ToolPathsSettings()
		respond(w, 200, v, err)
	})
	mux.HandleFunc("PUT /api/runtime/tool-paths", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Directories []string `json:"directories"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		saved, err := rt.store.SetToolPaths(body.Directories)
		if err != nil {
			respond(w, 200, nil, err)
			return
		}
		SetCustomToolPaths(saved.Directories)
		tc := rt.refreshToolchain()
		status, err := RuntimeDefaultsStatus(rt.store, tc)
		if err != nil {
			respond(w, 500, nil, err)
			return
		}
		reply(w, 200, map[string]any{"settings": saved, "status": status})
	})
	mux.HandleFunc("POST /api/runtime/tools-directory/add-to-path", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		res, err := rt.addToolchainToUserPath(r.Context())
		respond(w, 200, res, err)
	})
}
