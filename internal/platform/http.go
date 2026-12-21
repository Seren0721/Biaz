package platform

import (
	hostsys "baiz/internal/host"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type HTTP struct {
	Store  *Store
	WebDir string
	ports  map[string]bool
}

type Integrations struct {
	DirectoryPicker DirectoryPicker
	DirectoryOpener DirectoryOpener
	Devices         *DeviceIntegration
	AppStore        *AppStoreIntegration
	Runtime         *RuntimeIntegration
	Updater         *Updater
}

func NewHandler(store *Store, webDir, addr string) (http.Handler, error) {
	return NewHandlerWithIntegrations(store, webDir, addr, Integrations{})
}

func NewHandlerWithIntegrations(store *Store, webDir, addr string, integrations Integrations) (http.Handler, error) {
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		store.mu.Lock()
		store.reportOrigin = "http://" + net.JoinHostPort(host, port)
		store.mu.Unlock()
	}

	host, port, e := net.SplitHostPort(addr)
	if e != nil || !loopbackHost(host) {
		return nil, fmt.Errorf("Phase 1 仅支持绑定 loopback 地址（127.0.0.1 / ::1 / localhost）")
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("监听端口无效")
	}
	h := &HTTP{Store: store, WebDir: webDir, ports: map[string]bool{port: true, "39191": true}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/methodology", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, auditPolicy()) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		mode := "simulation"
		if integrations.Runtime != nil {
			mode = "native"
		}
		reply(w, 200, map[string]string{"status": "ok", "mode": mode, "application": "baiz", "version": AppVersion, "data_id": hostsys.DataIdentity(store.Root)})
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		v, e := store.StateFor(r.URL.Query().Get("project_id"), r.URL.Query().Get("task_id"))
		for index := range v.Tasks {
			store.presentTask(&v.Tasks[index])
		}
		respond(w, 200, v, e)
	})
	store.registerOverview(mux)
	store.registerEvidenceArchives(mux)
	store.registerRuntimeRoutes(mux)
	store.registerProviderRoutes(mux)
	store.registerWorkDirectory(mux, integrations.DirectoryPicker)
	store.registerDownloadSource(mux)
	if integrations.Updater != nil {
		integrations.Updater.RegisterRoutes(mux)
	}
	if integrations.Runtime != nil {
		integrations.Runtime.devices = integrations.Devices
		integrations.Runtime.registerDeviceEnvironmentRoutes(mux)
		if integrations.Devices != nil {
			integrations.Devices.onRegistered = integrations.Runtime.autoRegisterDeviceEnvironment
			integrations.Devices.afterUnregister = integrations.Runtime.onDeviceUnregistered
			integrations.Devices.onRootChanged = func(serial string, root bool) {
				state, e := store.deviceEnvironment(serial)
				if e == nil {
					state.Config.AutoRoot = root
					state.Root = "shell"
					if root {
						state.Root = "root"
					}
					_ = store.saveDeviceEnvironment(state)
				}
			}
		}
		store.prepareTaskDelete = func(ctx context.Context, taskID string) error {
			if err := integrations.Runtime.stopUnpack(ctx, taskID); err != nil {
				return err
			}
			if err := integrations.Runtime.stopTaskAuxiliary(ctx, taskID); err != nil {
				return err
			}
			return integrations.Runtime.restoreTaskEnvironment(ctx, taskID)
		}
		integrations.Runtime.RegisterRoutes(mux)
		integrations.Runtime.RegisterIntelRoutes(mux, addr)
	}
	store.registerProjectRoutes(mux)
	store.registerQueueRoutes(mux)
	store.registerTaskQueueRoutes(mux)
	store.registerGuardRoutes(mux)
	store.registerTaskGuardPolicy(mux)
	store.registerOperationAudit(mux)
	store.registerTrafficRoutes(mux)
	store.registerEndpointRoutes(mux)
	store.registerTaskDevice(mux)
	store.registerReportFiles(mux)
	store.registerResultDirectory(mux, integrations.DirectoryOpener)
	store.registerTaskDirectory(mux, integrations.DirectoryOpener)
	mux.HandleFunc("POST /api/projects", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DeviceSerial string   `json:"device_serial"`
			Name         string   `json:"name"`
			Description  string   `json:"description"`
			Scope        []string `json:"scope"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		if strings.TrimSpace(body.DeviceSerial) == "" {
			respond(w, 400, nil, bad("请选择项目执行设备或模拟器"))
			return
		}
		v, e := store.createProject(body.Name, body.Description, body.Scope, strings.TrimSpace(body.DeviceSerial))
		respond(w, 201, v, e)
	})
	mux.HandleFunc("POST /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			HTTPSMode    string             `json:"https_mode"`
			ProjectID    string             `json:"project_id"`
			DeviceSerial string             `json:"device_serial"`
			Name         string             `json:"name"`
			Module       string             `json:"module"`
			Entry        string             `json:"entry"`
			Goal         string             `json:"goal"`
			ClientEntry  string             `json:"client_entry"`
			SampleID     string             `json:"sample_id"`
			SerialQueue  bool               `json:"serial_queue"`
			Mode         string             `json:"mode"`
			Runtime      ExecutionSelection `json:"runtime"`
			LoginMode    string             `json:"login_mode"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		v, e := store.CreateTaskWithOptions(body.ProjectID, body.Name, body.Module, body.Entry, body.Goal, TaskOptions{LoginMode: body.LoginMode, HTTPSMode: body.HTTPSMode, AutoValidation: body.Mode == "native", DeviceSerial: body.DeviceSerial, ClientEntry: body.ClientEntry, SampleID: body.SampleID, SerialQueue: body.SerialQueue, Mode: body.Mode, Runtime: body.Runtime})
		if e == nil && v.Discovery == nil && body.LoginMode == "install" && integrations.Runtime != nil {
			if prepared, prepareErr := integrations.Runtime.startTaskLogin(v.ID); prepareErr == nil {
				v = prepared
			} else {
				v, _ = store.setTaskLogin(v.ID, func(t *Task) error { t.Login.Status = "failed"; t.Login.Error = prepareErr.Error(); return nil })
			}
		}
		respond(w, 201, v, e)
	})
	store.registerTaskDeletion(mux)
	store.registerTaskGoalUpdate(mux)
	store.registerTrafficExportRepair(mux)
	mux.HandleFunc("GET /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, e := store.Task(r.PathValue("id"))
		store.presentTask(&v)
		respond(w, 200, v, e)
	})
	mux.HandleFunc("GET /api/tasks/{id}/closure", func(w http.ResponseWriter, r *http.Request) {
		task, err := store.Task(r.PathValue("id"))
		if err == nil && !closureEnded(task) {
			err = conflict("任务尚未结束")
		}
		if err != nil {
			respond(w, 400, nil, err)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="closure.json"`)
		respond(w, 200, closureSnapshot(task), nil)
	})
	mux.HandleFunc("POST /api/tasks/{id}/guard", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		if body.Enabled == nil {
			respond(w, 400, nil, bad("enabled 必须为布尔值"))
			return
		}
		v, e := store.SetTaskGuard(r.PathValue("id"), *body.Enabled)
		respond(w, 200, v, e)
	})
	for _, action := range []string{"start", "cancel", "resume", "pause", "review-original"} {
		mux.HandleFunc("POST /api/tasks/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			if !emptyBody(w, r) {
				return
			}
			v, e := store.Action(r.PathValue("id"), action)
			respond(w, 200, v, e)
		})
	}
	mux.HandleFunc("POST /api/tasks/{id}/follow-ups", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Message string `json:"message"`
		}
		if !jsonBody(w, r, &body) {
			return
		}
		v, e := store.FollowUp(r.PathValue("id"), body.Message)
		respond(w, 200, v, e)
	})
	mux.HandleFunc("GET /api/tasks/{id}/report", h.report)
	mux.HandleFunc("POST /api/tasks/{id}/knowledge", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		v, e := store.CreateKnowledge(r.PathValue("id"))
		respond(w, 200, v, e)
	})
	mux.HandleFunc("POST /api/knowledge/{id}/publish", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		v, e := store.Publish(r.PathValue("id"))
		respond(w, 200, v, e)
	})
	store.registerKnowledgeRoutes(mux)
	store.registerIntelRoutes(mux)
	mux.HandleFunc("GET /api/samples", func(w http.ResponseWriter, r *http.Request) {
		state, e := store.State()
		respond(w, 200, state.Samples, e)
	})
	mux.HandleFunc("POST /api/samples", h.upload)
	store.registerSampleManagement(mux)
	if integrations.Devices != nil {
		integrations.Devices.RegisterRoutes(mux)
	} else {
		mux.HandleFunc("/api/devices", integrationUnavailable("设备"))
		mux.HandleFunc("/api/devices/", integrationUnavailable("设备"))
	}
	if integrations.AppStore != nil {
		integrations.AppStore.RegisterRoutes(mux)
	} else {
		mux.HandleFunc("/api/appstore/", integrationUnavailable("应用商店"))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 404, map[string]string{"error": "接口不存在或请求方法错误"})
	})
	mux.HandleFunc("/", h.static)
	audited := store.auditHTTP(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		if !h.allowedHost(r.Host) {
			reply(w, 403, map[string]string{"error": "仅允许从本机 loopback Host 访问"})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, e := url.Parse(origin)
			if e != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !h.allowedHost(u.Host) {
				reply(w, 403, map[string]string{"error": "跨站 Origin 已拒绝"})
				return
			}
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			reply(w, 403, map[string]string{"error": "跨站请求已拒绝"})
			return
		}
		audited.ServeHTTP(w, r)
	}), nil
}

func integrationUnavailable(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusServiceUnavailable, map[string]string{"error": name + "集成未启用，请通过 Baiz 主服务启动"})
	}
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
func (h *HTTP) allowedHost(raw string) bool {
	host, port, e := net.SplitHostPort(raw)
	return e == nil && loopbackHost(host) && h.ports[port]
}
func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
func respond(w http.ResponseWriter, status int, value any, e error) {
	if e != nil {
		var problem *Error
		if errors.As(e, &problem) {
			reply(w, problem.Status, map[string]string{"error": problem.Message})
		} else {
			reply(w, 500, map[string]string{"error": "持久化操作失败，请检查本机服务日志与数据目录"})
		}
		return
	}
	reply(w, status, value)
}
func jsonBody(w http.ResponseWriter, r *http.Request, out any) bool {
	return jsonBodyLimit(w, r, out, 1<<20)
}
func jsonBodyLimit(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	typ, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || typ != "application/json" {
		reply(w, 415, map[string]string{"error": "请求必须使用 application/json"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if e = decoder.Decode(out); e != nil {
		reply(w, 400, map[string]string{"error": "JSON 格式、字段或长度无效"})
		return false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		reply(w, 400, map[string]string{"error": "请求必须只包含一个 JSON 对象"})
		return false
	}
	return true
}
func emptyBody(w http.ResponseWriter, r *http.Request) bool {
	var body struct{}
	return jsonBody(w, r, &body)
}
func (h *HTTP) report(w http.ResponseWriter, r *http.Request) {
	t, e := h.Store.Task(r.PathValue("id"))
	if e != nil {
		respond(w, 200, nil, e)
		return
	}
	if t.Status != "completed" && t.Status != "blocked" {
		reply(w, 409, map[string]string{"error": "任务尚未完成，报告不可下载"})
		return
	}
	report, err := h.Store.reportWithTraffic(t)
	if err != nil {
		respond(w, 500, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "baiz-" + t.ID + ".md"}))
	io.WriteString(w, report)
}
func (h *HTTP) upload(w http.ResponseWriter, r *http.Request) {
	// Large local samples stream directly to disk. Header limits remain on the
	// server; body transfer must not inherit the ordinary short JSON deadlines.
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		respond(w, 500, nil, err)
		return
	}
	if err := controller.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		respond(w, 500, nil, err)
		return
	}

	reader, e := r.MultipartReader()
	if e != nil {
		reply(w, 400, map[string]string{"error": "需要 multipart/form-data 文件上传"})
		return
	}
	var metadata Sample
	var uploadRoot string
	projectID, taskID := "", ""
	fields := map[string]bool{}
	var tempName, finalName string
	defer func() {
		if tempName != "" {
			os.Remove(tempName)
		}
	}()
	found := false
	for {
		part, e := reader.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			reply(w, 400, map[string]string{"error": "上传中断或格式无效"})
			return
		}
		if part.FileName() == "" && (part.FormName() == "project_id" || part.FormName() == "task_id") {
			key := part.FormName()
			value, err := io.ReadAll(io.LimitReader(part, 513))
			part.Close()
			if err != nil || len(value) > 512 || fields[key] {
				reply(w, 400, map[string]string{"error": "材料归属字段重复或无效"})
				return
			}
			fields[key] = true
			if key == "project_id" {
				projectID = strings.TrimSpace(string(value))
			} else {
				taskID = strings.TrimSpace(string(value))
			}
			continue
		}
		if part.FormName() != "file" || part.FileName() == "" {
			part.Close()
			reply(w, 400, map[string]string{"error": "上传必须仅包含一个名为 file 的文件"})
			return
		}
		if found {
			part.Close()
			reply(w, 400, map[string]string{"error": "每次只允许上传一个文件"})
			return
		}
		found = true
		settings, settingsErr := h.Store.WorkDirectorySettings()
		if settingsErr != nil {
			respond(w, 500, nil, settingsErr)
			return
		}
		uploadRoot = settings.Path
		dir, dirErr := workspaceDir(uploadRoot, "samples")
		if dirErr != nil {
			respond(w, 500, nil, dirErr)
			return
		}
		if e = os.MkdirAll(dir, 0700); e != nil {
			respond(w, 201, nil, e)
			return
		}
		file, e := os.CreateTemp(dir, ".upload-")
		if e != nil {
			respond(w, 201, nil, e)
			return
		}
		tempName = file.Name()
		hash := sha256.New()
		size, e := io.Copy(io.MultiWriter(file, hash), part)
		part.Close()
		if e != nil {
			file.Close()
			reply(w, 400, map[string]string{"error": "上传中断或格式无效"})
			return
		}
		if size == 0 {
			file.Close()
			reply(w, 400, map[string]string{"error": "不能上传空文件"})
			return
		}
		if e = file.Sync(); e != nil {
			file.Close()
			respond(w, 201, nil, e)
			return
		}
		if e = file.Close(); e != nil {
			respond(w, 201, nil, e)
			return
		}
		// The original filename is metadata only; every disk name is a generated ID.
		name := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
		if len(name) > 240 {
			name = name[:240]
		}
		sampleID := id("sample")
		platform := "binary"
		switch strings.ToLower(filepath.Ext(name)) {
		case ".apk":
			platform = "android"
		case ".ipa":
			platform = "ios"
		case ".bin", ".img", ".fw":
			platform = "firmware"
		}
		metadata = Sample{StorageRoot: uploadRoot, ID: sampleID, Name: name, Platform: platform, Size: size, SHA256: hex.EncodeToString(hash.Sum(nil)), CreatedAt: now()}
		finalName = filepath.Join(dir, sampleID+".blob")
	}
	if !found {
		reply(w, 400, map[string]string{"error": "缺少 file 文件"})
		return
	}
	if e = h.Store.ValidateResourceContext(projectID, taskID, true); e != nil {
		respond(w, 201, nil, e)
		return
	}
	metadata.ProjectID = projectID
	metadata.TaskID = taskID
	if e = os.Rename(tempName, finalName); e != nil {
		respond(w, 201, nil, e)
		return
	}
	tempName = ""
	if e = h.Store.AddSample(metadata); e != nil {
		os.Remove(finalName)
		respond(w, 201, nil, e)
		return
	}
	reply(w, 201, metadata)
}
func (h *HTTP) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		reply(w, 405, map[string]string{"error": "请求方法不支持"})
		return
	}
	absolute, e := filepath.Abs(h.WebDir)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	requestPath := strings.TrimPrefix(r.URL.Path, "/")
	candidate := filepath.Join(absolute, filepath.FromSlash(requestPath))
	relative, e := filepath.Rel(absolute, candidate)
	if e != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	if info, e := os.Stat(candidate); e == nil && !info.IsDir() {
		http.ServeFile(w, r, candidate)
		return
	}
	if strings.HasPrefix(requestPath, "assets/") || filepath.Ext(requestPath) != "" {
		http.NotFound(w, r)
		return
	}
	index := filepath.Join(absolute, "index.html")
	if _, e = os.Stat(index); e != nil {
		reply(w, 503, map[string]string{"error": "Web 尚未构建，请在 web 目录执行 npm run build"})
		return
	}
	http.ServeFile(w, r, index)
}
