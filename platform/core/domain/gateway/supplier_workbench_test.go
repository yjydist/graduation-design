package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	domreg "grad/platform/core/domain/registry"
	"grad/platform/internal/workbenchmodel"
	preg "grad/protocol/registry"
)

type supplierTaskStub struct {
	SupplierTaskReader
	task preg.Task
	err  error
}

func (s supplierTaskStub) ReadTask(context.Context, string) (preg.Task, error) {
	return s.task, s.err
}

type supplierAccessStub struct {
	SupplierAccess
	Observer
	updated   ContextUpdateRequest
	updateErr error
	context   *TrustedContext
}

func (s *supplierAccessStub) Observations() Observer { return s }

func (s *supplierAccessStub) GetTrustedContext(context.Context, string) (*TrustedContext, error) {
	return s.context, nil
}

func (s *supplierAccessStub) UpdateContext(_ context.Context, _ string, req ContextUpdateRequest) (*ContextResponse, error) {
	s.updated = req
	return nil, s.updateErr
}

func TestSupplierContextAndEvidenceUseBoundTask(t *testing.T) {
	now := time.Now().UTC()
	task := preg.Task{
		ID: preg.Digest([]byte("confirmed-task")), Bound: preg.Bound{DeploymentID: "deployment"},
		Creator: "did:web:a.local:u", Domain: "A", Version: preg.Version{Status: preg.Active, Revision: 1},
		Interval: preg.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: now.Add(time.Hour).Unix()},
	}
	access := &supplierAccessStub{}
	reader := &supplierTaskStub{task: task}
	supplier := SupplierWorkbench{Access: access, Tasks: reader, DeploymentID: task.DeploymentID,
		Buyer: domreg.GrantRecipient{DID: task.Creator}, Now: func() time.Time { return now }}
	require.NoError(t, supplier.EnsureSupplierContext(t.Context(), task.ID))
	require.Equal(t, int64(0), access.updated.ExpectedContextVersion)
	require.Equal(t, task.EXP, access.updated.AccessDeadline)
	require.Equal(t, "NORMAL", access.updated.RiskLevel)
	access.updateErr = preg.Reject(preg.ErrCodeStateChanged)
	access.context = &TrustedContext{}
	require.NoError(t, supplier.EnsureSupplierContext(t.Context(), task.ID))

	_, err := supplier.ReadRemoteTaskEvidence(t.Context(), "not-a-digest")
	require.True(t, preg.HasCode(err, preg.ErrCodeInvalidSchema))
	reader.err = workbenchmodel.ErrNotFound
	_, err = supplier.ReadRemoteTaskEvidence(t.Context(), task.ID)
	require.ErrorIs(t, err, workbenchmodel.ErrNotFound)
	reader.err = errors.New("peer unavailable")
	_, err = supplier.ReadRemoteTaskEvidence(t.Context(), task.ID)
	require.ErrorIs(t, err, reader.err)
}
