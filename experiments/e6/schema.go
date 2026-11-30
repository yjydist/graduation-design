package e6

import (
	"grad/experiments/harness"
	"time"
)

type RevocationRow struct {
	RunID               string                  `csv:"run_id"`
	Mode                string                  `csv:"mode"`
	Configuration       string                  `csv:"configuration"`
	RevokedGrantID      string                  `csv:"revoked_grant_id"`
	RevocationTxID      string                  `csv:"revocation_tx_id"`
	RevocationBlockR    int64                   `csv:"revocation_block_r"`
	RevocationBlockHash string                  `csv:"revocation_block_hash"`
	TxIndex             int                     `csv:"tx_index"`
	ValidationCode      string                  `csv:"validation_code"`
	TSubmitNs           harness.Nullable[int64] `csv:"t_submit_ns"`
	TValidNs            harness.Nullable[int64] `csv:"t_valid_ns"`
	TApplyNs            harness.Nullable[int64] `csv:"t_apply_ns"`
	InstanceID          string                  `csv:"instance_id"`
	ProbeRole           string                  `csv:"probe_role"`
	TAdoptNs            harness.Nullable[int64] `csv:"t_adopt_ns"`
	AdoptBlockH         harness.Nullable[int64] `csv:"adopt_block_h"`
	ProbeIntervalMs     int64                   `csv:"probe_interval_ms"`
	ProbeLifetimeMs     int64                   `csv:"probe_lifetime_ms"`
	DetectIntervalMs    int64                   `csv:"detect_interval_ms"`
	ClockTimebase       string                  `csv:"clock_timebase"`
	ClockResolutionNs   int64                   `csv:"clock_resolution_ns"`
	ClockErrorNs        int64                   `csv:"clock_error_ns"`
	Status              string                  `csv:"status"`
	UnobservedReason    string                  `csv:"unobserved_reason"`
}

type RequestRow struct {
	RunID               string                  `csv:"run_id"`
	Mode                string                  `csv:"mode"`
	Configuration       string                  `csv:"configuration"`
	Phase               string                  `csv:"phase"`
	InstanceID          string                  `csv:"instance_id"`
	ProbeRole           string                  `csv:"probe_role"`
	Seq                 int64                   `csv:"seq"`
	PlannedAtNs         int64                   `csv:"planned_at_ns"`
	ActualIntervalNs    harness.Nullable[int64] `csv:"actual_interval_ns"`
	SubmittedAtNs       harness.Nullable[int64] `csv:"submitted_at_ns"`
	DecisionAtNs        harness.Nullable[int64] `csv:"decision_at_ns"`
	CommittedAtNs       harness.Nullable[int64] `csv:"committed_at_ns"`
	RespondedAtNs       harness.Nullable[int64] `csv:"responded_at_ns"`
	DecisionAtSec       harness.Nullable[int64] `csv:"decision_at_sec"`
	IdempotencyKey      string                  `csv:"idempotency_key"`
	RequestID           string                  `csv:"request_id"`
	ChallengeID         string                  `csv:"challenge_id"`
	DecisionID          string                  `csv:"decision_id"`
	OrderID             string                  `csv:"order_id"`
	HTTPStatus          harness.Nullable[int]   `csv:"http_status"`
	Code                string                  `csv:"code"`
	Outcome             string                  `csv:"outcome"`
	Disposition         string                  `csv:"disposition"`
	BlockNumber         harness.Nullable[int64] `csv:"block_number"`
	BlockHash           string                  `csv:"block_hash"`
	G1StatusAtBlock     string                  `csv:"g1_status_at_block"`
	ProbeTxID           string                  `csv:"probe_tx_id"`
	ProbeBlock          harness.Nullable[int64] `csv:"probe_block"`
	ProbeSentAtNs       harness.Nullable[int64] `csv:"probe_sent_at_ns"`
	ProbeDeadlineNs     harness.Nullable[int64] `csv:"probe_deadline_ns"`
	ProbeSentMonoNs     harness.Nullable[int64] `csv:"probe_sent_mono_ns"`
	ProbeCheckedMonoNs  harness.Nullable[int64] `csv:"probe_checked_mono_ns"`
	ProbeDeadlineMonoNs harness.Nullable[int64] `csv:"probe_deadline_mono_ns"`
	ClockTimebase       string                  `csv:"clock_timebase"`
	ClockResolutionNs   int64                   `csv:"clock_resolution_ns"`
	UnobservedReason    string                  `csv:"unobserved_reason"`
}

const (
	DriverMetadataFile = "driver-metadata.json"
	DriverSummaryFile  = "driver-summary.json"
)

type DriverMetadata struct {
	Deployment        DeploymentMetadata `json:"deployment"`
	PolicyDigest      string             `json:"policyDigest"`
	FixtureDigest     string             `json:"fixtureDigest"`
	ClockTimebase     string             `json:"clockTimebase"`
	ClockResolutionNs int64              `json:"clockResolutionNs"`
	ClockErrorNs      int64              `json:"clockErrorNs"`
	EffectiveSampling EffectiveSampling  `json:"effectiveSampling"`
}

type DeploymentMetadata struct {
	DeploymentID          string `json:"deploymentId"`
	ChannelID             string `json:"channelId"`
	GenesisHash           string `json:"genesisHash"`
	InstanceID            string `json:"instanceId"`
	RegistryName          string `json:"registryName"`
	ChaincodeSourceSHA256 string `json:"chaincodeSourceSha256"`
	ChaincodeBuildSHA256  string `json:"chaincodeBuildSha256"`
}

type EffectiveSampling struct {
	ModeShort            string `json:"modeShort"`
	AuthorizationMode    string `json:"authorizationMode"`
	Configuration        string `json:"configuration"`
	TaskID               string `json:"taskId"`
	RootGrantID          string `json:"rootGrantId"`
	RevokedGrantID       string `json:"revokedGrantId"`
	LeafGrantID          string `json:"leafGrantId"`
	GatewayInstances     int    `json:"gatewayInstances"`
	ProbeIntervalMs      int64  `json:"probeIntervalMs"`
	ProbeLifetimeMs      int64  `json:"probeLifetimeMs"`
	DetectIntervalMs     int64  `json:"detectIntervalMs"`
	RevokeAfterMs        int64  `json:"revokeAfterMs"`
	PostRevokeDurationMs int64  `json:"postRevokeDurMs"`
}

type DriverSummary struct {
	RunID             string                     `json:"runId"`
	Status            string                     `json:"status"`
	Stage             string                     `json:"stage"`
	Error             string                     `json:"error,omitempty"`
	DeploymentID      string                     `json:"deploymentId,omitempty"`
	Mode              string                     `json:"mode"`
	ModeShort         string                     `json:"modeShort"`
	Configuration     string                     `json:"configuration"`
	StartedAt         time.Time                  `json:"startedAt"`
	FinishedAt        time.Time                  `json:"finishedAt"`
	ClockTimebase     string                     `json:"clockTimebase"`
	ClockResolutionNs int64                      `json:"clockResolutionNs"`
	Revocation        *RevocationSummary         `json:"revocation,omitempty"`
	Instances         map[string]InstanceSummary `json:"instances,omitempty"`
	RequestAccounting SampleAccounting           `json:"requestAccounting"`
}

type RevocationSummary struct {
	GrantID        string `json:"grantId"`
	TxID           string `json:"txId"`
	BlockNumber    uint64 `json:"blockNumberR"`
	BlockHash      string `json:"blockHash"`
	TxIndex        int    `json:"txIndex"`
	ValidationCode string `json:"validationCode"`
	TSubmitNs      int64  `json:"tSubmitNs"`
	TValidNs       int64  `json:"tValidNs"`
	TApplyNs       *int64 `json:"tApplyNs"`
}

type InstanceSummary struct {
	ProbeRole   string `json:"probeRole"`
	TAdoptNs    *int64 `json:"tAdoptNs"`
	AdoptBlockH *int64 `json:"adoptBlockH"`
}

type SampleAccounting struct {
	Warmup           int                   `json:"warmup"`
	Planned          int                   `json:"planned"`
	Started          int                   `json:"started"`
	Completed        int                   `json:"completed"`
	Missed           int                   `json:"missed"`
	Timeout          int                   `json:"timeout"`
	Allowed          int                   `json:"allowed"`
	Denied           int                   `json:"denied"`
	Error            int                   `json:"error"`
	AvailabilityRate *float64              `json:"availabilityRate,omitempty"`
	MedianIntervalMs *float64              `json:"medianActualIntervalMs,omitempty"`
	MaxIntervalMs    *float64              `json:"maxActualIntervalMs,omitempty"`
	IntervalStats    *harness.LatencyStats `json:"intervalStats,omitempty"`
}
