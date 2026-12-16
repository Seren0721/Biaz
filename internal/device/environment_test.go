package device

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

type environmentRunner struct {
	mode, owner, forward string
	connectivityShort    string
	connectivityShortErr error
	connectivityFull     string
	connectivityFullErr  error
	runOutputLimit       int
	calls                []string
	defaultDetail        bool
}

const sampleIdleConnectivityShort = `Active default network: 100

Current Networks:
  NetworkAgentInfo{network{100} handle{432902426637} ni{[type: WIFI[], state: CONNECTED/CONNECTED, extra: "Office VPN"]} nc{[ Transports: WIFI Capabilities: NOT_METERED&INTERNET&NOT_RESTRICTED&TRUSTED&NOT_VPN&VALIDATED&FOREGROUND Specifier: <"Office VPN"> ]}}
    Requests:
      NetworkRequest [ REQUEST id=1, [ Capabilities: INTERNET&NOT_RESTRICTED&TRUSTED&NOT_VCN_MANAGED ] ]
    Lingered:

Network Requests:
  NetworkRequest [ LISTEN id=15, [ Transports: VPN Capabilities: NOT_RESTRICTED&TRUSTED&NOT_VCN_MANAGED Uid: 10123 ] ]
`

func (r *environmentRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	key := strings.Join(args[2:], " ")
	r.calls = append(r.calls, key)
	switch {
	case key == "shell am get-current-user":
		return []byte("0"), nil
	case key == "shell dumpsys vpn_management":
		return []byte("VPNs:\n  0: " + r.owner + "\n"), nil
	case key == "shell dumpsys connectivity --short":
		if r.connectivityShortErr != nil {
			return []byte(r.connectivityShort), r.connectivityShortErr
		}
		if r.connectivityShort != "" {
			return []byte(r.connectivityShort), nil
		}
		return []byte(sampleIdleConnectivityShort), nil
	case key == "shell dumpsys connectivity":
		if r.connectivityFullErr != nil {
			return []byte(r.connectivityFull), r.connectivityFullErr
		}
		if r.connectivityFull != "" {
			return []byte(r.connectivityFull), nil
		}
		return []byte(sampleIdleConnectivityShort), nil
	case strings.Contains(key, "appops get"):
		if r.mode == "default" {
			if r.defaultDetail {
				return []byte("No operations.\nDefault mode: ignore"), nil
			}
			return []byte("No operations."), nil
		}
		return []byte("ACTIVATE_VPN: " + r.mode + "; time=123"), nil
	case strings.Contains(key, "appops set"):
		r.mode = args[len(args)-1]
		return nil, nil
	case key == "forward --list":
		return []byte(r.forward), nil
	case strings.HasPrefix(key, "forward --remove"):
		r.forward = ""
		return nil, nil
	case strings.HasPrefix(key, "push "):
		return nil, nil
	case strings.HasPrefix(key, "shell sh /data/local/tmp/baiz-frida-"):
		return []byte("BAIZ_FRIDA_RESTORED"), nil
	case strings.Contains(key, "BAIZ_FRIDA_RESTORED"):
		return []byte("BAIZ_FRIDA_RESTORED"), nil
	default:
		return nil, fmt.Errorf("unexpected fixture command: %s", key)
	}
}
func TestVPNDefaultDetailAndInterruptedGrantAreRecoverable(t *testing.T) {
	r := &environmentRunner{mode: "default", owner: "com.baiz.capture", defaultDetail: true}
	l := environmentLab(r)
	ctx := context.Background()
	lease, err := l.PlanVPNPermission(ctx)
	if err != nil || lease == nil || lease.Original != "default" {
		t.Fatal(lease, err)
	}
	if err = l.ApplyVPNPermission(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if err = l.ApplyVPNPermission(ctx, lease); err != nil {
		t.Fatal("interrupted grant not resumable", err)
	}
	if err = l.RestoreVPNPermission(ctx, lease); err != nil || r.mode != "default" {
		t.Fatal("original unset operation not restored", err)
	}
}
func environmentLab(r *environmentRunner) *Lab {
	return &Lab{manager: &Manager{options: Options{Runner: r}}, Serial: "emulator-5554", Emulator: true, binary: "fake-adb"}
}

func TestVPNAuthorizationLeaseRestoresOnlyTaskChanges(t *testing.T) {
	ctx := context.Background()
	for _, original := range []string{"default", "allow", "ignore", "deny"} {
		t.Run(original, func(t *testing.T) {
			r := &environmentRunner{mode: original, owner: "[Legacy VPN]"}
			l := environmentLab(r)
			lease, err := l.PlanVPNPermission(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if original == "allow" {
				if lease != nil {
					t.Fatal("existing permission became task-owned")
				}
				return
			}
			if err = l.ApplyVPNPermission(ctx, lease); err != nil || r.mode != "allow" {
				t.Fatal(err, r.mode)
			}
			if err = l.RestoreVPNPermission(ctx, lease); err != nil || r.mode != original {
				t.Fatal(err, r.mode)
			}
			if err = l.RestoreVPNPermission(ctx, lease); err != nil {
				t.Fatal("restore not idempotent", err)
			}
		})
	}
}
func TestVPNAuthorizationDoesNotReplaceForeignVPNOrLaterUserChange(t *testing.T) {
	ctx := context.Background()
	r := &environmentRunner{mode: "default", owner: "com.example.vpn"}
	l := environmentLab(r)
	if _, err := l.PlanVPNPermission(ctx); err == nil {
		t.Fatal("foreign VPN replaced")
	}
	for _, call := range r.calls {
		if strings.Contains(call, "appops set") {
			t.Fatal("foreign VPN permission mutated")
		}
	}
	r.owner = "[Legacy VPN]"
	lease, err := l.PlanVPNPermission(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.ApplyVPNPermission(ctx, lease); err != nil {
		t.Fatal(err)
	}
	r.mode = "deny"
	if err = l.RestoreVPNPermission(ctx, lease); err == nil || r.mode != "deny" {
		t.Fatal("later user change overwritten", err)
	}
	l.Emulator = false
	if _, err = l.PlanVPNPermission(ctx); err == nil {
		t.Fatal("physical-device permission automated")
	}
}
func TestFridaCleanupRejectsForeignForwardAndNeverUsesGlobalProcessKill(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			lease, err := PlanFrida("17.18.0", strings.Repeat("a", 64), 41001)
			if err != nil {
				t.Fatal(err)
			}
			remote := lease.DevicePort
			if changed {
				remote++
			}
			r := &environmentRunner{forward: fmt.Sprintf("emulator-5554 tcp:41001 tcp:%d\n", remote)}
			err = environmentLab(r).RestoreFrida(context.Background(), lease)
			if (err != nil) != changed {
				t.Fatal(err)
			}
			for _, call := range r.calls {
				if strings.Contains(call, "killall") || strings.Contains(call, "pkill") || strings.Contains(call, "remove-all") {
					t.Fatal("global cleanup", call)
				}
				if changed && (strings.Contains(call, "--remove") || strings.Contains(call, "kill -TERM")) {
					t.Fatal("foreign mapping was touched")
				}
			}
			if !changed && r.forward != "" {
				t.Fatal("owned mapping left behind")
			}
		})
	}
}

func TestLabRootSharesExistingSerialLease(t *testing.T) {
	runner := newFakeRunner()
	registry := &memoryRegistry{devices: map[string]Device{runner.serial: {Serial: runner.serial, Registered: true}}}
	manager := NewManager(registry, Options{ADBBinary: "fake-adb", Runner: runner, Resolver: func(_, configured string) (string, error) { return configured, nil }})
	defer manager.Close()
	lab, err := manager.AcquireLab(context.Background(), runner.serial)
	if err != nil {
		t.Fatal(err)
	}
	defer lab.Close()
	if err = lab.SetRoot(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err = lab.SetRoot(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if runner.roots != 1 || runner.unroots != 1 {
		t.Fatal("Lab root/unroot did not roundtrip", runner.roots, runner.unroots)
	}
}

type boundedEnvironmentRunner struct {
	*environmentRunner
}

func (r *boundedEnvironmentRunner) RunOutput(ctx context.Context, binary string, limit int, args ...string) ([]byte, error) {
	r.runOutputLimit = limit
	return r.Run(ctx, binary, args...)
}

func TestLegacyVPNCheckIgnoresSystemRequestsAndHistoricalLogs(t *testing.T) {
	cases := []struct {
		name string
		dump string
	}{
		{
			name: "systemui_listen_and_event_log",
			dump: sampleIdleConnectivityShort + `
Network Offers:
  NetworkOffer [ Score(0) Caps [ Transports: VPN Capabilities: INTERNET ] ]

Event Log:
  12-16 09:00:00.000 - [type: VPN[], state: DISCONNECTED] Transports: VPN
`,
		},
		{
			name: "empty_current_networks_with_vpn_listener",
			dump: "Active default network: none\n\nCurrent Networks:\n\nNetwork Requests:\n  NetworkRequest [ LISTEN id=9, [ Transports: VPN Capabilities: NOT_RESTRICTED ] ]\n",
		},
		{
			name: "nested_requests_and_validation_logs_under_wifi",
			dump: `Current Networks:
  NetworkAgentInfo{network{100} ni{[type: WIFI[], state: CONNECTED/CONNECTED]} nc{[ Transports: WIFI Capabilities: INTERNET&NOT_VPN ]}}
    Requests:
      NetworkRequest [ LISTEN id=15, [ Transports: VPN Capabilities: NOT_RESTRICTED ] ]
    Validation logs:
      12-16 09:00:00 - prev Transports: VPN type: VPN
Network Requests:
  NetworkRequest [ LISTEN id=16, [ Transports: VPN ] ]
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &boundedEnvironmentRunner{&environmentRunner{mode: "default", owner: "[Legacy VPN]", connectivityShort: tc.dump}}
			l := &Lab{manager: &Manager{options: Options{Runner: r}}, Serial: "emulator-5554", Emulator: true, binary: "fake-adb"}
			lease, err := l.PlanVPNPermission(context.Background())
			if err != nil || lease == nil || lease.Original != "default" {
				t.Fatalf("expected idle Legacy VPN to pass, got lease=%+v err=%v", lease, err)
			}
			if r.runOutputLimit != 2<<20 {
				t.Fatalf("expected 2MiB RunOutput limit, got %d", r.runOutputLimit)
			}
		})
	}
}

func TestLegacyVPNCheckBlocksActiveVPNNetworks(t *testing.T) {
	cases := []struct {
		name string
		dump string
	}{
		{
			name: "transport_vpn",
			dump: "Current Networks:\n  NetworkAgentInfo{network{102} nc{[ Transports: VPN Capabilities: INTERNET ]}}\n",
		},
		{
			name: "combined_wifi_vpn_transport",
			dump: "Current Networks:\n  NetworkAgentInfo{network{102} nc{[ Transports: WIFI|VPN Capabilities: INTERNET ]}}\n",
		},
		{
			name: "legacy_type_vpn",
			dump: "Current Networks:\n  NetworkAgentInfo{network{102} ni{[type: VPN[], state: CONNECTED/CONNECTED]}}\n",
		},
		{
			name: "android12_short_ni_vpn",
			dump: "Current Networks:\n  NetworkAgentInfo{network{102} ni{VPN CONNECTED extra: \"\"}}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &environmentRunner{mode: "default", owner: "[Legacy VPN]", connectivityShort: tc.dump}
			l := environmentLab(r)
			if _, err := l.PlanVPNPermission(context.Background()); err == nil || !strings.Contains(err.Error(), "活跃 VPN") {
				t.Fatalf("expected active VPN to be rejected, got err=%v", err)
			}
			for _, call := range r.calls {
				if strings.Contains(call, "appops set") {
					t.Fatalf("appops mutated despite active VPN: %s", call)
				}
			}
		})
	}
}

func TestLegacyVPNCheckFallsBackAndFailsClosed(t *testing.T) {
	t.Run("fallback_when_short_unsupported", func(t *testing.T) {
		r := &environmentRunner{
			mode:              "default",
			owner:             "[Legacy VPN]",
			connectivityShort: "Unknown option: --short",
			connectivityFull:  sampleIdleConnectivityShort,
		}
		lease, err := environmentLab(r).PlanVPNPermission(context.Background())
		if err != nil || lease == nil {
			t.Fatalf("expected fallback to full dumpsys connectivity to pass, got lease=%+v err=%v", lease, err)
		}
	})
	t.Run("fail_closed_when_current_networks_missing", func(t *testing.T) {
		r := &environmentRunner{
			mode:              "default",
			owner:             "[Legacy VPN]",
			connectivityShort: "truncated tail without header",
			connectivityFull:  "truncated tail without header",
		}
		if _, err := environmentLab(r).PlanVPNPermission(context.Background()); err == nil || !strings.Contains(err.Error(), "无法核对当前网络连接") {
			t.Fatalf("expected fail-closed error when Current Networks header missing, got %v", err)
		}
	})
	t.Run("fail_closed_when_command_errors", func(t *testing.T) {
		r := &environmentRunner{
			mode:                 "default",
			owner:                "[Legacy VPN]",
			connectivityShortErr: fmt.Errorf("adb failed"),
			connectivityFullErr:  fmt.Errorf("adb failed"),
		}
		if _, err := environmentLab(r).PlanVPNPermission(context.Background()); err == nil || !strings.Contains(err.Error(), "无法核对当前网络连接") {
			t.Fatalf("expected fail-closed error when dumpsys fails, got %v", err)
		}
	})
}
