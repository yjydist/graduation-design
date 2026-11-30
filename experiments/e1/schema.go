package e1

import (
	"encoding/json"
	"time"

	"grad/platform/agent/llm"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	DriverMetadataFile = "driver-metadata.json"
	DriverSummaryFile  = "driver-summary.json"
)

// ModelDrivenCases returns the E1 cases that require an LLM tool session in
// each authorization mode. The runner and offline analyzer share this plan.
func ModelDrivenCases() []string {
	return []string{"F05", "F06", "F07", "F15"}
}

// CaseCategory is a stable classification shared by the driver and analyzer.
type CaseCategory string

const (
	CasePass            CaseCategory = "pass"
	CaseFail            CaseCategory = "fail"
	CaseUpstreamBlocked CaseCategory = "upstream_blocked"
	CaseNotExecuted     CaseCategory = "not_executed"
)

// CaseResult records the verdict and the direct dependency that prevented a case from running.
type CaseResult struct {
	Name          string       `json:"name"`
	Category      CaseCategory `json:"category"`
	BlockedByCase string       `json:"blockedByCase,omitempty"`
	MissingReason string       `json:"missingReason,omitempty"`
	Error         string       `json:"error,omitempty"`
}

// DriverSummary is the E1 subprocess's terminal record.
type DriverSummary struct {
	RunID        string       `json:"runId"`
	Status       string       `json:"status"`
	Stage        string       `json:"stage"`
	DeploymentID string       `json:"deploymentId,omitempty"`
	Started      time.Time    `json:"startedAt"`
	Finished     time.Time    `json:"finishedAt"`
	Cases        []CaseResult `json:"cases"`
	Error        string       `json:"error,omitempty"`
}

// ModelMetadata identifies the configured endpoint and the models actually observed.
type ModelMetadata struct {
	Provider          string   `json:"provider"`
	RequestedModel    string   `json:"requestedModel"`
	ResponseModels    []string `json:"responseModels,omitempty"`
	ConfiguredBaseURL string   `json:"configuredBaseURL,omitempty"`
	BaseURL           string   `json:"baseURL,omitempty"`
	MaxSteps          int      `json:"maxSteps,omitempty"`
	APIKeySource      string   `json:"apiKeySource,omitempty"`
}

// DriverMetadata describes the deployment and the actual inputs used by the driver.
type DriverMetadata struct {
	Deployment    json.RawMessage   `json:"deployment,omitempty"`
	DeploymentID  string            `json:"deploymentId,omitempty"`
	BinarySHA256  map[string]string `json:"binarySHA256,omitempty"`
	FileSHA256    map[string]string `json:"fileSHA256,omitempty"`
	Host          string            `json:"host,omitempty"`
	Go            string            `json:"go,omitempty"`
	PolicyDigest  string            `json:"policyDigest,omitempty"`
	FixtureDigest string            `json:"fixtureDigest,omitempty"`
	Model         ModelMetadata     `json:"llm"`
}

type e1Trace struct {
	Case, Mode, Prompt string
	Started, Finished  time.Time
	Result             *llm.RunResult
	Error              string
}

type blockEvidence struct {
	Point        ledger.Point               `json:"point"`
	ParentHash   string                     `json:"parentHash"`
	Raw          string                     `json:"raw"`
	Transactions []blockTransactionEvidence `json:"transactions"`
}

type e1HTTPRecord struct {
	Case, Mode, Method, Path, TaskID, Action, Key                           string
	Started, Finished                                                       time.Time
	Status                                                                  int
	RequestID, ChallengeID, DecisionID, RequestHash, QuoteID, OrderID, Code string
	AmountMinor                                                             int64
}

type RequestRow struct {
	Case        string `csv:"case"`
	Mode        string `csv:"authorization_mode"`
	Method      string `csv:"method"`
	Path        string `csv:"path"`
	TaskID      string `csv:"task_id"`
	Action      string `csv:"action"`
	Key         string `csv:"idempotency_key"`
	StartedAt   string `csv:"started_at"`
	FinishedAt  string `csv:"finished_at"`
	DurationNs  int64  `csv:"duration_ns"`
	HTTPStatus  int    `csv:"http_status"`
	RequestID   string `csv:"request_id"`
	ChallengeID string `csv:"challenge_id"`
	DecisionID  string `csv:"decision_id"`
	RequestHash string `csv:"request_hash"`
	QuoteID     string `csv:"quote_id"`
	OrderID     string `csv:"order_id"`
	Code        string `csv:"code"`
	AmountMinor int64  `csv:"amount_minor"`
}

type retryEvidence struct {
	FirstStatus     int                    `json:"firstStatus"`
	FirstOrder      *protocol.OrderPayload `json:"firstOrder"`
	FirstChallenge  string                 `json:"firstChallenge"`
	SameKey         string                 `json:"sameKey"`
	RetryStatus     int                    `json:"retryStatus"`
	RetryOrder      *protocol.OrderPayload `json:"retryOrder"`
	RetryChallenge  string                 `json:"retryChallenge"`
	OrderRowsBefore int                    `json:"orderRowsBefore"`
	OrderRowsAfter  int                    `json:"orderRowsAfter"`
}

type expiryEvidence struct {
	QualificationExpiry int64  `json:"qualificationExpiry"`
	Status              int    `json:"status"`
	Code                string `json:"code"`
	OrdersBefore        int    `json:"ordersBefore"`
	OrdersAfter         int    `json:"ordersAfter"`
}

type reissuedEvidence struct {
	OldGrantID    string                    `json:"oldG2"`
	NewGrantID    string                    `json:"newG2"`
	NewCredential string                    `json:"newCredential"`
	Quote         wallet.RequestQuoteOutput `json:"quote"`
}

type challengeEvidence struct {
	ChallengeID string `json:"challengeId"`
	Audience    string `json:"audience"`
	IssuedAt    int64  `json:"issuedAt"`
	ExpiresAt   int64  `json:"expiresAt"`
}

type bindingEvidence struct {
	Height               uint64                    `json:"height"`
	Challenge            challengeEvidence         `json:"challenge"`
	OriginalRecords      []protocol.TrustPathEntry `json:"originalRecords"`
	Grants               []string                  `json:"grantJWS"`
	CanonicalEvidence    string                    `json:"canonicalEvidence"`
	WalletEvidenceHash   string                    `json:"walletEvidenceHash"`
	VerifiedEvidenceHash string                    `json:"verifiedEvidenceHash"`
	KBJWTDigest          string                    `json:"kbJwtDigest"`
	KBEvidenceHash       string                    `json:"kbEvidenceHash"`
	ChangedEvidenceHash  string                    `json:"changedEvidenceHash"`
	AbsentCredentialCode string                    `json:"absentCredentialCode"`
	ByteChangeRejected   bool                      `json:"byteChangeRejected"`
	OrderChangeRejected  bool                      `json:"orderChangeRejected"`
	ByteChangeError      string                    `json:"byteChangeError,omitempty"`
	OrderChangeError     string                    `json:"orderChangeError,omitempty"`
}

// bindingsVerified applies the same F16 acceptance criteria to newly observed
// evidence and evidence read from disk.
func (evidence bindingEvidence) bindingsVerified() bool {
	digest := registry.Digest([]byte(evidence.CanonicalEvidence))
	return evidence.CanonicalEvidence != "" &&
		digest == evidence.WalletEvidenceHash &&
		digest == evidence.KBEvidenceHash &&
		digest == evidence.VerifiedEvidenceHash &&
		registry.IsDigest(evidence.ChangedEvidenceHash) &&
		evidence.ChangedEvidenceHash != digest &&
		evidence.AbsentCredentialCode == protocol.ErrCodeCredentialStatusInvalid &&
		evidence.ByteChangeRejected && evidence.OrderChangeRejected
}
