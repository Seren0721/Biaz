package platform

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/adler32"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"baiz/internal/device"
	"baiz/internal/host"
)

const (
	unpackScanWindow   = 16 << 20
	unpackScanRegion   = 512 << 20
	unpackScanTotal    = 1536 << 20
	unpackDexPadding   = 1 << 20
	unpackDexMaxSize   = 256 << 20
	unpackChunkTimeout = 90 * time.Second
)

// unpackMemoryDex is one repaired dex recovered from process memory.
type unpackMemoryDex struct {
	Data       []byte
	ClassCount int
	Address    uint64
	Repaired   bool
}

// zeroInjectionDump reads decrypted dex copies from /proc/<pid>/mem without
// injecting anything into the target. It returns an empty slice (not an error)
// when the address space simply contains no dex, so the agent can try Frida.
func (rt *RuntimeIntegration) zeroInjectionDump(ctx context.Context, taskID, stateID, serial, pid string) ([]unpackMemoryDex, error) {
	adb, err := unpackADBPath()
	if err != nil {
		return nil, err
	}
	maps, err := runUnpackADB(ctx, adb, serial, 30*time.Second, "exec-out", "cat", "/proc/"+pid+"/maps")
	if err != nil || len(maps) == 0 {
		return nil, fmt.Errorf("读取进程 %s 的内存映射失败（需要 adb root）", pid)
	}
	regions := unpackScanRegions(parseUnpackMaps(maps))
	if len(regions) == 0 {
		return nil, errors.New("没有可扫描的匿名内存段")
	}
	seen := map[[sha256.Size]byte]bool{}
	result := []unpackMemoryDex{}
	var scanned uint64
	lastReport := time.Now()
	for _, region := range regions {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if scanned >= unpackScanTotal {
			break
		}
		limit := region.end - region.start
		if limit > unpackScanRegion {
			limit = unpackScanRegion
		}
		limit = min(limit, unpackScanTotal-scanned)
		offset := uint64(0)
		for offset < limit {
			chunk := min(uint64(unpackScanWindow), limit-offset)
			data, _ := readUnpackMemory(ctx, adb, serial, pid, region.start+offset, chunk)
			scanned += uint64(len(data))
			if len(data) >= 112 {
				for _, hit := range findDexMagic(data) {
					address := region.start + offset + uint64(hit)
					dex, err := readUnpackDex(ctx, adb, serial, pid, address, region.end)
					if err != nil || dex == nil {
						continue
					}
					sum := sha256.Sum256(dex.Data)
					if seen[sum] {
						continue
					}
					seen[sum] = true
					result = append(result, *dex)
				}
			}
			if time.Since(lastReport) > 4*time.Second {
				lastReport = time.Now()
				rt.unpackDeviceProgress(ctx, taskID, stateID, "", "", "", "zero-injection-scan", fmt.Sprintf("零注入扫描内存 DEX：已扫描 %d MB，命中 %d 个", scanned>>20, len(result)))
			}
			if uint64(len(data)) < chunk {
				// dd stops at an unmapped hole; skip one page and continue.
				advance := (uint64(len(data))/4096 + 1) * 4096
				if advance == 0 {
					advance = 4096
				}
				offset += advance
			} else {
				offset += chunk
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ClassCount != result[j].ClassCount {
			return result[i].ClassCount > result[j].ClassCount
		}
		return result[i].Address < result[j].Address
	})
	return result, nil
}

type unpackMapRegion struct {
	start, end uint64
	name       string
}

func parseUnpackMaps(raw []byte) []unpackMapRegion {
	regions := []unpackMapRegion{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		bounds := strings.SplitN(fields[0], "-", 2)
		if len(bounds) != 2 {
			continue
		}
		start, err := strconv.ParseUint(bounds[0], 16, 64)
		if err != nil {
			continue
		}
		end, err := strconv.ParseUint(bounds[1], 16, 64)
		if err != nil || end <= start {
			continue
		}
		perms := fields[1]
		if len(perms) < 1 || perms[0] != 'r' {
			continue
		}
		name := ""
		if len(fields) > 5 {
			name = strings.Join(fields[5:], " ")
		}
		regions = append(regions, unpackMapRegion{start: start, end: end, name: name})
	}
	return regions
}

// unpackScanRegions keeps anonymous/decrypted code heaps and drops file-backed
// mappings whose contents are not the runtime-decrypted business dex.
func unpackScanRegions(regions []unpackMapRegion) []unpackMapRegion {
	excluded := []string{
		"/system/", "/apex/", "/vendor/", "/product/", "/data/app/",
		"/data/dalvik-cache/", ".so", ".art", ".vdex", ".odex", ".oat",
		".jar", ".zip", ".apk", ".ttf", "/dev/",
	}
	result := []unpackMapRegion{}
	for _, region := range regions {
		name := region.name
		if name != "" && !strings.HasPrefix(name, "[anon:") && !strings.HasPrefix(name, "[heap") && !strings.HasPrefix(name, "/memfd:") && !strings.Contains(name, "ashmem") {
			continue
		}
		skip := false
		for _, bad := range excluded {
			if strings.Contains(name, bad) && !(bad == "/dev/" && strings.Contains(name, "ashmem")) {
				skip = true
				break
			}
		}
		if skip || region.end-region.start < 4096 {
			continue
		}
		result = append(result, region)
	}
	sort.SliceStable(result, func(i, j int) bool {
		return unpackRegionPriority(result[i].name) > unpackRegionPriority(result[j].name)
	})
	return result
}

func unpackRegionPriority(name string) int {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "dalvik") || strings.Contains(lower, "dex"):
		return 4
	case strings.Contains(lower, "scudo"):
		return 3
	case name == "" || strings.HasPrefix(name, "[anon:") || strings.HasPrefix(name, "[heap"):
		return 2
	}
	return 1
}

func findDexMagic(data []byte) []int {
	hits := []int{}
	for i := 0; i+112 <= len(data); {
		index := bytes.Index(data[i:], []byte("dex\n"))
		if index < 0 {
			break
		}
		at := i + index
		if at+112 <= len(data) && data[at+4] == '0' && data[at+5] == '3' && data[at+7] == 0 && binary.LittleEndian.Uint32(data[at+36:at+40]) == 112 && binary.LittleEndian.Uint32(data[at+40:at+44]) == 0x12345678 {
			hits = append(hits, at)
		}
		i = at + 4
	}
	return hits
}

func readUnpackDex(ctx context.Context, adb, serial, pid string, address, regionEnd uint64) (*unpackMemoryDex, error) {
	header, err := readUnpackMemory(ctx, adb, serial, pid, address, 112)
	if err != nil || len(header) < 112 {
		return nil, fmt.Errorf("读取 dex header 失败")
	}
	fileSize := uint64(binary.LittleEndian.Uint32(header[32:36]))
	readSize := fileSize + unpackDexPadding
	if fileSize < 112 {
		readSize = unpackDexPadding
	}
	if readSize > unpackDexMaxSize {
		return nil, fmt.Errorf("dex 体积异常")
	}
	if available := regionEnd - address; available < readSize {
		readSize = available
	}
	raw, err := readUnpackMemory(ctx, adb, serial, pid, address, readSize)
	if err != nil || len(raw) < 112 {
		return nil, fmt.Errorf("读取 dex 内容失败")
	}
	if fileSize >= 112 && fileSize <= uint64(len(raw)) && adler32.Checksum(raw[12:fileSize]) == binary.LittleEndian.Uint32(raw[8:12]) {
		classes := binary.LittleEndian.Uint32(raw[96:100])
		if classes == 0 {
			return nil, nil
		}
		return &unpackMemoryDex{Data: append([]byte(nil), raw[:fileSize]...), ClassCount: int(classes), Address: address}, nil
	}
	// The packer rewrote file_size; keep the extra padding and rebuild the
	// signature/checksum exactly as the knowledge base prescribes.
	if fileSize > uint64(len(raw)) {
		return nil, fmt.Errorf("dex header 声明的长度超出可读范围")
	}
	data := append([]byte(nil), raw...)
	binary.LittleEndian.PutUint32(data[32:36], uint32(len(data)))
	sum := sha1.Sum(data[32:])
	copy(data[12:32], sum[:])
	binary.LittleEndian.PutUint32(data[8:12], adler32.Checksum(data[12:]))
	classes := binary.LittleEndian.Uint32(data[96:100])
	if classes == 0 {
		return nil, nil
	}
	return &unpackMemoryDex{Data: data, ClassCount: int(classes), Address: address, Repaired: true}, nil
}

type unpackCappedBuffer struct {
	data  []byte
	limit int
}

func (b *unpackCappedBuffer) Write(p []byte) (int, error) {
	if len(b.data) >= b.limit {
		return len(p), nil
	}
	n := len(p)
	if len(b.data)+n > b.limit {
		n = b.limit - len(b.data)
	}
	b.data = append(b.data, p[:n]...)
	return len(p), nil
}

func unpackADBPath() (string, error) {
	if binary := os.Getenv("BAIZ_ADB_BIN"); binary != "" && host.Executable(binary) {
		return binary, nil
	}
	if binary, err := exec.LookPath("adb"); err == nil {
		return binary, nil
	}
	for _, dir := range strings.Split(toolSearchPath(), string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		if binary := host.FindExecutable(dir, "adb"); binary != "" {
			return binary, nil
		}
	}
	return "", errors.New("未找到 adb，无法读取进程内存")
}

func runUnpackADB(ctx context.Context, adb, serial string, timeout time.Duration, args ...string) ([]byte, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, adb, append([]string{"-s", serial}, args...)...)
	out := &unpackCappedBuffer{limit: 8 << 20}
	errOut := &unpackCappedBuffer{limit: 8 << 10}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.WaitDelay = time.Second
	err := host.RunServiceClient(cmd)
	return out.data, err
}

func readUnpackMemory(ctx context.Context, adb, serial, pid string, address, length uint64) ([]byte, error) {
	if length == 0 {
		return nil, nil
	}
	page := address &^ 4095
	skipWithin := address - page
	pages := (skipWithin + length + 4095) / 4096
	if pages > (unpackScanWindow+unpackDexPadding)/4096+2 {
		return nil, fmt.Errorf("单次读取超出上限")
	}
	script := fmt.Sprintf("dd if=/proc/%s/mem bs=4096 skip=%d count=%d 2>/dev/null", pid, page/4096, pages)
	data, err := runUnpackADB(ctx, adb, serial, unpackChunkTimeout, "exec-out", "sh", "-c", script)
	if uint64(len(data)) <= skipWithin {
		return nil, err
	}
	end := skipWithin + length
	if end > uint64(len(data)) {
		end = uint64(len(data))
	}
	return data[skipWithin:end], err
}

// launchUnpackApp installs the verified original sample and launches it so the
// packer decrypts its dex in memory.
func (rt *RuntimeIntegration) launchUnpackApp(ctx context.Context, lab *device.Lab, taskID, stateID string, t Task) (string, string, error) {
	var sample Sample
	var path string
	err := rt.store.transaction(func(tx *sql.Tx) error {
		for _, sampleID := range taskSampleIDs(t) {
			loaded, e := get[Sample](tx, "sample", sampleID)
			if e != nil {
				return e
			}
			if loaded.Platform == "android" {
				sample = loaded
				return nil
			}
		}
		return errors.New("任务没有 Android 样本")
	})
	if err != nil {
		return "", "", err
	}
	if path, err = rt.store.sampleFile(sample); err != nil {
		return "", "", err
	}
	identity, err := device.ReadAPKIdentity(path)
	if err != nil || identity.Package == "" {
		return "", "", fmt.Errorf("无法从样本读取包名：%v", err)
	}
	rt.unpackDevice(ctx, taskID, stateID, "", "", "", "安装原始 APK 到模拟器")
	pkg, err := lab.EnsureSampleAPK(ctx, path, sample.SHA256, true)
	if err != nil {
		return "", "", fmt.Errorf("安装原始 APK 失败：%w", err)
	}
	rt.unpackDevice(ctx, taskID, stateID, "", "", "", "启动 App 并等待壳解密 DEX")
	if out, err := lab.Command(ctx, "shell", "monkey", "-p", pkg, "-c", "android.intent.category.LAUNCHER", "1"); err == nil && !bytes.Contains(out, []byte("No activities found")) {
		return pkg, path, nil
	}
	out, err := lab.Command(ctx, "shell", "cmd", "package", "resolve-activity", "--brief", pkg)
	component := ""
	if err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) > 1 && strings.Contains(lines[len(lines)-1], "/") {
			component = strings.TrimSpace(lines[len(lines)-1])
		}
	}
	if component == "" {
		return "", "", errors.New("无法解析 App 的启动 Activity")
	}
	if _, err = lab.Command(ctx, "shell", "am", "start", "-n", component); err != nil {
		return "", "", fmt.Errorf("启动 App 失败：%w", err)
	}
	return pkg, path, nil
}

func waitUnpackPID(ctx context.Context, lab *device.Lab, pkg string) (string, error) {
	for attempt := 0; attempt < 30; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		out, err := lab.Command(ctx, "shell", "pidof", pkg)
		if err == nil {
			for _, field := range strings.Fields(string(out)) {
				if pid, e := strconv.Atoi(field); e == nil && pid > 0 {
					return strconv.Itoa(pid), nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("App %s 启动后未找到进程；可能在模拟器环境中崩溃", pkg)
}

// prepareZeroInjection runs install/launch plus the memory scan and stores the
// repaired dex under unpacked/dex. Zero hits are returned without an error.
func (rt *RuntimeIntegration) prepareZeroInjection(ctx context.Context, taskID, stateID string, t Task, lab *device.Lab) (int, error) {
	pkg, _, err := rt.launchUnpackApp(ctx, lab, taskID, stateID, t)
	if err != nil {
		return 0, err
	}
	pid, err := waitUnpackPID(ctx, lab, pkg)
	if err != nil {
		return 0, err
	}
	rt.unpackLog(taskID, stateID, UnpackLog{Source: "host", Level: "info", Title: "目标 App 进程已就绪", Detail: fmt.Sprintf("%s（PID %s）", pkg, pid)})
	time.Sleep(1500 * time.Millisecond)
	if !lab.RootAvailable(ctx) {
		return 0, errors.New("模拟器未获得 root，无法读取 /proc/<pid>/mem；请使用 google_apis（userdebug）镜像")
	}
	rt.unpackDevice(ctx, taskID, stateID, "", "", "", "零注入扫描内存 DEX")
	root, err := rt.store.taskDirectory(t)
	if err != nil {
		return 0, err
	}
	dexDir := filepath.Join(root, "unpacked", "dex")
	if err = os.MkdirAll(dexDir, 0700); err != nil {
		return 0, err
	}
	dex, err := rt.zeroInjectionDump(ctx, taskID, stateID, lab.Serial, pid)
	if err != nil {
		return 0, err
	}
	if len(dex) == 0 {
		rt.unpackLog(taskID, stateID, UnpackLog{Source: "host", Level: "warn", Title: "零注入未扫描到有效 DEX", Detail: "将尝试准备 Frida 回退通道并交由脱壳 Agent 进一步核查"})
		return 0, nil
	}
	written := []string{}
	for i, item := range dex {
		name := "classes.dex"
		if i > 0 {
			name = fmt.Sprintf("classes%d.dex", i+1)
		}
		path := filepath.Join(dexDir, name)
		temp := path + ".tmp"
		if err = os.WriteFile(temp, item.Data, 0600); err != nil {
			return 0, err
		}
		if err = os.Rename(temp, path); err != nil {
			return 0, err
		}
		written = append(written, name)
	}
	totalClasses := totalDexClasses(dex)
	repairedCount := repairedDexCount(dex)
	facts := map[string]any{
		"method":         "zero_injection",
		"process":        pkg,
		"pid":            pid,
		"dex_files":      written,
		"classes":        totalClasses,
		"repaired_count": repairedCount,
	}
	raw, _ := json.MarshalIndent(facts, "", "  ")
	_ = workspaceWrite(root, filepath.Join("unpacked", "host-dump.json"), raw)
	summary := fmt.Sprintf("零注入已导出 %d 个 DEX（%d 个类，修复 header %d 个）", len(dex), totalClasses, repairedCount)
	_ = rt.updateUnpack(taskID, stateID, func(task *Task, s *UnpackState) {
		s.DexFiles = append([]string(nil), written...)
		s.ClassCount = totalClasses
		appendUnpackLog(s, UnpackLog{Source: "host", Level: "success", Title: "零注入导出内存 DEX 完成", Detail: summary})
	})
	rt.unpackEvent(taskID, "unpack_stage", summary)
	return len(dex), nil
}

func totalDexClasses(dex []unpackMemoryDex) int {
	total := 0
	for _, item := range dex {
		total += item.ClassCount
	}
	return total
}

func repairedDexCount(dex []unpackMemoryDex) int {
	count := 0
	for _, item := range dex {
		if item.Repaired {
			count++
		}
	}
	return count
}
