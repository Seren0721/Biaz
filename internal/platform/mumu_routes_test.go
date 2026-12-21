package platform

import (
	"baiz/internal/device"
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type cancelledMuMuRouteRunner struct{ entered chan struct{} }

func (r *cancelledMuMuRouteRunner) Run(ctx context.Context, _ string, args ...string) ([]byte, error) {
	if strings.Join(args, " ") != "info -v all" {
		panic("unexpected device command")
	}
	close(r.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestMuMuDiscoveryRouteValidatesBodyAndCancelsCommand(t *testing.T) {
	store := testStore(t)
	runner := &cancelledMuMuRouteRunner{entered: make(chan struct{})}
	integration, err := NewDeviceIntegration(store, "adb", "", device.Options{MuMuBinary: os.Args[0], Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	defer integration.Close()
	handler, err := NewHandlerWithIntegrations(store, t.TempDir(), "127.0.0.1:39190", Integrations{Devices: integration})
	if err != nil {
		t.Fatal(err)
	}
	if response := call(handler, "POST", "/api/devices/discover-mumu", "invalid"); response.Code != 400 {
		t.Fatalf("invalid body: %d", response.Code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest("POST", "http://127.0.0.1:39190/api/devices/discover-mumu", strings.NewReader("{}")).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { handler.ServeHTTP(response, request); close(done) }()
	select {
	case <-runner.entered:
	case <-time.After(time.Second):
		t.Fatal("query did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled query did not finish")
	}
	if response.Code != 504 {
		t.Fatalf("cancelled request claimed success: %d %s", response.Code, response.Body.String())
	}
}
