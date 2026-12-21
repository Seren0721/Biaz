package platform

import (
	"archive/zip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/adler32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const unpackFactsRelative = "unpacked/unpack-facts.json"

type unpackArtifactDex struct {
	Name       string
	Data       []byte
	ClassCount int
	Repaired   bool
}

// unpackFinalResult carries the validated artifacts into completeUnpack, which
// persists them and resumes the task.
type unpackFinalResult struct {
	Method           string
	DexFiles         []string
	ClassCount       int
	FactsPath        string
	Notes            string
	Artifact         *Sample
	ArtifactBlobPath string
}

func (rt *RuntimeIntegration) finalizeUnpack(ctx context.Context, taskID, stateID string, t Task, output string, agentErr error, hostDex int) (unpackFinalResult, error) {
	root, err := rt.store.taskDirectory(t)
	if err != nil {
		return unpackFinalResult{}, err
	}
	dexDir := filepath.Join(root, "unpacked", "dex")
	items, fridaDex, err := readUnpackArtifacts(dexDir)
	if err != nil {
		return unpackFinalResult{}, err
	}
	factsPath := filepath.Join(root, unpackFactsRelative)
	facts, factsOK := loadUnpackFacts(factsPath)
	method := deriveUnpackMethod(facts, hostDex, fridaDex, len(items) > 0)
	if len(items) == 0 {
		carrier := strings.TrimSpace(stringValue(facts["carrier"]))
		if carrier != "" || method == "not_required" {
			synthesized := !factsOK
			if synthesized {
				facts = map[string]any{
					"carrier":        carrier,
					"method":         "not_required",
					"host_generated": true,
					"coverage":       map[string]any{"restored": []string{}, "gaps": []string{"Agent 判断业务不在 dex，未产出脱壳 DEX"}},
				}
			} else {
				facts["method"] = "not_required"
			}
			if err = writeUnpackFacts(factsPath, facts); err != nil {
				return unpackFinalResult{}, err
			}
			notes := "业务载体为" + carrier
			if carrier == "" {
				notes = "脱壳 Agent 判断无需脱壳"
			}
			return unpackFinalResult{Method: "not_required", FactsPath: unpackFactsRelative, Notes: notes}, nil
		}
		message := "未恢复出可用的 DEX 产物"
		if agentErr != nil {
			message += "（脱壳 Agent：" + agentErr.Error() + "）"
		}
		if tail := tailText(output, 600); tail != "" {
			message += "；Agent 输出尾部：" + tail
		}
		return unpackFinalResult{}, errors.New(message)
	}
	if ctx.Err() != nil {
		return unpackFinalResult{}, ctx.Err()
	}
	names, err := writeUnpackDex(dexDir, items)
	if err != nil {
		return unpackFinalResult{}, err
	}
	classCount := 0
	for _, item := range items {
		classCount += item.ClassCount
	}
	original, originalPath, err := rt.unpackOriginalSample(t)
	if err != nil {
		return unpackFinalResult{}, err
	}
	if ctx.Err() != nil {
		return unpackFinalResult{}, ctx.Err()
	}
	storageRoot := rt.store.sampleStorageRoot(original)
	if err = requireStorageDirectory(storageRoot); err != nil {
		return unpackFinalResult{}, err
	}
	if _, err = workspaceDir(storageRoot, "samples"); err != nil {
		return unpackFinalResult{}, err
	}
	artifact := Sample{
		StorageRoot: storageRoot,
		ProjectID:   t.ProjectID,
		TaskID:      t.ID,
		ID:          id("sample"),
		Name:        strings.TrimSuffix(original.Name, filepath.Ext(original.Name)) + "-unpacked.apk",
		Platform:    "android",
		CreatedAt:   now(),
		Source:      "unpack",
		PackageName: original.PackageName,
		VersionName: original.VersionName,
		SourceRef:   original.ID,
	}
	blobPath := filepath.Join(storageRoot, "samples", artifact.ID+".blob")
	if err = rebuildUnpackAPK(originalPath, blobPath, items); err != nil {
		return unpackFinalResult{}, err
	}
	info, err := os.Stat(blobPath)
	if err != nil {
		_ = os.Remove(blobPath)
		return unpackFinalResult{}, err
	}
	digest, err := hashFile(blobPath)
	if err != nil {
		_ = os.Remove(blobPath)
		return unpackFinalResult{}, err
	}
	artifact.Size, artifact.SHA256 = info.Size(), digest
	notes := []string{}
	if agentErr != nil {
		notes = append(notes, "脱壳 Agent 异常结束："+agentErr.Error())
	}
	if fridaDex > 0 {
		notes = append(notes, fmt.Sprintf("含 Frida 补充 DEX %d 个", fridaDex))
	}
	if !factsOK || strings.ToLower(strings.TrimSpace(stringValue(facts["method"]))) != method {
		if !factsOK {
			facts = map[string]any{
				"packer":         "",
				"carrier":        "",
				"method":         method,
				"host_generated": true,
				"verification": map[string]any{
					"jads":             false,
					"business_anchors": []string{},
					"notes":            "宿主未读取到 Agent 事实文件，仅登记可验证的产物统计",
				},
				"coverage": map[string]any{
					"restored": []string{fmt.Sprintf("DEX %d 个，类 %d 个", len(names), classCount)},
					"gaps":     []string{"未提供业务锚点验证，不能视为全量恢复"},
				},
			}
			if agentErr != nil {
				facts["agent_error"] = agentErr.Error()
			}
		} else {
			facts["method"] = method
		}
		if err = writeUnpackFacts(factsPath, facts); err != nil {
			_ = os.Remove(blobPath)
			return unpackFinalResult{}, err
		}
	}
	return unpackFinalResult{
		Method:           method,
		DexFiles:         names,
		ClassCount:       classCount,
		FactsPath:        unpackFactsRelative,
		Notes:            strings.Join(notes, "；"),
		Artifact:         &artifact,
		ArtifactBlobPath: blobPath,
	}, nil
}

func (rt *RuntimeIntegration) completeUnpack(taskID, stateID string, result unpackFinalResult) {
	message := fmt.Sprintf("脱壳完成（%s）：恢复 DEX %d 个、类 %d 个", result.Method, len(result.DexFiles), result.ClassCount)
	if result.Artifact != nil {
		message += "；已登记脱壳样本 " + result.Artifact.ID + "，仅用于静态分析"
	}
	if result.Notes != "" {
		message += "；" + result.Notes
	}
	err := rt.store.transaction(func(tx *sql.Tx) error {
		t, e := get[Task](tx, "task", taskID)
		if e != nil {
			return e
		}
		if t.Unpack == nil || t.Unpack.ID != stateID {
			return errNotFound
		}
		if result.Artifact != nil {
			if _, _, e = contextInTx(tx, t.ProjectID, t.ID, true); e != nil {
				return e
			}
			if e = save(tx, "sample", result.Artifact.ID, *result.Artifact); e != nil {
				return e
			}
		}
		t.Unpack.Status, t.Unpack.Stage, t.Unpack.EndedAt = "completed", "", now()
		t.Unpack.Method = result.Method
		t.Unpack.DexFiles = result.DexFiles
		t.Unpack.ClassCount = result.ClassCount
		t.Unpack.FactsPath = result.FactsPath
		t.Unpack.Error = ""
		if result.Artifact != nil {
			t.Unpack.ArtifactSampleID = result.Artifact.ID
		}
		t.PackingReview = ""
		appendUnpackLog(t.Unpack, UnpackLog{Source: "host", Level: "success", Title: "脱壳完成", Detail: message})
		event(&t, "unpack_completed", message)
		return save(tx, "task", taskID, t)
	})
	if err != nil {
		if result.ArtifactBlobPath != "" {
			_ = os.Remove(result.ArtifactBlobPath)
		}
		rt.finishUnpackFailure(taskID, stateID, err, false)
		return
	}
	if _, err = rt.store.moduleAction(taskID, "resume"); err != nil {
		_ = rt.store.transaction(func(tx *sql.Tx) error {
			t, e := get[Task](tx, "task", taskID)
			if e != nil {
				return e
			}
			if t.Unpack == nil || t.Unpack.ID != stateID {
				return nil
			}
			t.Unpack.Error = "脱壳已完成，但自动恢复失败：" + err.Error()
			appendUnpackLog(t.Unpack, UnpackLog{Source: "host", Level: "warn", Title: "自动恢复任务失败", Detail: err.Error()})
			event(&t, "unpack_resume_failed", t.Unpack.Error)
			return save(tx, "task", taskID, t)
		})
		return
	}
	rt.unpackLog(taskID, stateID, UnpackLog{Source: "host", Level: "success", Title: "主任务已自动恢复", Detail: "客户端静态分析将使用脱壳样本"})
	rt.unpackEvent(taskID, "unpack_stage", "任务已自动恢复，客户端静态分析将使用脱壳样本")
}

func (rt *RuntimeIntegration) unpackOriginalSample(t Task) (Sample, string, error) {
	var sample Sample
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
		return errors.New("任务缺少 Android 样本，无法重建脱壳包")
	})
	if err != nil {
		return Sample{}, "", err
	}
	path, err := rt.store.sampleFile(sample)
	if err != nil {
		return Sample{}, "", err
	}
	return sample, path, nil
}

func readUnpackArtifacts(dir string) ([]unpackArtifactDex, int, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	seen := map[[sha256.Size]byte]bool{}
	items := []unpackArtifactDex{}
	frida := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".dex") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > unpackDexMaxSize {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		data, classes, repaired, ok := inspectUnpackDex(raw)
		if !ok {
			continue
		}
		sum := sha256.Sum256(data)
		if seen[sum] {
			continue
		}
		seen[sum] = true
		items = append(items, unpackArtifactDex{Name: entry.Name(), Data: data, ClassCount: classes, Repaired: repaired})
		if isFridaDexName(entry.Name()) {
			frida++
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ClassCount != items[j].ClassCount {
			return items[i].ClassCount > items[j].ClassCount
		}
		return items[i].Name < items[j].Name
	})
	return items, frida, nil
}

// inspectUnpackDex accepts a valid dex or repairs a rewritten header exactly as
// the knowledge base prescribes: file_size=len, sha1 over [32:], adler32 over
// [12:]. Truncated dumps whose header claims more than the available bytes
// cannot be repaired and are dropped.
func inspectUnpackDex(data []byte) ([]byte, int, bool, bool) {
	if len(data) < 112 || string(data[0:4]) != "dex\n" || data[4] != '0' || data[5] < '3' || data[5] > '9' || data[7] != 0 {
		return nil, 0, false, false
	}
	if binary.LittleEndian.Uint32(data[36:40]) != 112 || binary.LittleEndian.Uint32(data[40:44]) != 0x12345678 {
		return nil, 0, false, false
	}
	fileSize := uint64(binary.LittleEndian.Uint32(data[32:36]))
	classes := int(binary.LittleEndian.Uint32(data[96:100]))
	if classes == 0 {
		return nil, 0, false, false
	}
	if fileSize >= 112 && fileSize <= uint64(len(data)) && adler32.Checksum(data[12:fileSize]) == binary.LittleEndian.Uint32(data[8:12]) {
		return data[:fileSize], classes, false, true
	}
	if fileSize > uint64(len(data)) {
		return nil, 0, false, false
	}
	fixed := append([]byte(nil), data...)
	binary.LittleEndian.PutUint32(fixed[32:36], uint32(len(fixed)))
	sum := sha1.Sum(fixed[32:])
	copy(fixed[12:32], sum[:])
	binary.LittleEndian.PutUint32(fixed[8:12], adler32.Checksum(fixed[12:]))
	return fixed, classes, true, true
}

func isFridaDexName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "frida-") && strings.HasSuffix(lower, ".dex")
}

func writeUnpackDex(dir string, items []unpackArtifactDex) ([]string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(items))
	for i, item := range items {
		name := "classes.dex"
		if i > 0 {
			name = fmt.Sprintf("classes%d.dex", i+1)
		}
		path := filepath.Join(dir, name)
		temp := path + ".tmp"
		if err := os.WriteFile(temp, item.Data, 0600); err != nil {
			return names, err
		}
		if err := os.Rename(temp, path); err != nil {
			return names, err
		}
		names = append(names, name)
	}
	return names, nil
}

func rebuildUnpackAPK(samplePath, blobPath string, items []unpackArtifactDex) error {
	reader, err := zip.OpenReader(samplePath)
	if err != nil {
		return fmt.Errorf("读取原始 APK 失败：%w", err)
	}
	defer reader.Close()
	file, err := os.OpenFile(blobPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	writer := zip.NewWriter(file)
	failed := func(err error) error {
		writer.Close()
		file.Close()
		os.Remove(blobPath)
		return err
	}
	for _, entry := range reader.File {
		if unpackDropAPKEntry(entry.Name) {
			continue
		}
		header := entry.FileHeader
		dest, err := writer.CreateHeader(&header)
		if err != nil {
			return failed(err)
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		src, err := entry.Open()
		if err != nil {
			return failed(err)
		}
		_, err = io.Copy(dest, src)
		src.Close()
		if err != nil {
			return failed(err)
		}
	}
	for i, item := range items {
		name := "classes.dex"
		if i > 0 {
			name = fmt.Sprintf("classes%d.dex", i+1)
		}
		dest, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
		if err != nil {
			return failed(err)
		}
		if _, err = dest.Write(item.Data); err != nil {
			return failed(err)
		}
	}
	if err = writer.Close(); err != nil {
		file.Close()
		os.Remove(blobPath)
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		os.Remove(blobPath)
		return err
	}
	return file.Close()
}

// unpackDropAPKEntry removes the original dex (replaced by recovered copies)
// and any v1 signature files so the analysis-only APK is not mistaken for a
// signed installable package.
func unpackDropAPKEntry(name string) bool {
	lower := strings.ToLower(name)
	if !strings.Contains(name, "/") && strings.HasPrefix(lower, "classes") && strings.HasSuffix(lower, ".dex") {
		return true
	}
	if strings.HasPrefix(lower, "meta-inf/") {
		switch strings.ToLower(filepath.Ext(lower)) {
		case ".sf", ".rsa", ".dsa", ".ec", ".mf":
			return true
		}
	}
	return false
}

func loadUnpackFacts(path string) (map[string]any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}, false
	}
	facts := map[string]any{}
	if err = json.Unmarshal(raw, &facts); err != nil {
		return map[string]any{}, false
	}
	return facts, true
}

func writeUnpackFacts(path string, facts map[string]any) error {
	raw, err := json.MarshalIndent(facts, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp := path + ".tmp"
	if err = os.WriteFile(temp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func deriveUnpackMethod(facts map[string]any, hostDex, fridaDex int, haveDex bool) string {
	method := strings.ToLower(strings.TrimSpace(stringValue(facts["method"])))
	if haveDex {
		if method == "zero_injection" || method == "frida_dexdump" {
			return method
		}
		if hostDex > 0 {
			return "zero_injection"
		}
		if fridaDex > 0 {
			return "frida_dexdump"
		}
		return "unknown"
	}
	if method == "not_required" || strings.TrimSpace(stringValue(facts["carrier"])) != "" {
		return "not_required"
	}
	return "unknown"
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func tailText(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return "…" + string(runes[len(runes)-limit:])
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
