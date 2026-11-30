// Package runner owns the formal experiment lifecycle and its run records.
package runner

import (
	"time"

	"grad/experiments/e1"
	"grad/experiments/e6"
	"grad/experiments/harness"
)

const (
	DriverTypeRealLLMMCP    = "real-llm-mcp"
	DriverTypeDeterministic = "deterministic-wallet-tools"
)

const (
	statusInitialized = "INITIALIZED"
	statusIncomplete  = "INCOMPLETE"
	statusPlanned     = "PLANNED"
	statusPass        = "PASS"
	statusFail        = "FAIL"
	statusAborted     = "ABORTED"
)

// Options identifies an isolated run and its experiment-specific parameters.
type Options struct {
	Experiment   string
	Revision     string
	InstanceDir  string
	BasePort     int
	OutRoot      string
	RunID        string
	PlanOnly     bool
	WorkspaceSUT bool
	E1           E1Options
	E6           e6.Sampling
}

type E1Options struct {
	Seed int
}

type PlannedItem struct {
	ID   string `json:"id"`
	Mode string `json:"mode,omitempty"`
	Kind string `json:"kind"`
}

type RunPlan struct {
	Experiment         string        `json:"experiment"`
	DriverType         string        `json:"driverType"`
	Configuration      string        `json:"configuration"`
	AuthorizationModes []string      `json:"authorizationModes"`
	Seed               *int          `json:"seed,omitempty"`
	Items              []PlannedItem `json:"items"`
	E1                 *E1Plan       `json:"e1,omitempty"`
	E6                 *E6Plan       `json:"e6,omitempty"`
}

type E1Plan struct {
	LLMDriverCases     []string `json:"llmDriverCases"`
	DeterministicCases []string `json:"deterministicCases"`
}

type E6Plan struct {
	Mode             string `json:"modeShort"`
	Configuration    string `json:"configuration"`
	GatewayInstances int    `json:"gatewayInstances"`
	ProbeIntervalMs  int64  `json:"probeIntervalMs"`
	ProbeLifetimeMs  int64  `json:"probeLifetimeMs"`
	DetectIntervalMs int64  `json:"detectIntervalMs"`
	RevokeAfterMs    int64  `json:"revokeAfterMs"`
	PostRevocationMs int64  `json:"postRevokeDurMs"`
}

type SourceSnapshot struct {
	WorkspaceCommit string   `json:"workspaceCommit"`
	WorkspaceDirty  bool     `json:"workspaceDirty"`
	ArchiveFile     string   `json:"archiveFile"`
	ArchiveSHA256   string   `json:"archiveSha256"`
	IncludedFiles   []string `json:"includedFiles"`
}

type SecretScan struct {
	Passed   bool     `json:"passed"`
	Files    int      `json:"files"`
	Findings []string `json:"findings,omitempty"`
}

// Manifest records the pinned build and actual inputs. The runner owns it for
// the run's lifetime. Drivers publish their own typed records for inclusion.
type Manifest struct {
	harness.RunIdentity
	SchemaVersion      string             `json:"schemaVersion"`
	Experiment         string             `json:"experiment"`
	DriverType         string             `json:"driverType"`
	Configuration      string             `json:"configuration"`
	AuthorizationModes []string           `json:"authorizationModes"`
	Seed               *int               `json:"seed,omitempty"`
	Plan               RunPlan            `json:"plan"`
	StartedAt          time.Time          `json:"startedAt"`
	FinishedAt         *time.Time         `json:"finishedAt,omitempty"`
	Status             string             `json:"status"`
	Stage              string             `json:"stage"`
	Instance           string             `json:"instance"`
	BasePort           int                `json:"basePort"`
	Snapshot           *SourceSnapshot    `json:"driverSnapshot,omitempty"`
	FileSHA256         map[string]string  `json:"fileSHA256,omitempty"`
	BinarySHA256       map[string]string  `json:"binarySHA256,omitempty"`
	SUTSource          string             `json:"sutSource,omitempty"`
	BuildDurationMs    *int64             `json:"buildDurationMs,omitempty"`
	NetworkEnv         map[string]string  `json:"networkEnv,omitempty"`
	Host               string             `json:"host"`
	Go                 string             `json:"go"`
	Clock              string             `json:"clock"`
	LLM                *e1.ModelMetadata  `json:"llm,omitempty"`
	E1                 *e1.DriverMetadata `json:"e1,omitempty"`
	E6                 *e6.DriverMetadata `json:"e6,omitempty"`
	SecretScan         *SecretScan        `json:"secretScan,omitempty"`
}

// Summary pairs the terminal run status with the experiment's typed verdicts
// and observations.
type Summary struct {
	harness.RunConclusion
	Experiment    string            `json:"experiment"`
	Aborted       bool              `json:"aborted,omitempty"`
	DeploymentID  string            `json:"deploymentId,omitempty"`
	StartedAt     time.Time         `json:"startedAt"`
	FinishedAt    *time.Time        `json:"finishedAt,omitempty"`
	ExitCode      int               `json:"exitCode"`
	PlannedCount  int               `json:"plannedCount"`
	ExecutedCount int               `json:"executedCount"`
	MissingCount  int               `json:"missingCount"`
	E1            *e1.DriverSummary `json:"e1,omitempty"`
	E6            *e6.DriverSummary `json:"e6,omitempty"`
	SecretScan    *SecretScan       `json:"secretScan,omitempty"`
}

type Result struct {
	RunID   string
	RunDir  string
	Summary Summary
}
