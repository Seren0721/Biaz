package device

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

type mumuTestRunner struct {
	instances map[string]mumuInstance
	calls     []string
	online    string
	state     string
	connected bool
}

func TestMuMuInventoryAndRegistrationUseCachedMetadata(t *testing.T) {
	runner := newFakeRunner()
	runner.serial, runner.qemu = "127.0.0.1:31001", "0"
	registry := &memoryRegistry{devices: map[string]Device{}}
	options := Options{MuMuBinary: os.Args[0], Runner: runner, Resolver: func(string, string) (string, error) { return "adb", nil }}
	manager := NewManager(registry, options)
	defer manager.Close()
	manager.rememberMuMu(map[string]mumuInstance{"2": {Name: "Android 15 Test", Host: "127.0.0.1", Port: 31001, Started: true, Process: true}})
	for range 2 {
		inventory, err := manager.Inventory(context.Background())
		if err != nil || len(inventory.Devices) != 1 {
			t.Fatalf("inventory: %+v %v", inventory, err)
		}
		if d := inventory.Devices[0]; d.Provider != "mumu" || d.InstanceName != "Android 15 Test" || d.Emulator {
			t.Fatalf("metadata: %+v", d)
		}
	}
	registered, err := manager.Register(context.Background(), runner.serial)
	if err != nil {
		t.Fatal(err)
	}
	if registered.Provider != "mumu" || registered.InstanceName != "Android 15 Test" {
		t.Fatalf("registration lost metadata: %+v", registered)
	}
	// A fresh manager has no discovery cache: persisted metadata must survive.
	fresh := NewManager(registry, options)
	defer fresh.Close()
	reregistered, err := fresh.Register(context.Background(), runner.serial)
	if err != nil || reregistered.InstanceName != "Android 15 Test" {
		t.Fatalf("reregistration: %+v %v", reregistered, err)
	}
	runner.connected = false
	inventory, err := fresh.Inventory(context.Background())
	if err != nil || len(inventory.Devices) != 1 || inventory.Devices[0].Provider != "mumu" || inventory.Devices[0].InstanceName != "Android 15 Test" {
		t.Fatalf("offline metadata: %+v %v", inventory, err)
	}
	for _, call := range runner.calls {
		if len(call) > 1 && (call[1] == "info" || call[1] == "connect") {
			t.Fatalf("read/registration invoked discovery: %v", call)
		}
	}
}

func TestMuMuDiscoveryHonorsSerialLockAndCancellation(t *testing.T) {
	serial := "127.0.0.1:31003"
	runner := &mumuTestRunner{instances: map[string]mumuInstance{"0": {Name: "test", Host: "127.0.0.1", Port: 31003, Started: true, Process: true}}, state: "device"}
	manager := NewManager(&memoryRegistry{devices: map[string]Device{}}, Options{MuMuBinary: os.Args[0], Runner: runner, Resolver: func(string, string) (string, error) { return "adb", nil }})
	defer manager.Close()
	unlock, err := acquire(context.Background(), &manager.deviceLocks, serial)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = manager.DiscoverMuMu(ctx)
	unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected serial lock wait to cancel, got %v", err)
	}
	for _, call := range runner.calls {
		if strings.HasPrefix(call, "connect ") {
			t.Fatalf("connected while device was leased: %v", runner.calls)
		}
	}
	// Both discovery and serial locks must be released after cancellation.
	result, err := manager.DiscoverMuMu(context.Background())
	if err != nil || len(result.Instances) != 1 || result.Instances[0].Status != "connected" {
		t.Fatalf("retry: %+v %v", result, err)
	}
}

type cancelMuMuRunner struct {
	base   *mumuTestRunner
	cancel context.CancelFunc
}

func TestMuMuDiscoveryRechecksConnectionAfterTakingSerialLock(t *testing.T) {
	runner := &mumuTestRunner{instances: map[string]mumuInstance{"0": {Name: "test", Host: "127.0.0.1", Port: 31003, Started: true, Process: true}}, state: "device", connected: true}
	manager := NewManager(&memoryRegistry{devices: map[string]Device{}}, Options{MuMuBinary: os.Args[0], Runner: runner, Resolver: func(string, string) (string, error) { return "adb", nil }})
	defer manager.Close()
	result, err := manager.DiscoverMuMu(context.Background())
	if err != nil || len(result.Instances) != 1 || result.Instances[0].Status != "already_connected" {
		t.Fatalf("result: %+v %v", result, err)
	}
	for _, call := range runner.calls {
		if strings.HasPrefix(call, "connect ") {
			t.Fatalf("reconnected an already-online transport: %v", runner.calls)
		}
	}
}

func (r *cancelMuMuRunner) Run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	output, err := r.base.Run(ctx, binary, args...)
	if len(args) > 0 && args[0] == "connect" {
		r.cancel()
		return nil, ctx.Err()
	}
	return output, err
}
func TestMuMuCancellationStopsRemainingInstancesAndReleasesLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := &mumuTestRunner{instances: map[string]mumuInstance{
		"0": {Host: "127.0.0.1", Port: 31003, Started: true, Process: true},
		"1": {Host: "127.0.0.1", Port: 31004, Started: true, Process: true},
	}, state: "device"}
	manager := NewManager(&memoryRegistry{devices: map[string]Device{}}, Options{MuMuBinary: os.Args[0], Runner: &cancelMuMuRunner{base: base, cancel: cancel}, Resolver: func(string, string) (string, error) { return "adb", nil }})
	defer manager.Close()
	_, err := manager.DiscoverMuMu(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	connects := 0
	for _, call := range base.calls {
		if strings.HasPrefix(call, "connect ") {
			connects++
		}
	}
	if connects != 1 {
		t.Fatalf("continued after cancellation: %v", base.calls)
	}
	check, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	unlock, err := acquire(check, &manager.deviceLocks, "127.0.0.1:31003")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func (r *mumuTestRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	command := strings.Join(args, " ")
	r.calls = append(r.calls, command)
	switch {
	case command == "info -v all":
		data, _ := json.Marshal(r.instances)
		return data, nil
	case command == "devices -l":
		return []byte(r.online), nil
	case strings.HasPrefix(command, "connect "):
		r.connected = true
		return []byte("connected"), nil
	case strings.HasSuffix(command, " get-state"):
		if !r.connected && !strings.Contains(r.online, args[1]+" device") {
			return []byte("offline"), fmt.Errorf("offline")
		}
		return []byte(r.state), nil
	default:
		return nil, fmt.Errorf("unexpected command: %s", command)
	}
}
func TestMuMuDiscoveryConnectsOnlyReadyLoopbackAndVerifies(t *testing.T) {
	ready := mumuInstance{Name: "test", Host: "127.0.0.1", Port: 31003, Started: true, Process: true}
	for _, test := range []struct {
		name                  string
		instance              mumuInstance
		online, state, status string
		connect               bool
	}{
		{"connect", ready, "", "device", "connected", true},
		{"already online", ready, "127.0.0.1:31003 device", "device", "already_connected", false},
		{"failed verification", ready, "", "offline", "failed", true},
		{"remote", mumuInstance{Host: "192.0.2.1", Port: 31003, Started: true, Process: true}, "", "device", "failed", false},
		{"stopped", mumuInstance{Host: "127.0.0.1", Port: 31003}, "", "device", "skipped", false},
		{"invalid port", mumuInstance{Host: "127.0.0.1", Port: 70000, Started: true, Process: true}, "", "device", "failed", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := &mumuTestRunner{instances: map[string]mumuInstance{"0": test.instance}, online: test.online, state: test.state}
			registry := &memoryRegistry{devices: map[string]Device{}}
			manager := NewManager(registry, Options{MuMuBinary: os.Args[0], Runner: runner, Resolver: func(string, string) (string, error) { return "adb", nil }})
			defer manager.Close()
			result, err := manager.DiscoverMuMu(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Instances) != 1 || result.Instances[0].Status != test.status {
				t.Fatalf("unexpected result: %+v", result)
			}
			connected := false
			for _, call := range runner.calls {
				if strings.HasPrefix(call, "connect ") {
					connected = true
				}
			}
			if connected != test.connect {
				t.Fatalf("commands: %v", runner.calls)
			}
			if registry.saves != 0 {
				t.Fatal("discovery registered device")
			}
		})
	}
}
