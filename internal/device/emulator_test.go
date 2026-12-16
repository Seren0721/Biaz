package device

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func wait(t *testing.T, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if predicate() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for fake emulator lifecycle")
}
func TestLocalAVDListAndAlreadyRunningDoNotSpawn(t *testing.T) {
	m, runner, _, launcher := setup(t)
	local := m.LocalEmulators(context.Background())
	if !local.Available || len(local.Emulators) != 2 || !local.Emulators[0].Running || local.Emulators[0].Serial != runner.serial {
		t.Fatal("AVD live correlation failed", local)
	}
	result, err := m.Launch(context.Background(), "demo-avd")
	if err != nil || result.Status != "running" || launcher.count() != 0 {
		t.Fatal("already running AVD spawned", result, err)
	}
	if roots, unroots := runner.counts(); roots != 0 || unroots != 0 {
		t.Fatal("AVD listing switched root")
	}
}
func TestAVDNameAndExistenceValidation(t *testing.T) {
	m, runner, _, launcher := setup(t)
	for _, name := range []string{"", "-wipe-data", "../escape", "a/b", "a b", "x;id", strings.Repeat("x", 65)} {
		if _, err := m.Launch(context.Background(), name); errorStatus(err) != 400 {
			t.Fatal("invalid AVD name accepted", name, err)
		}
	}
	if runner.callCount() != 0 || launcher.count() != 0 {
		t.Fatal("invalid AVD invoked tools")
	}
	if _, err := m.Launch(context.Background(), "not-installed"); errorStatus(err) != 404 {
		t.Fatal("missing AVD accepted", err)
	}
	if launcher.count() != 0 {
		t.Fatal("unknown AVD spawned")
	}
}
func TestAVDExplicitLaunchOnlyOnceAndObserveOnline(t *testing.T) {
	t.Setenv("DISPLAY", ":0")
	m, runner, registry, launcher := setup(t)
	runner.setConnected(false)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := m.Launch(context.Background(), "demo-avd")
			if err != nil || result.Status != "starting" {
				t.Error("fake launch", result, err)
			}
		}()
	}
	wg.Wait()
	if launcher.count() != 1 {
		t.Fatal("duplicate AVD processes", launcher.count())
	}
	launcher.mu.Lock()
	args := append([]string{}, launcher.calls[0]...)
	launcher.mu.Unlock()
	if len(args) != 3 || args[1] != "-avd" || args[2] != "demo-avd" {
		t.Fatal("AVD argv changed", args)
	}
	local := m.LocalEmulators(context.Background())
	if !local.Emulators[0].Launching {
		t.Fatal("starting state not exposed")
	}
	runner.setConnected(true)
	wait(t, func() bool {
		local = m.LocalEmulators(context.Background())
		return local.Emulators[0].Running && !local.Emulators[0].Launching
	})
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.saves != 0 {
		t.Fatal("AVD launch implicitly registered a device")
	}
}
func TestAVDLaunchFailureAndEarlyExitSurfaceRealReasons(t *testing.T) {
	for _, early := range []bool{false, true} {
		t.Run(map[bool]string{false: "spawn-failure", true: "early-exit"}[early], func(t *testing.T) {
			m, runner, _, launcher := setup(t)
			runner.setConnected(false)
			if !early {
				launcher.err = errors.New("fake permission denied")
				if _, err := m.Launch(context.Background(), "demo-avd"); errorStatus(err) != 502 || !strings.Contains(err.Error(), "fake permission denied") {
					t.Fatal("spawn failure lost", err)
				}
			} else {
				if _, err := m.Launch(context.Background(), "demo-avd"); err != nil {
					t.Fatal(err)
				}
				launcher.mu.Lock()
				process := launcher.process
				launcher.mu.Unlock()
				process.done <- errors.New("fake invalid system image")
			}
			wait(t, func() bool {
				local := m.LocalEmulators(context.Background())
				return !local.Emulators[0].Launching && local.Emulators[0].Error != ""
			})
		})
	}
}
func TestAVDBackgroundPollingStopsOnClose(t *testing.T) {
	m, runner, _, _ := setup(t)
	runner.setConnected(false)
	if _, err := m.Launch(context.Background(), "demo-avd"); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	count := runner.callCount()
	time.Sleep(5 * time.Millisecond)
	if runner.callCount() != count {
		t.Fatal("polling survived manager close")
	}
	if _, err := m.Launch(context.Background(), "demo-avd"); errorStatus(err) != 503 {
		t.Fatal("closed service accepted launch", err)
	}
}
func TestBoundedOutputRetainsTailAndReportsFullWrite(t *testing.T) {
	buffer := &boundedOutput{limit: 5}
	if n, _ := buffer.Write([]byte("12345678")); n != 8 {
		t.Fatal("writer truncated write count")
	}
	buffer.Write([]byte("9"))
	if got := string(buffer.Bytes()); got != "56789" {
		t.Fatal("wrong diagnostic tail", got)
	}
}

type envRecordingLauncher struct {
	fakeLauncher
	envs [][]string
}

func (l *envRecordingLauncher) StartEnv(env []string, binary string, args ...string) (Process, error) {
	l.mu.Lock()
	l.envs = append(l.envs, append([]string{}, env...))
	l.mu.Unlock()
	return l.Start(binary, args...)
}

func TestAVDLaunchHeadlessLinuxAndSDKEnvPropagation(t *testing.T) {
	noDisplay := func(string) string { return "" }
	x11Display := func(key string) string {
		if key == "DISPLAY" {
			return ":0"
		}
		return ""
	}
	waylandDisplay := func(key string) string {
		if key == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	}
	if got := strings.Join(emulatorLaunchArgs("linux", noDisplay, "Baiz_Android_33"), " "); got != "-avd Baiz_Android_33 -no-window -no-audio -no-boot-anim" {
		t.Fatalf("expected headless flags on display-less Linux, got %q", got)
	}
	for _, tc := range []struct {
		goos   string
		getenv func(string) string
	}{
		{"linux", x11Display},
		{"linux", waylandDisplay},
		{"darwin", noDisplay},
		{"windows", noDisplay},
	} {
		if got := strings.Join(emulatorLaunchArgs(tc.goos, tc.getenv, "Baiz_Android_33"), " "); got != "-avd Baiz_Android_33" {
			t.Fatalf("unexpected headless flags for %s: %q", tc.goos, got)
		}
	}

	registry := &memoryRegistry{}
	runner := newFakeRunner()
	runner.setConnected(false)
	launcher := &envRecordingLauncher{}
	sdkDir := t.TempDir()
	m := NewManager(registry, Options{
		SDKRoot:        sdkDir,
		Runner:         runner,
		Launcher:       launcher,
		Resolver:       func(tool, configured string) (string, error) { return "fake-" + tool, nil },
		CommandTimeout: 100 * time.Millisecond,
		PollInterval:   time.Millisecond,
		LaunchTimeout:  200 * time.Millisecond,
	})
	defer m.Close()
	if _, err := m.Launch(context.Background(), "demo-avd"); err != nil {
		t.Fatal(err)
	}
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	if len(launcher.envs) != 1 {
		t.Fatalf("expected StartEnv called once, got %d", len(launcher.envs))
	}
	joined := "\n" + strings.Join(launcher.envs[0], "\n") + "\n"
	if !strings.Contains(joined, "\nANDROID_HOME="+sdkDir+"\n") || !strings.Contains(joined, "\nANDROID_SDK_ROOT="+sdkDir+"\n") {
		t.Fatalf("expected ANDROID_HOME and ANDROID_SDK_ROOT=%s in launcher env", sdkDir)
	}
}
