package procurement_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

type interruptedRotation struct {
	procurement.Ledger
	submissions []protocol.ApplicationKey
}

func (l *interruptedRotation) Submit(ctx context.Context, manager protocol.Management, method string, input any) ([]byte, error) {
	if method != "RotateKey" {
		return l.Ledger.Submit(ctx, manager, method, input)
	}
	l.submissions = append(l.submissions, input.(protocol.RotateInput).Key)
	if len(l.submissions) == 1 {
		return nil, errors.New("peer unavailable before submit")
	}
	if _, err := l.Ledger.Submit(ctx, manager, method, input); err != nil {
		return nil, err
	}
	return nil, errors.New("lost commit acknowledgement")
}

type unavailableActivation struct{ framework.WalletStore }

func (w unavailableActivation) ReplaceMaterial(ctx context.Context, id string, before, after json.RawMessage) error {
	var row struct {
		Pending json.RawMessage `json:"pending"`
	}
	if err := json.Unmarshal(after, &row); err != nil {
		return err
	}
	if row.Pending == nil {
		return errors.New("wallet unavailable after commit")
	}
	return w.WalletStore.ReplaceMaterial(ctx, id, before, after)
}

func checkRotationRecovery(t *testing.T, operator, buyer *procurement.Scene, path string) {
	t.Helper()
	ctx := t.Context()
	db := buyer.Local.Wallet.(*store.DB)
	ledger := &interruptedRotation{Ledger: buyer.Ledger}
	buyer.Ledger, buyer.Local.Wallet = ledger, unavailableActivation{db}
	defer func() { buyer.Ledger = ledger.Ledger }()
	document := func() string {
		t.Helper()
		raw, err := buyer.DIDDocument(ctx, "B", "/subjects/B1/did.json")
		if err != nil {
			t.Fatal(err)
		}
		return protocol.DigestBytes(raw)
	}
	old := document()
	if err := operator.Rotate(ctx, "B1"); err == nil || document() != old {
		t.Fatalf("uncommitted rotation must preserve the active document: %v", err)
	}
	if err := operator.Rotate(ctx, "B1"); err == nil {
		t.Fatal("expected wallet activation failure")
	}
	if len(ledger.submissions) != 2 || ledger.submissions[0] != ledger.submissions[1] {
		t.Fatal("retry must submit the same staged public key")
	}
	committed := ledger.submissions[1]
	if committed.KeyVersion != 2 || committed.DocumentDigest == old {
		t.Fatal("expected a new version and digest")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.OpenWallet(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	buyer.Local.Wallet, buyer.Ledger = reopened, ledger.Ledger
	if _, _, err := buyer.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if document() != committed.DocumentDigest {
		t.Fatal("reopened wallet did not publish the committed DID document")
	}
	buyer.Ledger = unavailableLedger{ledger.Ledger}
	if document() != committed.DocumentDigest {
		t.Fatal("recovered wallet still requires the peer")
	}
}
