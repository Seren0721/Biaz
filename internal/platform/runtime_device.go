package platform

import (
	"baiz/internal/host"
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"baiz/internal/device"
	"baiz/internal/traffic"
)

//go:embed defaults/network-observer.js
var networkObserver string

type DeviceCaptureState struct {
	Serial               string         `json:"serial,omitempty"`
	RunID                string         `json:"run_id,omitempty"`
	Purpose              string         `json:"purpose,omitempty"`
	PreparationStage     string         `json:"preparation_stage,omitempty"`
	PreparationStartedAt string         `json:"preparation_started_at,omitempty"`
	PreparationEndedAt   string         `json:"preparation_ended_at,omitempty"`
	UIObservations       int            `json:"ui_observations,omitempty"`
	UIActions            int            `json:"ui_actions,omitempty"`
	UICompleted          int            `json:"ui_completed,omitempty"`
	UI                   string         `json:"ui,omitempty"`
	UIError              string         `json:"ui_error,omitempty"`
	Preparation          string         `json:"preparation,omitempty"`
	Root                 string         `json:"root,omitempty"`
	VPN                  string         `json:"vpn,omitempty"`
	DebuggerCheckedAt    string         `json:"debugger_checked_at,omitempty"`
	Debugger             string         `json:"debugger,omitempty"`
	DebuggerAddress      string         `json:"debugger_address,omitempty"`
	DebuggerClient       string         `json:"debugger_client,omitempty"`
	DebuggerVersion      string         `json:"debugger_version,omitempty"`
	App                  string         `json:"app,omitempty"`
	HookError            string         `json:"hook_error,omitempty"`
	DebugError           string         `json:"debug_error,omitempty"`
	HTTPS                HTTPSState     `json:"https"`
	Device               *device.Device `json:"device,omitempty"`
	Status               string         `json:"status"`
	Package              string         `json:"package,omitempty"`
	Hook                 string         `json:"hook"`
	Error                string         `json:"error,omitempty"`
	Cleanup              string         `json:"cleanup"`
	Packets              int64          `json:"packets"`
	Dropped              int64          `json:"dropped"`
	UpdatedAt            string         `json:"updated_at"`
}
type deviceJournal struct {
	TaskID                                      string
	RootOriginal                                string
	VPNPermission                               *device.VPNPermissionLease
	Frida                                       *device.FridaLease
	Serial, Token, Config, Remote, Local, RunID string
	MappingEstablished                          bool
	Certificate                                 *device.CertificateLease
	ProbeRemote, ProbeLocal                     string
	ProbeEstablished                            bool
	ProbeServers                                []probeMapping
}
type sealedDeviceJournal struct {
	Data []byte `json:"data"`
}
type runtimeDevice struct {
	debugMu           sync.Mutex
	uiMu              sync.Mutex
	updateMu          sync.Mutex
	uiSnapshots       map[string]*uiSnapshot
	uiSnapshotOrder   []string
	uiCurrentSnapshot string
	prepared          chan struct{}
	fridaAddress      string
	fridaArtifact     *runtimeFridaArtifact
	preloadErr        error
	rt                *RuntimeIntegration
	t                 Task
	q                 QueueEntry
	run               RuntimeRun
	capture           *taskTraffic
	ctx               context.Context
	cancel            context.CancelFunc
	done              chan struct{}
	mu                sync.Mutex
	state             DeviceCaptureState
	lab               *device.Lab
	relay             *traffic.DeviceRelay
	journal           deviceJournal
	hookCancel        context.CancelFunc
	hookDone          chan struct{}
	lastHeartbeat     time.Time
	vpnReady          bool
	probe             *traffic.TrustProbe
	tlsResults        chan tlsCheckResult
	probeNonce        string
	tlsBusy           bool
	tlsOnce           sync.Once
	loginOnly         bool
}

func (rt *RuntimeIntegration) journal(serial string, j *deviceJournal) error {
	return rt.store.transaction(func(tx *sql.Tx) error {
		key := "capture:" + serial
		if j == nil {
			_, e := tx.Exec("DELETE FROM records WHERE kind=? AND id=?", "device_journal", key)
			return e
		}
		raw, e := json.Marshal(j)
		if e != nil {
			return e
		}
		nonce := make([]byte, rt.store.aead.NonceSize())
		if _, e = rand.Read(nonce); e != nil {
			return e
		}
		sealed := rt.store.aead.Seal(nonce, nonce, raw, []byte(key))
		return save(tx, "device_journal", key, sealedDeviceJournal{sealed})
	})
}
func (rt *RuntimeIntegration) loadJournal(serial string) (*deviceJournal, error) {
	var out *deviceJournal
	e := rt.store.transaction(func(tx *sql.Tx) error {
		key := "capture:" + serial
		v, e := get[sealedDeviceJournal](tx, "device_journal", key)
		if e == errNotFound {
			return nil
		}
		if e != nil {
			return e
		}
		n := rt.store.aead.NonceSize()
		if len(v.Data) < n {
			return fmt.Errorf("设备恢复日志损坏")
		}
		raw, e := rt.store.aead.Open(nil, v.Data[:n], v.Data[n:], []byte(key))
		if e != nil {
			return e
		}
		var j deviceJournal
		if e = json.Unmarshal(raw, &j); e != nil {
			return e
		}
		out = &j
		return nil
	})
	return out, e
}
func (rt *RuntimeIntegration) restoreDevice(ctx context.Context, lab *device.Lab) error {
	j, e := rt.loadJournal(lab.Serial)
	if e != nil || j == nil {
		return e
	}
	// The protected activity stops only the matching token; no global VPN reset.
	if j.Config != "" {
		if _, e = lab.Command(ctx, "shell", "am", "start", "-n", "com.baiz.capture/.ConfigActivity", "--es", "action", "stop", "--es", "config", j.Config); e != nil {
			return fmt.Errorf("停止专用采集通道失败，保留恢复日志")
		}
		stopped := false
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			out, err := lab.Command(ctx, "shell", "am", "broadcast", "-n", "com.baiz.capture/.ControlReceiver", "-a", "com.baiz.capture.STATUS", "--es", "session", j.RunID)
			if err != nil {
				return fmt.Errorf("无法确认设备 VPN 已停止，保留恢复日志")
			}
			status := strings.ReplaceAll(string(out), "BAIZ2_", "BAIZ_")
			if strings.Contains(status, "BAIZ_STOPPED") {
				stopped = true
				break
			}
			if strings.Contains(status, "BAIZ_OTHER") {
				return fmt.Errorf("设备采集会话已改变，未停止其他会话，保留恢复日志")
			}
			if !strings.Contains(status, "BAIZ_ACTIVE") {
				return fmt.Errorf("采集组件不支持退出确认，请更新采集 APK 后重试恢复")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
		if !stopped {
			return fmt.Errorf("设备 VPN 退出未确认，保留恢复日志")
		}
	}
	if j.Certificate != nil {
		if e = lab.RestoreCertificate(ctx, j.Certificate); e != nil {
			return e
		}
	}
	if j.Frida != nil {
		if e = lab.RestoreFrida(ctx, j.Frida); e != nil {
			return e
		}
		j.Frida = nil
		if e = rt.journal(lab.Serial, j); e != nil {
			return e
		}
	}
	out, e := lab.Command(ctx, "reverse", "--list")
	if e != nil {
		return fmt.Errorf("核对 ADB 转发失败")
	}
	for _, mapping := range j.ProbeServers {
		if e = removeProbeMapping(ctx, &runtimeDevice{lab: lab}, mapping); e != nil {
			return e
		}
	}
	if len(j.ProbeServers) > 0 {
		j.ProbeServers = nil
		if e = rt.journal(lab.Serial, j); e != nil {
			return e
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[len(f)-2] == j.Remote {
			if !j.MappingEstablished {
				return fmt.Errorf("任务转发归属未确认，保留映射及恢复日志，请人工核对")
			}
			if f[len(f)-1] != j.Local {
				return fmt.Errorf("转发已被其他程序修改，需人工恢复")
			}
			if _, e = lab.Command(ctx, "reverse", "--remove", j.Remote); e != nil {
				return fmt.Errorf("移除任务转发失败")
			}
		}
	}
	if j.ProbeRemote != "" {
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) >= 3 && f[len(f)-2] == j.ProbeRemote {
				if !j.ProbeEstablished || f[len(f)-1] != j.ProbeLocal {
					return fmt.Errorf("证书探测映射归属已改变，未移除")
				}
				if _, e = lab.Command(ctx, "reverse", "--remove", j.ProbeRemote); e != nil {
					return e
				}
			}
		}
	}
	if j.VPNPermission != nil {
		if e = lab.RestoreVPNPermission(ctx, j.VPNPermission); e != nil {
			return e
		}
		j.VPNPermission = nil
		if e = rt.journal(lab.Serial, j); e != nil {
			return e
		}
	}
	if j.RootOriginal == "shell" {
		if e = lab.SetRoot(ctx, true); e != nil {
			return fmt.Errorf("恢复任务临时 Root 失败：%w", e)
		}
	} else if j.RootOriginal != "" {
		return fmt.Errorf("设备 Root 恢复记录无效")
	}
	return rt.journal(lab.Serial, nil)
}
func (d *runtimeDevice) update(fn func(*DeviceCaptureState)) {
	// Heartbeats, UI and TLS callbacks arrive concurrently. Serialize the
	// mutation and database commit so an older snapshot cannot commit last.
	d.updateMu.Lock()
	defer d.updateMu.Unlock()
	d.mu.Lock()
	previous := d.state
	fn(&d.state)
	d.state.UpdatedAt = now()
	state := d.state
	d.mu.Unlock()
	persistErr := d.rt.store.transaction(func(tx *sql.Tx) error {
		t, e := get[Task](tx, "task", d.t.ID)
		if e != nil {
			return e
		}
		if t.DeviceSerial != "" && t.DeviceSerial != d.t.DeviceSerial {
			return &Error{409, "任务已更换设备，原设备状态不再回写"}
		}
		t.DeviceCapture = &state
		if d.q.Module == "backend" && !d.loginOnly {
			recordCaptureDiagnosis(&t, previous, state)
		}
		if state.DebugError != previous.DebugError && (strings.HasPrefix(state.DebugError, "设备 Frida 版本不匹配") || strings.HasPrefix(state.DebugError, "设备 Frida Server 版本无法核验")) {
			event(&t, "environment_check", state.DebugError)
		}
		if state.DebuggerVersion != "" && previous.DebuggerVersion != state.DebuggerVersion {
			event(&t, "environment_check", "Frida 版本核对通过：本机 "+state.DebuggerVersion+"，设备 Server "+state.DebuggerVersion+"（不代表连接已就绪）。")
		}
		if previous.PreparationStage != state.PreparationStage || previous.Status != state.Status || previous.Hook != state.Hook || previous.Cleanup != state.Cleanup || previous.Preparation != state.Preparation || previous.Root != state.Root || previous.VPN != state.VPN || previous.Debugger != state.Debugger || previous.HTTPS.Certificate != state.HTTPS.Certificate || previous.HTTPS.Trust != state.HTTPS.Trust || previous.HTTPS.Decryption != state.HTTPS.Decryption {
			event(&t, "device_capture", fmt.Sprintf("设备采集 %s；被动 Hook %s；恢复 %s；准备 %s；阶段 %s；Root %s；VPN %s；Frida %s。%s", state.Status, state.Hook, state.Cleanup, state.Preparation, state.PreparationStage, state.Root, state.VPN, state.Debugger, truncateText(state.Error, 300)))
		}
		if httpsEventNeeded(previous.HTTPS, state.HTTPS) {
			event(&t, "https", fmt.Sprintf("HTTPS 证书 %s；信任 %s；应用 %s；已解密 %d 条。%s", state.HTTPS.Certificate, state.HTTPS.Trust, state.HTTPS.Decryption, state.HTTPS.Decrypted, state.HTTPS.Error))
		}
		if t.Validation != nil && d.q.Module == validationModule {
			t.Validation.EnvironmentStatus = state.Status
			t.Validation.EnvironmentError = state.Error
			t.Validation.CleanupStatus = state.Cleanup
		}
		return save(tx, "task", t.ID, t)
	})
	if persistErr != nil {
		d.mu.Lock()
		d.state.Status = "blocked"
		d.state.Error = "设备状态无法持久化，已停止采集以保留审计边界"
		d.mu.Unlock()
		d.cancel()
	}
}

func httpsEventNeeded(previous, current HTTPSState) bool {
	if current.Mode != "auto" {
		return false
	}
	changed := previous.Certificate != current.Certificate || previous.Trust != current.Trust || previous.Decryption != current.Decryption || previous.TrustError != current.TrustError || previous.Error != current.Error
	if !changed {
		return false
	}
	if !current.PreflightReused {
		return true
	}
	// Reopening a temporary capture is not another CA/trust check. Successful
	// reused states live in the status panel; new failures still reach the log.
	return current.Trust == "failed" || current.Trust == "unconfirmed" || current.Decryption == "app_rejected" || current.Decryption == "blocked" || current.Failures > previous.Failures || current.TrustError != "" || current.Error != ""
}
func (d *runtimeDevice) status() DeviceCaptureState {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state
	if s.Status == "ready" && time.Since(d.lastHeartbeat) > 12*time.Second {
		s.Status = "interrupted"
		s.Error = "设备采集心跳超时，不能声明持续覆盖"
	}
	return s
}
func (rt *RuntimeIntegration) startDevice(ctx context.Context, t Task, q QueueEntry, run RuntimeRun, c *taskTraffic) *runtimeDevice {
	return rt.startDeviceForPurpose(ctx, t, q, run, c, false)
}

func (rt *RuntimeIntegration) startDeviceForPurpose(ctx context.Context, t Task, q QueueEntry, run RuntimeRun, c *taskTraffic, loginOnly bool) *runtimeDevice {
	if c == nil || rt.devices == nil || t.DeviceSerial == "" || (!t.DeviceTraffic && len(taskSampleIDs(t)) == 0) {
		return nil
	}
	if environment, e := rt.store.deviceEnvironment(t.DeviceSerial); e == nil && environment.Status != "not_prepared" {
		if !environment.Config.Enabled {
			return nil
		}
		t.HTTPSMode = environment.Config.HTTPSMode
	}
	if t.Discovery != nil {
		t.HTTPSMode = "opaque"
	}
	ctx, cancel := context.WithCancel(ctx)
	d := &runtimeDevice{rt: rt, t: t, q: q, run: run, capture: c, ctx: ctx, cancel: cancel, loginOnly: loginOnly, done: make(chan struct{}), prepared: make(chan struct{}), tlsResults: make(chan tlsCheckResult, 1)}
	c.device.Store(d)
	d.update(func(s *DeviceCaptureState) {
		*s = DeviceCaptureState{Serial: t.DeviceSerial, RunID: run.ID, Purpose: "testing", Preparation: "preparing", PreparationStage: "device_lease", PreparationStartedAt: now(), Status: "preparing", Hook: "not_started", Debugger: "preparing", App: "pending", Cleanup: "pending"}
		if loginOnly {
			s.Purpose = "login"
			if t.Discovery != nil {
				s.Purpose = "discovery"
			}
			s.Debugger, s.Hook = "not_requested", "not_requested"
		}
	})
	go func() {
		defer close(d.done)
		e := d.setup()
		if e == nil {
			e = d.prepareRuntime()
		}
		if e != nil {
			d.update(func(s *DeviceCaptureState) { s.Preparation = "blocked"; s.Status = "blocked"; s.Error = e.Error() })
		}
		d.update(func(s *DeviceCaptureState) { s.PreparationEndedAt = now() })
		close(d.prepared)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				d.cleanup()
				return
			case <-ticker.C:
				state := d.status()
				if state.Status == "interrupted" {
					d.update(func(s *DeviceCaptureState) { s.Status = state.Status; s.Error = state.Error })
				}
			}
		}
	}()
	return d
}
func (d *runtimeDevice) setup() error {
	lab, e := d.rt.devices.manager.AcquireLab(d.ctx, d.t.DeviceSerial)
	if e != nil {
		return e
	}
	d.lab = lab
	if info, e := lab.Describe(d.ctx); e == nil {
		d.update(func(s *DeviceCaptureState) { s.Device = &info })
	}
	d.preparationStage("companion")
	if _, e = d.rt.ensureDeviceCompanion(d.ctx, lab); e != nil {
		return e
	}
	d.preparationStage("restore")
	if e = d.rt.restoreWithLab(d.ctx, lab); e != nil {
		return e
	}
	d.journal = deviceJournal{Serial: lab.Serial, RunID: d.run.ID, TaskID: d.t.ID}
	d.preparationStage("root")
	if e = d.prepareRoot(); e != nil {
		return e
	}
	ids := taskSampleIDs(d.t)
	if len(ids) != 1 {
		return fmt.Errorf("当前自动安装要求单个完整 APK；split 样本需人工准备")
	}
	var selectedSample Sample
	e = d.rt.store.transaction(func(tx *sql.Tx) error {
		var err error
		selectedSample, err = get[Sample](tx, "sample", ids[0])
		return err
	})
	if e != nil {
		return e
	}
	samplePath, e := d.rt.store.sampleFile(selectedSample)
	if e != nil {
		return e
	}
	allowInstall := d.t.Login == nil || d.t.Login.Mode != "skip"
	d.preparationStage("apk")
	pkg, e := lab.EnsureSampleAPK(d.ctx, samplePath, selectedSample.SHA256, allowInstall)
	if e != nil {
		return e
	}
	d.update(func(s *DeviceCaptureState) { s.Package = pkg })
	// Preload frida-server before launching the VPN tunnel so slow or failing
	// network downloads never starve the device companion heartbeat.
	if !d.loginOnly && d.t.Discovery == nil {
		d.preparationStage("debugger_resource")
		if err := d.preloadDebugger(); err != nil {
			d.preloadErr = err
		}
	}
	deviceConfig := d.capture.config
	deviceConfig.EmulatorGateway = lab.Emulator
	deviceConfig.RequirePlaintext = d.t.HTTPSMode == "auto"
	if lab.Emulator {
		exclude := deviceConfig.Exclude
		deviceConfig.Exclude = func(u *url.URL) bool {
			if exclude == nil {
				return false
			}
			if exclude(u) {
				return true
			}
			if u.Hostname() == "10.0.2.2" {
				mapped := *u
				mapped.Host = net.JoinHostPort("127.0.0.1", u.Port())
				return exclude(&mapped)
			}
			return false
		}
	}
	relay, e := traffic.StartDevice(deviceConfig, func(v map[string]any) {
		if v["target"] != pkg || v["session"] != d.run.ID {
			return
		}
		if v["kind"] == "tls_check" {
			d.mu.Lock()
			matched := v["nonce"] == d.probeNonce && d.tlsBusy
			d.mu.Unlock()
			if matched {
				success, _ := v["success"].(bool)
				detail, _ := v["detail"].(string)
				select {
				case d.tlsResults <- tlsCheckResult{Success: success, Detail: detail}:
				default:
				}
			}
			return
		}
		if v["kind"] == "status" {
			d.mu.Lock()
			d.lastHeartbeat = time.Now()
			d.vpnReady = v["state"] == "ready"
			d.mu.Unlock()
			d.update(func(s *DeviceCaptureState) {
				if v["state"] == "ready" {
					if d.t.HTTPSMode != "auto" || (s.HTTPS.Trust == "verified" || s.HTTPS.Trust == "manual_declared") {
						s.Status = "ready"
					} else if s.HTTPS.Trust == "failed" || s.HTTPS.Trust == "unconfirmed" {
						s.Status = "awaiting_certificate"
					} else {
						s.Status = "checking_tls"
					}
					s.Error = ""
				}
				if v["state"] == "failed" {
					s.Status = "blocked"
					s.Error = "设备 VPN 或转发异常，不能声明持续采集"
				}
				if v["state"] == "stopped" {
					s.Status = "interrupted"
				}
				if n, ok := v["packets"].(float64); ok {
					s.Packets = int64(n)
				}
				if n, ok := v["dropped"].(float64); ok {
					s.Dropped = int64(n)
				}
			})
			if v["state"] == "ready" && d.t.HTTPSMode == "auto" {
				d.tlsOnce.Do(func() { go d.verifyHTTPS() })
			}
			return
		}
		raw, _ := json.Marshal(v)
		destination := "device"
		urlAuthority := "device"
		if ip, ok := v["ip"].(string); ok && net.ParseIP(ip) != nil {
			destination = ip
			urlAuthority = ip
			if strings.Contains(ip, ":") {
				urlAuthority = "[" + ip + "]"
			}
		}
		if p, ok := v["port"].(float64); ok && p > 0 && p <= 65535 {
			destination = net.JoinHostPort(destination, fmt.Sprint(int(p)))
			urlAuthority = destination
		}
		_ = d.capture.config.Save(traffic.Exchange{ID: id("flow"), Source: "device_packet", StartedAt: now(), Method: "PACKET", URL: "packet://" + urlAuthority + "/", Host: destination, Path: "/", State: fmt.Sprint(v["state"]), ContentType: "application/json", Request: traffic.Message{Body: raw, Bytes: int64(len(raw)), ReadComplete: true}})
	})
	if e != nil {
		return e
	}
	d.relay = relay
	_, port, _ := net.SplitHostPort(relay.Addr)
	raw, _ := json.Marshal(map[string]any{"target": pkg, "token": relay.Token, "session": d.run.ID, "port": mustPort(port), "network": d.capture.network})
	config := base64.RawURLEncoding.EncodeToString(raw)
	d.journal.Token, d.journal.Config, d.journal.Remote, d.journal.Local = relay.Token, config, "tcp:"+port, "tcp:"+port
	if d.t.HTTPSMode == "auto" {
		d.preparationStage("https")
		if e = d.prepareHTTPS(); e != nil {
			return e
		}
		if !d.status().HTTPS.PreflightReused {
			if e = d.prepareTrustProbe(); e != nil {
				return e
			}
		}

	} else {
		d.update(func(s *DeviceCaptureState) {
			s.HTTPS = HTTPSState{Mode: "opaque", Certificate: "not_requested", Trust: "not_requested", Decryption: "opaque"}
		})
	}

	if e = d.rt.journal(lab.Serial, &d.journal); e != nil {
		return fmt.Errorf("无法保存恢复日志，未配置设备通道")
	}
	if _, e = lab.Command(d.ctx, "reverse", "--no-rebind", d.journal.Remote, d.journal.Local); e != nil {
		return fmt.Errorf("ADB 端口映射冲突，未覆盖已有映射")
	}
	d.journal.MappingEstablished = true
	if e = d.rt.journal(lab.Serial, &d.journal); e != nil {
		return fmt.Errorf("端口已建立但日志更新失败，需要恢复检查")
	}
	d.preparationStage("vpn")
	if lab.Emulator {
		lease, err := lab.PlanVPNPermission(d.ctx)
		if err != nil {
			return err
		}
		if lease != nil {
			d.journal.VPNPermission = lease
			if e = d.rt.journal(lab.Serial, &d.journal); e != nil {
				return e
			}
			if e = lab.ApplyVPNPermission(d.ctx, lease); e != nil {
				return e
			}
		}
		d.update(func(s *DeviceCaptureState) { s.VPN = "authorized" })
	} else {
		d.update(func(s *DeviceCaptureState) { s.VPN = "manual_required" })
	}
	d.update(func(s *DeviceCaptureState) {
		s.Status = "awaiting_consent"
		s.Error = "请在测试设备确认 Baiz VPN 权限；仅捕获当前 App"
	})
	if _, e = lab.Command(d.ctx, "shell", "am", "start", "-n", "com.baiz.capture/.ConfigActivity", "--es", "config", config); e != nil {
		return fmt.Errorf("无法打开设备采集授权页")
	}
	return nil
}
func mustPort(s string) int { n := 0; fmt.Sscan(s, &n); return n }
func (d *runtimeDevice) cleanup() {
	d.uiMu.Lock()
	defer d.uiMu.Unlock()
	d.uiSnapshots = nil
	d.uiSnapshotOrder = nil
	d.uiCurrentSnapshot = ""
	d.mu.Lock()
	cancel, done := d.hookCancel, d.hookDone
	d.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	if d.relay != nil {
		d.relay.Close()
	}
	if d.probe != nil {
		d.probe.Close()
	}
	if d.lab == nil {
		d.update(func(s *DeviceCaptureState) { s.Cleanup = "not_needed" })
		return
	}
	defer d.lab.Close()
	ctx, stop := context.WithTimeout(context.Background(), 60*time.Second)
	defer stop()
	e := d.rt.restoreDevice(ctx, d.lab)
	d.update(func(s *DeviceCaptureState) {
		s.Cleanup = "restored"
		s.Preparation = "stopped"
		if s.UI == "ready" {
			s.UI = "stopped"
		}
		s.DebuggerAddress = ""
		if s.Debugger == "preparing" {
			s.Debugger = "not_started"
		}
		if s.Debugger == "ready" || s.Debugger == "starting" {
			s.Debugger = "stopped"
		}
		if s.HTTPS.Mode == "auto" {
			switch {
			case s.HTTPS.Certificate == "device_managed":
				// The device environment owns this CA mount; this session never
				// installed or removed it, so report it as still device-managed.
				s.HTTPS.Cleanup = "device_owned"
			case d.journal.Certificate != nil:
				s.HTTPS.Cleanup = "restored"
			default:
				s.HTTPS.Cleanup = "not_managed"
			}
		}
		if e != nil {
			s.Cleanup = "failed"
			s.Status = "cleanup_failed"
			if s.HTTPS.Mode == "auto" {
				s.HTTPS.Cleanup = "failed"
			}
			s.Error = e.Error()
		}
		if e == nil {
			s.Status = "stopped"
			s.VPN = "restored"
			if d.journal.RootOriginal == "shell" {
				s.Root = "shell"
			}
		}
	})
}
func (d *runtimeDevice) Close() { d.cancel(); <-d.done }

// Local App work does not depend on successful TLS trust. The relay still
// refuses opaque fallback when the task requires plaintext.
func (d *runtimeDevice) localAppReady() bool {
	d.mu.Lock()
	state, ready := d.state, d.vpnReady
	d.mu.Unlock()
	return d.ctx.Err() == nil && ready && (state.Status == "ready" || state.Status == "awaiting_certificate" || state.Status == "checking_tls")
}

func (d *runtimeDevice) appStart() error {
	return d.startApp(false)
}

func (d *runtimeDevice) startApp(foreground bool) error {
	state := d.status()
	if d.t.HTTPSMode == "auto" && (state.HTTPS.Trust != "verified" && state.HTTPS.Trust != "manual_declared") {
		return &Error{409, "HTTPS 系统信任尚未准备完成；请先等待证书就绪或调用 device_https_verify，避免启动时流量被阻止"}
	}

	if !d.localAppReady() {
		return bad("设备通道未就绪；先确认 VPN 授权与心跳")
	}
	if !foreground {
		if out, e := d.lab.Command(d.ctx, "shell", "pidof", state.Package); e == nil && len(strings.Fields(string(out))) > 0 {
			d.update(func(s *DeviceCaptureState) { s.App = "running" })
			return nil
		}
	}
	_, e := d.lab.Command(d.ctx, "shell", "monkey", "--pct-syskeys", "0", "-p", state.Package, "-c", "android.intent.category.LAUNCHER", "1")
	if e == nil {
		d.update(func(s *DeviceCaptureState) { s.App = "running" })
	}
	return e
}
func (d *runtimeDevice) hook() error {
	if !d.localAppReady() {
		return bad("先等待设备通道就绪")
	}
	d.mu.Lock()
	if d.hookCancel != nil {
		select {
		case <-d.hookDone:
			d.hookCancel()
			d.hookCancel = nil
		default:
			d.mu.Unlock()
			return nil
		}
	}
	ctx, cancel := context.WithCancel(d.ctx)
	d.hookCancel = cancel
	d.hookDone = make(chan struct{})
	done := d.hookDone
	d.mu.Unlock()
	file, e := os.CreateTemp("", "baiz-hook-*.js")
	if e != nil {
		cancel()
		close(done)
		return e
	}
	path := file.Name()
	file.Chmod(0600)
	_, e = file.WriteString(networkObserver)
	file.Close()
	if e != nil {
		os.Remove(path)
		cancel()
		close(done)
		return e
	}
	d.update(func(s *DeviceCaptureState) { s.Hook = "starting" })
	go func() {
		defer close(done)
		defer cancel()
		defer os.Remove(path)
		args := []string{"-D", d.t.DeviceSerial}
		if d.fridaAddress != "" {
			args = []string{"-H", d.fridaAddress}
		}
		outPID, pidErr := d.lab.Command(ctx, "shell", "pidof", d.status().Package)
		if pidErr == nil && len(strings.Fields(string(outPID))) > 0 {
			args = append(args, "-N", d.status().Package)
		} else {
			args = append(args, "-f", d.status().Package)
		}
		args = append(args, "-l", path, "-q", "-t", "inf", "--no-auto-reload")
		client := "frida"
		if d.fridaArtifact != nil && d.fridaArtifact.Client != "" {
			client = d.fridaArtifact.Client
		}
		cmd := exec.CommandContext(ctx, client, args...)
		out, e := cmd.StdoutPipe()
		if e != nil {
			d.update(func(s *DeviceCaptureState) { s.Hook = "blocked"; s.HookError = "无法读取 Frida 观察输出" })
			return
		}
		cmd.Stderr = cmd.Stdout
		process, e := host.Start(cmd)
		if e != nil {
			d.update(func(s *DeviceCaptureState) {
				s.Hook = "blocked"
				s.HookError = "无法启动宿主 Frida 客户端：" + e.Error()
			})
			return
		}
		diagnostics := []string{}
		scan := bufio.NewScanner(out)
		scan.Buffer(make([]byte, 4096), 64<<10)
		for scan.Scan() {
			line := scan.Text()
			if fridaConnectionFailed(line) {
				d.debuggerBlocked(fmt.Errorf("Frida直连协议失败；调用device_hook_start进行受控自检和恢复"))
			}
			i := strings.Index(line, "BAIZ_OBSERVE:")
			markerLength := len("BAIZ_OBSERVE:")
			if i < 0 {
				i = strings.Index(line, "BAIZ2_OBSERVE:")
				markerLength = len("BAIZ2_OBSERVE:")
			}
			if i < 0 {
				if strings.TrimSpace(line) != "" {
					diagnostics = append(diagnostics, truncateText(line, 500))
					if len(diagnostics) > 8 {
						diagnostics = diagnostics[len(diagnostics)-8:]
					}
				}
				continue
			}
			raw := []byte(line[i+markerLength:])
			var v struct{ Kind, URL, Method string }
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			if v.Kind == "unsupported" {
				d.update(func(s *DeviceCaptureState) {
					s.Hook = "unsupported"
					s.Debugger = "ready"
					s.App = "running"
					s.HookError = "当前 App 未发现 URLConnection/OkHttp 适配器；Native/其他网络栈未覆盖"
				})
				continue
			}
			if v.Kind == "ready" {
				d.update(func(s *DeviceCaptureState) {
					s.Hook = "ready"
					s.Debugger = "ready"
					s.App = "running"
					s.HookError = ""
				})
				continue
			}
			u, e := urlForHook(v.URL)
			if e != nil || !d.capture.config.Allow(u) || d.capture.config.Exclude(u) {
				continue
			}
			_ = d.capture.config.Save(traffic.Exchange{ID: id("flow"), Source: "device_hook", StartedAt: now(), Method: v.Method, URL: u.String(), Host: u.Host, Path: u.RequestURI(), Scheme: u.Scheme, State: "observed", ContentType: "application/json", Error: "被动 Hook 观察；不是完整网络报文", Request: traffic.Message{Body: raw, Bytes: int64(len(raw)), ReadComplete: true}})
		}
		readErr := scan.Err()
		if readErr != nil {
			cancel() // A failed reader must not leave an infinite quiet-mode child.
		}
		waitErr := process.Wait()
		exitCode := -1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
		detail := fmt.Sprintf("Frida 观察进程已退出（exit %d）", exitCode)
		if waitErr != nil {
			detail += "：" + waitErr.Error()
		}
		if readErr != nil {
			detail += "；输出读取失败：" + readErr.Error()
		}
		if len(diagnostics) > 0 {
			detail += "；最近诊断：" + strings.Join(diagnostics, " | ")
		}
		d.update(func(s *DeviceCaptureState) {
			if ctx.Err() != nil && readErr == nil {
				s.Hook = "stopped"
			} else {
				if s.Hook == "ready" {
					detail = "已就绪后观察中断；" + detail
				}
				s.Hook = "blocked"
				s.HookError = detail
				s.Preparation = "degraded"
			}
		})
	}()
	return nil
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
func (rt *RuntimeIntegration) registerDeviceRestore(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/devices/{serial}/restore-traffic", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		if rt.devices == nil {
			respond(w, 503, nil, bad("设备服务不可用"))
			return
		}
		ctx, stop := context.WithTimeout(r.Context(), 60*time.Second)
		defer stop()
		lab, e := rt.devices.manager.AcquireLab(ctx, r.PathValue("serial"))
		if e == nil {
			defer lab.Close()
			e = rt.restoreWithLab(ctx, lab)
		}
		respond(w, 200, map[string]any{"restored": e == nil}, e)
	})
}

func urlForHook(s string) (*url.URL, error) {
	u, e := url.Parse(s)
	if e != nil {
		return nil, e
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported URL")
	}
	return u, nil
}
