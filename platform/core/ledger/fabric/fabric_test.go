package fabric

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	gw "github.com/hyperledger/fabric-protos-go-apiv2/gateway"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"grad/platform/core/ledger"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestOperationRejectedBeforeSigning(t *testing.T) {
	code := "ENDORSEMENT_REJECTED"
	now := time.Now()
	rejected := Operation{
		Status:      "FAILED",
		Stage:       "ENDORSE",
		FailureCode: &code,
		Observation: "incorrect timestamp",
		TxID:        registry.Digest([]byte("original")),
		Proposal:    []byte("signed proposal"),
	}
	assert.True(t, rejected.RejectedBeforeSigning())

	for _, tc := range []struct {
		name   string
		change func(*Operation)
	}{
		{"pending", func(op *Operation) { op.Status = "PENDING" }},
		{"commit stage", func(op *Operation) { op.Stage = "COMMIT" }},
		{"no rejection code", func(op *Operation) { op.FailureCode = nil }},
		{"no rejection observation", func(op *Operation) { op.Observation = "" }},
		{"no original proposal", func(op *Operation) { op.Proposal = nil }},
		{"signed transaction", func(op *Operation) { op.Signed = []byte("signed transaction") }},
		{"signing recorded", func(op *Operation) { op.SignedAt = &now }},
		{"broadcast recorded", func(op *Operation) { op.BroadcastAt = &now }},
		{"commit recorded", func(op *Operation) { op.Commit = &Outcome{Code: "MVCC_READ_CONFLICT"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := rejected
			tc.change(&op)
			assert.False(t, op.RejectedBeforeSigning())
		})
	}
}

type stubEndorseError struct {
	st      *status.Status
	details []*gw.ErrorDetail
}

func (e *stubEndorseError) Error() string              { return e.st.Err().Error() }
func (e *stubEndorseError) GRPCStatus() *status.Status { return e.st }
func (e *stubEndorseError) Details() []*gw.ErrorDetail { return e.details }

func TestParseEndorsementFailureCanonicalCodes(t *testing.T) {
	makeEndorseErr := func(code codes.Code, msgs ...string) error {
		st := status.New(code, "rpc error: endorsement failed")
		details := make([]*gw.ErrorDetail, 0, len(msgs))
		for _, m := range msgs {
			details = append(details, &gw.ErrorDetail{Address: "peer-c:7051", MspId: "CMsp", Message: m})
		}
		return &stubEndorseError{st: st, details: details}
	}

	assert.Equal(t, registry.ErrCodeUnauthorized,
		ParseEndorsementFailure(makeEndorseErr(codes.Aborted, "chaincode response 500, UNAUTHORIZED")))
	assert.Equal(t, registry.ErrCodeInvalidStructure,
		ParseEndorsementFailure(makeEndorseErr(codes.Aborted, "chaincode response 500, INVALID_STRUCTURE")))
	assert.Equal(t, registry.ErrCodePurchasingAuthorityInvalid,
		ParseEndorsementFailure(makeEndorseErr(codes.Aborted, "chaincode response 500, PURCHASING_AUTHORITY_INVALID: mismatch")))
	assert.Equal(t, registry.ErrCodeAlreadyRevoked,
		ParseEndorsementFailure(makeEndorseErr(codes.Aborted, "chaincode response 500, ALREADY_REVOKED", "chaincode response 500, ALREADY_REVOKED")))

	// Conflicting canonical codes across endorsers collapse to ENDORSEMENT_REJECTED.
	assert.Equal(t, "ENDORSEMENT_REJECTED",
		ParseEndorsementFailure(makeEndorseErr(codes.Aborted, "chaincode response 500, UNAUTHORIZED", "chaincode response 500, INVALID_STATE")))

	// Legacy D0: prefix is NOT recognized; chaincode emits bare canonical codes only.
	assert.Equal(t, "", extractChaincodeErrorCode("chaincode response 500, D0:UNAUTHORIZED"))

	for _, code := range []string{registry.ErrCodeCommitInvalid, registry.ErrCodeOperationUnknown, registry.ErrCodeEndorsementRejected} {
		assert.True(t, registry.IsKnownCode(code))
		assert.Empty(t, extractChaincodeErrorCode("chaincode response 500, "+code))
	}

	// Transient transport errors remain PENDING (empty code).
	assert.Equal(t, "", ParseEndorsementFailure(status.Error(codes.Unavailable, "peer unreachable")))
	assert.Equal(t, "", ParseEndorsementFailure(status.Error(codes.Aborted, "insufficient peers available")))

	// Proposal timestamp rejection is deterministic ENDORSEMENT_REJECTED.
	assert.Equal(t, "ENDORSEMENT_REJECTED", ParseEndorsementFailure(status.Error(codes.Aborted, "incorrect timestamp")))
}

func TestIsMissingRecordCanonicalOnly(t *testing.T) {
	assert.True(t, IsMissingRecord(&PeerResponseError{Status: 500, Message: registry.ErrCodeMissingDependency}))
	assert.False(t, IsMissingRecord(&PeerResponseError{Status: 500, Message: "D0:MISSING_DEPENDENCY"}))
	assert.False(t, IsMissingRecord(&PeerResponseError{Status: 404, Message: registry.ErrCodeMissingDependency}))
	assert.False(t, IsMissingRecord(&PeerResponseError{Status: 500, Message: registry.ErrCodeUnauthorized}))
}

func TestPostLockProbePreservesOriginalDeadline(t *testing.T) {
	start := time.Now()
	now := start.Add(4 * time.Second)
	old := ledger.ProbeLease{
		TxID:           "old",
		SentAt:         start,
		Deadline:       start.Add(5 * time.Second),
		SentMonoNs:     1,
		DeadlineMonoNs: 5_000_000_001,
	}
	rt := &Online{
		ready:     true,
		TimeLimit: 5 * time.Second,
		attempts:  map[string]time.Time{"old": start},
	}
	sp := &StateProvider{
		runtime:   rt,
		monoClock: func() time.Time { return now },
		lastProbe: &old,
	}

	got, err := sp.IsProbeFresh(old)
	require.NoError(t, err)
	assert.Equal(t, old.TxID, got.TxID)
	assert.True(t, got.Deadline.Equal(old.Deadline))
	assert.Equal(t, old.DeadlineMonoNs, got.DeadlineMonoNs)

	// Adopting a newer probe must NOT extend the original request's deadline.
	newProbe := ledger.ProbeLease{TxID: "new", SentAt: now, Deadline: now.Add(5 * time.Second)}
	rt.attempts["new"] = now
	sp.lastProbe = &newProbe
	now = old.Deadline

	_, err = sp.IsProbeFresh(old)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateStale))

	gotNew, err := sp.IsProbeFresh()
	require.NoError(t, err)
	assert.Equal(t, "new", gotNew.TxID)

	rt.ready = false
	_, err = sp.IsProbeFresh(newProbe)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
}

func TestOpenInstanceConfigurableRolesAndDirectSpec(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "network.env"), []byte("FABRIC_PEER_A=7051\nFABRIC_PEER_C=9051\n"), 0600))

	// Without WithRoles or roles.json, there is no hardcoded 29-role test map.
	inst, err := OpenInstance(dir)
	require.NoError(t, err)
	assert.Empty(t, inst.Roles())
	_, ok := inst.resolveRoleSpec("wrongA")
	assert.False(t, ok)

	// Explicit "<org>:<user>" specs work out of the box and reject traversal.
	spec, ok := inst.resolveRoleSpec("c:User8")
	require.True(t, ok)
	assert.Equal(t, RoleSpec{Org: "c", User: "User8"}, spec)
	_, ok = inst.resolveRoleSpec("c:../evil")
	assert.False(t, ok)

	// ForDomain accepts structured specs matching the domain org and rejects cross-org mismatch.
	domA, err := inst.ForDomain("A", "a:User2", "127.0.0.1:7051")
	require.NoError(t, err)
	assert.Equal(t, "a", domA.clientOrg)
	assert.Equal(t, "a:User2", domA.readRole)
	_, err = inst.ForDomain("A", "b:User2", "")
	require.Error(t, err)

	// Injected WithRoles enables named role resolution.
	withNamed := inst.WithRoles(map[string]RoleSpec{
		"readerA": {Org: "a", User: "User2"},
	})
	assert.Equal(t, []string{"readerA"}, withNamed.Roles())
	domNamed, err := withNamed.ForDomain("A", "readerA", "")
	require.NoError(t, err)
	assert.Equal(t, "readerA", domNamed.readRole)
}
