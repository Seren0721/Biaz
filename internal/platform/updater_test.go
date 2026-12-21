package platform

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildTestReleaseArchive(t *testing.T, assetName string, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	rootFolder := strings.TrimSuffix(strings.TrimSuffix(assetName, ".tar.gz"), ".zip")
	if strings.HasSuffix(assetName, ".zip") {
		zw := zip.NewWriter(&buf)
		for name, content := range files {
			fw, err := zw.Create(rootFolder + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = fw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		for name, content := range files {
			hdr := &tar.Header{Name: rootFolder + "/" + name, Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func makeFakeReleaseDir(t *testing.T, exeName string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, exeName), []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "web", "dist"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "dist", "index.html"), []byte("<html>old</html>"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "custom.txt"), []byte("keep-web-file"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "work", "keep.db"), []byte("precious-user-data"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestUpdaterVersionComparisonAndChecksumParsing(t *testing.T) {
	if !isNewerVersion("v0.2.0", "v0.2.1") || !isNewerVersion("0.2.0", "v0.10.0") {
		t.Fatal("expected newer semver detected")
	}
	if isNewerVersion("v0.2.1", "v0.2.1") || isNewerVersion("v0.3.0", "v0.2.9") || isNewerVersion("dev", "v0.2.1") {
		t.Fatal("unexpected version comparison result")
	}
	sum := strings.Repeat("a", 64)
	content := strings.Repeat("b", 64) + "  other.zip\n" + sum + " *baiz-darwin-arm64.tar.gz\n"
	if got := parseChecksumLine(content, "baiz-darwin-arm64.tar.gz"); got != sum {
		t.Fatalf("expected %s, got %q", sum, got)
	}
	if got := parseChecksumLine("invalid  baiz-darwin-arm64.tar.gz\n", "baiz-darwin-arm64.tar.gz"); got != "" {
		t.Fatalf("expected invalid hash rejected, got %q", got)
	}
}

func TestUpdaterExtractTarGzSecurityAndRootStripping(t *testing.T) {
	// Reject symlink entry.
	var badBuf bytes.Buffer
	gw := gzip.NewWriter(&badBuf)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{Name: "baiz-darwin-arm64/evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	_ = tw.Close()
	_ = gw.Close()
	badArchive := filepath.Join(t.TempDir(), "bad.tar.gz")
	if err := os.WriteFile(badArchive, badBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGz(context.Background(), badArchive, filepath.Join(t.TempDir(), "out")); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("expected symlink rejected, got %v", err)
	}

	// Reject path traversal.
	var travBuf bytes.Buffer
	gw2 := gzip.NewWriter(&travBuf)
	tw2 := tar.NewWriter(gw2)
	_ = tw2.WriteHeader(&tar.Header{Name: "../escape", Mode: 0644, Size: 2, Typeflag: tar.TypeReg})
	_, _ = tw2.Write([]byte("hi"))
	_ = tw2.Close()
	_ = gw2.Close()
	travArchive := filepath.Join(t.TempDir(), "trav.tar.gz")
	if err := os.WriteFile(travArchive, travBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGz(context.Background(), travArchive, filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("expected traversal rejected")
	}

	// Valid archive strips single root and drops work/.
	raw, _ := buildTestReleaseArchive(t, "baiz-darwin-arm64.tar.gz", map[string]string{
		"baiz":                "new-bin",
		"web/dist/index.html": "<html>new</html>",
		"work/should-drop.db": "evil-overwrite",
	})
	goodArchive := filepath.Join(t.TempDir(), "good.tar.gz")
	if err := os.WriteFile(goodArchive, raw, 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "extracted")
	if err := extractTarGz(context.Background(), goodArchive, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "work")); !os.IsNotExist(err) {
		t.Fatal("archive work/ must be dropped during extraction")
	}
	entries, err := collectSwapEntries(dest)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(entries, ",")
	if !strings.Contains(joined, "baiz") || !strings.Contains(joined, filepath.Join("web", "dist")) || strings.Contains(joined, "work") {
		t.Fatalf("unexpected swap entries: %v", entries)
	}
}

func TestUpdaterSwapPreservesWorkAndWebSiblingsAndRollsBack(t *testing.T) {
	exeName := "baiz"
	if runtime.GOOS == "windows" {
		exeName = "baiz.exe"
	}
	appRoot := makeFakeReleaseDir(t, exeName)
	extracted := t.TempDir()
	if err := os.WriteFile(filepath.Join(extracted, exeName), []byte("new-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(extracted, "web", "dist"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extracted, "web", "dist", "index.html"), []byte("<html>new</html>"), 0644); err != nil {
		t.Fatal(err)
	}
	entries, err := collectSwapEntries(extracted)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(appRoot, updateDirName, "backup-test")
	if err := swapManagedEntries(appRoot, extracted, backup, entries); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(appRoot, exeName)); string(raw) != "new-binary" {
		t.Fatalf("binary not replaced: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(appRoot, "web", "dist", "index.html")); string(raw) != "<html>new</html>" {
		t.Fatalf("web/dist not replaced: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(appRoot, "web", "custom.txt")); string(raw) != "keep-web-file" {
		t.Fatalf("unrelated web file lost: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(appRoot, "work", "keep.db")); string(raw) != "precious-user-data" {
		t.Fatalf("work data touched: %q", raw)
	}

	// Verify rollback when a later entry is missing from extracted dir.
	appRoot2 := makeFakeReleaseDir(t, exeName)
	extracted2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(extracted2, exeName), []byte("partial-new"), 0755)
	if err := swapManagedEntries(appRoot2, extracted2, filepath.Join(appRoot2, updateDirName, "bak2"), []string{exeName, "missing-file"}); err == nil {
		t.Fatal("expected swap error on missing entry")
	}
	if raw, _ := os.ReadFile(filepath.Join(appRoot2, exeName)); string(raw) != "old-binary" {
		t.Fatalf("expected rollback to restore old binary, got %q", raw)
	}
}

func TestUpdaterCheckAndApplyRespectSourceModeChecksumsAndRestart(t *testing.T) {
	t.Setenv("BAIZ_GITHUB_MIRROR", "off")
	origVer := AppVersion
	AppVersion = "v0.2.0"
	t.Cleanup(func() { AppVersion = origVer })

	exeName := "baiz"
	if runtime.GOOS == "windows" {
		exeName = "baiz.exe"
	}
	assetName := expectedUpdateAssetName(runtime.GOOS, runtime.GOARCH)
	archive, digest := buildTestReleaseArchive(t, assetName, map[string]string{
		exeName:               "v0.2.1-bin",
		"web/dist/index.html": "<html>v0.2.1</html>",
	})

	var serverURL string
	var serveBadChecksum atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + UpdateRepo + "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v0.2.1",
				"html_url":     serverURL + "/" + UpdateRepo + "/releases/tag/v0.2.1",
				"body":         "release notes",
				"published_at": "2026-12-21T09:00:00Z",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": serverURL + "/" + UpdateRepo + "/releases/download/v0.2.1/" + assetName, "size": len(archive)},
					{"name": "checksums.txt", "browser_download_url": serverURL + "/" + UpdateRepo + "/releases/download/v0.2.1/checksums.txt", "size": 128},
				},
			})
		case "/" + UpdateRepo + "/releases/download/v0.2.1/checksums.txt":
			hash := digest
			if serveBadChecksum.Load() {
				hash = strings.Repeat("0", 64)
			}
			_, _ = w.Write([]byte(hash + "  " + assetName + "\n"))
		case "/" + UpdateRepo + "/releases/download/v0.2.1/" + assetName:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	// Source mode (.git present) refuses to overwrite.
	srcRoot := makeFakeReleaseDir(t, exeName)
	_ = os.Mkdir(filepath.Join(srcRoot, ".git"), 0755)
	srcUpdater := NewUpdater(testStore(t), UpdateConfig{AppRoot: srcRoot, Executable: filepath.Join(srcRoot, exeName)})
	srcUpdater.apiBaseURL, srcUpdater.checkBaseURL, srcUpdater.client = srv.URL, srv.URL, srv.Client()
	if st, err := srcUpdater.Check(context.Background(), true); err != nil || !st.UpdateAvailable || st.CanApply || st.InstallMode != "source" {
		t.Fatalf("unexpected source mode status: %+v err=%v", st, err)
	}
	if _, err := srcUpdater.Apply(context.Background(), false); err == nil {
		t.Fatal("source mode must refuse apply")
	}

	// Release mode aborts cleanly on SHA-256 mismatch.
	relRoot := makeFakeReleaseDir(t, exeName)
	var restarted atomic.Bool
	relUpdater := NewUpdater(testStore(t), UpdateConfig{
		AppRoot:    relRoot,
		Executable: filepath.Join(relRoot, exeName),
		OnRestart:  func() { restarted.Store(true) },
	})
	relUpdater.apiBaseURL, relUpdater.checkBaseURL, relUpdater.client = srv.URL, srv.URL, srv.Client()
	relUpdater.relaunchFn = func(extracted string, entries []string, backupDir string) error {
		return swapManagedEntries(relRoot, extracted, backupDir, entries)
	}
	if _, err := relUpdater.Check(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	serveBadChecksum.Store(true)
	if _, err := relUpdater.Apply(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	// Use a clean polling helper bounded by 5 seconds.
	awaitJob := func(want string) UpdateJob {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			job := relUpdater.Status().Job
			if job.Phase == want {
				return job
			}
			time.Sleep(15 * time.Millisecond)
		}
		return relUpdater.Status().Job
	}
	if job := awaitJob("failed"); !strings.Contains(job.Error, "SHA-256") || restarted.Load() {
		t.Fatalf("expected SHA-256 mismatch abort, got %+v restarted=%v", job, restarted.Load())
	}

	// Valid checksum swaps files, preserves work/, and triggers OnRestart.
	serveBadChecksum.Store(false)
	if _, err := relUpdater.Apply(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if job := awaitJob("restarting"); job.Phase != "restarting" {
		t.Fatalf("expected restarting phase, got %+v", job)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !restarted.Load() {
		time.Sleep(15 * time.Millisecond)
	}
	if !restarted.Load() {
		t.Fatal("expected OnRestart invoked after swap")
	}
	if raw, _ := os.ReadFile(filepath.Join(relRoot, exeName)); string(raw) != "v0.2.1-bin" {
		t.Fatalf("expected upgraded binary, got %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(relRoot, "work", "keep.db")); string(raw) != "precious-user-data" {
		t.Fatalf("expected work/keep.db untouched, got %q", raw)
	}
}
