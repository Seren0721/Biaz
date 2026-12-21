package device

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type MuMuConnection struct {
	Index  string `json:"index"`
	Name   string `json:"name"`
	Serial string `json:"serial,omitempty"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}
type MuMuDiscovery struct {
	Instances []MuMuConnection `json:"instances"`
}
type mumuInstance struct {
	Name      string `json:"name"`
	Host      string `json:"adb_host_ip"`
	Port      int    `json:"adb_port"`
	Started   bool   `json:"is_android_started"`
	Process   bool   `json:"is_process_started"`
	ErrorCode int    `json:"error_code"`
}

func (m *Manager) mumuBinary() (string, error) {
	configured := m.options.MuMuBinary
	if configured == "" {
		configured = os.Getenv("BAIZ_MUMU_BIN")
	}
	if configured != "" {
		return exec.LookPath(configured)
	}
	if path, err := exec.LookPath("MuMuManager.exe"); err == nil {
		return path, nil
	}
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if root == "" {
			continue
		}
		path := filepath.Join(root, "NetEase", "MuMu", "nx_main", "MuMuManager.exe")
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("未找到 MuMuManager，请安装 MuMu 或配置 BAIZ_MUMU_BIN")
}

// Metadata is display-only. Only explicit discovery executes MuMuManager.
func (m *Manager) rememberMuMu(instances map[string]mumuInstance) {
	result := map[string]string{}
	for _, instance := range instances {
		ip := net.ParseIP(instance.Host)
		if instance.Started && instance.Process && instance.ErrorCode == 0 && ip != nil && ip.IsLoopback() && instance.Port > 0 && instance.Port <= 65535 {
			result[net.JoinHostPort(ip.String(), strconv.Itoa(instance.Port))] = instance.Name
		}
	}
	m.mumuMu.Lock()
	m.mumuNames = result
	m.mumuMu.Unlock()
}

func (m *Manager) mumuMetadata(serial string) (string, bool) {
	m.mumuMu.RLock()
	defer m.mumuMu.RUnlock()
	name, ok := m.mumuNames[serial]
	return name, ok
}

// DiscoverMuMu connects running local instances without registering or rooting them.
func (m *Manager) DiscoverMuMu(parent context.Context) (MuMuDiscovery, error) {
	result := MuMuDiscovery{Instances: []MuMuConnection{}}
	ctx, cancel := m.operationContext(parent, m.options.InventoryTimeout)
	defer cancel()
	release, err := acquire(ctx, &m.mumuDiscoveryLocks, "discovery")
	if err != nil {
		return result, err
	}
	defer release()
	binary, err := m.mumuBinary()
	if err != nil {
		return result, err
	}
	output, err := m.run(ctx, binary, "info", "-v", "all")
	if err != nil {
		return result, commandFailure("查询 MuMu 实例", output, err)
	}
	var instances map[string]mumuInstance
	if err = json.Unmarshal(output, &instances); err != nil {
		return result, fmt.Errorf("MuMu 实例信息格式无效：%w", err)
	}
	if len(instances) > 64 {
		return result, fmt.Errorf("MuMu 实例数量超过限制")
	}
	m.rememberMuMu(instances)
	adb, err := m.resolve("adb")
	if err != nil {
		return result, err
	}
	output, err = m.run(ctx, adb, "devices", "-l")
	if err != nil {
		return result, commandFailure("查询 ADB 设备", output, err)
	}
	online := map[string]bool{}
	for _, d := range parseDevices(output) {
		online[d.Serial] = d.State == "online"
	}
	keys := []string{}
	for key := range instances {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		instance := instances[key]
		item := MuMuConnection{Index: key, Name: instance.Name, Status: "skipped"}
		if !instance.Started || !instance.Process || instance.ErrorCode != 0 {
			item.Error = "实例尚未就绪"
			result.Instances = append(result.Instances, item)
			continue
		}
		ip := net.ParseIP(instance.Host)
		if ip == nil || !ip.IsLoopback() || instance.Port < 1 || instance.Port > 65535 {
			item.Status = "failed"
			item.Error = "实例 ADB 地址必须是有效的本机回环地址"
			result.Instances = append(result.Instances, item)
			continue
		}
		item.Serial = net.JoinHostPort(ip.String(), strconv.Itoa(instance.Port))
		if online[item.Serial] {
			item.Status = "already_connected"
			result.Instances = append(result.Instances, item)
			continue
		}
		unlock, lockErr := acquire(ctx, &m.deviceLocks, item.Serial)
		if lockErr != nil {
			return result, lockErr
		}
		// A task may have reconnected adbd while discovery waited for its lease.
		state, stateErr := m.adb(ctx, adb, item.Serial, "get-state")
		if stateErr == nil && strings.TrimSpace(string(state)) == "device" {
			item.Status = "already_connected"
			result.Instances = append(result.Instances, item)
			unlock()
			continue
		}
		output, connectErr := m.run(ctx, adb, "connect", item.Serial)
		if connectErr == nil {
			state, stateErr := m.adb(ctx, adb, item.Serial, "get-state")
			if stateErr == nil && strings.TrimSpace(string(state)) == "device" {
				item.Status = "connected"
				online[item.Serial] = true
			} else {
				item.Status = "failed"
				item.Error = "连接后设备未上线"
			}
		} else {
			item.Status = "failed"
			item.Error = commandFailure("连接 MuMu", output, connectErr).Error()
		}
		result.Instances = append(result.Instances, item)
		unlock()
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
	}
	return result, nil
}
