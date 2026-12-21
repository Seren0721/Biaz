package platform

import (
	"baiz/internal/downloads"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/ulikunitz/xz"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var fridaReleaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var fridaDigestTag = regexp.MustCompile(`<clipboard-copy\b[^>]*>`)
var fridaDigestValue = regexp.MustCompile(`\bvalue="sha256:([a-f0-9]{64})"`)

// A throttled accelerator must not consume the whole preparation budget.
const fridaMirrorAttempt = 25 * time.Second

type fridaDigestRedirectKey struct{}

func withFridaMirrorCDNRedirect(ctx context.Context) context.Context {
	return context.WithValue(ctx, fridaDigestRedirectKey{}, true)
}

func isPublicHTTPSRedirect(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}

// GitHub stopped publishing SHA-256 digests for older releases: the API reports
// digest=null and the release asset page carries no digest markup. These hashes
// were computed from the official github.com/frida/frida release asset after
// checking xz integrity, ELF architecture and the embedded version string. Only
// add versions whose live digest is unavailable, and only from verified assets.
var fridaPinnedDigests = map[string]string{
	"16.7.19/arm64":  "36ec3d7474b1ac69c4e7ec985612fae771d37ffb71cb94858bc6978f69f5e581",
	"16.7.19/arm":    "3ea56972f936d0bbba286c6b0609b36ea528bdda7162df43ba99dd4513257c77",
	"16.7.19/x86_64": "4bc938db27cbe1fec859e28f6bd34d269995a719de2f10e97e28c1bdcd9416c7",
	"16.7.19/x86":    "3b90a20d6849d8c8c127b25028354342ebbc47eca24c0d24af7900759daf7db0",
}

func fridaHTMLDigest(page []byte, name string) string {
	for _, tag := range fridaDigestTag.FindAll(page, -1) {
		if !strings.Contains(string(tag), `aria-label="Copy to clipboard digest for `+name+`"`) {
			continue
		}
		if value := fridaDigestValue.FindSubmatch(tag); len(value) == 2 {
			return string(value[1])
		}
	}
	return ""
}

type fridaCachedBinary struct {
	Version      string `json:"version"`
	Architecture string `json:"architecture"`
	SHA256       string `json:"sha256"`
}

func readFridaManifest(path string) []byte {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return nil
	}
	return raw
}

func fridaFileHash(path, arch string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 64 || info.Size() > 256<<20 {
		return "", fmt.Errorf("Frida 缓存文件无效")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	header := make([]byte, 64)
	if _, err = io.ReadFull(f, header); err != nil {
		return "", err
	}
	machines := map[string]uint16{"arm64": 183, "arm": 40, "x86_64": 62, "x86": 3}
	if string(header[:4]) != "\x7fELF" || header[5] != 1 || binary.LittleEndian.Uint16(header[18:20]) != machines[arch] {
		return "", fmt.Errorf("Frida 文件架构不匹配")
	}
	h := sha256.New()
	h.Write(header)
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fridaDownloadClient() *http.Client {
	// Assets reach tens of megabytes. Bound dial/header waits so unresponsive
	// mirrors fail fast, while the caller's context bounds the full transfer.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 8 * time.Second
	transport.ResponseHeaderTimeout = 12 * time.Second
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 5 || r.URL.Scheme != "https" || r.URL.User != nil || r.URL.Port() != "" {
				return fmt.Errorf("Frida 下载重定向无效")
			}
			if allowedDownloadURLContext(r.Context(), r.URL) {
				return nil
			}
			// Mirror transfers are verified against the official SHA-256 digest
			// before decompression; allow public HTTPS CDN hops in mirror mode.
			if allowed, _ := r.Context().Value(fridaDigestRedirectKey{}).(bool); allowed {
				if p, ok := downloads.FromContext(r.Context()); (!ok || p.Mode != downloads.Official) && isPublicHTTPSRedirect(r.URL) {
					return nil
				}
			}
			return fmt.Errorf("Frida 下载重定向无效")
		},
	}
}

func (rt *RuntimeIntegration) fridaPinnedDigest(version, arch string) string {
	if rt.fridaPinned != nil {
		return rt.fridaPinned[version+"/"+arch]
	}
	return fridaPinnedDigests[version+"/"+arch]
}

// fridaServerCached checks whether the exact matching frida-server binary and
// manifest are already cached locally so preflight checks do not falsely claim
// Frida is ready when an offline/blocked GitHub download would fail at runtime.
func (rt *RuntimeIntegration) fridaServerCached(version, arch string) bool {
	version = strings.TrimSpace(version)
	arch = strings.TrimSpace(arch)
	if !fridaReleaseVersion.MatchString(version) || (arch != "arm64" && arch != "arm" && arch != "x86_64" && arch != "x86") {
		return false
	}
	dir, err := workspaceDir(rt.store.Root, filepath.Join("tools", "frida", version, arch))
	if err != nil {
		return false
	}
	var cached fridaCachedBinary
	if raw := readFridaManifest(filepath.Join(dir, "manifest.json")); json.Unmarshal(raw, &cached) != nil || cached.Version != version || cached.Architecture != arch || strings.TrimSpace(cached.SHA256) == "" {
		return false
	}
	info, err := os.Lstat(filepath.Join(dir, "frida-server"))
	return err == nil && info.Mode().IsRegular() && info.Size() >= 64
}

// Downloads are version/ABI keyed and shared by every task. The official release
// asset's SHA256 is checked before bounded, streaming xz decompression.
func (rt *RuntimeIntegration) fridaBinary(ctx context.Context, version, arch string) (string, error) {
	var policyErr error
	ctx, policyErr = rt.downloadContext(ctx)
	if policyErr != nil {
		return "", policyErr
	}
	if !fridaReleaseVersion.MatchString(version) || (arch != "arm64" && arch != "arm" && arch != "x86_64" && arch != "x86") {
		return "", fmt.Errorf("Frida 版本或设备架构无效")
	}
	rt.fridaMu.Lock()
	defer rt.fridaMu.Unlock()
	dir, err := workspaceDir(rt.store.Root, filepath.Join("tools", "frida", version, arch))
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "frida-server")
	var cached fridaCachedBinary
	if raw := readFridaManifest(filepath.Join(dir, "manifest.json")); json.Unmarshal(raw, &cached) == nil && cached.Version == version && cached.Architecture == arch {
		if sum, e := fridaFileHash(path, arch); e == nil && sum == cached.SHA256 {
			return path, nil
		}
	}
	client := rt.fridaClient
	if client == nil {
		client = fridaDownloadClient()
	}
	get := func(requestCtx context.Context, address, accept string, metadata bool) (*http.Response, error) {
		req, e := http.NewRequestWithContext(requestCtx, "GET", address, nil)
		if e != nil {
			return nil, e
		}
		req.Header.Set("User-Agent", "Baiz-Frida-Environment/1")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		requestClient := *client
		if metadata && (requestClient.Timeout == 0 || requestClient.Timeout > 8*time.Second) {
			requestClient.Timeout = 8 * time.Second
		}
		response, e := requestClient.Do(req)
		if e != nil {
			return nil, fmt.Errorf("Frida 资源请求失败（%s）：%w", address, e)
		}
		if response.StatusCode != 200 {
			response.Body.Close()
			return nil, fmt.Errorf("Frida 资源暂不可用（HTTP %d）", response.StatusCode)
		}
		return response, nil
	}
	var raw []byte
	if metadata, e := get(ctx, "https://api.github.com/repos/frida/frida/releases/tags/"+version, "", true); e == nil {
		raw, err = io.ReadAll(io.LimitReader(metadata.Body, (4<<20)+1))
		metadata.Body.Close()
		if err != nil || len(raw) > 4<<20 {
			raw = nil
		}
	}
	var release struct {
		Assets []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	_ = json.Unmarshal(raw, &release)
	name := "frida-server-" + version + "-android-" + arch + ".xz"
	address, digest := "", ""
	for _, asset := range release.Assets {
		if asset.Name == name {
			address, digest = asset.URL, strings.TrimPrefix(asset.Digest, "sha256:")
			break
		}
	}
	wantURL := "https://github.com/frida/frida/releases/download/" + version + "/" + name
	if address == "" || len(digest) != 64 {
		// GitHub's anonymous API has a shared-IP rate limit. Its official asset
		// page publishes the same digest and remains usable without credentials.
		// Older releases publish no digest at all, so pinned verified hashes are
		// the last fallback.
		verified := rt.fridaPinnedDigest(version, arch)
		page, pageErr := get(ctx, "https://github.com/frida/frida/releases/expanded_assets/"+version, "", true)
		if pageErr != nil {
			if verified == "" {
				return "", pageErr
			}
		} else {
			body, readErr := io.ReadAll(io.LimitReader(page.Body, (4<<20)+1))
			page.Body.Close()
			if readErr != nil || len(body) > 4<<20 {
				if verified == "" {
					return "", fmt.Errorf("Frida 官方资源页无效")
				}
			} else if published := fridaHTMLDigest(body, name); published != "" {
				verified = published
			}
		}
		address, digest = wantURL, verified
	}
	u, e := url.Parse(address)
	if e != nil || u.String() != wantURL || len(digest) != 64 {
		return "", fmt.Errorf("官方发布缺少匹配架构或可验证的 Frida 文件指纹")
	}
	if _, e = hex.DecodeString(digest); e != nil {
		return "", fmt.Errorf("官方 Frida 文件指纹无效")
	}
	archive, err := os.CreateTemp(dir, "download-*.xz")
	if err != nil {
		return "", err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	// Domestic accelerators come first; the official endpoint is the fallback.
	// Bytes from any source must match the verified digest before deployment,
	// so a stale or tampered mirror is skipped rather than trusted.
	sources := githubSourcesContext(ctx, address, "application/octet-stream")
	var downloadErr error
	var sourceFailures []string
	downloaded := false
	recordSourceFailure := func(rawURL string, cause error) {
		if cause == nil {
			return
		}
		label := rawURL
		if parsed, parseErr := url.Parse(rawURL); parseErr == nil && parsed.Host != "" {
			label = parsed.Host
		}
		msg := strings.TrimSpace(cause.Error())
		if len(msg) > 140 {
			msg = msg[:140] + "…"
		}
		sourceFailures = append(sourceFailures, label+": "+msg)
	}
	for index, source := range sources {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		isMirrorSource := index < len(sources)-1
		sourceCtx, cancel := ctx, func() {}
		if isMirrorSource {
			sourceCtx, cancel = context.WithTimeout(withFridaMirrorCDNRedirect(ctx), fridaMirrorAttempt)
		}
		var lastSourceErr error
		for attempt := 0; attempt < 2; attempt++ {
			if err = sourceCtx.Err(); err != nil {
				lastSourceErr = err
				downloadErr = err
				break
			}
			response, e := get(sourceCtx, source.URL, source.Accept, false)
			if e != nil {
				lastSourceErr = e
				downloadErr = e
				// Move on quickly from an unreachable mirror instead of burning
				// a second full dial timeout; retry only on the final fallback.
				if !isMirrorSource && attempt == 0 && sourceCtx.Err() == nil {
					continue
				}
				break
			}
			if err = archive.Truncate(0); err != nil {
				response.Body.Close()
				cancel()
				return "", err
			}
			if _, err = archive.Seek(0, 0); err != nil {
				response.Body.Close()
				cancel()
				return "", err
			}
			h := sha256.New()
			n, copyErr := io.Copy(io.MultiWriter(archive, h), io.LimitReader(response.Body, (64<<20)+1))
			response.Body.Close()
			if copyErr != nil {
				lastSourceErr = fmt.Errorf("Frida 下载网络中断，未部署；可恢复任务后复用已验证缓存")
				downloadErr = lastSourceErr
				if attempt == 0 && sourceCtx.Err() == nil {
					continue
				}
				break
			}
			if n > 64<<20 || hex.EncodeToString(h.Sum(nil)) != digest {
				lastSourceErr = fmt.Errorf("Frida 文件大小或指纹不符，未部署")
				downloadErr = lastSourceErr
				break
			}
			downloaded = true
			break
		}
		cancel()
		if downloaded {
			break
		}
		recordSourceFailure(source.URL, lastSourceErr)
	}
	if !downloaded {
		if len(sourceFailures) > 1 {
			return "", fmt.Errorf("Frida 资源下载失败（已依次尝试 %d 个源：%s）；可检查网络/代理或通过 BAIZ_GITHUB_MIRROR 指定可用镜像", len(sourceFailures), strings.Join(sourceFailures, "；"))
		}
		if downloadErr == nil {
			downloadErr = fmt.Errorf("Frida 下载网络中断，未部署；可恢复任务后复用已验证缓存")
		}
		return "", downloadErr
	}
	if err = archive.Close(); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "server-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	compressed, err := os.Open(archive.Name())
	if err != nil {
		return "", err
	}
	defer compressed.Close()
	out, err := (xz.ReaderConfig{DictCap: 64 << 20}).NewReader(compressed)
	if err != nil {
		return "", fmt.Errorf("Frida资源解压失败: %w", err)
	}
	n, copyErr := io.Copy(file, io.LimitReader(&fridaContextReader{ctx: ctx, reader: out}, (256<<20)+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n > 256<<20 {
		return "", fmt.Errorf("Frida资源解压失败或超过大小上限")
	}
	sum, err := fridaFileHash(file.Name(), arch)
	if err != nil {
		return "", err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	encoded, _ := json.Marshal(fridaCachedBinary{Version: version, Architecture: arch, SHA256: sum})
	if err = workspaceWrite(rt.store.Root, filepath.Join("tools", "frida", version, arch, "manifest.json"), encoded); err != nil {
		return "", err
	}
	return path, nil
}

// Some Frida CLI failures exit with code zero; the protocol diagnostic must
// invalidate readiness independently of the shell's exit status.
func fridaConnectionFailed(output string) bool {
	value := strings.ToLower(output)
	for _, pattern := range []string{"protocolerror", "unable to connect", "unable to communicate with remote frida-server", "connection is closed", "connection terminated"} {
		if strings.Contains(value, pattern) {
			return true
		}
	}
	return false
}

var fridaInvocation = regexp.MustCompile(`(?is)(frida[^\n]*\s-(H|D|U)\b|import\s+frida\b)`)

func fridaCommandFailed(command, output string) bool {
	return fridaInvocation.MatchString(command) && fridaConnectionFailed(output)
}

type fridaContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *fridaContextReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.reader.Read(p)
}
