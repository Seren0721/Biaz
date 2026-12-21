package main

import (
	"baiz/internal/appidentity"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"baiz/internal/device"
	"baiz/internal/intelmcp"
	"baiz/internal/localtime"
	"baiz/internal/mcplaunch"
	"baiz/internal/platform"
)

func env(key, fallback string) string {
	if value := appidentity.Env(key); value != "" {
		return value
	}
	return fallback
}
func main() {
	time.Local = localtime.Beijing
	log.SetPrefix("北京时间 ")
	if err := run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.ExitCode())
		}
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) > 1 && os.Args[1] == "report" {
		return exportReport(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "import-legacy" {
		return importLegacy(os.Args[2:])
	}
	// BaizAgent spawns this binary as a stdio MCP; it must not open the database
	// or bind a port before speaking JSON-RPC on stdout.
	if len(os.Args) > 1 && os.Args[1] == "mcp-intel" {
		return intelmcp.Serve(os.Stdin, os.Stdout)
	}
	if len(os.Args) > 1 && os.Args[1] == "mcp-exec" {
		return mcplaunch.Run(os.Args[2:])
	}
	addr := flag.String("addr", env("BAIZ_ADDR", "127.0.0.1:39190"), "loopback listen address")
	dataDir := flag.String("data-dir", env("BAIZ_DATA_DIR", ""), "SQLite directory; default: application work directory")
	webDir := flag.String("web-dir", env("BAIZ_WEB_DIR", ""), "SPA directory; default: application web/dist")
	adbBinary := flag.String("adb-bin", env("BAIZ_ADB_BIN", ""), "ADB executable, discovered from PATH/SDK by default")
	emulatorBinary := flag.String("emulator-bin", env("BAIZ_EMULATOR_BIN", ""), "Android emulator executable, discovered from PATH/SDK by default")
	openBrowser := flag.Bool("open", false, "open the local workbench in the default browser")
	sdkRoot := flag.String("android-sdk-root", env("BAIZ_ANDROID_SDK_ROOT", ""), "Android SDK root for emulator installation and management")
	flag.Parse()
	cwd, e := os.Getwd()
	if e != nil {
		return e
	}
	executable, e := os.Executable()
	if e != nil {
		return e
	}
	_, source, _, _ := runtime.Caller(0)
	paths, e := resolveRuntimePaths(cwd, executable, source, *dataDir, *webDir)
	if e != nil {
		return e
	}
	*dataDir, *webDir = paths.Data, paths.Web
	listener, e := net.Listen("tcp", *addr)
	if e != nil {
		if *openBrowser && existingWorkbench(*addr, *dataDir) {
			return openWorkbench(*addr)
		}
		return fmt.Errorf("无法监听本地地址 %s（端口可能已占用）：%w", *addr, e)
	}
	defer listener.Close()
	*addr = listener.Addr().String()
	store, e := platform.Open(*dataDir)
	if e != nil {
		return e
	}
	defer store.Close()
	log.Printf("工作空间数据目录：%s · 前端资源：%s", store.Root, *webDir)
	platform.SetAndroidSDKRoot(*sdkRoot)
	devices, e := platform.NewDeviceIntegration(store, *adbBinary, *emulatorBinary, device.Options{SDKRoot: *sdkRoot})
	if e != nil {
		return e
	}
	defer devices.Close()
	appStore, e := platform.NewAppStoreIntegration(store)
	if e != nil {
		return e
	}
	defer appStore.Close()
	runtime := platform.NewRuntimeIntegration(store)
	defer runtime.Close()
	if report, e := platform.EnsureRuntimeDefaults(store, runtime.Toolchain(), false); e != nil {
		log.Printf("内置运行时默认项播种失败: %v", e)
	} else if len(report.Seeded)+len(report.Upgraded) > 0 {
		log.Printf("内置运行时默认项 v%d：新增 %d，更新未修改模板 %d", report.Version, len(report.Seeded), len(report.Upgraded))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	updater := platform.NewUpdater(store, platform.UpdateConfig{
		AppRoot:    paths.Root,
		Executable: executable,
		Args:       relaunchArgs(os.Args[1:]),
		OnRestart:  stop,
	})
	handler, e := platform.NewHandlerWithIntegrations(store, *webDir, *addr, platform.Integrations{Devices: devices, AppStore: appStore, Runtime: runtime, Updater: updater})
	if e != nil {
		return e
	}
	runtimeDone := make(chan struct{})
	go func() { defer close(runtimeDone); runtime.Run(ctx) }()
	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		store.RunScheduler(ctx, time.Second, func(e error) { log.Printf("模块调度持久化失败: %v", e) })
	}()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 95 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(listener) }()
	log.Printf("Baiz listening on http://%s · task_mode=simulation|native · 按任务选择执行方式", *addr)
	if *openBrowser {
		if e = openWorkbench(*addr); e != nil {
			log.Printf("无法自动打开浏览器，请手工访问 http://%s：%v", *addr, e)
		}
	}
	select {
	case <-ctx.Done():
	case e = <-serverDone:
		if e != nil && e != http.ErrServerClosed {
			log.Printf("HTTP 服务停止: %v", e)
		}
		stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e = server.Shutdown(shutdownCtx); e != nil {
		server.Close()
	}
	<-schedulerDone
	<-runtimeDone
	return nil
}

func relaunchArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "-open" || arg == "--open" || arg == "-open=true" || arg == "--open=true" {
			continue
		}
		out = append(out, arg)
	}
	return out
}
