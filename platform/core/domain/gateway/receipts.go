package gateway

import (
	"context"
	"errors"
	"strings"
	"time"

	"grad/platform/internal/gatewaymodel"
	"grad/protocol/registry"
)

// ReceiptKey identifies a persisted reconciliation receipt.
type ReceiptKey = gatewaymodel.ReceiptKey

// ReceiptSender returns nil only after verifying the receiver's acknowledgement.
type ReceiptSender func(ctx context.Context, receipt OrderOutcomeReceipt) error

// ReceiptStore owns short outbox transactions. Calls return with their locks released.
type ReceiptStore interface {
	ClaimReceipt(context.Context, ReceiptKey, time.Duration) (gatewaymodel.ReceiptClaim, error)
	FinishReceipt(context.Context, ReceiptKey, string, bool, string) (bool, error)
	PendingReceipts(context.Context, string) ([]ReceiptKey, error)
}

const (
	receiptLeaseDuration  = 60 * time.Second
	receiptConfirmTimeout = 5 * time.Second
)

var errReceiptBusy = registry.NewError(registry.ErrCodeStateUnavailable, "receipt delivery is already in progress")

// ReceiptDelivery sends committed receipts for one deployment and reconciles their outbox state.
type ReceiptDelivery struct {
	store        ReceiptStore
	deploymentID string
}

// NewReceiptDelivery binds the outbox delivery process to a single deployment.
func NewReceiptDelivery(store ReceiptStore, deploymentID string) *ReceiptDelivery {
	return &ReceiptDelivery{store: store, deploymentID: deploymentID}
}

// Deliver acknowledges an already delivered receipt or attempts its delivery once.
func (d *ReceiptDelivery) Deliver(ctx context.Context, key ReceiptKey, send ReceiptSender) error {
	_, err := d.deliver(ctx, key, send)
	return err
}

// DeliverPending sends pending receipts in sequence order, skipping active claims.
func (d *ReceiptDelivery) DeliverPending(ctx context.Context, send ReceiptSender) (int, error) {
	if send == nil {
		return 0, errors.New("receipt sender is required")
	}
	pending, err := d.store.PendingReceipts(ctx, d.deploymentID)
	if err != nil {
		return 0, err
	}
	delivered := 0
	for _, key := range pending {
		sent, err := d.deliver(ctx, key, send)
		if err != nil && !errors.Is(err, errReceiptBusy) {
			return delivered, err
		}
		if sent {
			delivered++
		}
	}
	return delivered, nil
}

func (d *ReceiptDelivery) deliver(ctx context.Context, key ReceiptKey, send ReceiptSender) (bool, error) {
	if send == nil {
		return false, errors.New("receipt sender is required")
	}
	if strings.TrimSpace(key.DeploymentID) == "" {
		key.DeploymentID = d.deploymentID
	}
	if key.DeploymentID != d.deploymentID {
		return false, registry.NewError(registry.ErrCodeBindingMismatch, "receipt belongs to another deployment")
	}
	// Start the local deadline before claiming so database latency cannot
	// extend the sender beyond the database lease's guaranteed window.
	sendDeadline := time.Now().Add(receiptLeaseDuration - receiptConfirmTimeout)
	claim, err := d.store.ClaimReceipt(ctx, key, receiptLeaseDuration)
	if err != nil || claim.Delivered {
		return false, err
	}
	if claim.Token == "" {
		return false, errReceiptBusy
	}
	sendContext, cancelSend := context.WithDeadline(ctx, sendDeadline)
	sendErr := sendContext.Err()
	if sendErr == nil {
		sendErr = send(sendContext, claim.Receipt)
	}
	cancelSend()
	message := ""
	if sendErr != nil {
		message = sendErr.Error()
	}
	// A canceled call still releases a completed attempt when the lease is live.
	confirmContext, cancelConfirm := context.WithTimeout(context.WithoutCancel(ctx), receiptConfirmTimeout)
	defer cancelConfirm()
	finished, err := d.store.FinishReceipt(confirmContext, key, claim.Token, sendErr == nil, message)
	if err != nil {
		return false, errors.Join(sendErr, err)
	}
	if !finished {
		return false, errors.Join(sendErr, registry.NewError(registry.ErrCodeStateUnavailable, "receipt delivery lease expired"))
	}
	return sendErr == nil, sendErr
}

func (s *Service) DeliverReceipt(ctx context.Context, key ReceiptKey, send ReceiptSender) error {
	return s.receipts.Deliver(ctx, key, send)
}

func (s *Service) DeliverPendingReceipts(ctx context.Context, send ReceiptSender) (int, error) {
	return s.receipts.DeliverPending(ctx, send)
}
