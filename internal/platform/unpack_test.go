package platform

import (
	"archive/zip"
	"baiz/internal/agent"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/adler32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func syntheticDex(classes int, fill byte) []byte {
	data := make([]byte, 112+64)
	copy(data, "dex\n035\x00")
	for i := 112; i < len(data); i++ {
		data[i] = fill
	}
	binary.LittleEndian.PutUint32(data[32:36], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[36:40], 112)
	binary.LittleEndian.PutUint32(data[40:44], 0x12345678)
	binary.LittleEndian.PutUint32(data[96:100], uint32(classes))
	sum := sha1.Sum(data[32:])
	copy(data[12:32], sum[:])
	binary.LittleEndian.PutUint32(data[8:12], adler32.Checksum(data[12:]))
	return data
}

func TestInspectUnpackDexRepairsHeaderOnlyWhenRecoverable(t *testing.T) {
	valid := syntheticDex(3, 0x11)
	data, classes, repaired, ok := inspectUnpackDex(valid)
	if !ok || repaired || classes != 3 || len(data) != len(valid) {
		t.Fatal("valid dex was rewritten", classes, repaired, ok)
	}
	broken := append([]byte(nil), valid...)
	broken[130] ^= 0xff
	data, classes, repaired, ok = inspectUnpackDex(broken)
	if !ok || !repaired || classes != 3 {
		t.Fatal("broken checksum was not repaired", classes, repaired, ok)
	}
	if binary.LittleEndian.Uint32(data[8:12]) != adler32.Checksum(data[12:]) || string(data[12:32]) != string(sha1Sum(data[32:])) {
		t.Fatal("repaired header does not match KB rules")
	}
	truncated := append([]byte(nil), valid...)
	binary.LittleEndian.PutUint32(truncated[32:36], uint32(len(truncated)+4096))
	if _, _, _, ok = inspectUnpackDex(truncated); ok {
		t.Fatal("truncated dump with oversized file_size was accepted")
	}
	wrong := append([]byte(nil), valid...)
	wrong[5] = '2'
	if _, _, _, ok = inspectUnpackDex(wrong); ok {
		t.Fatal("non-dex version was accepted")
	}
}

func sha1Sum(data []byte) []byte {
	sum := sha1.Sum(data)
	return sum[:]
}

func TestReadUnpackArtifactsDeduplicatesAndCountsFrida(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "classes.dex"), syntheticDex(2, 0x01), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "copy.dex"), syntheticDex(2, 0x01), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "frida-1.dex"), syntheticDex(7, 0x02), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "garbage.dex"), []byte("not a dex"), 0600); err != nil {
		t.Fatal(err)
	}
	items, frida, err := readUnpackArtifacts(dir)
	if err != nil || len(items) != 2 || frida != 1 || items[0].ClassCount != 7 {
		t.Fatal(items, frida, err)
	}
}

func TestRebuildUnpackAPKReplacesStubDexAndDropsSignatures(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.apk")
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	for name, content := range map[string]string{
		"AndroidManifest.xml":  "manifest",
		"classes.dex":          "stub",
		"classes3.dex":         "stub3",
		"META-INF/CERT.SF":     "sf",
		"META-INF/CERT.RSA":    "rsa",
		"META-INF/MANIFEST.MF": "mf",
		"assets/keep.txt":      "keep",
	} {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(t.TempDir(), "artifact.blob")
	first, second := syntheticDex(4, 0x21), syntheticDex(9, 0x22)
	if err = rebuildUnpackAPK(source, blob, []unpackArtifactDex{{Name: "classes.dex", Data: first}, {Name: "classes2.dex", Data: second}}); err != nil {
		t.Fatal(err)
	}
	reader, err := zip.OpenReader(blob)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	contents := map[string]string{}
	for _, entry := range reader.File {
		stream, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(stream)
		stream.Close()
		contents[entry.Name] = string(raw)
	}
	if contents["classes.dex"] != string(first) || contents["classes2.dex"] != string(second) {
		t.Fatal("canonical dex was not injected")
	}
	if contents["assets/keep.txt"] != "keep" || contents["AndroidManifest.xml"] != "manifest" {
		t.Fatal("non-dex entries were lost")
	}
	for _, name := range []string{"classes3.dex", "META-INF/CERT.SF", "META-INF/CERT.RSA", "META-INF/MANIFEST.MF"} {
		if _, ok := contents[name]; ok {
			t.Fatal("stale entry survived rebuild", name)
		}
	}
}

func TestAnalysisSampleIDsKeepDynamicInstallOnTheOriginal(t *testing.T) {
	task := Task{Module: "both", Entry: "sample:original", ClientEntry: "sample:original", Unpack: &UnpackState{Status: "completed", ArtifactSampleID: "unpacked"}}
	if slices.Contains(taskSampleIDs(task), "unpacked") {
		t.Fatal("artifact leaked into dynamic install inputs")
	}
	if !slices.Contains(analysisSampleIDs(task), "unpacked") || !slices.Contains(analysisSampleIDs(task), "original") {
		t.Fatal("static inputs lost the artifact", analysisSampleIDs(task))
	}
	if entry := moduleEntry(task, "reverse"); entry != "sample:unpacked" {
		t.Fatal("reverse direction did not switch to the artifact", entry)
	}
	if entry := moduleEntry(task, "validation"); entry != task.Entry {
		t.Fatal("other directions changed entry", entry)
	}
	task.Unpack.Status = "failed"
	if entry := moduleEntry(task, "reverse"); entry != "sample:original" {
		t.Fatal("failed unpack switched inputs", entry)
	}
}

func TestUnpackRequestValidationAndMutualExclusion(t *testing.T) {
	s := testStore(t)
	p := testProject(t, s)
	task := testTask(t, s, p, "reverse")
	rt := &RuntimeIntegration{store: s}
	if _, err := rt.requestUnpack(task.ID, "random", ""); err == nil || !strings.Contains(err.Error(), "只支持") {
		t.Fatal("unknown strategy accepted", err)
	}
	if _, err := rt.requestUnpack(task.ID, "existing", "../bad"); err == nil || !strings.Contains(err.Error(), "模拟器名称无效") {
		t.Fatal("unsafe emulator name accepted", err)
	}
	if _, err := rt.requestUnpack(task.ID, "existing", ""); err == nil || !strings.Contains(err.Error(), "仅 BaizAgent 任务") {
		t.Fatal("simulation task unpack accepted", err)
	}
	mutateTask(t, s, task.ID, func(v *Task) {
		v.Mode = "native"
		v.Status = "paused"
		v.PackingReview = "libjiagu.so"
		v.Unpack = &UnpackState{ID: "u", Strategy: "existing", Status: "running"}
	})
	if _, err := rt.requestUnpack(task.ID, "existing", ""); err == nil || !strings.Contains(err.Error(), "已在进行中") {
		t.Fatal("concurrent unpack accepted", err)
	}
	if _, err := s.moduleAction(task.ID, "resume"); err == nil || !strings.Contains(err.Error(), "脱壳作业已在进行中") {
		t.Fatal("resume bypassed an active unpack", err)
	}
	if _, err := s.moduleAction(task.ID, "review-original"); err == nil || !strings.Contains(err.Error(), "脱壳作业已在进行中") {
		t.Fatal("review-original bypassed an active unpack", err)
	}
}

func TestUnpackFinalizeKeepsCarrierDecisionAndRegistersAnalysisOnlyAPK(t *testing.T) {
	s := testStore(t)
	p := testProject(t, s)
	sampleRoot := filepath.Join(s.Root, "samples")
	if err := os.MkdirAll(sampleRoot, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(sampleRoot, "sample-orig.blob")
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	entry, _ := archive.Create("classes.dex")
	_, _ = entry.Write([]byte("packed stub"))
	entry, _ = archive.Create("AndroidManifest.xml")
	_, _ = entry.Write([]byte("manifest"))
	entry, _ = archive.Create("META-INF/CERT.SF")
	_, _ = entry.Write([]byte("sf"))
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(source)
	digest := sha256.Sum256(raw)
	original := Sample{ID: "sample-orig", Name: "orig.apk", Platform: "android", Size: int64(len(raw)), SHA256: hex.EncodeToString(digest[:]), CreatedAt: now()}
	if err = s.AddSample(original); err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(p.ID, "packed", "reverse", "sample:"+original.ID, "unpack")
	if err != nil {
		t.Fatal(err)
	}
	root, err := s.taskDirectory(task)
	if err != nil {
		t.Fatal(err)
	}
	dexDir := filepath.Join(root, "unpacked", "dex")
	if err = os.MkdirAll(dexDir, 0700); err != nil {
		t.Fatal(err)
	}
	recovered := syntheticDex(11, 0x33)
	if err = os.WriteFile(filepath.Join(dexDir, "classes.dex"), recovered, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dexDir, "frida-1.dex"), syntheticDex(11, 0x33), 0600); err != nil {
		t.Fatal(err)
	}
	if err = writeUnpackFacts(filepath.Join(root, unpackFactsRelative), map[string]any{"packer": "jiagu", "carrier": "", "method": "zero_injection"}); err != nil {
		t.Fatal(err)
	}
	rt := &RuntimeIntegration{store: s}
	result, err := rt.finalizeUnpack(t.Context(), task.ID, "u", task, "", nil, 1)
	if err != nil || result.Method != "zero_injection" || len(result.DexFiles) != 1 || result.ClassCount != 11 || result.Artifact == nil {
		t.Fatal(result, err)
	}
	if result.Artifact.Source != "unpack" || result.Artifact.SourceRef != original.ID || result.Artifact.Platform != "android" {
		t.Fatal("artifact provenance lost", result.Artifact)
	}
	reader, err := zip.OpenReader(result.ArtifactBlobPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	names := []string{}
	for _, entry := range reader.File {
		names = append(names, entry.Name)
	}
	if !slices.Contains(names, "classes.dex") || !slices.Contains(names, "AndroidManifest.xml") || slices.Contains(names, "META-INF/CERT.SF") {
		t.Fatal("rebuilt APK entries unexpected", names)
	}

	carrierTask, err := s.CreateTask(p.ID, "flutter", "reverse", "sample:"+original.ID, "unpack")
	if err != nil {
		t.Fatal(err)
	}
	carrierRoot, err := s.taskDirectory(carrierTask)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeUnpackFacts(filepath.Join(carrierRoot, unpackFactsRelative), map[string]any{"carrier": "Flutter"}); err != nil {
		t.Fatal(err)
	}
	result, err = rt.finalizeUnpack(t.Context(), carrierTask.ID, "u2", carrierTask, "", nil, 0)
	if err != nil || result.Method != "not_required" || result.Artifact != nil {
		t.Fatal("carrier decision was not preserved", result, err)
	}
	emptyTask, err := s.CreateTask(p.ID, "empty", "reverse", "sample:"+original.ID, "unpack")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rt.finalizeUnpack(t.Context(), emptyTask.ID, "u3", emptyTask, "agent output tail", nil, 0); err == nil || !strings.Contains(err.Error(), "agent output tail") {
		t.Fatal("empty unpack did not surface agent output", err)
	}
}

func TestCompleteUnpackClearsGateAndSurfacesResumeOutcome(t *testing.T) {
	s := testStore(t)
	p := testProject(t, s)
	task := testTask(t, s, p, "reverse")
	mutateTask(t, s, task.ID, func(v *Task) {
		v.Mode = "native"
		v.Status = "paused"
		v.PackingReview = "libjiagu.so"
		v.Unpack = &UnpackState{ID: "u1", Strategy: "existing", Status: "verifying"}
	})
	rt := &RuntimeIntegration{store: s}
	artifact := Sample{ID: "sample-artifact", Name: "orig-unpacked.apk", Platform: "android", Size: 1, SHA256: strings.Repeat("a", 64), Source: "unpack", SourceRef: "orig", CreatedAt: now()}
	rt.completeUnpack(task.ID, "u1", unpackFinalResult{Method: "zero_injection", DexFiles: []string{"classes.dex"}, ClassCount: 5, FactsPath: unpackFactsRelative, Artifact: &artifact})
	saved, err := s.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Unpack == nil || saved.Unpack.Status != "completed" || saved.Unpack.ArtifactSampleID != "sample-artifact" || saved.PackingReview != "" {
		t.Fatal("completion did not persist", saved.Unpack, saved.PackingReview)
	}
	stored, err := getSampleForTest(s, "sample-artifact")
	if err != nil || stored.Source != "unpack" {
		t.Fatal("artifact sample missing", err)
	}
	if saved.Unpack.Error != "" && !strings.Contains(saved.Unpack.Error, "自动恢复失败") {
		t.Fatal("unexpected resume diagnostics", saved.Unpack.Error)
	}
	rt.finishUnpackFailure(task.ID, "u1", os.ErrDeadlineExceeded, true)
	saved, _ = s.Task(task.ID)
	if saved.Unpack.Status != "completed" {
		t.Fatal("late failure overwrote a completed unpack", saved.Unpack.Status)
	}
}

func TestRecoverUnpackMarksInterruptedJobsButKeepsDecisionGate(t *testing.T) {
	s := testStore(t)
	p := testProject(t, s)
	task := testTask(t, s, p, "reverse")
	mutateTask(t, s, task.ID, func(v *Task) {
		v.Status = "paused"
		v.PackingReview = "libjiagu.so"
		v.Unpack = &UnpackState{ID: "u1", Strategy: "new", Status: "provisioning"}
	})
	done := testTask(t, s, p, "reverse")
	mutateTask(t, s, done.ID, func(v *Task) { v.Unpack = &UnpackState{ID: "u2", Status: "completed"} })
	(&RuntimeIntegration{store: s}).recoverUnpack()
	saved, _ := s.Task(task.ID)
	if saved.Unpack.Status != "failed" || !strings.Contains(saved.Unpack.Error, "服务中断") || saved.PackingReview != "libjiagu.so" || saved.Status != "paused" {
		t.Fatal("interrupted job was not preserved for retry", saved.Unpack, saved.PackingReview, saved.Status)
	}
	if saved, _ = s.Task(done.ID); saved.Unpack.Status != "completed" {
		t.Fatal("completed job was rewritten")
	}
}

func TestUnpackLogsAndAgentOperationProgress(t *testing.T) {
	s := testStore(t)
	p := testProject(t, s)
	task := testTask(t, s, p, "reverse")
	mutateTask(t, s, task.ID, func(v *Task) {
		v.Mode = "native"
		v.Status = "paused"
		v.PackingReview = "libjiagu.so"
		v.Unpack = &UnpackState{ID: "u-log", Strategy: "existing", Status: "running", Stage: "运行脱壳 Agent"}
	})
	rt := &RuntimeIntegration{store: s}

	// Host progress update with same ID replaces in place.
	rt.unpackDeviceProgress(t.Context(), task.ID, "u-log", "", "", "", "zero-injection-scan", "零注入扫描内存 DEX：已扫描 32 MB，命中 1 个")
	rt.unpackDeviceProgress(t.Context(), task.ID, "u-log", "", "", "", "zero-injection-scan", "零注入扫描内存 DEX：已扫描 64 MB，命中 2 个")

	// Agent command started -> updates stage and logs; completed without command preserves previous detail.
	rt.recordUnpackAgentOperation(task.ID, "u-log", agent.OperationObservation{
		ID:      "call-1",
		Type:    "commandExecution",
		Phase:   "started",
		Command: "jadx -d jadx unpacked/dex/classes.dex",
	}, nil)
	saved, err := s.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(saved.Unpack.Stage, "jadx -d jadx") {
		t.Fatalf("expected live agent command in stage, got %q", saved.Unpack.Stage)
	}
	rt.recordUnpackAgentOperation(task.ID, "u-log", agent.OperationObservation{
		ID:     "call-1",
		Type:   "commandExecution",
		Phase:  "completed",
		Status: "completed",
	}, nil)
	// Raw JSON message should be skipped; plain explanation should be logged.
	rt.recordUnpackAgentEvent(task.ID, "u-log", "agentMessage", `{"ok":true,"dex_count":2}`, nil)
	rt.recordUnpackAgentEvent(task.ID, "u-log", "agentMessage", "已完成反编译，正在核对登录接口业务锚点。", nil)
	rt.recordUnpackAgentEvent(task.ID, "u-log", "self_correction", "缺少 facts 文件，补充写入。", nil)
	// Tool failure surfaces error detail.
	rt.recordUnpackAgentOperation(task.ID, "u-log", agent.OperationObservation{
		ID:        "call-2",
		Type:      "dynamicToolCall",
		Tool:      "workspace_read",
		Phase:     "completed",
		Status:    "failed",
		Arguments: json.RawMessage(`{"path":"unpacked/missing.json"}`),
		Error:     json.RawMessage(`"file not found"`),
	}, nil)

	saved, err = s.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Unpack.Logs) != 5 {
		t.Fatalf("expected 5 deduplicated/updated unpack logs, got %d: %#v", len(saved.Unpack.Logs), saved.Unpack.Logs)
	}
	if saved.Unpack.Logs[0].Title != "零注入扫描内存 DEX：已扫描 64 MB，命中 2 个" {
		t.Fatalf("in-place scan progress did not update: %#v", saved.Unpack.Logs[0])
	}
	if saved.Unpack.Logs[1].Title != "执行命令完成" || !strings.Contains(saved.Unpack.Logs[1].Detail, "jadx -d jadx") || saved.Unpack.Logs[1].Level != "success" {
		t.Fatalf("completed command log did not preserve detail: %#v", saved.Unpack.Logs[1])
	}
	if saved.Unpack.Logs[2].Title != "脱壳 Agent 说明" || !strings.Contains(saved.Unpack.Logs[2].Detail, "业务锚点") {
		t.Fatalf("agent explanation log missing: %#v", saved.Unpack.Logs[2])
	}
	if saved.Unpack.Logs[3].Title != "脱壳 Agent 自动纠偏" || saved.Unpack.Logs[3].Level != "warn" {
		t.Fatalf("self correction log missing: %#v", saved.Unpack.Logs[3])
	}
	if saved.Unpack.Logs[4].Level != "warn" || !strings.Contains(saved.Unpack.Logs[4].Detail, "file not found") {
		t.Fatalf("failed tool log unexpected: %#v", saved.Unpack.Logs[4])
	}

	// Verify ring-buffer cap at maxUnpackLogs.
	state := &UnpackState{}
	for i := 0; i < maxUnpackLogs+25; i++ {
		appendUnpackLog(state, UnpackLog{Title: fmt.Sprintf("step-%d", i)})
	}
	if len(state.Logs) != maxUnpackLogs || state.Logs[0].Title != "step-25" {
		t.Fatalf("expected capped log buffer of %d starting at step-25, got len=%d first=%q", maxUnpackLogs, len(state.Logs), state.Logs[0].Title)
	}
}

func getSampleForTest(s *Store, id string) (Sample, error) {
	var sample Sample
	err := s.transaction(func(tx *sql.Tx) error {
		loaded, e := get[Sample](tx, "sample", id)
		sample = loaded
		return e
	})
	return sample, err
}
