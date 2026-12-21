package platform

import (
	"baiz/internal/guard"
	"baiz/internal/localtime"
	"baiz/internal/research"
)

type Project struct {
	StorageRoot   string   `json:"storage_root,omitempty"`
	WorkDirectory string   `json:"work_directory,omitempty"`
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Scope         []string `json:"scope"`
	DeviceSerial  string   `json:"device_serial,omitempty"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at,omitempty"`
}
type Node struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Kind        string   `json:"kind"`
	Module      string   `json:"module,omitempty"`
	Status      string   `json:"status"`
	DependsOn   []string `json:"depends_on"`
	Summary     string   `json:"summary"`
	EvidenceIDs []string `json:"evidence_ids"`
}
type Event struct {
	DispatchModule string `json:"dispatch_module,omitempty"`
	ID             string `json:"id"`
	TaskID         string `json:"task_id"`
	Message        string `json:"message"`
	CreatedAt      string `json:"created_at"`
	Kind           string `json:"kind"`
}
type Evidence struct {
	Module    string `json:"module,omitempty"`
	ID        string `json:"id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
}
type Finding struct {
	LastRetestID      string                 `json:"last_retest_id,omitempty"`
	Disposition       string                 `json:"disposition,omitempty"`
	Hypothesis        *CombinationHypothesis `json:"hypothesis,omitempty"`
	Analysis          *FindingAnalysis       `json:"analysis,omitempty"`
	DynamicValidation *DynamicValidation     `json:"dynamic_validation,omitempty"`
	Module            string                 `json:"module,omitempty"`
	ID                string                 `json:"id"`
	Title             string                 `json:"title"`
	Severity          string                 `json:"severity"`
	Verdict           string                 `json:"verdict"`
	Description       string                 `json:"description"`
	EvidenceIDs       []string               `json:"evidence_ids"`
	Category          string                 `json:"category,omitempty"`
	Gates             []EvidenceGate         `json:"gates,omitempty"`
	Acceptance        string                 `json:"acceptance,omitempty"`
}
type EvidenceGate struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}
type Message struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
}
type UnpackLog struct {
	ID     string `json:"id,omitempty"`
	Time   string `json:"time"`
	Source string `json:"source"`
	Level  string `json:"level,omitempty"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}
type UnpackState struct {
	ID               string      `json:"id"`
	Strategy         string      `json:"strategy"`
	Status           string      `json:"status"`
	Stage            string      `json:"stage,omitempty"`
	Emulator         string      `json:"emulator,omitempty"`
	EmulatorSerial   string      `json:"emulator_serial,omitempty"`
	SDKJobID         string      `json:"sdk_job_id,omitempty"`
	SessionID        string      `json:"session_id,omitempty"`
	ArtifactSampleID string      `json:"artifact_sample_id,omitempty"`
	FactsPath        string      `json:"facts_path,omitempty"`
	Method           string      `json:"method,omitempty"`
	DexFiles         []string    `json:"dex_files,omitempty"`
	ClassCount       int         `json:"class_count,omitempty"`
	Logs             []UnpackLog `json:"logs,omitempty"`
	Error            string      `json:"error,omitempty"`
	StartedAt        string      `json:"started_at,omitempty"`
	EndedAt          string      `json:"ended_at,omitempty"`
}
type Task struct {
	Discovery          *APIDiscovery         `json:"api_discovery,omitempty"`
	PackingReview      string                `json:"packing_review,omitempty"`
	PackingChecked     bool                  `json:"packing_checked,omitempty"`
	Unpack             *UnpackState          `json:"unpack,omitempty"`
	DispatchRound      int                   `json:"dispatch_round,omitempty"`
	GuardPolicy        *guard.PolicySnapshot `json:"guard_policy,omitempty"`
	RetestOf           *RetestReference      `json:"retest_of,omitempty"`
	ReportGeneration   *ReportGeneration     `json:"report_generation,omitempty"`
	ReportFiles        []TaskReportFile      `json:"report_files,omitempty"`
	SampleIdentities   []TaskSampleIdentity  `json:"sample_identities,omitempty"`
	LoginObservation   *LoginObservation     `json:"login_observation,omitempty"`
	Login              *TaskLoginPreparation `json:"login_preparation,omitempty"`
	CapabilityUses     []CapabilityUse       `json:"capability_uses,omitempty"`
	TokenUsage         *TokenUsage           `json:"token_usage,omitempty"`
	ReportTraffic      []ReportTrafficRef    `json:"report_traffic,omitempty"`
	StorageRoot        string                `json:"storage_root,omitempty"`
	WorkDirectory      string                `json:"work_directory,omitempty"`
	HTTPSMode          string                `json:"https_mode,omitempty"`
	Features           []FeatureCoverage     `json:"features,omitempty"`
	ValidationAttempts []ValidationAttempt   `json:"validation_attempts,omitempty"`
	Commands           []CommandObservation  `json:"command_observations,omitempty"`
	DeviceCapture      *DeviceCaptureState   `json:"device_capture,omitempty"`
	Validation         *ValidationStage      `json:"validation,omitempty"`
	ValidationRuntime  *RuntimeBundle        `json:"validation_runtime,omitempty"`
	DeviceTraffic      bool                  `json:"device_traffic,omitempty"`
	DeviceSerial       string                `json:"device_serial,omitempty"`
	executionModule    string
	Runtime            *RuntimeBundle `json:"runtime,omitempty"`
	ClientRuntime      *RuntimeBundle `json:"client_runtime,omitempty"`
	Methodology        *AuditPolicy   `json:"methodology,omitempty"`
	ID                 string         `json:"id"`
	ProjectID          string         `json:"project_id"`
	Name               string         `json:"name"`
	Module             string         `json:"module"`
	Entry              string         `json:"entry"`
	ClientEntry        string         `json:"client_entry,omitempty"`
	SampleID           string         `json:"sample_id,omitempty"`
	SerialQueue        bool           `json:"serial_queue"`
	QueueOrder         int64          `json:"queue_order"`
	QueuedAt           string         `json:"queued_at"`
	QueuePosition      int            `json:"queue_position"`
	Scheduling         *TaskSchedule  `json:"scheduling,omitempty"`
	GoalReview         *GoalReview    `json:"goal_review,omitempty"`
	Goal               string         `json:"goal"`
	Status             string         `json:"status"`
	Mode               string         `json:"mode"`
	GraphVersion       int            `json:"graph_version"`
	Nodes              []Node         `json:"nodes"`
	Events             []Event        `json:"events"`
	Evidence           []Evidence     `json:"evidence"`
	Findings           []Finding      `json:"findings"`
	Report             string         `json:"report"`
	Messages           []Message      `json:"messages"`
	CreatedAt          string         `json:"created_at"`
	UpdatedAt          string         `json:"updated_at"`
	StartedAt          string         `json:"started_at,omitempty"`
	EndedAt            string         `json:"ended_at,omitempty"`
}
type Intelligence struct {
	Details     *IntelDetails    `json:"details,omitempty"`
	Research    *research.Record `json:"research,omitempty"`
	Name        string           `json:"name,omitempty"`
	Version     string           `json:"version,omitempty"`
	Asset       string           `json:"asset,omitempty"`
	Method      string           `json:"method,omitempty"`
	Notes       string           `json:"notes,omitempty"`
	Encrypted   bool             `json:"encrypted,omitempty"`
	UpdatedAt   string           `json:"updated_at,omitempty"`
	ID          string           `json:"id"`
	ProjectID   string           `json:"project_id"`
	TaskID      string           `json:"task_id"`
	Type        string           `json:"type"`
	Value       string           `json:"value"`
	Masked      bool             `json:"masked"`
	Source      string           `json:"source"`
	ScopeStatus string           `json:"scope_status"`
	CreatedAt   string           `json:"created_at"`
}
type Knowledge struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	TaskID    string `json:"task_id"`
	Category  string `json:"category"`
	Topic     string `json:"topic"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
}
type Sample struct {
	StorageRoot string `json:"storage_root,omitempty"`
	ProjectID   string `json:"project_id"`
	TaskID      string `json:"task_id,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Platform    string `json:"platform"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	CreatedAt   string `json:"created_at"`
	Source      string `json:"source,omitempty"`
	PackageName string `json:"package_name,omitempty"`
	VersionName string `json:"version_name,omitempty"`
	SourceRef   string `json:"source_ref,omitempty"`
}
type State struct {
	TaskCatalog  []TaskSummary  `json:"task_catalog"`
	Mode         string         `json:"mode"`
	Projects     []Project      `json:"projects"`
	Tasks        []Task         `json:"tasks"`
	Intelligence []Intelligence `json:"intelligence"`
	Knowledge    []Knowledge    `json:"knowledge"`
	Samples      []Sample       `json:"samples"`
	Devices      []any          `json:"devices"`
	Activity     []Event        `json:"activity"`
}
type TaskSummary struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Module    string `json:"module"`
	Status    string `json:"status"`
}

func now() string { return localtime.Stamp() }
