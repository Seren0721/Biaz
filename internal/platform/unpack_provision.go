package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"baiz/internal/device"
)

const (
	unpackLaunchTimeout = 5 * time.Minute
	unpackSDKTimeout    = 60 * time.Minute
	unpackPollInterval  = 2 * time.Second
)

// provisionUnpackDevice starts (or creates) and registers the emulator used by
// the unpack worker. It never triggers the full device environment preparation:
// the worker only needs ADB, root and a lab lease.
func (rt *RuntimeIntegration) provisionUnpackDevice(ctx context.Context, t Task, stateID string) (string, error) {
	if rt.devices == nil || rt.devices.manager == nil {
		return "", errors.New("设备服务未启用，无法准备脱壳模拟器")
	}
	var serial string
	var err error
	switch t.Unpack.Strategy {
	case "new":
		serial, err = rt.provisionNewEmulator(ctx, t, stateID)
	case "existing":
		serial, err = rt.provisionExistingEmulator(ctx, t, stateID)
	default:
		err = bad("脱壳策略无效")
	}
	if err != nil {
		return "", err
	}
	if err = rt.prepareUnpackDevice(ctx, t, stateID, serial); err != nil {
		return "", err
	}
	return serial, nil
}

func (rt *RuntimeIntegration) provisionExistingEmulator(ctx context.Context, t Task, stateID string) (string, error) {
	manager := rt.devices.manager
	listed := manager.LocalEmulators(ctx)
	if !listed.Available {
		reason := strings.TrimSpace(listed.Error)
		if reason == "" {
			reason = "本机 Android SDK 未提供模拟器"
		}
		return "", fmt.Errorf("本机没有可用模拟器：%s；请改用新建模拟器", reason)
	}
	wanted := strings.TrimSpace(t.Unpack.Emulator)
	var chosen *device.LocalEmulator
	if wanted != "" {
		for i := range listed.Emulators {
			if listed.Emulators[i].Name == wanted {
				chosen = &listed.Emulators[i]
				break
			}
		}
		if chosen == nil {
			return "", fmt.Errorf("本机不存在 AVD「%s」，请选择其他模拟器或新建", wanted)
		}
		if chosen.Error != "" && !chosen.Launching {
			return "", fmt.Errorf("模拟器「%s」不可用：%s", wanted, chosen.Error)
		}
	} else {
		for i := range listed.Emulators {
			if listed.Emulators[i].Running {
				chosen = &listed.Emulators[i]
				break
			}
		}
		if chosen == nil {
			for i := range listed.Emulators {
				if listed.Emulators[i].Error == "" || listed.Emulators[i].Launching {
					chosen = &listed.Emulators[i]
					break
				}
			}
		}
		if chosen == nil {
			return "", errors.New("本机未发现 AVD，请选择新建模拟器")
		}
	}
	name := chosen.Name
	rt.unpackDevice(ctx, t.ID, stateID, name, "", "", "使用本机模拟器 "+name)
	if !chosen.Running {
		rt.unpackDevice(ctx, t.ID, stateID, "", "", "", "启动模拟器 "+name)
		if _, err := manager.Launch(ctx, name); err != nil {
			return "", fmt.Errorf("启动模拟器「%s」失败：%w", name, err)
		}
	}
	serial, err := rt.waitEmulatorRunning(ctx, name)
	if err != nil {
		return "", err
	}
	if _, err = manager.Register(ctx, serial); err != nil {
		return "", fmt.Errorf("登记模拟器「%s」失败：%w", name, err)
	}
	return serial, nil
}

func (rt *RuntimeIntegration) provisionNewEmulator(ctx context.Context, t Task, stateID string) (string, error) {
	manager := rt.devices.manager
	status := manager.SDKStatus()
	if !status.Supported {
		return "", fmt.Errorf("当前平台 %s 不支持自动创建模拟器", status.Host)
	}
	if !status.Ready {
		rt.unpackDevice(ctx, t.ID, stateID, "", "", "", "安装 Android SDK 组件（下载量较大，请耐心等待）")
		job, err := rt.runUnpackSDKJob(ctx, t.ID, stateID, device.SDKOperation{Action: "install_tools", AcceptLicenses: true})
		if err != nil {
			return "", fmt.Errorf("安装 Android SDK 组件失败：%w", err)
		}
		if job.Status != "completed" {
			return "", fmt.Errorf("安装 Android SDK 组件未完成（%s）：%s", job.Status, job.Error)
		}
	}
	image, err := rt.selectUnpackImage(ctx)
	if err != nil {
		return "", err
	}
	if !image.Installed {
		rt.unpackDevice(ctx, t.ID, stateID, "", "", "", "下载系统镜像 "+image.ID)
		job, err := rt.runUnpackSDKJob(ctx, t.ID, stateID, device.SDKOperation{Action: "install_image", Image: image.ID, AcceptLicenses: true})
		if err != nil {
			return "", fmt.Errorf("下载系统镜像失败：%w", err)
		}
		if job.Status != "completed" {
			return "", fmt.Errorf("下载系统镜像未完成（%s）：%s", job.Status, job.Error)
		}
	}
	name := unpackAVDName(t.ID)
	var existing *device.LocalEmulator
	listed := manager.LocalEmulators(ctx)
	for i := range listed.Emulators {
		if listed.Emulators[i].Name == name {
			existing = &listed.Emulators[i]
			break
		}
	}
	if existing == nil {
		rt.unpackDevice(ctx, t.ID, stateID, name, "", "", "创建 AVD "+name)
		job, err := rt.runUnpackSDKJob(ctx, t.ID, stateID, device.SDKOperation{Action: "create", Name: name, Image: image.ID, AcceptLicenses: true})
		if err != nil {
			return "", fmt.Errorf("创建 AVD 失败：%w", err)
		}
		if job.Status != "completed" {
			return "", fmt.Errorf("创建 AVD 未完成（%s）：%s", job.Status, job.Error)
		}
	}
	rt.unpackDevice(ctx, t.ID, stateID, name, "", "", "启动模拟器 "+name)
	if _, err = manager.Launch(ctx, name); err != nil {
		return "", fmt.Errorf("启动模拟器「%s」失败：%w", name, err)
	}
	serial, err := rt.waitEmulatorRunning(ctx, name)
	if err != nil {
		return "", err
	}
	if _, err = manager.Register(ctx, serial); err != nil {
		return "", fmt.Errorf("登记模拟器「%s」失败：%w", name, err)
	}
	return serial, nil
}

func (rt *RuntimeIntegration) prepareUnpackDevice(ctx context.Context, t Task, stateID, serial string) error {
	manager := rt.devices.manager
	rt.unpackDevice(ctx, t.ID, stateID, "", serial, "", "启用 adb root 并检查设备")
	if _, err := manager.SetRoot(ctx, serial, false); err != nil {
		// Root is required for /proc/<pid>/mem, but adb root may fail on
		// non-debuggable images. Report the real reason later when the dump runs.
	}
	if err := rt.bindUnpackDevice(t.ID, serial); err != nil {
		return err
	}
	return nil
}

// bindUnpackDevice associates an otherwise device-less task with the unpack
// emulator so resumed analysis has a concrete default device. A task that
// already has a device keeps it; only the unpack worker uses the emulator.
func (rt *RuntimeIntegration) bindUnpackDevice(taskID, serial string) error {
	return rt.store.transaction(func(tx *sql.Tx) error {
		t, e := get[Task](tx, "task", taskID)
		if e != nil {
			return e
		}
		if t.DeviceSerial != "" {
			return nil
		}
		t.DeviceSerial = serial
		t.UpdatedAt = now()
		return save(tx, "task", taskID, t)
	})
}

func (rt *RuntimeIntegration) selectUnpackImage(ctx context.Context) (device.SystemImage, error) {
	manager := rt.devices.manager
	// manager.Images already ranks installed, host-compatible, rootable and
	// system-CA-compatible images (API 26–33 standard 4KB builds) first.
	usable := func(images []device.SystemImage) []device.SystemImage {
		result := []device.SystemImage{}
		for _, image := range images {
			if !image.Compatible || image.Variant != "google_apis" {
				continue
			}
			result = append(result, image)
		}
		return result
	}
	if images, err := manager.Images(ctx, false); err == nil {
		if candidates := usable(images); len(candidates) > 0 {
			return candidates[0], nil
		}
	}
	if remote, err := manager.Images(ctx, true); err == nil {
		if candidates := usable(remote); len(candidates) > 0 {
			return candidates[0], nil
		}
	}
	// A pinned fallback keeps one-click provisioning working when the remote
	// catalog cannot be enumerated; the download itself still validates the ID.
	abi := manager.SDKStatus().ABI
	if abi != "arm64-v8a" && abi != "x86_64" {
		return device.SystemImage{}, fmt.Errorf("本机架构 %s 没有可用的 google_apis 系统镜像", abi)
	}
	return device.SystemImage{ID: "system-images;android-33;google_apis;" + abi, API: 33, Variant: "google_apis", ABI: abi, Compatible: true}, nil
}

func (rt *RuntimeIntegration) runUnpackSDKJob(ctx context.Context, taskID, stateID string, op device.SDKOperation) (SDKJob, error) {
	job, err := rt.devices.startSDKJob(op)
	if err != nil {
		return SDKJob{}, err
	}
	rt.unpackDevice(ctx, taskID, stateID, "", "", job.ID, "")
	deadline := time.NewTimer(unpackSDKTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(unpackPollInterval)
	defer ticker.Stop()
	lastStage := ""
	for {
		current, err := rt.devices.SDKJob(job.ID)
		if err != nil {
			rt.devices.cancelSDKJob(job.ID)
			return SDKJob{}, err
		}
		if stage := strings.TrimSpace(current.Progress.Stage); stage != "" && stage != lastStage {
			lastStage = stage
			logID := ""
			if strings.Contains(stage, "%") {
				logID = "sdk-progress-" + job.ID
			}
			rt.unpackDeviceProgress(ctx, taskID, stateID, "", "", "", logID, stage)
		}
		switch current.Status {
		case "running":
		default:
			return current, nil
		}
		select {
		case <-ctx.Done():
			rt.devices.cancelSDKJob(job.ID)
			return SDKJob{}, ctx.Err()
		case <-deadline.C:
			rt.devices.cancelSDKJob(job.ID)
			return current, errors.New("模拟器操作超时")
		case <-ticker.C:
		}
	}
}

func (rt *RuntimeIntegration) waitEmulatorRunning(ctx context.Context, name string) (string, error) {
	deadline := time.NewTimer(unpackLaunchTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(unpackPollInterval)
	defer ticker.Stop()
	lastError := ""
	for {
		listed := rt.devices.manager.LocalEmulators(ctx)
		for _, emulator := range listed.Emulators {
			if emulator.Name != name {
				continue
			}
			if emulator.Running && emulator.Serial != "" {
				return emulator.Serial, nil
			}
			if emulator.Error != "" && !emulator.Launching {
				lastError = emulator.Error
				return "", fmt.Errorf("模拟器「%s」启动失败：%s", name, lastError)
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			if lastError != "" {
				return "", fmt.Errorf("模拟器「%s」启动超时：%s", name, lastError)
			}
			return "", fmt.Errorf("模拟器「%s」启动超时，请检查 Android SDK 与镜像", name)
		case <-ticker.C:
		}
	}
}

func (rt *RuntimeIntegration) unpackDevice(ctx context.Context, taskID, stateID, name, serial, jobID, stage string) {
	rt.unpackDeviceProgress(ctx, taskID, stateID, name, serial, jobID, "", stage)
}

func (rt *RuntimeIntegration) unpackDeviceProgress(ctx context.Context, taskID, stateID, name, serial, jobID, logID, stage string) {
	if err := ctx.Err(); err != nil {
		return
	}
	_ = rt.updateUnpack(taskID, stateID, func(t *Task, s *UnpackState) {
		if name != "" {
			s.Emulator = name
		}
		if serial != "" {
			s.EmulatorSerial = serial
		}
		if jobID != "" {
			s.SDKJobID = jobID
		}
		if stage != "" {
			s.Stage = stage
			appendUnpackLog(s, UnpackLog{ID: logID, Source: "host", Level: "info", Title: stage})
		}
	})
}

func unpackAVDName(taskID string) string {
	var suffix []byte
	for i := len(taskID) - 1; i >= 0 && len(suffix) < 8; i-- {
		c := taskID[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			suffix = append(suffix, c)
		}
	}
	if len(suffix) == 0 {
		return "baiz-unpack"
	}
	for i, j := 0, len(suffix)-1; i < j; i, j = i+1, j-1 {
		suffix[i], suffix[j] = suffix[j], suffix[i]
	}
	return "baiz-unpack-" + string(suffix)
}
