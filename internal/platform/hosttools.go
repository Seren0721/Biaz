package platform

import (
	"archive/zip"
	"baiz/internal/device"
	"baiz/internal/downloads"
	"baiz/internal/host"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Host tools are installed into <workspace>/tools so a stock Windows or macOS
// machine needs no administrator rights, package manager or manual PATH edits.
// Every wrapper lands in <workspace>/tools/bin, which detection and agent
// shell commands both search first.

const (
	githubAPI      = "https://api.github.com"
	maxDownload    = int64(512 << 20)
	maxExpandedZip = int64(4 << 30)
	// Mirror attempts are abandoned quickly so a throttled proxy cannot stall
	// the whole install; the official endpoint keeps the full client budget.
	mirrorAttemptTimeout   = 20 * time.Minute
	officialAttemptTimeout = 45 * time.Minute
)

// defaultGithubMirrors accelerates GitHub downloads from mainland China.
// BAIZ_GITHUB_MIRROR overrides the comma separated prefixes; set it to "off"
// to use only official endpoints.
var defaultGithubMirrors = []string{"https://gh-proxy.org/", "https://gh-proxy.com/", "https://ghfast.top/", "https://hk.gh-proxy.org/"}

var (
	hostToolsClient = &http.Client{
		Timeout: 45 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 8 {
				return errors.New("下载重定向次数过多")
			}
			if !allowedDownloadURLContext(req.Context(), req.URL) {
				return errors.New("拒绝非官方下载地址：" + req.URL.Host)
			}
			return nil
		},
	}
	jadxAssetPattern    = regexp.MustCompile(`^jadx-[0-9][^/]*\.zip$`)
	apktoolAssetPattern = regexp.MustCompile(`^apktool_[^/]+\.jar$`)
)

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type hostToolProgress struct {
	ToolID   string
	ToolName string
	State    string // installing | installed | failed | skipped
	Stage    string
	Message  string
	Done     int64
	Total    int64
}

type hostToolSummary struct {
	Installed []string
	Failed    map[string]string
	Skipped   map[string]string
}

func newHostToolSummary() hostToolSummary {
	return hostToolSummary{Installed: []string{}, Failed: map[string]string{}, Skipped: map[string]string{}}
}

func (s *hostToolSummary) finish(id, state, reason string) {
	switch state {
	case "installed":
		s.Installed = append(s.Installed, id)
	case "skipped":
		s.Skipped[id] = reason
	default:
		s.Failed[id] = reason
	}
}

var androidHostTools = []string{"aapt", "aapt2", "apksigner", "dexdump", "apkanalyzer"}

func installableHostTool(id string) bool {
	switch id {
	case "jadx", "apktool", "sqlmap", "nuclei", "frida", "emulator":
		return true
	}
	for _, item := range androidHostTools {
		if id == item {
			return true
		}
	}
	return false
}

func allowedDownloadURL(u *url.URL) bool { return allowedDownloadURLContext(context.Background(), u) }

func allowedDownloadURLContext(ctx context.Context, u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	name := strings.ToLower(u.Hostname())
	if name == "github.com" || name == "api.github.com" || name == "codeload.github.com" {
		return true
	}
	if strings.HasSuffix(name, ".github.com") || strings.HasSuffix(name, ".githubusercontent.com") {
		return true
	}
	for _, prefix := range githubMirrorsContext(ctx) {
		if parsed, err := url.Parse(prefix); err == nil {
			host := strings.ToLower(parsed.Hostname())
			if host != "" && (name == host || strings.HasSuffix(name, "."+host)) {
				return true
			}
		}
	}
	return false
}

// githubMirrors returns the configured GitHub accelerators in priority order.
func githubMirrors() []string {
	raw, ok := os.LookupEnv("BAIZ_GITHUB_MIRROR")
	raw = strings.TrimSpace(raw)
	if ok && raw != "" {
		switch strings.ToLower(raw) {
		case "off", "official", "direct":
			return nil
		}
		mirrors := make([]string, 0, 4)
		for _, item := range strings.Split(raw, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if !strings.HasSuffix(item, "/") {
				item += "/"
			}
			mirrors = append(mirrors, item)
		}
		return mirrors
	}
	return defaultGithubMirrors
}

// A saved selection overrides the legacy environment switch, but custom
// accelerator prefixes remain usable in mirror mode.
func githubMirrorsContext(ctx context.Context) []string {
	if p, ok := downloads.FromContext(ctx); ok {
		if p.Mode == downloads.Official {
			return nil
		}
		if mirrors := githubMirrors(); len(mirrors) > 0 {
			return mirrors
		}
		return defaultGithubMirrors
	}
	return githubMirrors()
}

type downloadSource struct {
	URL    string
	Accept string
}

// githubSources prefixes a GitHub URL with every configured mirror and keeps
// the official URL as the last resort.
func githubSources(direct, accept string) []downloadSource {
	return githubSourcesContext(context.Background(), direct, accept)
}

func githubSourcesContext(ctx context.Context, direct, accept string) []downloadSource {
	mirrors := githubMirrorsContext(ctx)
	sources := make([]downloadSource, 0, len(mirrors)+1)
	for _, prefix := range mirrors {
		sources = append(sources, downloadSource{URL: prefix + direct, Accept: accept})
	}
	return append(sources, downloadSource{URL: direct, Accept: accept})
}

// assetSources mirrors the human-facing release URL while the official
// fallback stays on api.github.com, which follows the release CDN itself.
func assetSources(asset githubAsset) []downloadSource {
	return assetSourcesContext(context.Background(), asset)
}

func assetSourcesContext(ctx context.Context, asset githubAsset) []downloadSource {
	direct := asset.URL
	browser := asset.BrowserDownloadURL
	if browser == "" {
		browser = direct
	}
	if direct == "" {
		direct = browser
	}
	sources := githubSourcesContext(ctx, browser, "application/octet-stream")
	if len(sources) > 0 {
		sources[len(sources)-1].URL = direct
	}
	return sources
}

func downloadFromSources(ctx context.Context, sources []downloadSource, dest string, limit, expected int64, progress func(done, total int64)) (int64, error) {
	var lastErr error
	for index, source := range sources {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if u, err := url.Parse(source.URL); err == nil {
			stage := "下载：" + u.Host
			if index > 0 {
				stage = "下载源不可用，切换：" + u.Host
			}
			downloads.Report(ctx, stage)
		}
		timeout := mirrorAttemptTimeout
		if index == len(sources)-1 {
			timeout = officialAttemptTimeout
		}
		attempt, cancel := context.WithTimeout(ctx, timeout)
		written, err := downloadURL(attempt, source.URL, source.Accept, dest, limit, expected, progress)
		cancel()
		if err == nil {
			return written, nil
		}
		_ = os.Remove(dest)
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的下载地址")
	}
	return 0, lastErr
}

func githubLatestRelease(ctx context.Context, repo string) (githubRelease, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", githubAPI+"/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return githubRelease{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "baiz-host-tools")
	response, err := hostToolsClient.Do(request)
	if err != nil {
		return githubRelease{}, fmt.Errorf("读取 %s 版本信息失败：%w", repo, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return githubRelease{}, fmt.Errorf("读取 %s 版本信息失败：HTTP %d", repo, response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return githubRelease{}, err
	}
	var release githubRelease
	if err = json.Unmarshal(data, &release); err != nil {
		return githubRelease{}, err
	}
	if release.TagName == "" || len(release.Assets) == 0 {
		return githubRelease{}, fmt.Errorf("%s 最新版本没有可下载资产", repo)
	}
	return release, nil
}

func pickAsset(release githubRelease, match func(string) bool) (githubAsset, error) {
	for _, asset := range release.Assets {
		if asset.Size <= 0 || asset.Size > maxDownload || asset.URL == "" {
			continue
		}
		if match(asset.Name) {
			return asset, nil
		}
	}
	return githubAsset{}, fmt.Errorf("%s 没有适配本机 %s/%s 的安装包", release.TagName, runtime.GOOS, runtime.GOARCH)
}

func downloadAsset(ctx context.Context, asset githubAsset, dest string, progress func(done, total int64)) (int64, error) {
	return downloadFromSources(ctx, assetSourcesContext(ctx, asset), dest, maxDownload, asset.Size, progress)
}

func downloadURL(ctx context.Context, address, accept, dest string, limit, expected int64, progress func(done, total int64)) (int64, error) {
	u, parseErr := url.Parse(address)
	if parseErr != nil || !allowedDownloadURLContext(ctx, u) {
		return 0, errors.New("无效的工具下载地址")
	}
	request, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("User-Agent", "baiz-host-tools")
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	response, err := hostToolsClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("下载服务返回 HTTP %d", response.StatusCode)
	}
	total := response.ContentLength
	if expected > 0 {
		total = expected
	}
	if total > limit {
		return 0, errors.New("安装包大小超过允许上限")
	}
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	var written int64
	last := time.Time{}
	buffer := make([]byte, 128<<10)
	reader := io.LimitReader(response.Body, limit+1)
	for {
		if err = ctx.Err(); err != nil {
			file.Close()
			return written, err
		}
		n, readErr := reader.Read(buffer)
		if n > 0 {
			if _, writeErr := file.Write(buffer[:n]); writeErr != nil {
				file.Close()
				return written, writeErr
			}
			written += int64(n)
			if written > limit {
				file.Close()
				return written, errors.New("安装包大小超过允许上限")
			}
			if progress != nil && time.Since(last) > 500*time.Millisecond {
				progress(written, total)
				last = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			return written, readErr
		}
	}
	if err = file.Close(); err != nil {
		return written, err
	}
	if expected > 0 && written != expected {
		return written, fmt.Errorf("安装包大小不符：期望 %d 字节，实际 %d 字节", expected, written)
	}
	if progress != nil {
		progress(written, max(total, written))
	}
	return written, nil
}

// extractZip unpacks a tool archive with path-traversal and symlink guards. A
// single common top-level directory (vendor archives usually have one) is
// stripped so callers get a predictable layout.
func extractZip(ctx context.Context, archivePath, dest string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer reader.Close()
	if len(reader.File) > 20000 {
		return errors.New("安装包文件数量异常")
	}
	root := commonZipRoot(reader.File)
	if root == "." || root == ".." {
		return errors.New("安装包包含不安全路径")
	}
	if err = os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	var expanded int64
	for _, entry := range reader.File {
		if err = ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if name == "" || name == root {
			continue
		}
		if root != "" {
			name = strings.TrimPrefix(name, root+"/")
		}
		if strings.Contains(name, "\\") {
			return errors.New("安装包包含意外路径")
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == "." || filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" ||
			clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return errors.New("安装包包含不安全路径")
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return errors.New("安装包包含符号链接")
		}
		path := filepath.Join(dest, clean)
		if entry.FileInfo().IsDir() {
			if err = os.MkdirAll(path, 0755); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() {
			return errors.New("安装包包含非普通文件")
		}
		if entry.UncompressedSize64 > 1<<30 {
			return errors.New("安装包单个文件过大")
		}
		expanded += int64(entry.UncompressedSize64)
		if expanded > maxExpandedZip {
			return errors.New("安装包解压大小超限")
		}
		if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		source, err := entry.Open()
		if err != nil {
			return err
		}
		mode := os.FileMode(0644)
		if entry.Mode()&0111 != 0 {
			mode = 0755
		}
		out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			source.Close()
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(source, int64(entry.UncompressedSize64)+1))
		closeErr := out.Close()
		source.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func commonZipRoot(files []*zip.File) string {
	root := ""
	for _, entry := range files {
		name := strings.TrimSuffix(entry.Name, "/")
		if name == "" {
			continue
		}
		part, _, found := strings.Cut(name, "/")
		if !found && !entry.FileInfo().IsDir() {
			// A top-level file means entries do not share a wrapper folder.
			return ""
		}
		if root == "" {
			root = part
		} else if root != part {
			return ""
		}
	}
	return root
}

func findFile(root, name string) string {
	var found string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if !entry.IsDir() && strings.EqualFold(entry.Name(), name) {
			found = path
		}
		return nil
	})
	return found
}

func sanitizeVersion(tag string) string {
	tag = strings.TrimSpace(tag)
	tag = strings.TrimPrefix(tag, "v")
	var out strings.Builder
	for _, r := range tag {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-' || r == '_' {
			out.WriteRune(r)
		} else {
			out.WriteRune('-')
		}
	}
	value := strings.Trim(out.String(), "-.")
	if value == "" {
		return "latest"
	}
	return value
}

type toolWrapper struct {
	Direct      string
	Java        string // java executable; defaults to "java" on PATH
	JavaJar     string
	Interpreter string
	Script      string
}

func escapeBatchPath(path string) string {
	return strings.ReplaceAll(path, "%", "%%")
}

// quotePOSIXLiteral preserves paths without variable or command expansion.
func quotePOSIXLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// makeExecutable restores the executable bit that ZIP archives assembled on
// Windows often omit; macOS and Linux refuse to launch a tool without it.
func makeExecutable(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&0111 != 0 {
		return nil
	}
	return os.Chmod(path, info.Mode().Perm()|0755)
}

func writeToolWrapper(name string, spec toolWrapper) error {
	bin := managedToolBin()
	if bin == "" {
		return errors.New("未配置 Baiz 工具目录")
	}
	if err := os.MkdirAll(bin, 0755); err != nil {
		return err
	}
	if spec.Direct != "" {
		if err := makeExecutable(spec.Direct); err != nil {
			return err
		}
	}
	if runtime.GOOS == "windows" {
		line := ""
		switch {
		case spec.Direct != "":
			call := ""
			if ext := strings.ToLower(filepath.Ext(spec.Direct)); ext == ".bat" || ext == ".cmd" {
				call = "call "
			}
			line = call + `"` + escapeBatchPath(spec.Direct) + `" %*`
		case spec.JavaJar != "":
			java := spec.Java
			if java == "" {
				java = "java"
			}
			line = `"` + escapeBatchPath(java) + `" -jar "` + escapeBatchPath(spec.JavaJar) + `" %*`
		case spec.Interpreter != "" && spec.Script != "":
			line = `"` + escapeBatchPath(spec.Interpreter) + `" "` + escapeBatchPath(spec.Script) + `" %*`
		default:
			return errors.New("工具启动方式无效")
		}
		content := "@echo off\r\n" + line + "\r\n"
		return os.WriteFile(filepath.Join(bin, name+".bat"), []byte(content), 0644)
	}
	line := ""
	switch {
	case spec.Direct != "":
		line = "exec " + quotePOSIXLiteral(spec.Direct) + ` "$@"`
	case spec.JavaJar != "":
		java := spec.Java
		if java == "" {
			java = "java"
		}
		line = "exec " + quotePOSIXLiteral(java) + " -jar " + quotePOSIXLiteral(spec.JavaJar) + ` "$@"`
	case spec.Interpreter != "" && spec.Script != "":
		line = "exec " + quotePOSIXLiteral(spec.Interpreter) + " " + quotePOSIXLiteral(spec.Script) + ` "$@"`
	default:
		return errors.New("工具启动方式无效")
	}
	content := "#!/bin/sh\n" + line + "\n"
	path := filepath.Join(bin, name)
	if err := os.WriteFile(path, []byte(content), 0755); err != nil {
		return err
	}
	return os.Chmod(path, 0755)
}

// cleanStaleStages removes abandoned staging directories left behind by a
// crash or a canceled download. A live download finishes within the attempt
// timeout, so only entries older than an hour are touched.
func cleanStaleStages(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".baiz-install-") {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		_ = os.RemoveAll(filepath.Join(parent, entry.Name()))
	}
}

// prepareInstallDir creates a staging directory next to the final location and
// returns a commit function. Existing broken installations are replaced only
// after the new download has been fully verified.
func prepareInstallDir(final string) (stage string, commit func(source string) error, cleanup func(), err error) {
	parent := filepath.Dir(final)
	if err = os.MkdirAll(parent, 0755); err != nil {
		return "", nil, nil, err
	}
	cleanStaleStages(parent)
	stage, err = os.MkdirTemp(parent, ".baiz-install-")
	if err != nil {
		return "", nil, nil, err
	}
	cleanup = func() { _ = os.RemoveAll(stage) }
	commit = func(source string) error {
		if _, statErr := os.Lstat(final); statErr == nil {
			if removeErr := os.RemoveAll(final); removeErr != nil {
				return removeErr
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		// Defender and other scanners briefly hold freshly extracted files on
		// Windows, which surfaces as ERROR_ACCESS_DENIED for the directory
		// rename even though nothing in the installer has an open handle.
		var err error
		for attempt := 0; attempt < 8; attempt++ {
			if err = os.Rename(source, final); err == nil {
				return nil
			}
			time.Sleep(time.Duration(attempt+1) * 150 * time.Millisecond)
		}
		return err
	}
	return stage, commit, cleanup, nil
}

func (rt *RuntimeIntegration) installJadx(ctx context.Context, tc Toolchain, report func(stage string, done, total int64)) error {
	if tc.JavaHome == "" {
		return errors.New("需要 JDK 17+ 才能运行 jadx")
	}
	release, err := githubLatestRelease(ctx, "skylot/jadx")
	if err != nil {
		return err
	}
	asset, err := pickAsset(release, func(name string) bool { return jadxAssetPattern.MatchString(name) })
	if err != nil {
		return err
	}
	version := sanitizeVersion(release.TagName)
	final := filepath.Join(ManagedToolsRoot(), "jadx", version)
	stage, commit, cleanup, err := prepareInstallDir(final)
	if err != nil {
		return err
	}
	defer cleanup()
	report("下载 jadx "+release.TagName, 0, asset.Size)
	archive := filepath.Join(stage, "jadx.zip")
	if _, err = downloadAsset(ctx, asset, archive, func(done, total int64) {
		report("下载 jadx "+release.TagName, done, total)
	}); err != nil {
		return err
	}
	report("解压 jadx", 0, 0)
	unpacked := filepath.Join(stage, "unpacked")
	if err = extractZip(ctx, archive, unpacked); err != nil {
		return err
	}
	executable := host.FindExecutable(filepath.Join(unpacked, "bin"), "jadx")
	if executable == "" && runtime.GOOS != "windows" {
		// Some release archives lose the POSIX executable bit on packing.
		launcher := filepath.Join(unpacked, "bin", "jadx")
		if info, statErr := os.Stat(launcher); statErr == nil && info.Mode().IsRegular() {
			if chmodErr := os.Chmod(launcher, info.Mode().Perm()|0755); chmodErr == nil {
				executable = launcher
			}
		}
	}
	if executable == "" {
		return errors.New("jadx 安装包缺少 bin/jadx 启动器")
	}
	_ = os.Remove(archive)
	if err = commit(unpacked); err != nil {
		return err
	}
	relative, err := filepath.Rel(unpacked, executable)
	if err != nil {
		return err
	}
	target := filepath.Join(final, relative)
	if err = writeToolWrapper("jadx", toolWrapper{Direct: target}); err != nil {
		return err
	}
	return nil
}

func (rt *RuntimeIntegration) installApktool(ctx context.Context, tc Toolchain, report func(stage string, done, total int64)) error {
	if tc.JavaHome == "" {
		return errors.New("需要 JDK 17+ 才能运行 apktool")
	}
	release, err := githubLatestRelease(ctx, "iBotPeaches/Apktool")
	if err != nil {
		return err
	}
	asset, err := pickAsset(release, func(name string) bool { return apktoolAssetPattern.MatchString(name) })
	if err != nil {
		return err
	}
	final := filepath.Join(ManagedToolsRoot(), "apktool")
	stage, commit, cleanup, err := prepareInstallDir(final)
	if err != nil {
		return err
	}
	defer cleanup()
	report("下载 apktool "+release.TagName, 0, asset.Size)
	jar := filepath.Join(stage, "apktool.jar")
	if _, err = downloadAsset(ctx, asset, jar, func(done, total int64) {
		report("下载 apktool "+release.TagName, done, total)
	}); err != nil {
		return err
	}
	if _, err = zipDecompressCheck(jar); err != nil {
		return errors.New("apktool 安装包不是有效的 jar 文件")
	}
	if err = commit(stage); err != nil {
		return err
	}
	target := filepath.Join(final, "apktool.jar")
	java := host.FindExecutable(filepath.Join(tc.JavaHome, "bin"), "java")
	if java == "" {
		java = "java"
	}
	if err = writeToolWrapper("apktool", toolWrapper{Java: java, JavaJar: target}); err != nil {
		return err
	}
	return nil
}

// zipDecompressCheck validates the central directory of a jar/zip file without
// leaving any extracted content behind.
func zipDecompressCheck(path string) (string, error) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer reader.Close()
	if len(reader.File) == 0 {
		return "", errors.New("空归档")
	}
	return reader.File[0].Name, nil
}

func (rt *RuntimeIntegration) installNuclei(ctx context.Context, report func(stage string, done, total int64)) error {
	release, err := githubLatestRelease(ctx, "projectdiscovery/nuclei")
	if err != nil {
		return err
	}
	asset, err := pickAsset(release, matchNucleiAsset)
	if err != nil {
		return err
	}
	final := filepath.Join(ManagedToolsRoot(), "nuclei")
	stage, commit, cleanup, err := prepareInstallDir(final)
	if err != nil {
		return err
	}
	defer cleanup()
	report("下载 nuclei "+release.TagName, 0, asset.Size)
	archive := filepath.Join(stage, "nuclei.zip")
	if _, err = downloadAsset(ctx, asset, archive, func(done, total int64) {
		report("下载 nuclei "+release.TagName, done, total)
	}); err != nil {
		return err
	}
	if checksum, ok := findChecksumsAsset(release); ok {
		report("校验 nuclei "+release.TagName, 0, 0)
		sums := filepath.Join(stage, "checksums.txt")
		if _, err = downloadFromSources(ctx, assetSourcesContext(ctx, checksum), sums, 1<<20, checksum.Size, nil); err != nil {
			return fmt.Errorf("下载 %s 校验文件失败：%w", release.TagName, err)
		}
		if err = verifyArchiveChecksum(archive, sums, asset.Name); err != nil {
			return err
		}
	}
	unpacked := filepath.Join(stage, "unpacked")
	if err = extractZip(ctx, archive, unpacked); err != nil {
		return err
	}
	name := "nuclei"
	if runtime.GOOS == "windows" {
		name = "nuclei.exe"
	}
	executable := findFile(unpacked, name)
	if executable == "" {
		return errors.New("nuclei 安装包缺少可执行文件")
	}
	_ = os.Remove(archive)
	if err = commit(unpacked); err != nil {
		return err
	}
	relative, err := filepath.Rel(unpacked, executable)
	if err != nil {
		return err
	}
	target := filepath.Join(final, relative)
	if err = writeToolWrapper("nuclei", toolWrapper{Direct: target}); err != nil {
		return err
	}
	return nil
}

// findChecksumsAsset locates the checksum manifest some projects publish next
// to their binaries, so mirrored downloads can be verified against the
// official release.
func findChecksumsAsset(release githubRelease) (githubAsset, bool) {
	for _, item := range release.Assets {
		name := strings.ToLower(item.Name)
		if strings.Contains(name, "checksum") && strings.HasSuffix(name, ".txt") && item.URL != "" && item.Size > 0 && item.Size <= 1<<20 {
			return item, true
		}
	}
	return githubAsset{}, false
}

func verifyArchiveChecksum(archive, checksums, name string) error {
	raw, err := os.ReadFile(checksums)
	if err != nil {
		return err
	}
	expected := ""
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			expected = strings.ToLower(fields[0])
		}
	}
	if expected == "" {
		return fmt.Errorf("校验文件缺少 %s 的 SHA-256", name)
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, file); err != nil {
		return err
	}
	if actual := hex.EncodeToString(hash.Sum(nil)); actual != expected {
		return errors.New("安装包校验失败：SHA-256 与官方不一致，请重试或设置 BAIZ_GITHUB_MIRROR=off 直连官方")
	}
	return nil
}

func matchNucleiAsset(name string) bool {
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".zip") {
		return false
	}
	osName := map[string]string{"windows": "windows", "darwin": "macos", "linux": "linux"}[runtime.GOOS]
	if osName == "" || !strings.Contains(lower, "_"+osName+"_") {
		return false
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		return strings.Contains(lower, "_amd64")
	}
	if arch == "arm64" {
		return strings.Contains(lower, "_arm64")
	}
	return false
}

func pythonExecutable() string {
	for _, name := range []string{"python", "python3"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		// The Microsoft Store ships a `python.exe` stub that exits non-zero.
		// Verify the interpreter actually runs before wrapping sqlmap with it.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, path, "--version")
		cmd.WaitDelay = time.Second
		out, runErr := cmd.Output()
		cancel()
		if runErr == nil && strings.Contains(strings.ToLower(string(out)), "python") {
			return path
		}
	}
	return ""
}

func (rt *RuntimeIntegration) installSQLMap(ctx context.Context, report func(stage string, done, total int64)) error {
	python := pythonExecutable()
	if python == "" {
		return errors.New("需要 Python 3 才能运行 sqlmap")
	}
	const address = "https://codeload.github.com/sqlmapproject/sqlmap/zip/refs/heads/master"
	final := filepath.Join(ManagedToolsRoot(), "sqlmap")
	stage, commit, cleanup, err := prepareInstallDir(final)
	if err != nil {
		return err
	}
	defer cleanup()
	report("下载 sqlmap 源码包", 0, 0)
	archive := filepath.Join(stage, "sqlmap.zip")
	if _, err = downloadFromSources(ctx, githubSourcesContext(ctx, address, ""), archive, 128<<20, 0, func(done, total int64) {
		report("下载 sqlmap 源码包", done, total)
	}); err != nil {
		return err
	}
	unpacked := filepath.Join(stage, "unpacked")
	if err = extractZip(ctx, archive, unpacked); err != nil {
		return err
	}
	script := findFile(unpacked, "sqlmap.py")
	if script == "" {
		return errors.New("sqlmap 源码包缺少 sqlmap.py")
	}
	_ = os.Remove(archive)
	if err = commit(unpacked); err != nil {
		return err
	}
	relative, err := filepath.Rel(unpacked, script)
	if err != nil {
		return err
	}
	target := filepath.Join(final, relative)
	if err = writeToolWrapper("sqlmap", toolWrapper{Interpreter: python, Script: target}); err != nil {
		return err
	}
	return nil
}

// emulatorEnvironmentPending reports whether the SDK still lacks ADB
// (platform-tools) or the emulator package that the settings one-click should
// provision together with the other host tools.
func (rt *RuntimeIntegration) emulatorEnvironmentPending() bool {
	if rt.devices == nil || rt.devices.manager == nil {
		return false
	}
	status := rt.devices.manager.SDKStatus()
	return status.Supported && (!status.PlatformTools || !status.Emulator)
}

func missingToolByID(tools []ToolStatus, id string) bool {
	for _, tool := range tools {
		if tool.ID == id {
			return true
		}
	}
	return false
}

// installMissingHostTools installs every missing executable Baiz knows how to
// provision. Frida installs host CLI tools here; device servers remain owned
// by their task and are prepared only for its selected ABI. Java stays manual.
func (rt *RuntimeIntegration) installMissingHostTools(ctx context.Context, missing []ToolStatus, tc Toolchain, report func(hostToolProgress)) hostToolSummary {
	summary := newHostToolSummary()
	var policyErr error
	ctx, policyErr = rt.downloadContext(ctx)
	if policyErr != nil {
		for _, tool := range missing {
			summary.finish(tool.ID, "failed", "读取下载源设置失败："+policyErr.Error())
		}
		return summary
	}
	byID := map[string]ToolStatus{}
	for _, tool := range missing {
		byID[tool.ID] = tool
	}
	ordered := []string{"frida", "jadx", "apktool", "sqlmap", "nuclei"}
	for _, id := range ordered {
		tool, ok := byID[id]
		if !ok {
			continue
		}
		report(hostToolProgress{ToolID: id, ToolName: tool.Name, State: "installing", Message: "开始安装宿主工具：" + tool.Name})
		progress := func(stage string, done, total int64) {
			message := tool.Name + "：" + stage
			if total > 0 && done > 0 {
				message += fmt.Sprintf("（%s / %s）", formatBytes(done), formatBytes(total))
			}
			report(hostToolProgress{ToolID: id, ToolName: tool.Name, State: "installing", Stage: stage, Message: message, Done: done, Total: total})
		}
		var err error
		installCtx := downloads.WithReporter(ctx, progress)
		switch id {
		case "frida":
			err = rt.installFridaTools(installCtx, tc, progress)
		case "jadx":
			err = rt.installJadx(installCtx, tc, progress)
		case "apktool":
			err = rt.installApktool(installCtx, tc, progress)
		case "sqlmap":
			err = rt.installSQLMap(installCtx, progress)
		case "nuclei":
			err = rt.installNuclei(installCtx, progress)
		}
		if err != nil {
			if ctx.Err() != nil {
				summary.finish(id, "failed", "安装已取消")
				report(hostToolProgress{ToolID: id, ToolName: tool.Name, State: "failed", Message: "宿主工具 " + tool.Name + " 安装已取消"})
			} else {
				summary.finish(id, "failed", err.Error())
				report(hostToolProgress{ToolID: id, ToolName: tool.Name, State: "failed", Message: "宿主工具 " + tool.Name + " 安装失败：" + err.Error()})
			}
			continue
		}
		summary.finish(id, "installed", "")
		report(hostToolProgress{ToolID: id, ToolName: tool.Name, State: "installed", Message: "宿主工具 " + tool.Name + " 已安装"})
	}
	android := []string{}
	for _, id := range androidHostTools {
		if _, ok := byID[id]; ok {
			android = append(android, id)
		}
	}
	if len(android) > 0 {
		for _, id := range android {
			report(hostToolProgress{ToolID: id, ToolName: byID[id].Name, State: "installing", Stage: "准备 Android SDK", Message: "准备安装 Android SDK 工具：" + byID[id].Name})
		}
		var err error
		if rt.devices == nil || rt.devices.manager == nil {
			err = errors.New("设备集成尚未初始化")
		} else {
			err = rt.devices.manager.EnsureAndroidHostTools(ctx, func(progress device.SDKProgress) {
				message := "Android SDK：" + progress.Stage
				if progress.Total > 0 {
					message += fmt.Sprintf("（%s / %s）", formatBytes(progress.Bytes), formatBytes(progress.Total))
				}
				for _, id := range android {
					report(hostToolProgress{ToolID: id, ToolName: byID[id].Name, State: "installing", Stage: progress.Stage, Message: message, Done: progress.Bytes, Total: progress.Total})
				}
			})
		}
		for _, id := range android {
			if err != nil {
				summary.finish(id, "failed", err.Error())
				report(hostToolProgress{ToolID: id, ToolName: byID[id].Name, State: "failed", Message: "宿主工具 " + byID[id].Name + " 安装失败：" + err.Error()})
				continue
			}
			summary.finish(id, "installed", "")
			report(hostToolProgress{ToolID: id, ToolName: byID[id].Name, State: "installed", Message: "宿主工具 " + byID[id].Name + " 已安装"})
		}
	}
	if tool, ok := byID["emulator"]; ok {
		report(hostToolProgress{ToolID: "emulator", ToolName: tool.Name, State: "installing", Stage: "准备 Android 模拟器环境", Message: "准备安装 Android Emulator 与 ADB"})
		var err error
		if rt.devices == nil || rt.devices.manager == nil {
			err = errors.New("设备集成尚未初始化")
		} else {
			err = rt.devices.manager.EnsureEmulatorEnvironment(ctx, func(progress device.SDKProgress) {
				message := "Android 模拟器环境：" + progress.Stage
				if progress.Total > 0 {
					message += fmt.Sprintf("（%s / %s）", formatBytes(progress.Bytes), formatBytes(progress.Total))
				}
				report(hostToolProgress{ToolID: "emulator", ToolName: tool.Name, State: "installing", Stage: progress.Stage, Message: message, Done: progress.Bytes, Total: progress.Total})
			})
		}
		switch {
		case err != nil && ctx.Err() != nil:
			summary.finish("emulator", "failed", "安装已取消")
			report(hostToolProgress{ToolID: "emulator", ToolName: tool.Name, State: "failed", Message: "Android Emulator 与 ADB 安装已取消"})
		case err != nil:
			summary.finish("emulator", "failed", err.Error())
			report(hostToolProgress{ToolID: "emulator", ToolName: tool.Name, State: "failed", Message: "Android Emulator 与 ADB 安装失败：" + err.Error()})
		default:
			summary.finish("emulator", "installed", "")
			report(hostToolProgress{ToolID: "emulator", ToolName: tool.Name, State: "installed", Message: "Android Emulator 与 ADB 已安装"})
		}
	}

	return summary
}

func formatBytes(value int64) string {
	if value <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB"}
	size := float64(value)
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d B", value)
	}
	return fmt.Sprintf("%.1f %s", size, units[unit])
}
