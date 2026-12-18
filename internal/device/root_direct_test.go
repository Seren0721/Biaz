package device

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type directRootRunner struct{ calls []string }

func (r *directRootRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	cmd := strings.Join(args[2:], " ")
	r.calls = append(r.calls, cmd)
	switch cmd {
	case "shell id -u":
		return []byte("0"), nil
	case "shell sh /data/local/tmp/test.sh":
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected %s", cmd)
	}
}

type blockingRootRunner struct{ entered chan struct{} }

func (r *blockingRootRunner) Run(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	close(r.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestRootProbeWaiterCanCancelWithoutWaitingForSuPrompt(t *testing.T) {
	runner := &blockingRootRunner{entered: make(chan struct{})}
	lab := &Lab{manager: &Manager{options: Options{Runner: runner}}, Serial: "fixture"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- lab.RootAvailable(ctx) }()
	<-runner.entered
	waiting, stop := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer stop()
	if lab.RootAvailable(waiting) {
		t.Fatal("cancelled waiter claimed root")
	}
	cancel()
	select {
	case result := <-done:
		if result {
			t.Fatal("cancelled probe claimed root")
		}
	case <-time.After(time.Second):
		t.Fatal("probe did not stop")
	}
}
func TestNonQEMUDeviceUsesVerifiedRootAdbdWithoutSu(t *testing.T) {
	runner := &directRootRunner{}
	lab := &Lab{manager: &Manager{options: Options{Runner: runner}}, Serial: "fixture"}
	if !lab.RootAvailable(context.Background()) {
		t.Fatal("root adbd not detected")
	}
	if _, err := lab.privilegedScript(context.Background(), "/data/local/tmp/test.sh"); err != nil {
		t.Fatal(err)
	}
	for _, call := range runner.calls {
		if strings.Contains(call, "su ") {
			t.Fatalf("unexpected su: %s", call)
		}
	}
}
