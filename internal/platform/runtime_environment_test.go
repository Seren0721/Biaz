package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"baiz/internal/agent"
	"baiz/internal/device"
	"baiz/internal/downloads"
)

type environmentTransport func(*http.Request) (*http.Response, error)

func (f environmentTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type interruptedFridaDownload struct{ prefix []byte }

func (r *interruptedFridaDownload) Read(p []byte) (int, error) {
	return copy(p, r.prefix), io.ErrUnexpectedEOF
}

// arm64FridaArchive builds a minimal xz-compressed arm64 ELF that passes the
// same architecture and checksum checks as the official asset.
func arm64FridaArchive(t *testing.T) ([]byte, string) {
	t.Helper()
	xz, err := exec.LookPath("xz")
	if err != nil {
		t.Skip("xz unavailable")
	}
	elf := make([]byte, 128)
	copy(elf, "\x7fELF")
	elf[4] = 2
	elf[5] = 1
	binary.LittleEndian.PutUint16(elf[18:20], 183)
	compress := exec.Command(xz, "-c")
	compress.Stdin = bytes.NewReader(elf)
	archive, err := compress.Output()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	return archive, hex.EncodeToString(sum[:])
}

// Explicit opt-in: download/cache the official host resource without touching
// Android or opening a running application's database.
func TestOfficialFridaCacheSmoke(t *testing.T) {
	root := os.Getenv("BAIZ2_FRIDA_DOWNLOAD_ROOT")
	if root == "" {
		t.Skip("official resource download opt-in")
	}
	if !filepath.IsAbs(root) {
		t.Fatal("cache root must be absolute")
	}
	rt := &RuntimeIntegration{store: &Store{Root: root}}
	version := os.Getenv("BAIZ2_FRIDA_VERSION")
	if version == "" {
		version = "17.18.0"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	path, err := rt.fridaBinary(ctx, version, "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fridaFileHash(path, "arm64"); err != nil {
		t.Fatal(err)
	}
	t.Log("Verified official Frida cache", path)
}

func TestFridaDownloadFallsBackFromAPILimitAndCachesVerifiedBinary(t *testing.T) {
	t.Setenv("BAIZ_GITHUB_MIRROR", "off")
	archive, digest := arm64FridaArchive(t)
	var calls atomic.Int32
	var downloads atomic.Int32
	rt := NewRuntimeIntegration(testStore(t), "fake")
	defer rt.Close()
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		code, body := 200, []byte{}
		switch {
		case r.URL.Host == "api.github.com":
			code = 403
		case strings.Contains(r.URL.Path, "expanded_assets"):
			body = []byte(`<clipboard-copy aria-label="Copy to clipboard digest for unrelated.xz" value="sha256:` + strings.Repeat("b", 64) + `"></clipboard-copy><clipboard-copy aria-label="Copy to clipboard digest for frida-server-17.18.0-android-arm64.xz" value="sha256:` + digest + `"></clipboard-copy>`)
		case r.URL.Path == "/frida/frida/releases/download/17.18.0/frida-server-17.18.0-android-arm64.xz":
			if downloads.Add(1) == 1 {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(&interruptedFridaDownload{prefix: archive[:16]}), Header: make(http.Header)}, nil
			}
			body = archive
		default:
			t.Errorf("unexpected download URL: %s", r.URL)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	path, err := rt.fridaBinary(context.Background(), "17.18.0", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 {
		t.Fatal("unexpected download count", calls.Load())
	}
	if second, err := rt.fridaBinary(context.Background(), "17.18.0", "arm64"); err != nil || second != path || calls.Load() != 4 {
		t.Fatal("cache miss on identical version/ABI", second, err, calls.Load())
	}
	if err = os.WriteFile(path, []byte("corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = rt.fridaBinary(context.Background(), "17.18.0", "arm64"); err != nil || calls.Load() != 7 {
		t.Fatal("corrupted cache was trusted", err, calls.Load())
	}
	if _, err = rt.fridaBinary(context.Background(), "../../other", "arm64"); err == nil || calls.Load() != 7 {
		t.Fatal("untrusted version reached network")
	}
	if err = os.Remove(filepath.Join(filepath.Dir(path), "manifest.json")); err != nil {
		t.Fatal(err)
	}
	var badDownloads atomic.Int32
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(r *http.Request) (*http.Response, error) {
		body := archive
		if r.URL.Host == "api.github.com" {
			body = []byte(`{"assets":[{"name":"frida-server-17.18.0-android-arm64.xz","browser_download_url":"https://github.com/frida/frida/releases/download/17.18.0/frida-server-17.18.0-android-arm64.xz","digest":"sha256:` + strings.Repeat("0", 64) + `"}]}`)
		} else {
			badDownloads.Add(1)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	if _, err = rt.fridaBinary(context.Background(), "17.18.0", "arm64"); err == nil || badDownloads.Load() != 1 {
		t.Fatal("checksum mismatch was trusted or retried", err, badDownloads.Load())
	}
}

func TestFridaLegacyReleaseUsesPinnedDigest(t *testing.T) {
	t.Setenv("BAIZ_GITHUB_MIRROR", "off")
	archive, digest := arm64FridaArchive(t)
	var downloads atomic.Int32
	rt := NewRuntimeIntegration(testStore(t), "fake")
	defer rt.Close()
	rt.fridaPinned = map[string]string{"16.7.19/arm64": digest}
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(r *http.Request) (*http.Response, error) {
		body := []byte{}
		switch {
		case r.URL.Host == "api.github.com":
			// GitHub reports no digest for this release.
			body = []byte(`{"assets":[{"name":"frida-server-16.7.19-android-arm64.xz","browser_download_url":"https://github.com/frida/frida/releases/download/16.7.19/frida-server-16.7.19-android-arm64.xz","digest":null}]}`)
		case strings.Contains(r.URL.Path, "expanded_assets"):
			// The release asset page no longer publishes digest markup either.
			body = []byte(`<a href="/frida/frida/releases/download/16.7.19/frida-server-16.7.19-android-arm64.xz">download</a>`)
		case r.URL.Path == "/frida/frida/releases/download/16.7.19/frida-server-16.7.19-android-arm64.xz":
			downloads.Add(1)
			body = archive
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	path, err := rt.fridaBinary(context.Background(), "16.7.19", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fridaFileHash(path, "arm64"); err != nil || downloads.Load() != 1 {
		t.Fatal("pinned legacy release was not verified or downloaded", err, downloads.Load())
	}
	// Drop the verified cache; without the pinned hash the same metadata must
	// still be rejected instead of deploying an unverifiable file.
	if err = os.Remove(filepath.Join(filepath.Dir(path), "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rt.fridaPinned = map[string]string{}
	if _, err = rt.fridaBinary(context.Background(), "16.7.19", "arm64"); err == nil || downloads.Load() != 1 {
		t.Fatal("unverified legacy release was deployed", err, downloads.Load())
	}
}

func TestFridaPinnedDigestsAreWellFormed(t *testing.T) {
	for key, digest := range fridaPinnedDigests {
		parts := strings.Split(key, "/")
		if len(parts) != 2 || !fridaReleaseVersion.MatchString(parts[0]) {
			t.Fatalf("invalid pinned key %q", key)
		}
		switch parts[1] {
		case "arm64", "arm", "x86_64", "x86":
		default:
			t.Fatalf("invalid pinned architecture %q", key)
		}
		if len(digest) != 64 || digest != strings.ToLower(digest) {
			t.Fatalf("invalid pinned digest %q", key)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			t.Fatalf("invalid pinned digest %q", key)
		}
	}
}

func fridaReleaseJSON(version, arch, digest string) []byte {
	name := "frida-server-" + version + "-android-" + arch + ".xz"
	return []byte(`{"assets":[{"name":"` + name + `","browser_download_url":"https://github.com/frida/frida/releases/download/` + version + `/` + name + `","digest":"sha256:` + digest + `"}]}`)
}

func TestFridaDownloadUsesVerifiedMirrorBeforeOfficial(t *testing.T) {
	t.Setenv("BAIZ_GITHUB_MIRROR", "https://mirror.example/")
	archive, digest := arm64FridaArchive(t)
	var mirrorCalls, officialCalls atomic.Int32
	rt := NewRuntimeIntegration(testStore(t), "fake")
	defer rt.Close()
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(r *http.Request) (*http.Response, error) {
		body := []byte{}
		switch {
		case r.URL.Host == "api.github.com":
			body = fridaReleaseJSON("17.18.0", "arm64", digest)
		case r.URL.Host == "mirror.example":
			mirrorCalls.Add(1)
			body = archive
		case r.URL.Path == "/frida/frida/releases/download/17.18.0/frida-server-17.18.0-android-arm64.xz":
			officialCalls.Add(1)
			body = archive
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	if _, err := rt.fridaBinary(context.Background(), "17.18.0", "arm64"); err != nil {
		t.Fatal(err)
	}
	if mirrorCalls.Load() != 1 || officialCalls.Load() != 0 {
		t.Fatal("verified mirror was not used on its own", mirrorCalls.Load(), officialCalls.Load())
	}
}

func TestFridaDownloadFallsBackToOfficialWhenMirrorDigestDiffers(t *testing.T) {
	t.Setenv("BAIZ_GITHUB_MIRROR", "https://mirror.example/")
	archive, digest := arm64FridaArchive(t)
	var mirrorCalls, officialCalls atomic.Int32
	rt := NewRuntimeIntegration(testStore(t), "fake")
	defer rt.Close()
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(r *http.Request) (*http.Response, error) {
		body := []byte{}
		switch {
		case r.URL.Host == "api.github.com":
			body = fridaReleaseJSON("17.18.1", "arm64", digest)
		case r.URL.Host == "mirror.example":
			mirrorCalls.Add(1)
			body = []byte("stale mirror asset")
		case r.URL.Path == "/frida/frida/releases/download/17.18.1/frida-server-17.18.1-android-arm64.xz":
			officialCalls.Add(1)
			body = archive
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	if _, err := rt.fridaBinary(context.Background(), "17.18.1", "arm64"); err != nil {
		t.Fatal(err)
	}
	if mirrorCalls.Load() != 1 || officialCalls.Load() != 1 {
		t.Fatal("mirror was trusted or official fallback skipped", mirrorCalls.Load(), officialCalls.Load())
	}
}

func TestTaskDeletionRestoresOwnedDeviceJournalBeforeDeletingEvidence(t *testing.T) {
	for _, online := range []bool{true, false} {
		t.Run(fmt.Sprint(online), func(t *testing.T) {
			s := testStore(t)
			p := executionProject(t, s, testProject(t, s))
			task := runtimeTask(t, s, p)
			runner := &labRunner{}
			var di *DeviceIntegration
			if online {
				var err error
				di, err = NewDeviceIntegration(s, "fake-adb", "", device.Options{Runner: runner, Resolver: func(_, configured string) (string, error) { return configured, nil }})
				if err != nil {
					t.Fatal(err)
				}
				defer di.Close()
			}
			rt := NewRuntimeIntegration(s, "fake")
			defer rt.Close()
			rt.devices = di
			s.prepareTaskDelete = rt.restoreTaskEnvironment
			j := deviceJournal{Serial: p.DeviceSerial, TaskID: task.ID, RunID: "owned-run", Config: "synthetic-private-config"}
			if err := rt.journal(p.DeviceSerial, &j); err != nil {
				t.Fatal(err)
			}
			err := s.DeleteTask(task.ID)
			if online {
				if err != nil {
					t.Fatal(err)
				}
				if j, err := rt.loadJournal(p.DeviceSerial); err != nil || j != nil {
					t.Fatal("deleted evidence before device recovery", j, err)
				}
				if _, err = s.Task(task.ID); err != errNotFound {
					t.Fatal("task not deleted", err)
				}
			} else {
				if err == nil {
					t.Fatal("deleted task with unrecoverable device")
				}
				if _, err = s.Task(task.ID); err != nil {
					t.Fatal("task lost during failed recovery", err)
				}
				if j, err := rt.loadJournal(p.DeviceSerial); err != nil || j == nil {
					t.Fatal("recovery evidence lost", err)
				}
			}
		})
	}
}

func TestNoCandidateValidationStillReviewsGoalWithoutExtraCapture(t *testing.T) {
	s := testStore(t)
	task := validationTask(t, s, "backend")
	rt := NewRuntimeIntegration(s, "fake")
	defer rt.Close()
	var calls int
	rt.run = func(context.Context, agent.Spec, agent.Callbacks) (string, error) {
		calls++
		return `{"summary":"无候选","steps":[],"dynamic_validation":{"status":"performed","detail":"实际本机观察"},"findings":[]}`, nil
	}
	if _, err := s.Action(task.ID, "start"); err != nil {
		t.Fatal(err)
	}
	rt.tick(context.Background())
	waitRuntime(t, rt)
	if err := s.Advance(); err != nil {
		t.Fatal(err)
	}
	rt.tick(context.Background())
	waitRuntime(t, rt)
	var captures int
	var output string
	err := s.transaction(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT count(*) FROM records WHERE kind='traffic_capture' AND json_extract(body,'$.task_id')=?`, task.ID).Scan(&captures); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT json_extract(body,'$.output') FROM records WHERE kind='runtime_run' AND json_extract(body,'$.task_id')=? AND json_extract(body,'$.module')='validation'`, task.ID).Scan(&output)
	})
	if err != nil || calls != 2 || captures != 1 || !strings.Contains(output, `"summary":"无候选"`) {
		t.Fatal("empty validation misreported or created capture", calls, captures, output, err)
	}
}

func TestFailedEnvironmentCleanupCannotRemainReady(t *testing.T) {
	s := testStore(t)
	p := executionProject(t, s, testProject(t, s))
	task := runtimeTask(t, s, p)
	runner := &labRunner{status: "BAIZ2_OTHER"}
	di, err := NewDeviceIntegration(s, "fake-adb", "", device.Options{Runner: runner, Resolver: func(_, configured string) (string, error) { return configured, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer di.Close()
	rt := NewRuntimeIntegration(s, "fake")
	defer rt.Close()
	lab, err := di.manager.AcquireLab(context.Background(), p.DeviceSerial)
	if err != nil {
		t.Fatal(err)
	}
	j := deviceJournal{Serial: p.DeviceSerial, TaskID: task.ID, RunID: "owned", Config: "synthetic-private"}
	if err = rt.journal(p.DeviceSerial, &j); err != nil {
		t.Fatal(err)
	}
	d := &runtimeDevice{rt: rt, t: task, lab: lab, journal: j, state: DeviceCaptureState{Status: "ready", Preparation: "ready", Cleanup: "pending"}}
	d.cleanup()
	if state := d.state; state.Status != "cleanup_failed" || state.Cleanup != "failed" {
		t.Fatal("stopped relay still shown as ready", state)
	}
	if saved, err := rt.loadJournal(p.DeviceSerial); err != nil || saved == nil {
		t.Fatal("failed cleanup lost recovery evidence", err)
	}
}

func TestFridaMirrorRedirectsAndAggregatedFailures(t *testing.T) {
	t.Setenv("BAIZ_GITHUB_MIRROR", "https://mirror.example/")
	mirrorCtx := downloads.WithPolicy(context.Background(), downloads.Policy{Mode: downloads.Mirror})
	officialCtx := downloads.WithPolicy(context.Background(), downloads.Policy{Mode: downloads.Official})

	sub, _ := url.Parse("https://edgeone.mirror.example/frida/asset.xz")
	if !allowedDownloadURLContext(mirrorCtx, sub) {
		t.Fatal("expected mirror subdomain redirect to be allowed in mirror mode")
	}
	if allowedDownloadURLContext(officialCtx, sub) {
		t.Fatal("mirror subdomain must be rejected in official mode")
	}

	client := fridaDownloadClient()
	cdnReq, _ := http.NewRequestWithContext(withFridaMirrorCDNRedirect(mirrorCtx), "GET", "https://cdn.example.net/frida-server.xz", nil)
	if err := client.CheckRedirect(cdnReq, []*http.Request{cdnReq}); err != nil {
		t.Fatalf("expected public HTTPS CDN redirect in digest-verified mirror mode, got %v", err)
	}
	privReq, _ := http.NewRequestWithContext(withFridaMirrorCDNRedirect(mirrorCtx), "GET", "https://127.0.0.1/frida-server.xz", nil)
	if err := client.CheckRedirect(privReq, []*http.Request{privReq}); err == nil {
		t.Fatal("private IP redirect must be rejected")
	}
	offReq, _ := http.NewRequestWithContext(withFridaMirrorCDNRedirect(officialCtx), "GET", "https://cdn.example.net/frida-server.xz", nil)
	if err := client.CheckRedirect(offReq, []*http.Request{offReq}); err == nil {
		t.Fatal("non-GitHub redirect must be rejected in official mode")
	}

	// When both mirror and official fail, error must surface both causes.
	_, digest := arm64FridaArchive(t)
	rt := NewRuntimeIntegration(testStore(t), "fake")
	defer rt.Close()
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Host == "api.github.com":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(fridaReleaseJSON("17.32.1", "arm64", digest))), Header: make(http.Header)}, nil
		case r.URL.Host == "mirror.example":
			return &http.Response{StatusCode: 502, Body: io.NopCloser(strings.NewReader("bad gateway")), Header: make(http.Header)}, nil
		default:
			return nil, fmt.Errorf("dial tcp 20.6.7.17:443: connectex timeout")
		}
	})}
	_, err := rt.fridaBinary(context.Background(), "17.32.1", "arm64")
	if err == nil || !strings.Contains(err.Error(), "mirror.example") || !strings.Contains(err.Error(), "github.com") {
		t.Fatalf("expected aggregated multi-source failure diagnostic, got %v", err)
	}
}

type appLaunchRunner struct {
	base     *baselineRunner
	launched atomic.Bool
}

func (r *appLaunchRunner) Run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	if len(args) >= 4 && args[2] == "shell" && args[3] == "pidof" {
		return nil, fmt.Errorf("not running")
	}
	if len(args) >= 4 && args[2] == "shell" && args[3] == "monkey" {
		r.launched.Store(true)
		return []byte("Events injected: 1\n"), nil
	}
	return r.base.Run(ctx, binary, args...)
}

func TestPrepareRuntimeDegradesCleanlyWhenPreloadedFridaFailed(t *testing.T) {
	s := testStore(t)
	p := executionProject(t, s, testProject(t, s))
	runner := &appLaunchRunner{base: &baselineRunner{}}
	di, err := NewDeviceIntegration(s, "fake-adb", "", device.Options{Runner: runner, Resolver: func(_, configured string) (string, error) { return configured, nil }})
	if err != nil {
		t.Fatal(err)
	}
	rt := NewRuntimeIntegration(s, "fake")
	rt.devices = di
	t.Cleanup(func() { rt.Close(); di.Close() })
	task := runtimeTask(t, rt.store, p)
	task.HTTPSMode = "opaque"
	lab, err := rt.devices.manager.AcquireLab(context.Background(), p.DeviceSerial)
	if err != nil {
		t.Fatal(err)
	}
	defer lab.Close()
	rt.fridaClient = &http.Client{Transport: environmentTransport(func(*http.Request) (*http.Response, error) {
		t.Error("prepareRuntime must reuse preloaded failure instead of stalling VPN again")
		return nil, fmt.Errorf("should not be called")
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	d := &runtimeDevice{
		rt:            rt,
		t:             task,
		lab:           lab,
		ctx:           ctx,
		cancel:        cancel,
		vpnReady:      true,
		lastHeartbeat: time.Now(),
		preloadErr:    fmt.Errorf("Frida 资源下载失败：镜像与官方均超时"),
		state:         DeviceCaptureState{Purpose: "testing", Status: "ready", Preparation: "preparing", Package: "com.xiaomi.smarthome", App: "pending"},
	}
	if err := d.prepareRuntime(); err != nil {
		t.Fatalf("expected degraded preparation instead of hard block when Frida preload failed: %v", err)
	}
	state := d.status()
	if !runner.launched.Load() || state.Preparation != "degraded" || state.Debugger != "blocked" || state.App != "running" || state.Status != "ready" {
		t.Fatalf("unexpected degraded device state: launched=%v state=%+v", runner.launched.Load(), state)
	}
}
