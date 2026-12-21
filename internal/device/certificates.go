package device

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const systemCAStore = "/system/etc/security/cacerts"

type CertificateLease struct {
	Directory        string            `json:"directory"`
	Filename         string            `json:"filename"`
	FileSHA256       string            `json:"file_sha256"`
	Owner            string            `json:"owner"`
	MountID          string            `json:"mount_id,omitempty"`
	SharedMountOwner string            `json:"shared_mount_owner,omitempty"`
	Original         map[string]string `json:"original"`
}

var caDirPattern = regexp.MustCompile(`^/data/local/tmp/baiz-ca-[a-f0-9]{32}$`)
var caNamePattern = regexp.MustCompile(`^[a-f0-9]{8}\.[0-9]+$`)

func (l *Lab) PlanCertificate(ctx context.Context, certificate []byte) (*CertificateLease, error) {
	if l.Emulator {
		uid, e := l.Command(ctx, "shell", "id", "-u")
		if e != nil || strings.TrimSpace(string(uid)) != "0" {
			return nil, fmt.Errorf("模拟器尚未 Root，请先在设备页启用 Root，或手动配置证书")
		}
	} else if !l.RootAvailable(ctx) {
		return nil, fmt.Errorf("自动系统 CA 需要 Root 权限：请在设备上允许 Baiz 的 su 请求后重试，或手动配置 App 信任")
	}
	sdk, e := l.Command(ctx, "shell", "getprop", "ro.build.version.sdk")
	api, _ := strconv.Atoi(strings.TrimSpace(string(sdk)))
	if e == nil && api >= 34 {
		return nil, fmt.Errorf("Android %d（API %d）使用 Conscrypt APEX 证书存储；当前自动安装尚未覆盖应用挂载命名空间，请下载设备 CA 并配置测试 App 信任，再核验握手。Root 已通过检查，重复开启 Root 无法解决此限制", api-20, api)
	}
	if e != nil || api < 26 || api > 33 {
		return nil, fmt.Errorf("此版本的系统 CA 自动配置尚未验证，请手动配置证书（当前支持 Android 8–13）")
	}
	mount, e := l.Command(ctx, "shell", "cat", "/proc/self/mountinfo")
	if e != nil {
		return nil, e
	}
	mounted := certificateMount(string(mount))
	sharedOwner := ""
	if mounted != nil && !certificateOverlay(mounted) {
		// A prior Baiz installation can keep its own CA mount. Add one public
		// certificate to that existing store; never replace or unmount it.
		marker, err := l.Command(ctx, "shell", "cat", systemCAStore+"/.baiz-owner")
		sharedOwner = strings.TrimSpace(string(marker))
		if err != nil || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(sharedOwner) || mounted[3] != "/local/tmp/baiz-ca-"+sharedOwner+"/roots" {
			return nil, fmt.Errorf("系统 CA 目录已有其他挂载，未覆盖其证书配置")
		}
	}
	block, rest := pem.Decode(certificate)
	if block == nil || block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
		return nil, fmt.Errorf("CA PEM 无效")
	}
	cert, e := x509.ParseCertificate(block.Bytes)
	if e != nil || !cert.IsCA {
		return nil, fmt.Errorf("不是有效的 CA 证书")
	}
	hash := md5.Sum(cert.RawSubject)
	sum := sha256.Sum256(certificate)
	nonce := make([]byte, 16)
	if _, e = rand.Read(nonce); e != nil {
		return nil, e
	}
	original, e := l.certificateFiles(ctx)
	if e != nil {
		return nil, e
	}
	prefix := fmt.Sprintf("%08x", binary.LittleEndian.Uint32(hash[:4]))
	name := ""
	for i := 0; i < 1024; i++ {
		candidate := fmt.Sprintf("%s.%d", prefix, i)
		if _, exists := original[candidate]; !exists {
			name = candidate
			break
		}
	}
	if name == "" {
		return nil, fmt.Errorf("CA 同名证书槽位已满")
	}
	lease := &CertificateLease{Directory: "/data/local/tmp/baiz-ca-" + hex.EncodeToString(nonce), Filename: name, FileSHA256: hex.EncodeToString(sum[:]), Owner: hex.EncodeToString(nonce), Original: original, SharedMountOwner: sharedOwner}
	if mounted != nil && !certificateOverlay(mounted) {
		lease.MountID = mounted[0]
	}
	return lease, nil
}

// certificateMounts lists every mount at the system CA directory, oldest
// first as mountinfo reports them.
func certificateMounts(text string) [][]string {
	var found [][]string
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) > 5 && f[4] == systemCAStore {
			found = append(found, f)
		}
	}
	return found
}

// certificateMount returns the topmost mount at the system CA directory.
// Mounts stacked at the same point appear oldest first, so the last match is
// the one callers must verify or unmount.
func certificateMount(text string) []string {
	all := certificateMounts(text)
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1]
}

// certificateOverlay recognizes platform directory overlays (for example the
// tmpfs mirror Magisk uses to expose module-modified certificates). They bind
// the directory onto itself or a tmpfs root, so stacking a Baiz lease on top
// copies every visible certificate and unmounting restores the overlay intact.
func certificateOverlay(f []string) bool {
	return f[3] == f[4] || f[3] == "/"
}
func (l *Lab) certificateFiles(ctx context.Context) (map[string]string, error) {
	out, e := l.Command(ctx, "shell", "sh", "-c", `'sha256sum /system/etc/security/cacerts/*'`)
	if e != nil || len(out) > 256<<10 {
		return nil, fmt.Errorf("无法读取系统 CA 指纹清单")
	}
	result := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || len(f[0]) != 64 || !caNamePattern.MatchString(filepath.Base(f[1])) {
			return nil, fmt.Errorf("系统 CA 清单格式不支持")
		}
		if _, e = hex.DecodeString(f[0]); e != nil {
			return nil, e
		}
		result[filepath.Base(f[1])] = f[0]
	}
	if len(result) == 0 || len(result) > 1024 {
		return nil, fmt.Errorf("系统 CA 清单数量异常")
	}
	return result, nil
}
func validLease(c *CertificateLease) bool {
	return c != nil && caDirPattern.MatchString(c.Directory) && caNamePattern.MatchString(c.Filename) && len(c.FileSHA256) == 64 && c.Owner == strings.TrimPrefix(c.Directory, "/data/local/tmp/baiz-ca-")
}
func (l *Lab) InstallCertificate(ctx context.Context, c *CertificateLease, certificate []byte) error {
	if !validLease(c) {
		return fmt.Errorf("CA 安装记录无效")
	}
	sum := sha256.Sum256(certificate)
	if hex.EncodeToString(sum[:]) != c.FileSHA256 {
		return fmt.Errorf("CA 内容发生改变")
	}
	if c.SharedMountOwner != "" {
		if err := l.checkSharedCertificateMount(ctx, c); err != nil {
			return err
		}
		files, err := l.certificateFiles(ctx)
		if err != nil {
			return err
		}
		if !sameCertificates(files, c.Original) {
			return fmt.Errorf("系统 CA 在准备后发生变化，未写入")
		}
	}
	// The lease directory stays owned by the adb shell identity so the
	// certificate and script can be pushed into it; the privileged install
	// script copies and re-owns everything it mounts.
	if _, e := l.Command(ctx, "shell", "mkdir", "-p", "-m", "700", c.Directory); e != nil {
		return e
	}
	temporary, e := os.MkdirTemp("", "baiz-ca-public-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(temporary)
	path := filepath.Join(temporary, c.Filename)
	if e = os.WriteFile(path, certificate, 0600); e != nil {
		return e
	}
	if _, e = l.Command(ctx, "push", path, c.Directory+"/"+c.Filename); e != nil {
		return e
	}
	script := fmt.Sprintf(`set -e
D='%s'
S='/system/etc/security/cacerts'
test -d "$D"
# Re-installing the same lease (for example after a reboot) is a no-op when
# its verified mount is already in place; never stack a second bind mount.
if grep -qF " /local/tmp/baiz-ca-%s/roots $S " /proc/self/mountinfo; then
  [ "$(cat "$S/.baiz-owner")" = '%s' ]
  exit 0
fi
rm -rf "$D/roots"
mkdir "$D/roots"
cp -p "$S"/* "$D/roots/"
cp "$D/%s" "$D/roots/%s"
printf '%%s' '%s' > "$D/roots/.baiz-owner"
chmod 755 "$D/roots"
chmod 644 "$D/roots/"*
chown root:root "$D/roots" "$D/roots/"*
chcon u:object_r:system_file:s0 "$D/roots" "$D/roots/"* "$D/roots/.baiz-owner"
mount --bind "$D/roots" "$S"
`, c.Directory, c.Owner, c.Owner, c.Filename, c.Filename, c.Owner)
	if c.SharedMountOwner != "" {
		script = fmt.Sprintf(`set -e
S='/system/etc/security/cacerts'
[ "$(cat "$S/.baiz-owner")" = '%s' ]
(set -C; cat '%s/%s' > "$S/%s")
chmod 644 "$S/%s"
chown root:root "$S/%s"
chcon u:object_r:system_file:s0 "$S/%s"
`, c.SharedMountOwner, c.Directory, c.Filename, c.Filename, c.Filename, c.Filename, c.Filename)
	}
	local := filepath.Join(temporary, "install.sh")
	if e = os.WriteFile(local, []byte(script), 0600); e != nil {
		return e
	}
	if _, e = l.Command(ctx, "push", local, c.Directory+"/install.sh"); e != nil {
		return e
	}
	if _, e = l.privilegedScript(ctx, c.Directory+"/install.sh"); e != nil {
		return fmt.Errorf("临时系统 CA 配置失败，保留恢复记录")
	}
	mounts, e := l.Command(ctx, "shell", "cat", "/proc/self/mountinfo")
	if e != nil {
		return e
	}
	if c.SharedMountOwner != "" {
		installed, err := l.CertificateInstalled(ctx, c, certificate)
		if err != nil {
			return err
		}
		if !installed {
			return fmt.Errorf("追加的设备 CA 未核验通过，保留恢复记录")
		}
		return nil
	}
	f := certificateMount(string(mounts))
	if len(f) == 0 || !strings.HasSuffix(f[3], strings.TrimPrefix(c.Directory, "/data")+"/roots") {
		return fmt.Errorf("系统 CA 挂载归属未确认")
	}
	c.MountID = f[0]
	return nil
}
func (l *Lab) RestoreCertificate(ctx context.Context, c *CertificateLease) error {
	if !validLease(c) {
		return fmt.Errorf("CA 恢复记录无效")
	}
	if c.SharedMountOwner != "" {
		return l.restoreSharedCertificate(ctx, c)
	}
	mounts, e := l.Command(ctx, "shell", "cat", "/proc/self/mountinfo")
	if e != nil {
		return e
	}
	text := string(mounts)
	leaseRoot := strings.TrimPrefix(c.Directory, "/data") + "/roots"
	top := certificateMount(text)
	if top != nil && strings.HasSuffix(top[3], leaseRoot) {
		if c.MountID != "" && top[0] != c.MountID {
			return fmt.Errorf("CA 挂载已改变，未卸载其他配置")
		}
		marker, e := l.Command(ctx, "shell", "cat", systemCAStore+"/.baiz-owner")
		if e != nil || strings.TrimSpace(string(marker)) != c.Owner {
			return fmt.Errorf("CA 挂载标记不匹配，未卸载")
		}
		files, e := l.certificateFiles(ctx)
		if e != nil {
			return e
		}
		if files[c.Filename] != c.FileSHA256 {
			return fmt.Errorf("任务 CA 已改变，未删除")
		}
		delete(files, c.Filename)
		if len(files) != len(c.Original) {
			return fmt.Errorf("系统 CA 出现其他变更，未覆盖这些变更")
		}
		for name, hash := range c.Original {
			if files[name] != hash {
				return fmt.Errorf("系统 CA 出现其他变更，未覆盖这些变更")
			}
		}
		if output, err := l.privileged(ctx, "umount", systemCAStore); err != nil {
			message := strings.TrimSpace(string(output))
			if message == "" {
				message = err.Error()
			}
			if !strings.Contains(strings.ToLower(message), "busy") {
				return fmt.Errorf("任务 CA 挂载恢复失败：%s", message)
			}
			// Only detach this verified, unchanged task-owned bind mount. Never force
			// unmount or touch any other namespace / certificate configuration.
			current, readErr := l.Command(ctx, "shell", "cat", "/proc/self/mountinfo")
			if readErr != nil {
				return readErr
			}
			owned := certificateMount(string(current))
			if owned == nil || owned[0] != top[0] || owned[3] != top[3] {
				return fmt.Errorf("CA 挂载在恢复中发生变化，保留现场")
			}
			if retry, retryErr := l.privileged(ctx, "umount", "-l", systemCAStore); retryErr != nil {
				return fmt.Errorf("任务 CA 延迟卸载失败：%s（%w）", strings.TrimSpace(string(retry)), retryErr)
			}
		}
		after, verifyErr := l.Command(ctx, "shell", "cat", "/proc/self/mountinfo")
		if verifyErr != nil {
			return verifyErr
		}
		for _, left := range certificateMounts(string(after)) {
			if strings.HasSuffix(left[3], leaseRoot) {
				return fmt.Errorf("任务 CA 挂载仍存在，保留恢复记录")
			}
		}
	} else {
		// The lease is not mounted. A platform overlay under the store is fine,
		// but never delete a lease directory whose mount is still present below
		// someone else's mount.
		for _, m := range certificateMounts(text) {
			if strings.HasSuffix(m[3], leaseRoot) {
				return fmt.Errorf("CA 挂载被其他挂载覆盖，保留恢复记录")
			}
		}
	}
	// Delete only the exact host-created, random lease directory after unmount.
	_, e = l.privileged(ctx, "rm", "-rf", c.Directory)
	return e
}

func sameCertificates(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for name, sum := range b {
		if a[name] != sum {
			return false
		}
	}
	return true
}
func (l *Lab) checkSharedCertificateMount(ctx context.Context, c *CertificateLease) error {
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.SharedMountOwner) || c.MountID == "" {
		return fmt.Errorf("共享 CA 挂载记录无效")
	}
	raw, err := l.Command(ctx, "shell", "cat", "/proc/self/mountinfo")
	if err != nil {
		return err
	}
	mount := certificateMount(string(raw))
	if mount == nil || mount[0] != c.MountID || mount[3] != "/local/tmp/baiz-ca-"+c.SharedMountOwner+"/roots" {
		return fmt.Errorf("已有 CA 挂载发生变化，保留现场")
	}
	marker, err := l.Command(ctx, "shell", "cat", systemCAStore+"/.baiz-owner")
	if err != nil || strings.TrimSpace(string(marker)) != c.SharedMountOwner {
		return fmt.Errorf("已有 CA 挂载归属发生变化，未修改")
	}
	return nil
}
func (l *Lab) restoreSharedCertificate(ctx context.Context, c *CertificateLease) error {
	if err := l.checkSharedCertificateMount(ctx, c); err != nil {
		return err
	}
	files, err := l.certificateFiles(ctx)
	if err != nil {
		return err
	}
	sum, present := files[c.Filename]
	if present && sum != c.FileSHA256 {
		return fmt.Errorf("设备 CA 内容已改变，未删除")
	}
	delete(files, c.Filename)
	if !sameCertificates(files, c.Original) {
		return fmt.Errorf("系统 CA 出现其他变更，保留恢复记录")
	}
	if present {
		if _, err = l.privileged(ctx, "rm", "-f", systemCAStore+"/"+c.Filename); err != nil {
			return err
		}
	}
	remaining, err := l.certificateFiles(ctx)
	if err != nil {
		return err
	}
	if !sameCertificates(remaining, c.Original) {
		return fmt.Errorf("设备 CA 移除后清单不匹配，保留恢复记录")
	}
	// The previous Baiz mount and every original certificate remain intact.
	_, err = l.privileged(ctx, "rm", "-rf", c.Directory)
	return err
}
