package device

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestDeviceExecRunnerHelper(t *testing.T) {
	if os.Getenv("BAIZ_TEST_DEVICE_EXEC_HELPER") != "1" {
		return
	}
	fmt.Fprint(os.Stdout, "baiz_payload={\"ok\":true}\n")
	fmt.Fprint(os.Stderr, "adb diagnostic noise\n")
	if os.Getenv("BAIZ_TEST_DEVICE_EXEC_FAIL") == "1" {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestDeviceExecRunnerKeepsSuccessfulPayloadSeparateFromStderr(t *testing.T) {
	t.Setenv("BAIZ_TEST_DEVICE_EXEC_HELPER", "1")
	out, err := (ExecRunner{}).RunOutput(context.Background(), os.Args[0], 4096, "-test.run=^TestDeviceExecRunnerHelper$")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "baiz_payload=") || strings.Contains(string(out), "adb diagnostic noise") {
		t.Fatalf("stderr corrupted ADB payload: %q", out)
	}
}

func TestDeviceExecRunnerReturnsDiagnosticsOnFailure(t *testing.T) {
	t.Setenv("BAIZ_TEST_DEVICE_EXEC_HELPER", "1")
	t.Setenv("BAIZ_TEST_DEVICE_EXEC_FAIL", "1")
	out, err := (ExecRunner{}).RunOutput(context.Background(), os.Args[0], 4096, "-test.run=^TestDeviceExecRunnerHelper$")
	if err == nil || !strings.Contains(string(out), "adb diagnostic noise") {
		t.Fatalf("failure lost diagnostic: %q, %v", out, err)
	}
}

func TestDiagnosticPreservesTailFatalReasonAndValidUTF8(t *testing.T) {
	banner := "INFO | Android emulator version 37.3.10.0 " + strings.Repeat("INFO | Checking system compatibility：正常检查中 ", 40)
	fatal := "FATAL | KVM permission denied: /dev/kvm 无法访问"
	summary := diagnostic([]byte(banner + "\n" + fatal))
	if !strings.Contains(summary, "Android emulator version 37.3.10.0") {
		t.Fatalf("expected opening context preserved, got %q", summary)
	}
	if !strings.Contains(summary, fatal) {
		t.Fatalf("expected trailing fatal error preserved, got %q", summary)
	}
	if strings.ContainsRune(summary, '\uFFFD') {
		t.Fatalf("expected UTF-8 runes not split mid-character, got %q", summary)
	}
}

func TestFormatEmulatorExitErrorDiagnosesLinuxHeadlessKVMAndPS16K(t *testing.T) {
	issue2Log := "INFO | Android emulator version 37.3.10.0 (build_id 16970787) (CL:N/A) " +
		"INFO | Found systemPath /opt/Biaz/Android/Sdk/system-images/android-35/google_apis_ps16k/x86_64/ " +
		"WARNING | Your GPU drivers may have a bug. Switching to software rendering. " +
		"INFO | emuglConfig_init: vulkan_mode_selected:lavapipe gles_mode_selected:swangle " +
		"WARNING | Feature QuickbootFileBacked is disabled\n" +
		"qt.qpa.xcb: could not connect to display"
	err := formatEmulatorExitError(os.ErrClosed, []byte(issue2Log), "linux", "amd64", func() error { return os.ErrNotExist })
	msg := err.Error()
	for _, expected := range []string{
		"未检测到 /dev/kvm",
		"图形界面或 Linux 系统依赖库初始化失败",
		"16KB 页大小实验镜像（ps16k）",
		"qt.qpa.xcb: could not connect to display",
	} {
		if !strings.Contains(msg, expected) {
			t.Fatalf("expected %q in formatted error, got %q", expected, msg)
		}
	}
}
