package device

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type imageCatalogTransport func(*http.Request) (*http.Response, error)

func (f imageCatalogTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type imageListRunner struct {
	output string
	err    error
}

func (f imageListRunner) RunSDK(_ context.Context, _ string, _ []string, _ []string, _ string, out io.Writer) error {
	io.WriteString(out, f.output)
	return f.err
}

func TestSDKImageCatalogParsesWindowsOutputAndModernTags(t *testing.T) {
	raw := "\x1b[32mAvailable Packages:\x1b[0m\r\n system-images;android-35;google_apis_ps16k;x86_64 | 3 | Windows 16KB\r\n system-images;android-36.1;google_apis_playstore_tablet;arm64-v8a | 2 | ARM tablet\r\n"
	items := parseSDKImages([]byte(raw), "x86_64")
	if len(items) != 2 || !items[0].Compatible || items[1].Compatible || items[0].Variant != "google_apis_ps16k" || items[1].APIVersion != "36.1" || items[1].API != 36 {
		t.Fatal(items)
	}
}
func TestSDKZeroExitWarningsUseOfficialCatalogFallback(t *testing.T) {
	m, _, _ := sdkSetup(t)
	m.options.SDKRunner = imageListRunner{output: fmt.Sprintf("Installed Packages:\r\n system-images;android-35;google_apis;%s | 1 | Old image\r\nWarning: Failed to download repository manifests.\r\n", m.SDKStatus().ABI)}
	calls := 0
	m.options.ImageCatalogClient = &http.Client{Transport: imageCatalogTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "dl.google.com" {
			t.Fatal(r.URL)
		}
		data := fmt.Sprintf(`<repository><remotePackage path="system-images;android-35;google_apis;%s"><display-name>Official fixture</display-name><channelRef ref="channel-0"/><revision><major>4</major></revision></remotePackage><remotePackage path="system-images;android-36;google_apis;%s"><channelRef ref="channel-1"/></remotePackage></repository>`, m.SDKStatus().ABI, m.SDKStatus().ABI)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header), Request: r}, nil
	})}
	images, err := m.Images(context.Background(), true)
	if err != nil || len(images) != 1 || !images[0].Compatible || images[0].Version != "4" || calls == 0 {
		t.Fatal(images, err, calls)
	}
}
func TestSDKEmptyCatalogReturnsDiagnosticInsteadOfSuccess(t *testing.T) {
	m, _, root := sdkSetup(t)
	m.options.SDKRunner = imageListRunner{output: "Warning: Failed to download repository manifests"}
	m.options.ImageCatalogClient = &http.Client{Transport: imageCatalogTransport(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("synthetic Google network unavailable")
	})}
	_, err := m.Images(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "Failed to download repository") || !strings.Contains(err.Error(), root) || !strings.Contains(err.Error(), m.SDKStatus().ABI) || !strings.Contains(err.Error(), "synthetic Google network unavailable") {
		t.Fatal(err)
	}
}
func TestSDKCatalogCancelledBeforeFallbackDoesNotFetch(t *testing.T) {
	m, _, _ := sdkSetup(t)
	m.options.SDKRunner = imageListRunner{}
	m.options.ImageCatalogClient = &http.Client{Transport: imageCatalogTransport(func(*http.Request) (*http.Response, error) { t.Fatal("fetch after cancellation"); return nil, nil })}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Images(ctx, true); err == nil {
		t.Fatal("cancelled query succeeded")
	}
}

func TestSDKImagesRankRootAndSystemCACompatibleBuildsFirst(t *testing.T) {
	m, _, _ := sdkSetup(t)
	abi := m.SDKStatus().ABI
	m.options.SDKRunner = imageListRunner{output: fmt.Sprintf(
		"Available Packages:\n"+
			" system-images;android-36;google_apis_playstore;%s | 1 | Play 36\n"+
			" system-images;android-35;google_apis_ps16k;%s | 1 | 16KB 35\n"+
			" system-images;android-35;google_apis;%s | 1 | Standard 35\n"+
			" system-images;android-33;default;%s | 1 | AOSP 33\n"+
			" system-images;android-33;google_apis;%s | 1 | Google APIs 33\n",
		abi, abi, abi, abi, abi,
	)}
	images, err := m.Images(context.Background(), true)
	if err != nil || len(images) != 5 {
		t.Fatalf("unexpected images=%+v err=%v", images, err)
	}
	want := []string{
		"system-images;android-33;google_apis;" + abi,
		"system-images;android-33;default;" + abi,
		"system-images;android-35;google_apis;" + abi,
		"system-images;android-35;google_apis_ps16k;" + abi,
		"system-images;android-36;google_apis_playstore;" + abi,
	}
	for i, id := range want {
		if images[i].ID != id {
			t.Fatalf("position %d: got %s, want %s", i, images[i].ID, id)
		}
	}
}
