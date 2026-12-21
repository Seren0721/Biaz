package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func createExecutableFixture(t *testing.T, dir, base string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	name := base
	content := "#!/bin/sh\necho ok\n"
	if runtime.GOOS == "windows" {
		name = base + ".bat"
		content = "@echo ok\r\n"
	}
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestToolPathsValidationPersistenceAndAutoDiscovery(t *testing.T) {
	t.Cleanup(func() { SetCustomToolPaths(nil) })
	s := testStore(t)
	rt := NewRuntimeIntegration(s, "fake")
	defer rt.Close()
	mux := http.NewServeMux()
	rt.registerToolPathRoutes(mux)

	// Reject relative or missing paths.
	for _, body := range []string{
		`{"directories":["relative/path"]}`,
		`{"directories":["` + filepath.ToSlash(filepath.Join(t.TempDir(), "does-not-exist")) + `"]}`,
	} {
		if r := call(mux, "PUT", "/api/runtime/tool-paths", body); r.Code != 400 {
			t.Fatalf("expected 400 for %s, got %d %s", body, r.Code, r.Body.String())
		}
	}

	// Build a user tools parent folder with nested jadx/bin and Android/Sdk/build-tools.
	parent := t.TempDir()
	jadxBin := createExecutableFixture(t, filepath.Join(parent, "jadx-1.5.1", "bin"), "jadx")
	aapt2Bin := createExecutableFixture(t, filepath.Join(parent, "Android", "Sdk", "build-tools", "35.0.0"), "aapt2")
	payload, _ := json.Marshal(map[string]any{"directories": []string{parent, parent}})
	resp := call(mux, "PUT", "/api/runtime/tool-paths", string(payload))
	if resp.Code != 200 {
		t.Fatalf("PUT /api/runtime/tool-paths failed: %d %s", resp.Code, resp.Body.String())
	}
	var decoded struct {
		Settings ToolPathsSettings `json:"settings"`
		Status   DefaultsStatus    `json:"status"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Settings.Directories) != 1 || decoded.Settings.Directories[0] != parent {
		t.Fatalf("deduplicated directory not saved: %+v", decoded.Settings)
	}
	foundJadx, foundAapt2 := false, false
	for _, tool := range decoded.Status.Toolchain.Tools {
		if tool.ID == "jadx" && tool.Available && tool.Path == jadxBin {
			foundJadx = true
		}
		if tool.ID == "aapt2" && tool.Available && tool.Path == aapt2Bin {
			foundAapt2 = true
		}
	}
	if !foundJadx || !foundAapt2 {
		t.Fatalf("expected shallow auto-discovery for jadx (%v) and aapt2 (%v), tools=%+v", foundJadx, foundAapt2, decoded.Status.Toolchain.Tools)
	}
	searchPath := toolSearchPath()
	if !strings.Contains(searchPath, filepath.Dir(jadxBin)) {
		t.Fatalf("expected custom jadx bin in runtime toolSearchPath, got %q", searchPath)
	}

	// Persists across store reload.
	saved, err := s.ToolPathsSettings()
	if err != nil || len(saved.Directories) != 1 || saved.Directories[0] != parent {
		t.Fatalf("custom tool paths did not persist: %+v %v", saved, err)
	}
}

func TestUnixProfilePathWriteIsIdempotentAndPreservesExistingLines(t *testing.T) {
	home := t.TempDir()
	zshrc := filepath.Join(home, ".zshrc")
	original := "# user custom config\nexport LANG=en_US.UTF-8\n"
	if err := os.WriteFile(zshrc, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}

	firstDirs := []string{"/opt/baiz/tools/bin", "/Users/demo/My Tools/bin"}
	res, err := addDirsToUnixProfile(home, "/bin/zsh", "darwin", firstDirs)
	if err != nil {
		t.Fatal(err)
	}
	if res.Target != "~/.zshrc" || len(res.Added) != 2 {
		t.Fatalf("unexpected unix path result: %+v", res)
	}
	raw, err := os.ReadFile(zshrc)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "export LANG=en_US.UTF-8") || !strings.Contains(content, unixPathBlockStart) || !strings.Contains(content, "/Users/demo/My Tools/bin") {
		t.Fatalf("profile missing user lines or Baiz block:\n%s", content)
	}

	// Second update replaces the existing managed block in place without duplicating it.
	secondDirs := []string{"/opt/baiz/tools/bin", "/opt/extra/bin"}
	if _, err := addDirsToUnixProfile(home, "/bin/zsh", "darwin", secondDirs); err != nil {
		t.Fatal(err)
	}
	raw2, err := os.ReadFile(zshrc)
	if err != nil {
		t.Fatal(err)
	}
	content2 := string(raw2)
	if strings.Count(content2, unixPathBlockStart) != 1 || !strings.Contains(content2, "/opt/extra/bin") || strings.Contains(content2, "/Users/demo/My Tools/bin") {
		t.Fatalf("expected idempotent in-place block replacement:\n%s", content2)
	}
}

func TestWindowsUserPathMergeDeduplicatesCaseInsensitively(t *testing.T) {
	merged, added, already := mergeWindowsUserPath(
		`C:\Users\Demo\bin;D:\Tools\`,
		[]string{`d:\tools`, `D:\Baiz\work\tools\bin`, `C:\NewTools\bin`},
	)
	if len(already) != 1 || already[0] != `d:\tools` {
		t.Fatalf("expected case-insensitive duplicate detection, got already=%v", already)
	}
	if len(added) != 2 || added[0] != `D:\Baiz\work\tools\bin` || added[1] != `C:\NewTools\bin` {
		t.Fatalf("unexpected added list: %v", added)
	}
	if !strings.HasPrefix(merged, `C:\Users\Demo\bin;D:\Tools\;`) || !strings.HasSuffix(merged, `D:\Baiz\work\tools\bin;C:\NewTools\bin`) {
		t.Fatalf("unexpected merged windows path: %q", merged)
	}
}

func TestAddToolchainToUserPathEndpointCreatesManagedBinAndInvokesWriter(t *testing.T) {
	t.Cleanup(func() { SetCustomToolPaths(nil) })
	s := testStore(t)
	rt := NewRuntimeIntegration(s, "fake")
	defer rt.Close()
	custom := t.TempDir()
	SetCustomToolPaths([]string{custom})

	var received []string
	rt.userPathWriter = func(_ context.Context, dirs []string) (UserPathUpdateResult, error) {
		received = append([]string(nil), dirs...)
		return UserPathUpdateResult{Target: "~/.zshrc", Added: dirs, Message: "已写入 ~/.zshrc"}, nil
	}
	mux := http.NewServeMux()
	rt.registerToolPathRoutes(mux)

	resp := call(mux, "POST", "/api/runtime/tools-directory/add-to-path", `{}`)
	if resp.Code != 200 {
		t.Fatalf("add-to-path failed: %d %s", resp.Code, resp.Body.String())
	}
	expectedBin := filepath.Join(s.Root, "tools", "bin")
	if info, err := os.Stat(expectedBin); err != nil || !info.IsDir() {
		t.Fatalf("expected managed tools/bin created: %v", err)
	}
	hasBin, hasCustom := false, false
	for _, dir := range received {
		if dir == expectedBin {
			hasBin = true
		}
		if dir == custom {
			hasCustom = true
		}
	}
	if !hasBin || !hasCustom {
		t.Fatalf("writer did not receive expected dirs: received=%v", received)
	}
}

func TestNormalizeToolPathStripsExplorerQuotesAndSymlinkProfileStaysIntact(t *testing.T) {
	if got := normalizeToolPathInput(`  "/opt/tools/bin"  `); got != filepath.Clean("/opt/tools/bin") {
		t.Fatalf("expected surrounding quotes stripped, got %q", got)
	}
	if got := normalizeToolPathInput(`  '/opt/tools/bin'  `); got != filepath.Clean("/opt/tools/bin") {
		t.Fatalf("expected single quotes stripped, got %q", got)
	}

	// Verify symlinked ~/.zshrc is updated through its target instead of being replaced.
	home := t.TempDir()
	realRC := filepath.Join(t.TempDir(), "dotfiles-zshrc")
	if err := os.WriteFile(realRC, []byte("# dotfiles\n"), 0644); err != nil {
		t.Fatal(err)
	}
	linkRC := filepath.Join(home, ".zshrc")
	if err := os.Symlink(realRC, linkRC); err != nil {
		t.Skip("symlink unavailable on this host")
	}
	if _, err := addDirsToUnixProfile(home, "/bin/zsh", "darwin", []string{"/opt/baiz/tools/bin"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(linkRC)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink ~/.zshrc preserved, mode=%v err=%v", info.Mode(), err)
	}
	raw, err := os.ReadFile(realRC)
	if err != nil || !strings.Contains(string(raw), "/opt/baiz/tools/bin") {
		t.Fatalf("expected target file updated via symlink: %q %v", string(raw), err)
	}
}
