package device

import (
	"baiz/internal/downloads"
	"context"
	"net/http"
	"time"
)

type Device struct {
	Provider       string `json:"provider,omitempty"`
	InstanceName   string `json:"instance_name,omitempty"`
	AVDName        string `json:"avd_name,omitempty"`
	DeviceName     string `json:"device_name,omitempty"`
	Name           string `json:"name,omitempty"`
	Serial         string `json:"serial"`
	Platform       string `json:"platform"`
	State          string `json:"state"`
	Model          string `json:"model"`
	AndroidVersion string `json:"android_version"`
	SDKLevel       string `json:"sdk_level,omitempty"`
	ABI            string `json:"abi,omitempty"`
	Emulator       bool   `json:"emulator"`
	RootStatus     string `json:"root_status"`
	Registered     bool   `json:"registered"`
}
type Inventory struct {
	ADBAvailable bool     `json:"adb_available"`
	ADBError     string   `json:"adb_error,omitempty"`
	Devices      []Device `json:"devices"`
	UpdatedAt    string   `json:"updated_at"`
}
type LocalEmulator struct {
	Name      string `json:"name"`
	Running   bool   `json:"running"`
	Serial    string `json:"serial,omitempty"`
	State     string `json:"state,omitempty"`
	Launching bool   `json:"launching,omitempty"`
	Error     string `json:"error,omitempty"`
}
type LocalEmulators struct {
	Available bool            `json:"available"`
	Error     string          `json:"error,omitempty"`
	Emulators []LocalEmulator `json:"emulators"`
}
type LaunchResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// Registry stores only explicitly registered device snapshots. No tool access occurs in this interface.
type Registry interface {
	List(context.Context) ([]Device, error)
	Save(context.Context, Device) error
}
type Runner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}
type Process interface{ Done() <-chan error }
type Launcher interface {
	Start(string, ...string) (Process, error)
}
type Resolver func(tool, configured string) (string, error)

type Options struct {
	MuMuBinary         string
	DownloadPolicy     func() (downloads.Policy, error)
	ADBBinary          string
	EmulatorBinary     string
	SDKRoot            string
	JavaHome           string
	JavaHomeResolver   func() string
	SDKRunner          SDKRunner
	ImageCatalogClient *http.Client
	Runner             Runner
	Launcher           Launcher
	Resolver           Resolver
	CaptureIdleTimeout time.Duration
	CommandTimeout     time.Duration
	InventoryTimeout   time.Duration
	RootTimeout        time.Duration
	PollInterval       time.Duration
	LaunchTimeout      time.Duration
}

type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string                 { return e.Message }
func failure(status int, message string) error { return &Error{Status: status, Message: message} }
