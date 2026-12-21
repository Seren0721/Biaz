package platform

import (
	"archive/tar"
	"baiz/internal/downloads"
	"compress/gzip"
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
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AppVersion is overridden at build time via -ldflags -X baiz/internal/platform.AppVersion=vX.Y.Z.
var AppVersion = "dev"

const (
	UpdateRepo          = "Seren0721/Biaz"
	updateCheckCooldown = 15 * time.Minute
	maxUpdateArchive    = int64(256 << 20)
	maxUpdateExpanded   = int64(1 << 30)
	maxUpdateFile       = int64(512 << 20)
	maxUpdateEntries    = 20000
	updateDirName       = ".baiz-update"
)

var releaseTagPattern = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)$`)

type UpdateConfig struct {
	AppRoot    string
	Executable string
	Args       []string
	OnRestart  func()
}

type UpdateJob struct {
	Phase           string `json:"phase"` // idle | downloading | verifying | extracting | installing | restarting | failed
	Message         string `json:"message,omitempty"`
	TargetVersion   string `json:"target_version,omitempty"`
	DownloadedBytes int64  `json:"downloaded_bytes,omitempty"`
	TotalBytes      int64  `json:"total_bytes,omitempty"`
	Error           string `json:"error,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

type UpdateStatus struct {
	CurrentVersion    string    `json:"current_version"`
	IsDev             bool      `json:"is_dev"`
	LatestVersion     string    `json:"latest_version,omitempty"`
	UpdateAvailable   bool      `json:"update_available"`
	ReleaseURL        string    `json:"release_url,omitempty"`
	ReleaseNotes      string    `json:"release_notes,omitempty"`
	PublishedAt       string    `json:"published_at,omitempty"`
	AssetName         string    `json:"asset_name,omitempty"`
	AssetSize         int64     `json:"asset_size,omitempty"`
	InstallMode       string    `json:"install_mode"` // release | source | unknown
	CanApply          bool      `json:"can_apply"`
	CannotApplyReason string    `json:"cannot_apply_reason,omitempty"`
	RunningTasks      int       `json:"running_tasks"`
	CheckedAt         string    `json:"checked_at,omitempty"`
	CheckError        string    `json:"check_error,omitempty"`
	Job               UpdateJob `json:"job"`
}

type releaseAssetInfo struct {
	Name   string
	URL    string
	Size   int64
	Digest string
}

type releaseInfo struct {
	Tag          string
	URL          string
	Notes        string
	PublishedAt  string
	Assets       []releaseAssetInfo
	ChecksumURL  string
	ExpectedHash string
}

type Updater struct {
	store  *Store
	cfg    UpdateConfig
	client *http.Client
	repo   string

	mu           sync.Mutex
	cached       *releaseInfo
	checkedAt    time.Time
	checkErr     string
	job          UpdateJob
	applying     bool
	checkBaseURL string // overridable in tests
	apiBaseURL   string // overridable in tests
	relaunchFn   func(extractedDir string, entries []string, backupDir string) error
}

func NewUpdater(store *Store, cfg UpdateConfig) *Updater {
	u := &Updater{
		store: store,
		cfg:   cfg,
		repo:  UpdateRepo,
		job:   UpdateJob{Phase: "idle"},
	}
	if cfg.AppRoot != "" {
		cleanupUpdateArtifacts(cfg.AppRoot)
	}
	return u
}

func (u *Updater) httpClient() *http.Client {
	if u.client != nil {
		return u.client
	}
	return fridaDownloadClient()
}

func (u *Updater) apiBase() string {
	if u.apiBaseURL != "" {
		return strings.TrimRight(u.apiBaseURL, "/")
	}
	return "https://api.github.com"
}

func (u *Updater) webBase() string {
	if u.checkBaseURL != "" {
		return strings.TrimRight(u.checkBaseURL, "/")
	}
	return "https://github.com"
}

func parseSemverTag(raw string) ([3]int, bool) {
	m := releaseTagPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 4 {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func compareSemver(a, b [3]int) int {
	for i := 0; i < 3; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

func isNewerVersion(current, latest string) bool {
	cur, curOK := parseSemverTag(current)
	lat, latOK := parseSemverTag(latest)
	if !latOK || !curOK {
		return false
	}
	return compareSemver(lat, cur) > 0
}

func expectedUpdateAssetName(goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("baiz-%s-%s%s", goos, goarch, ext)
}

func (u *Updater) detectInstallMode() (string, string) {
	root := strings.TrimSpace(u.cfg.AppRoot)
	if root == "" {
		return "unknown", "无法定位当前程序目录，请手动下载最新安装包。"
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		return "source", "当前为源码仓库模式，为保护本地代码不会自动覆盖；请执行 git pull 后重新启动。"
	}
	if strings.TrimSpace(u.cfg.Executable) == "" {
		return "unknown", "无法定位当前可执行文件，请手动下载最新安装包。"
	}
	if _, err := os.Stat(filepath.Join(root, "web", "dist", "index.html")); err != nil {
		return "unknown", "未检测到标准发布包目录结构，请手动下载最新安装包。"
	}
	probe := filepath.Join(root, ".baiz-write-probe")
	if err := os.WriteFile(probe, []byte("ok"), 0600); err != nil {
		return "release", "当前程序目录无写入权限，请移动到可写目录或使用管理员权限更新。"
	}
	_ = os.Remove(probe)
	return "release", ""
}

func (u *Updater) Status() UpdateStatus {
	u.mu.Lock()
	cached := u.cached
	checkedAt := u.checkedAt
	checkErr := u.checkErr
	job := u.job
	u.mu.Unlock()

	cur := strings.TrimSpace(AppVersion)
	if cur == "" {
		cur = "dev"
	}
	_, curValid := parseSemverTag(cur)
	mode, modeReason := u.detectInstallMode()
	targetAsset := expectedUpdateAssetName(runtime.GOOS, runtime.GOARCH)

	out := UpdateStatus{
		CurrentVersion:    cur,
		IsDev:             !curValid,
		InstallMode:       mode,
		CanApply:          mode == "release" && modeReason == "",
		CannotApplyReason: modeReason,
		RunningTasks:      u.countActiveTasks(),
		CheckError:        checkErr,
		Job:               job,
	}
	if !checkedAt.IsZero() {
		out.CheckedAt = checkedAt.In(time.Local).Format(time.RFC3339)
	}
	if cached != nil {
		out.LatestVersion = cached.Tag
		out.ReleaseURL = cached.URL
		out.ReleaseNotes = strings.TrimSpace(cached.Notes)
		out.PublishedAt = cached.PublishedAt
		out.UpdateAvailable = isNewerVersion(cur, cached.Tag)
		if asset, ok := findAsset(cached.Assets, targetAsset); ok {
			out.AssetName = asset.Name
			out.AssetSize = asset.Size
		} else if out.CanApply {
			out.CanApply = false
			out.CannotApplyReason = fmt.Sprintf("最新版本 %s 未提供当前平台（%s/%s）的安装包 %s。", cached.Tag, runtime.GOOS, runtime.GOARCH, targetAsset)
		}
	}
	return out
}

func (u *Updater) countActiveTasks() int {
	if u.store == nil {
		return 0
	}
	state, err := u.store.State()
	if err != nil {
		return 0
	}
	n := 0
	for _, t := range state.Tasks {
		if t.Status == "running" || t.Status == "queued" {
			n++
		}
	}
	return n
}

func findAsset(assets []releaseAssetInfo, name string) (releaseAssetInfo, bool) {
	for _, a := range assets {
		if a.Name == name {
			return a, true
		}
	}
	return releaseAssetInfo{}, false
}

func (u *Updater) Check(ctx context.Context, force bool) (UpdateStatus, error) {
	u.mu.Lock()
	if !force && u.cached != nil && time.Since(u.checkedAt) < updateCheckCooldown {
		u.mu.Unlock()
		return u.Status(), nil
	}
	u.mu.Unlock()

	checkCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	info, err := u.fetchLatestRelease(checkCtx)

	u.mu.Lock()
	if err != nil {
		u.checkErr = err.Error()
	} else {
		u.cached = &info
		u.checkedAt = time.Now()
		u.checkErr = ""
	}
	u.mu.Unlock()
	if err != nil {
		return u.Status(), err
	}
	return u.Status(), nil
}

func (u *Updater) fetchLatestRelease(ctx context.Context) (releaseInfo, error) {
	client := u.httpClient()
	apiURL := u.apiBase() + "/repos/" + u.repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err == nil {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "Baiz-Updater/1")
		if resp, doErr := client.Do(req); doErr == nil {
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && readErr == nil && len(raw) <= 4<<20 {
				var parsed struct {
					TagName     string `json:"tag_name"`
					HTMLURL     string `json:"html_url"`
					Body        string `json:"body"`
					PublishedAt string `json:"published_at"`
					Assets      []struct {
						Name   string `json:"name"`
						URL    string `json:"browser_download_url"`
						Size   int64  `json:"size"`
						Digest string `json:"digest"`
					} `json:"assets"`
				}
				if json.Unmarshal(raw, &parsed) == nil && parsed.TagName != "" {
					info := releaseInfo{
						Tag:         strings.TrimSpace(parsed.TagName),
						URL:         parsed.HTMLURL,
						Notes:       parsed.Body,
						PublishedAt: parsed.PublishedAt,
					}
					if info.URL == "" {
						info.URL = u.webBase() + "/" + u.repo + "/releases/tag/" + info.Tag
					}
					for _, a := range parsed.Assets {
						info.Assets = append(info.Assets, releaseAssetInfo{
							Name:   a.Name,
							URL:    a.URL,
							Size:   a.Size,
							Digest: strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a.Digest)), "sha256:"),
						})
						if a.Name == "checksums.txt" {
							info.ChecksumURL = a.URL
						}
					}
					return info, nil
				}
			}
		}
	}

	// Fallback when api.github.com is rate-limited: resolve the latest tag from
	// the web redirect, then inspect expanded_assets for asset names & digests.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	latestURL := u.webBase() + "/" + u.repo + "/releases/latest"
	webReq, err := http.NewRequestWithContext(ctx, "GET", latestURL, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	webReq.Header.Set("User-Agent", "Baiz-Updater/1")
	webResp, err := noRedirect.Do(webReq)
	if err != nil {
		return releaseInfo{}, fmt.Errorf("检查最新版本失败：%w", err)
	}
	webResp.Body.Close()
	loc := webResp.Header.Get("Location")
	if webResp.StatusCode < 300 || webResp.StatusCode >= 400 || !strings.Contains(loc, "/releases/tag/") {
		return releaseInfo{}, fmt.Errorf("暂时无法获取最新版本信息（HTTP %d）", webResp.StatusCode)
	}
	tag := strings.TrimSpace(loc[strings.LastIndex(loc, "/releases/tag/")+len("/releases/tag/"):])
	if q := strings.IndexAny(tag, "?#"); q >= 0 {
		tag = tag[:q]
	}
	if _, ok := parseSemverTag(tag); !ok {
		return releaseInfo{}, fmt.Errorf("解析最新版本号失败：%s", tag)
	}
	info := releaseInfo{
		Tag: tag,
		URL: u.webBase() + "/" + u.repo + "/releases/tag/" + tag,
	}
	assetName := expectedUpdateAssetName(runtime.GOOS, runtime.GOARCH)
	info.ChecksumURL = u.webBase() + "/" + u.repo + "/releases/download/" + tag + "/checksums.txt"
	expandedURL := u.webBase() + "/" + u.repo + "/releases/expanded_assets/" + tag
	expReq, err := http.NewRequestWithContext(ctx, "GET", expandedURL, nil)
	if err == nil {
		expReq.Header.Set("User-Agent", "Baiz-Updater/1")
		if expResp, expErr := client.Do(expReq); expErr == nil {
			body, readErr := io.ReadAll(io.LimitReader(expResp.Body, (4<<20)+1))
			expResp.Body.Close()
			if expResp.StatusCode == http.StatusOK && readErr == nil && len(body) <= 4<<20 {
				if strings.Contains(string(body), assetName) {
					digest := fridaHTMLDigest(body, assetName)
					info.Assets = append(info.Assets, releaseAssetInfo{
						Name:   assetName,
						URL:    u.webBase() + "/" + u.repo + "/releases/download/" + tag + "/" + assetName,
						Digest: digest,
					})
				}
			}
		}
	}
	return info, nil
}

func (u *Updater) setJob(fn func(*UpdateJob)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fn(&u.job)
	u.job.UpdatedAt = now()
}

func (u *Updater) Apply(ctx context.Context, allowWithRunning bool) (UpdateStatus, error) {
	status := u.Status()
	if status.InstallMode == "source" {
		return status, &Error{409, status.CannotApplyReason}
	}
	if !status.CanApply {
		msg := status.CannotApplyReason
		if msg == "" {
			msg = "当前环境不支持自动更新，请手动下载安装包。"
		}
		return status, &Error{409, msg}
	}
	if status.RunningTasks > 0 && !allowWithRunning {
		return status, &Error{409, fmt.Sprintf("当前有 %d 个任务正在运行或排队，请先暂停/确认后再更新重启。", status.RunningTasks)}
	}
	u.mu.Lock()
	if u.applying {
		u.mu.Unlock()
		return u.Status(), &Error{409, "更新正在进行中，请稍候。"}
	}
	cached := u.cached
	u.applying = true
	u.job = UpdateJob{
		Phase:     "checking",
		Message:   "正在核对最新版本信息…",
		StartedAt: now(),
		UpdatedAt: now(),
	}
	u.mu.Unlock()

	if cached == nil {
		if _, err := u.Check(ctx, true); err != nil {
			u.finishApplyError(err)
			return u.Status(), err
		}
		u.mu.Lock()
		cached = u.cached
		u.mu.Unlock()
	}
	if cached == nil || !isNewerVersion(AppVersion, cached.Tag) {
		u.mu.Lock()
		u.applying = false
		u.job = UpdateJob{Phase: "idle", Message: "当前已是最新版本。"}
		u.mu.Unlock()
		return u.Status(), &Error{409, "当前已是最新版本，无需更新。"}
	}
	target := *cached
	u.setJob(func(j *UpdateJob) { j.TargetVersion = target.Tag })

	go u.runApply(target)
	return u.Status(), nil
}

func (u *Updater) finishApplyError(err error) {
	u.mu.Lock()
	u.applying = false
	u.job.Phase = "failed"
	u.job.Error = err.Error()
	u.job.Message = "更新未完成：" + err.Error()
	u.job.UpdatedAt = now()
	u.mu.Unlock()
}

func (u *Updater) downloadPolicyContext(ctx context.Context) context.Context {
	if u.store == nil {
		return ctx
	}
	p, err := u.store.downloadPolicy()
	if err != nil {
		return ctx
	}
	return downloads.WithPolicy(ctx, p)
}

func (u *Updater) runApply(target releaseInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	ctx = u.downloadPolicyContext(ctx)

	assetName := expectedUpdateAssetName(runtime.GOOS, runtime.GOARCH)
	asset, ok := findAsset(target.Assets, assetName)
	if !ok {
		u.finishApplyError(fmt.Errorf("版本 %s 未提供 %s", target.Tag, assetName))
		return
	}
	expectedURL := u.webBase() + "/" + u.repo + "/releases/download/" + target.Tag + "/" + assetName
	if asset.URL != expectedURL {
		u.finishApplyError(errors.New("发布包下载地址校验失败，已拒绝下载"))
		return
	}

	u.setJob(func(j *UpdateJob) {
		j.Phase = "verifying"
		j.Message = "正在获取发布包校验指纹…"
	})
	digest := asset.Digest
	if target.ChecksumURL != "" {
		if fetched, err := u.fetchChecksumForAsset(ctx, target.ChecksumURL, assetName); err == nil && len(fetched) == 64 {
			digest = fetched
		}
	}
	if len(digest) != 64 {
		u.finishApplyError(errors.New("未找到发布包的 SHA-256 校验指纹，为确保安全已取消更新"))
		return
	}
	if _, err := hex.DecodeString(digest); err != nil {
		u.finishApplyError(errors.New("发布包校验指纹格式无效"))
		return
	}

	updateBase := filepath.Join(u.cfg.AppRoot, updateDirName)
	staging := filepath.Join(updateBase, "staging-"+strings.TrimPrefix(target.Tag, "v"))
	_ = os.RemoveAll(staging)
	if err := os.MkdirAll(staging, 0700); err != nil {
		u.finishApplyError(fmt.Errorf("创建临时更新目录失败：%w", err))
		return
	}
	archivePath := filepath.Join(staging, assetName)
	u.setJob(func(j *UpdateJob) {
		j.Phase = "downloading"
		j.Message = "正在下载 " + target.Tag + " 安装包…"
		j.TotalBytes = asset.Size
	})
	if err := u.downloadVerifiedArchive(ctx, expectedURL, archivePath, digest, asset.Size); err != nil {
		_ = os.RemoveAll(staging)
		u.finishApplyError(err)
		return
	}

	u.setJob(func(j *UpdateJob) {
		j.Phase = "extracting"
		j.Message = "校验通过，正在解压安装包…"
	})
	extracted := filepath.Join(staging, "extracted")
	var extractErr error
	if strings.HasSuffix(assetName, ".zip") {
		extractErr = extractZip(ctx, archivePath, extracted)
	} else {
		extractErr = extractTarGz(ctx, archivePath, extracted)
	}
	if extractErr != nil {
		_ = os.RemoveAll(staging)
		u.finishApplyError(fmt.Errorf("解压安装包失败：%w", extractErr))
		return
	}
	_ = os.Remove(archivePath)

	exeName := "baiz"
	if runtime.GOOS == "windows" {
		exeName = "baiz.exe"
	}
	if _, err := os.Stat(filepath.Join(extracted, exeName)); err != nil {
		_ = os.RemoveAll(staging)
		u.finishApplyError(fmt.Errorf("安装包缺少可执行文件 %s", exeName))
		return
	}
	if _, err := os.Stat(filepath.Join(extracted, "web", "dist", "index.html")); err != nil {
		_ = os.RemoveAll(staging)
		u.finishApplyError(errors.New("安装包缺少前端静态资源 web/dist/index.html"))
		return
	}

	entries, err := collectSwapEntries(extracted)
	if err != nil || len(entries) == 0 {
		_ = os.RemoveAll(staging)
		u.finishApplyError(errors.New("安装包内容为空或校验失败"))
		return
	}

	u.setJob(func(j *UpdateJob) {
		j.Phase = "installing"
		j.Message = "正在替换程序文件并保留 work 数据目录…"
	})
	backupTag := strings.NewReplacer("/", "-", "\\", "-", ":", "-", " ", "-").Replace(strings.TrimSpace(AppVersion))
	if backupTag == "" {
		backupTag = "prev"
	}
	backupDir := filepath.Join(updateBase, "backup-"+backupTag+"-"+strconv.FormatInt(time.Now().Unix(), 10))
	if u.relaunchFn != nil {
		if err = u.relaunchFn(extracted, entries, backupDir); err != nil {
			_ = os.RemoveAll(staging)
			u.finishApplyError(err)
			return
		}
	} else if err = u.applyAndRelaunch(extracted, entries, backupDir); err != nil {
		_ = os.RemoveAll(staging)
		u.finishApplyError(err)
		return
	}

	u.setJob(func(j *UpdateJob) {
		j.Phase = "restarting"
		j.Message = "已安装 " + target.Tag + "，正在重启工作台…"
	})
	time.Sleep(700 * time.Millisecond)
	if u.cfg.OnRestart != nil {
		u.cfg.OnRestart()
	}
}

func (u *Updater) fetchChecksumForAsset(ctx context.Context, checksumURL, assetName string) (string, error) {
	client := u.httpClient()
	sources := githubSourcesContext(ctx, checksumURL, "text/plain")
	for index, src := range sources {
		attemptCtx, cancel := ctx, func() {}
		if index < len(sources)-1 {
			attemptCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
		}
		req, err := http.NewRequestWithContext(attemptCtx, "GET", src.URL, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("User-Agent", "Baiz-Updater/1")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		resp.Body.Close()
		cancel()
		if resp.StatusCode == http.StatusOK && readErr == nil {
			if sum := parseChecksumLine(string(raw), assetName); sum != "" {
				return sum, nil
			}
		}
	}
	return "", fmt.Errorf("未读取到 %s 的 SHA-256", assetName)
}

func parseChecksumLine(content, assetName string) string {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		name = filepath.Base(filepath.FromSlash(name))
		if len(hash) != 64 || name != assetName {
			continue
		}
		if _, err := hex.DecodeString(hash); err == nil {
			return hash
		}
	}
	return ""
}

func (u *Updater) downloadVerifiedArchive(ctx context.Context, directURL, dest, expectedDigest string, expectedSize int64) error {
	client := u.httpClient()
	sources := githubSourcesContext(ctx, directURL, "application/octet-stream")
	var failures []string
	for index, src := range sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		isMirror := index < len(sources)-1
		attemptCtx, cancel := ctx, func() {}
		if isMirror {
			attemptCtx, cancel = context.WithTimeout(withFridaMirrorCDNRedirect(ctx), 60*time.Second)
		}
		req, err := http.NewRequestWithContext(attemptCtx, "GET", src.URL, nil)
		if err != nil {
			cancel()
			failures = append(failures, err.Error())
			continue
		}
		req.Header.Set("User-Agent", "Baiz-Updater/1")
		if src.Accept != "" {
			req.Header.Set("Accept", src.Accept)
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			failures = append(failures, sourceHostLabel(src.URL)+": "+err.Error())
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			cancel()
			failures = append(failures, fmt.Sprintf("%s: HTTP %d", sourceHostLabel(src.URL), resp.StatusCode))
			continue
		}
		total := expectedSize
		if total <= 0 && resp.ContentLength > 0 {
			total = resp.ContentLength
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			resp.Body.Close()
			cancel()
			return err
		}
		h := sha256.New()
		buf := make([]byte, 64<<10)
		var written int64
		var copyErr error
		lastReport := time.Now()
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				written += int64(n)
				if written > maxUpdateArchive {
					copyErr = errors.New("安装包超过大小上限")
					break
				}
				if _, wErr := f.Write(buf[:n]); wErr != nil {
					copyErr = wErr
					break
				}
				h.Write(buf[:n])
				if time.Since(lastReport) > 150*time.Millisecond {
					lastReport = time.Now()
					w, t := written, total
					u.setJob(func(j *UpdateJob) {
						j.DownloadedBytes = w
						if t > 0 {
							j.TotalBytes = t
						}
					})
				}
			}
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				copyErr = rErr
				break
			}
		}
		resp.Body.Close()
		closeErr := f.Close()
		cancel()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(dest)
			if copyErr == nil {
				copyErr = closeErr
			}
			failures = append(failures, sourceHostLabel(src.URL)+": "+copyErr.Error())
			continue
		}
		actual := hex.EncodeToString(h.Sum(nil))
		if actual != expectedDigest {
			_ = os.Remove(dest)
			failures = append(failures, sourceHostLabel(src.URL)+": SHA-256 指纹不匹配")
			continue
		}
		u.setJob(func(j *UpdateJob) {
			j.DownloadedBytes = written
			if total > 0 {
				j.TotalBytes = total
			} else {
				j.TotalBytes = written
			}
		})
		return nil
	}
	return fmt.Errorf("下载更新包失败（%s）", strings.Join(failures, "；"))
}

func sourceHostLabel(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return raw
}

func extractTarGz(ctx context.Context, archivePath, dest string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	// First pass extracts safely into rawTmp, then detects a single enclosing folder.
	tr := tar.NewReader(gz)
	var allNames []string
	var entries int
	var rawTmp = dest + ".raw"
	_ = os.RemoveAll(rawTmp)
	if err = os.MkdirAll(rawTmp, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(rawTmp)
	var expanded int64
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
			continue
		}
		entries++
		if entries > maxUpdateEntries {
			return errors.New("安装包文件数量异常")
		}
		name := strings.TrimPrefix(strings.TrimSuffix(hdr.Name, "/"), "./")
		if name == "" || name == "." {
			continue
		}
		if strings.Contains(name, "\\") {
			return errors.New("安装包包含意外路径")
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == "." || filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" ||
			clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return errors.New("安装包包含不安全路径")
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return errors.New("安装包包含符号链接")
		}
		allNames = append(allNames, filepath.ToSlash(clean))
		target := filepath.Join(rawTmp, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err = os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > maxUpdateFile {
				return errors.New("安装包单个文件过大")
			}
			expanded += hdr.Size
			if expanded > maxUpdateExpanded {
				return errors.New("安装包解压大小超限")
			}
			if err = os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			mode := os.FileMode(0644)
			if hdr.Mode&0111 != 0 {
				mode = 0755
			}
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			if _, err = io.Copy(out, io.LimitReader(tr, hdr.Size+1)); err != nil {
				out.Close()
				return err
			}
			if err = out.Close(); err != nil {
				return err
			}
		default:
			return errors.New("安装包包含不支持的文件类型")
		}
	}
	// Detect single enclosing top-level directory (e.g. baiz-darwin-arm64/).
	top := ""
	singleRoot := len(allNames) > 0
	for _, n := range allNames {
		first := strings.SplitN(n, "/", 2)[0]
		if top == "" {
			top = first
		} else if top != first {
			singleRoot = false
			break
		}
	}
	srcDir := rawTmp
	if singleRoot && top != "" {
		candidate := filepath.Join(rawTmp, top)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			srcDir = candidate
		}
	}
	_ = os.RemoveAll(dest)
	if err = os.Rename(srcDir, dest); err != nil {
		return err
	}
	// Safety: never carry a work/ directory from an archive.
	_ = os.RemoveAll(filepath.Join(dest, "work"))
	return nil
}

func (u *Updater) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/system/update", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, u.Status())
	})
	mux.HandleFunc("POST /api/system/update/check", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		status, err := u.Check(r.Context(), true)
		if err != nil {
			respond(w, 200, status, err)
			return
		}
		reply(w, 200, status)
	})
	mux.HandleFunc("POST /api/system/update/apply", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AllowWithRunningTasks bool `json:"allow_with_running_tasks"`
		}
		if r.ContentLength > 0 {
			if !jsonBody(w, r, &body) {
				return
			}
		}
		status, err := u.Apply(r.Context(), body.AllowWithRunningTasks)
		respond(w, 200, status, err)
	})
}
