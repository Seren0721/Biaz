package platform

import (
	"baiz/internal/host"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	unixPathBlockStart = "# >>> Baiz toolchain PATH >>>"
	unixPathBlockEnd   = "# <<< Baiz toolchain PATH <<<"
)

type UserPathUpdateResult struct {
	Target         string   `json:"target"`
	Added          []string `json:"added"`
	AlreadyPresent []string `json:"already_present,omitempty"`
	Message        string   `json:"message"`
}

func (rt *RuntimeIntegration) collectUserPathDirs() []string {
	dirs := []string{}
	seen := map[string]bool{}
	add := func(dir string, createIfMissing bool) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		if isSystemStandardPathDir(dir) {
			return
		}
		info, err := os.Stat(dir)
		if os.IsNotExist(err) && createIfMissing {
			if mkErr := os.MkdirAll(dir, 0755); mkErr == nil {
				info, err = os.Stat(dir)
			}
		}
		if err != nil || !info.IsDir() {
			return
		}
		key := toolPathKey(dir)
		if seen[key] {
			return
		}
		seen[key] = true
		dirs = append(dirs, dir)
	}

	if bin := managedFridaBin(); bin != "" {
		add(bin, false)
	}
	if bin := managedToolBin(); bin != "" {
		add(bin, true)
	}
	for _, root := range androidSDKRoots() {
		if root == "" {
			continue
		}
		add(filepath.Join(root, "platform-tools"), false)
		add(filepath.Join(root, "emulator"), false)
	}
	if buildDirs := androidBuildToolDirs(); len(buildDirs) > 0 {
		add(buildDirs[0], false)
	}
	if apkanalyzer := findApkanalyzer(); apkanalyzer != "" {
		add(filepath.Dir(apkanalyzer), false)
	}
	// Include directories of any detected tools (including tools inside custom
	// directories or common package-manager directories not yet on PATH).
	for _, tool := range rt.Toolchain().Tools {
		if tool.Available && tool.Path != "" {
			add(filepath.Dir(tool.Path), false)
		}
	}
	for _, custom := range CustomToolPaths() {
		add(custom, false)
	}
	return dirs
}

func isSystemStandardPathDir(dir string) bool {
	if runtime.GOOS == "windows" {
		lower := strings.ToLower(filepath.Clean(dir))
		winDir := strings.ToLower(strings.TrimSpace(os.Getenv("SystemRoot")))
		if winDir == "" {
			winDir = `c:\windows`
		}
		return lower == winDir || lower == winDir+`\system32`
	}
	switch filepath.Clean(dir) {
	case "/usr/bin", "/bin", "/usr/sbin", "/sbin":
		return true
	}
	return false
}

func (rt *RuntimeIntegration) addToolchainToUserPath(ctx context.Context) (UserPathUpdateResult, error) {
	dirs := rt.collectUserPathDirs()
	if len(dirs) == 0 {
		return UserPathUpdateResult{}, bad("尚未找到可加入 PATH 的工具目录，请先一键安装工具或添加自定义目录")
	}
	if rt.userPathWriter != nil {
		return rt.userPathWriter(ctx, dirs)
	}
	if runtime.GOOS == "windows" {
		return addDirsToWindowsUserPath(ctx, dirs)
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return UserPathUpdateResult{}, fmt.Errorf("无法定位当前用户主目录：%w", err)
	}
	return addDirsToUnixProfile(home, os.Getenv("SHELL"), runtime.GOOS, dirs)
}

func resolveUnixProfile(home, shellEnv, goos string) string {
	shell := strings.ToLower(filepath.Base(strings.TrimSpace(shellEnv)))
	switch shell {
	case "zsh":
		return filepath.Join(home, ".zshrc")
	case "bash":
		if goos == "darwin" {
			bp := filepath.Join(home, ".bash_profile")
			if _, err := os.Stat(bp); err == nil {
				return bp
			}
		}
		return filepath.Join(home, ".bashrc")
	default:
		if goos == "darwin" {
			return filepath.Join(home, ".zshrc")
		}
		return filepath.Join(home, ".profile")
	}
}

func formatUnixPathExport(dirs []string) (string, error) {
	escaped := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if strings.ContainsAny(dir, "\x00\r\n") {
			return "", fmt.Errorf("路径包含非法换行符，未写入 profile")
		}
		// Escape double quotes, backslashes, dollar signs and backticks inside "...".
		replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
		escaped = append(escaped, replacer.Replace(dir))
	}
	return fmt.Sprintf("%s\nexport PATH=\"%s:$PATH\"\n%s", unixPathBlockStart, strings.Join(escaped, ":"), unixPathBlockEnd), nil
}

func mergeUnixProfileContent(existing, block string) string {
	start := strings.Index(existing, unixPathBlockStart)
	end := strings.Index(existing, unixPathBlockEnd)
	if start >= 0 && end >= start {
		afterEnd := end + len(unixPathBlockEnd)
		prefix := existing[:start]
		suffix := existing[afterEnd:]
		return prefix + block + suffix
	}
	if existing == "" {
		return block + "\n"
	}
	if !strings.HasSuffix(existing, "\n") {
		existing += "\n"
	}
	return existing + "\n" + block + "\n"
}

func addDirsToUnixProfile(home, shellEnv, goos string, dirs []string) (UserPathUpdateResult, error) {
	profile := resolveUnixProfile(home, shellEnv, goos)
	writeTarget := profile
	// Preserve symlinked dotfiles (e.g. chezmoi/stow) by writing to the target file.
	if resolved, linkErr := filepath.EvalSymlinks(profile); linkErr == nil && resolved != "" {
		writeTarget = resolved
	}
	block, err := formatUnixPathExport(dirs)
	if err != nil {
		return UserPathUpdateResult{}, err
	}
	existing := ""
	perm := os.FileMode(0644)
	if info, statErr := os.Stat(writeTarget); statErr == nil {
		perm = info.Mode().Perm()
		raw, readErr := os.ReadFile(writeTarget)
		if readErr != nil {
			return UserPathUpdateResult{}, fmt.Errorf("读取 %s 失败：%w", writeTarget, readErr)
		}
		existing = string(raw)
	} else if !os.IsNotExist(statErr) {
		return UserPathUpdateResult{}, fmt.Errorf("检查 %s 失败：%w", writeTarget, statErr)
	}

	updated := mergeUnixProfileContent(existing, block)
	temp := writeTarget + ".baiz.tmp"
	if err := os.WriteFile(temp, []byte(updated), perm); err != nil {
		return UserPathUpdateResult{}, fmt.Errorf("写入 %s 失败：%w", writeTarget, err)
	}
	if err := os.Rename(temp, writeTarget); err != nil {
		_ = os.Remove(temp)
		return UserPathUpdateResult{}, fmt.Errorf("更新 %s 失败：%w", writeTarget, err)
	}

	displayTarget := profile
	if strings.HasPrefix(profile, home+string(os.PathSeparator)) {
		displayTarget = "~/" + strings.TrimPrefix(profile, home+string(os.PathSeparator))
	}
	return UserPathUpdateResult{
		Target:  displayTarget,
		Added:   dirs,
		Message: fmt.Sprintf("已将 %d 个工具目录写入 %s，新开终端或执行 source %s 后生效。", len(dirs), displayTarget, displayTarget),
	}, nil
}

func mergeWindowsUserPath(existing string, dirs []string) (merged string, added []string, already []string) {
	parts := []string{}
	seen := map[string]bool{}
	normalize := func(v string) string {
		v = strings.TrimSpace(v)
		v = strings.TrimRight(v, `\/`)
		return strings.ToLower(v)
	}
	for _, raw := range strings.Split(existing, ";") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key := normalize(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		parts = append(parts, trimmed)
	}
	for _, dir := range dirs {
		clean := strings.TrimSpace(dir)
		if clean == "" {
			continue
		}
		key := normalize(clean)
		if seen[key] {
			already = append(already, clean)
			continue
		}
		seen[key] = true
		parts = append(parts, clean)
		added = append(added, clean)
	}
	return strings.Join(parts, ";"), added, already
}

const windowsMergeUserPathScript = `
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$existing = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($null -eq $existing) { $existing = '' }
$seen = @{}
$parts = New-Object System.Collections.Generic.List[string]
foreach ($item in ($existing -split ';')) {
  $t = $item.Trim()
  if ($t -eq '') { continue }
  $k = $t.TrimEnd('\', '/').ToLowerInvariant()
  if (-not $seen.ContainsKey($k)) {
    $seen[$k] = $true
    $parts.Add($t)
  }
}
$added = New-Object System.Collections.Generic.List[string]
$already = New-Object System.Collections.Generic.List[string]
foreach ($item in ($env:BAIZ_ADD_PATH_DIRS -split ';')) {
  $t = $item.Trim()
  if ($t -eq '') { continue }
  $k = $t.TrimEnd('\', '/').ToLowerInvariant()
  if ($seen.ContainsKey($k)) {
    $already.Add($t)
  } else {
    $seen[$k] = $true
    $parts.Add($t)
    $added.Add($t)
  }
}
if ($added.Count -gt 0) {
  [Environment]::SetEnvironmentVariable('Path', ($parts -join ';'), 'User')
}
[pscustomobject]@{ added = @($added); already_present = @($already) } | ConvertTo-Json -Compress
`

func addDirsToWindowsUserPath(ctx context.Context, dirs []string) (UserPathUpdateResult, error) {
	ps, err := exec.LookPath("powershell")
	if err != nil {
		ps, err = exec.LookPath("pwsh")
		if err != nil {
			return UserPathUpdateResult{}, fmt.Errorf("未找到 PowerShell，无法自动修改用户环境变量 PATH")
		}
	}
	// Perform read, Unicode-safe case-insensitive merge, and write inside a single
	// PowerShell process so existing non-ASCII (e.g. Chinese) user PATH entries
	// never round-trip through a GBK/CP936 console codepage.
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, ps, "-NoProfile", "-NonInteractive", "-Command", windowsMergeUserPathScript)
	cmd.Env = append(os.Environ(), "BAIZ_ADD_PATH_DIRS="+strings.Join(dirs, ";"))
	out, err := host.CombinedOutput(cmd)
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return UserPathUpdateResult{}, fmt.Errorf("写入当前用户 PATH 失败：%s", detail)
		}
		return UserPathUpdateResult{}, fmt.Errorf("写入当前用户 PATH 失败：%w", err)
	}
	var parsed struct {
		Added          []string `json:"added"`
		AlreadyPresent []string `json:"already_present"`
	}
	raw := strings.TrimSpace(string(out))
	if idx := strings.LastIndex(raw, "{"); idx >= 0 {
		raw = raw[idx:]
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return UserPathUpdateResult{
			Target:  `HKCU\Environment\Path`,
			Added:   dirs,
			Message: fmt.Sprintf("已更新当前用户环境变量 PATH（共处理 %d 个目录），重新打开终端后生效。", len(dirs)),
		}, nil
	}
	if len(parsed.Added) == 0 {
		return UserPathUpdateResult{
			Target:         `HKCU\Environment\Path`,
			Added:          []string{},
			AlreadyPresent: parsed.AlreadyPresent,
			Message:        fmt.Sprintf("这 %d 个工具目录已在当前用户 PATH 中，无需重复写入。", len(parsed.AlreadyPresent)),
		}, nil
	}
	return UserPathUpdateResult{
		Target:         `HKCU\Environment\Path`,
		Added:          parsed.Added,
		AlreadyPresent: parsed.AlreadyPresent,
		Message:        fmt.Sprintf("已将 %d 个新目录写入当前用户环境变量 PATH，重新打开终端后生效。", len(parsed.Added)),
	}, nil
}
