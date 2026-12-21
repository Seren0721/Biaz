package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"

	"baiz/internal/device"
)

// deviceRegistry adapts the shared durable database without coupling device control to platform.
type deviceRegistry struct{ store *Store }

func (r deviceRegistry) List(ctx context.Context) ([]device.Device, error) {
	var records []device.Device
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	err := r.store.transaction(func(tx *sql.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		records, err = list[device.Device](tx, "device")
		return err
	})
	return records, err
}
func (r deviceRegistry) Save(ctx context.Context, d device.Device) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.Registered = true
	return r.store.transaction(func(tx *sql.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		previous, e := get[device.Device](tx, "device", "android:"+d.Serial)
		if e != nil && e != errNotFound {
			return e
		}
		if e == nil {
			d.Name = previous.Name
			if d.AVDName == "" && d.Emulator {
				d.AVDName = previous.AVDName
			}
			if d.DeviceName == "" {
				d.DeviceName = previous.DeviceName
			}
		}
		return save(tx, "device", "android:"+d.Serial, d)
	})
}

// RegisteredDevices returns only database snapshots and never starts ADB or probes a device.
func (s *Store) RegisteredDevices() ([]device.Device, error) {
	return (deviceRegistry{store: s}).List(context.Background())
}

type DeviceIntegration struct {
	onRegistered    func(string)
	afterUnregister func(string)
	onRootChanged   func(string, bool)
	manager         *device.Manager
	store           *Store
	lifeMu          sync.Mutex
	closed          bool
	active          sync.WaitGroup
	captureMu       sync.Mutex
	captures        map[string]context.CancelFunc
	sdkMu           sync.Mutex
	sdkJobID        string
	sdkCancel       context.CancelFunc
}

// Construction is side-effect free with respect to tools and devices. Binary resolution is lazy.
func NewDeviceIntegration(store *Store, adbBinary, emulatorBinary string, overrides ...device.Options) (*DeviceIntegration, error) {
	if store == nil {
		return nil, errors.New("设备集成需要持久化 Store")
	}
	options := device.Options{}
	if len(overrides) > 0 {
		options = overrides[0]
	}
	options.ADBBinary = adbBinary
	options.EmulatorBinary = emulatorBinary
	if options.DownloadPolicy == nil {
		options.DownloadPolicy = store.downloadPolicy
	}
	if options.JavaHomeResolver == nil {
		options.JavaHomeResolver = detectJavaHome
	}
	if err := recoverSDKJobs(store); err != nil {
		return nil, err
	}
	if err := store.transaction(func(tx *sql.Tx) error {
		actions, err := list[deviceAction](tx, "device_action")
		if err != nil {
			return err
		}
		for _, action := range actions {
			if action.Status == "requested" {
				action.Status = "interrupted"
				action.CompletedAt = now()
				action.Error = "服务曾中断，请刷新设备核实实际身份"
				if err = save(tx, "device_action", action.ID, action); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := store.transaction(func(tx *sql.Tx) error {
		rows, e := list[ResourceCapture](tx, "resource_capture")
		if e != nil {
			return e
		}
		for _, v := range rows {
			if v.Status == "running" {
				v.Status = "interrupted"
				v.Error = "服务中断，请核对已采集材料后重试"
				v.UpdatedAt = now()
				if e = save(tx, "resource_capture", v.ID, v); e != nil {
					return e
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &DeviceIntegration{captures: map[string]context.CancelFunc{}, manager: device.NewManager(deviceRegistry{store: store}, options), store: store}, nil
}
func (d *DeviceIntegration) Close() error {
	d.lifeMu.Lock()
	d.closed = true
	d.lifeMu.Unlock()
	d.captureMu.Lock()
	for _, cancel := range d.captures {
		cancel()
	}
	d.captureMu.Unlock()
	d.sdkMu.Lock()
	if d.sdkCancel != nil {
		d.sdkCancel()
	}
	d.sdkMu.Unlock()
	err := d.manager.Close()
	d.active.Wait()
	return err
}
func (d *DeviceIntegration) request(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.lifeMu.Lock()
		if d.closed {
			d.lifeMu.Unlock()
			reply(w, 503, map[string]string{"error": "设备服务已关闭"})
			return
		}
		d.active.Add(1)
		d.lifeMu.Unlock()
		defer d.active.Done()
		handler(w, r)
	}
}
func deviceRespond(w http.ResponseWriter, status int, value any, err error) {
	if err != nil {
		var problem *device.Error
		if errors.As(err, &problem) {
			reply(w, problem.Status, map[string]string{"error": problem.Message})
			return
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			reply(w, 504, map[string]string{"error": "设备操作超时或请求已取消"})
			return
		}
	}
	respond(w, status, value, err)
}
func (d *DeviceIntegration) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/devices/discover-mumu", d.request(func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		result, err := d.manager.DiscoverMuMu(r.Context())
		for _, item := range result.Instances {
			if item.Status != "connected" && item.Status != "failed" {
				continue
			}
			action := deviceAction{ID: id("device_action"), Serial: item.Serial, Action: "mumu_connect", Status: item.Status, RequestedAt: now(), CompletedAt: now(), Error: item.Error}
			if auditErr := d.store.transaction(func(tx *sql.Tx) error { return save(tx, "device_action", action.ID, action) }); auditErr != nil {
				respond(w, 500, nil, auditErr)
				return
			}
		}
		deviceRespond(w, 200, result, err)
	}))
	d.registerCaptureRoutes(mux)
	d.registerSDKRoutes(mux)
	register := func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, d.request(handler)) }
	register("GET /api/devices", func(w http.ResponseWriter, r *http.Request) {
		pid, tid := r.URL.Query().Get("project_id"), r.URL.Query().Get("task_id")
		if pid != "" || tid != "" {
			if err := d.store.ValidateContext(pid, tid, false); err != nil {
				respond(w, 200, nil, err)
				return
			}
		}
		inventory, err := d.manager.Inventory(r.Context())

		deviceRespond(w, 200, inventory, err)
	})
	register("POST /api/devices/{serial}/register", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ProjectID string `json:"project_id"`
			TaskID    string `json:"task_id"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		if body.ProjectID != "" || body.TaskID != "" {
			if err := d.store.ValidateContext(body.ProjectID, body.TaskID, true); err != nil {
				respond(w, 200, nil, err)
				return
			}
		}
		value, err := d.manager.Register(r.Context(), r.PathValue("serial"))
		if err == nil && body.ProjectID != "" {
			err = d.bind(body.ProjectID, body.TaskID, value.Serial)
		}
		if err == nil && d.onRegistered != nil {
			d.onRegistered(value.Serial)
		}
		deviceRespond(w, 200, value, err)
	})
	register("POST /api/devices/{serial}/name", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		value, e := d.store.RenameDevice(r.PathValue("serial"), body.Name)
		respond(w, 200, value, e)
	})
	register("DELETE /api/devices/{serial}", func(w http.ResponseWriter, r *http.Request) {
		serial := r.PathValue("serial")
		e := d.manager.Unregister(r.Context(), serial)
		if e == nil {
			d.cancelDetachedCaptures(serial)
			if d.afterUnregister != nil {
				d.afterUnregister(serial)
			}
		}
		value := map[string]any{"deleted": e == nil, "serial": serial, "tasks_preserved": true}
		if e == nil {
			if state, err := d.store.deviceEnvironment(serial); err == nil {
				value["recovery_pending"] = state.RecoveryPending
			}
		}
		deviceRespond(w, 200, value, e)
	})
	register("POST /api/devices/{serial}/root", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Unroot    bool   `json:"unroot"`
			ProjectID string `json:"project_id"`
			TaskID    string `json:"task_id"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		// Root can restart adbd; override the transport deadline only for this explicitly requested operation.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(90 * time.Second))
		action := deviceAction{ProjectID: body.ProjectID, TaskID: body.TaskID, ID: id("device_action"), Serial: r.PathValue("serial"), Action: "root", Status: "requested", RequestedAt: now()}
		if body.Unroot {
			action.Action = "unroot"
		}
		if err := d.saveAction(action); err != nil {
			respond(w, 500, nil, err)
			return
		}
		value, err := d.manager.SetRoot(r.Context(), action.Serial, body.Unroot)
		if err == nil && d.onRootChanged != nil {
			d.onRootChanged(action.Serial, !body.Unroot)
		}
		action.CompletedAt = now()
		action.Status = "success"
		action.RootStatus = value.RootStatus
		if err != nil {
			action.Status = "failure"
			action.Error = err.Error()
			if len(action.Error) > 1500 {
				action.Error = action.Error[:1500]
			}
		}
		if auditErr := d.saveAction(action); auditErr != nil {
			reply(w, 500, map[string]string{"error": "设备操作审计结果登记失败，身份切换可能已生效；请刷新核实，不能视为完整成功"})
			return
		}
		deviceRespond(w, 200, value, err)
	})
	register("GET /api/devices/{serial}/packages", func(w http.ResponseWriter, r *http.Request) {
		apps, warning, err := d.manager.ListApplications(r.Context(), r.PathValue("serial"))
		packages := make([]string, 0, len(apps))
		for _, app := range apps {
			packages = append(packages, app.Package)
		}
		deviceRespond(w, 200, map[string]any{"serial": r.PathValue("serial"), "packages": packages, "apps": apps, "warning": warning}, err)
	})
	register("GET /api/devices/local-emulators", func(w http.ResponseWriter, r *http.Request) {
		if err := d.store.ValidateResourceContext(r.URL.Query().Get("project_id"), r.URL.Query().Get("task_id"), false); err != nil {
			respond(w, 200, nil, err)
			return
		}
		reply(w, 200, d.manager.LocalEmulators(r.Context()))
	})
	register("POST /api/devices/local-emulators", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name      string `json:"name"`
			ProjectID string `json:"project_id"`
			TaskID    string `json:"task_id"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		if body.ProjectID != "" || body.TaskID != "" {
			if err := d.store.ValidateContext(body.ProjectID, body.TaskID, true); err != nil {
				respond(w, 200, nil, err)
				return
			}
		}
		value, err := d.manager.Launch(r.Context(), body.Name)
		status := 202
		if value.Status == "running" {
			status = 200
		}
		deviceRespond(w, status, value, err)
	})
}

type deviceAction struct {
	ProjectID   string `json:"project_id,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	ID          string `json:"id"`
	Serial      string `json:"serial"`
	Action      string `json:"action"`
	Status      string `json:"status"`
	RequestedAt string `json:"requested_at"`
	CompletedAt string `json:"completed_at,omitempty"`
	RootStatus  string `json:"root_status,omitempty"`
	Error       string `json:"error,omitempty"`
}

func (d *DeviceIntegration) saveAction(action deviceAction) error {
	if action.Status == "requested" {
		registered, e := d.store.deviceRegistered(action.Serial)
		if e != nil {
			return e
		}
		if !registered {
			return &Error{403, "请先登记设备"}
		}
	}
	return d.store.transaction(func(tx *sql.Tx) error {
		if action.Status == "requested" && (action.ProjectID != "" || action.TaskID != "") {
			if _, _, err := contextInTx(tx, action.ProjectID, action.TaskID, true); err != nil {
				return err
			}

		}
		return save(tx, "device_action", action.ID, action)
	})
}

type deviceBinding struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	TaskID    string `json:"task_id,omitempty"`
	Serial    string `json:"serial"`
}

func (d *DeviceIntegration) bind(pid, tid, serial string) error {
	return d.store.transaction(func(tx *sql.Tx) error {
		if _, _, err := contextInTx(tx, pid, tid, true); err != nil {
			return err
		}
		v := deviceBinding{ID: "binding_" + pid + "_" + tid + "_" + serial, ProjectID: pid, TaskID: tid, Serial: serial}
		return save(tx, "device_binding", v.ID, v)
	})
}
func (d *DeviceIntegration) hasBinding(pid, tid, serial string) (bool, error) {
	found := false
	err := d.store.transaction(func(tx *sql.Tx) error {
		rows, err := list[deviceBinding](tx, "device_binding")
		for _, b := range rows {
			if b.ProjectID == pid && b.Serial == serial && (tid == "" || b.TaskID == "" || b.TaskID == tid) {
				found = true
			}
		}
		return err
	})
	return found, err
}
