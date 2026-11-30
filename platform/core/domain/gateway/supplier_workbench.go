package gateway

import (
	"context"
	"errors"
	"time"

	domreg "grad/platform/core/domain/registry"
	"grad/platform/internal/workbenchmodel"
	"grad/protocol"
	preg "grad/protocol/registry"
)

const workbenchContextSourceID = "C-workbench-demo-environment"

type ConfirmedRoot struct {
	Task  preg.Task
	Grant preg.Grant
}

// SupplierTaskReader supplies confirmed task and root records for Domain C.
type SupplierTaskReader interface {
	ReadTask(context.Context, string) (preg.Task, error)
	ReadTaskRoot(context.Context, string, string) (ConfirmedRoot, error)
}

// SupplierGrants coordinates original commits and material delivery for the supplier.
type SupplierGrants interface {
	IssueRoot(context.Context, string, string, domreg.RootGrantRequest) (*domreg.OperationView, *domreg.GrantDelivery, error)
	Published(context.Context, domreg.GrantRecipient, string) (*domreg.GrantDelivery, error)
	MarkReceived(context.Context, domreg.GrantDelivery, string) error
	AnchoredAmount(context.Context, preg.Grant) (int64, error)
	Sync(context.Context) error
}

// SupplierAccess owns context updates and task evidence on the supplier gateway.
type SupplierAccess interface {
	Observations() Observer
	UpdateContext(context.Context, string, ContextUpdateRequest) (*ContextResponse, error)
	ReadTaskEvidence(context.Context, string, string) (*TaskEvidence, error)
}

type RootGrantAmount struct {
	Digest         string `json:"digest"`
	MaxAmountMinor int64  `json:"maxAmountMinor"`
}

// SupplierWorkbench coordinates Domain C's workbench root grants and evidence.
type SupplierWorkbench struct {
	Access       SupplierAccess
	Tasks        SupplierTaskReader
	Grants       SupplierGrants
	DeploymentID string
	Buyer        domreg.GrantRecipient
	OwnerDID     string
	BrokerDID    string
	Now          func() time.Time
}

func (s *SupplierWorkbench) IssueRemoteRoot(ctx context.Context, req domreg.RootGrantRequest) (*domreg.GrantDelivery, *domreg.OperationView, error) {
	if req.Recipient != s.Buyer || req.GrantID != (workbenchmodel.Run{TaskID: req.TaskID}).GrantID("G0") ||
		req.Depth != 2 || req.TaskSpec.SupplierID != DefaultSupplierID {
		return nil, nil, preg.NewError(preg.ErrCodeBindingMismatch, "root request outside workbench scope")
	}
	op, delivery, err := s.Grants.IssueRoot(ctx, "C", "workbench-root/"+req.TaskID, req)
	return delivery, op, err
}

func (s *SupplierWorkbench) AckRemoteRootReceipt(ctx context.Context, grantID, digest string) error {
	delivery, err := s.Grants.Published(ctx, s.Buyer, grantID)
	if err != nil {
		return err
	}
	return s.Grants.MarkReceived(ctx, *delivery, digest)
}

func (s *SupplierWorkbench) validTask(task preg.Task) bool {
	return task.DeploymentID == s.DeploymentID && task.Creator == s.Buyer.DID && task.Domain == "A"
}

func (s *SupplierWorkbench) readTask(ctx context.Context, id string) (preg.Task, error) {
	if !preg.IsDigest(id) {
		return preg.Task{}, preg.NewError(preg.ErrCodeInvalidSchema, "invalid workbench task ID")
	}
	task, err := s.Tasks.ReadTask(ctx, id)
	if err == nil && (!s.validTask(task) || task.ID != id) {
		return preg.Task{}, preg.NewError(preg.ErrCodeBindingMismatch, "task is outside the workbench owner scope")
	}
	return task, err
}

func (s *SupplierWorkbench) EnsureSupplierContext(ctx context.Context, taskID string) error {
	task, err := s.readTask(ctx, taskID)
	if err != nil {
		return err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	current := now()
	if !task.Interval.Current(current, 0) || task.Status != preg.Active {
		return preg.NewError(preg.ErrCodeTaskInactive, "workbench task is no longer active")
	}
	_, err = s.Access.UpdateContext(ctx, task.ID, ContextUpdateRequest{
		SourceID: workbenchContextSourceID, ObservedAt: current.Unix(), AccessDeadline: task.EXP, RiskLevel: "NORMAL",
	})
	if err == nil || !preg.HasCode(err, preg.ErrCodeStateChanged) {
		return err
	}
	// A concurrent context installer or a newer risk observation already won.
	currentContext, readErr := s.Access.Observations().GetTrustedContext(ctx, task.ID)
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	if currentContext == nil {
		return err
	}
	return nil
}

func (s *SupplierWorkbench) ReadRemoteTaskEvidence(ctx context.Context, taskID string) (*TaskEvidence, error) {
	if _, err := s.readTask(ctx, taskID); err != nil {
		return nil, err
	}
	return s.Access.ReadTaskEvidence(ctx, s.BrokerDID, taskID)
}

func (s *SupplierWorkbench) ReadRemoteRootAmount(ctx context.Context, taskID string) (RootGrantAmount, error) {
	if !preg.IsDigest(taskID) {
		return RootGrantAmount{}, preg.NewError(preg.ErrCodeInvalidSchema, "invalid workbench task ID")
	}
	if err := s.Grants.Sync(ctx); err != nil {
		return RootGrantAmount{}, err
	}
	rootID := (workbenchmodel.Run{TaskID: taskID}).GrantID("G0")
	pair, err := s.Tasks.ReadTaskRoot(ctx, taskID, rootID)
	if err != nil {
		return RootGrantAmount{}, err
	}
	task, root := pair.Task, pair.Grant
	if !s.validTask(task) || task.ID != taskID || task.Mode != preg.RP || root.Mode != preg.RP || root.DeploymentID != s.DeploymentID ||
		root.Task != taskID || root.ID != rootID || root.Root != rootID || root.Parent != "" || root.Issuer != s.OwnerDID || root.Grantee != task.Creator {
		return RootGrantAmount{}, preg.NewError(preg.ErrCodeBindingMismatch, "root is outside the workbench task scope")
	}
	amount, err := s.Grants.AnchoredAmount(ctx, root)
	if err != nil {
		return RootGrantAmount{}, err
	}
	if amount == 0 {
		return RootGrantAmount{}, workbenchmodel.ErrNotFound
	}
	if amount < 0 || amount > protocol.MaxSafeInt {
		return RootGrantAmount{}, preg.NewError(preg.ErrCodeMaterialInvalid, "root amount is invalid")
	}
	return RootGrantAmount{Digest: root.Digest, MaxAmountMinor: amount}, nil
}
