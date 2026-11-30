// Package fabricauthority adapts the pinned Fabric peer to procurement authorization reads.
package fabricauthority

import (
	"context"

	"grad/platform/core/domain/procurement"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/fabric"
	preg "grad/protocol/registry"
)

// Registry opens a read session on the deployment's pinned peer.
type Registry struct {
	Instance *fabric.Instance
}

// Read serves the authorization callback using one context and peer connection.
func (r Registry) Read(ctx context.Context, use func(procurement.AuthorityRecords) error) error {
	peer, err := r.Instance.ReadPeer()
	if err != nil {
		return err
	}
	defer peer.Close()
	return use(authorityRecords{ctx: ctx, peer: peer})
}

type authorityRecords struct {
	ctx  context.Context
	peer *fabric.PeerClient
}

func (r authorityRecords) Domain(id string) (preg.Domain, error) {
	return authorityRecord[preg.Domain](r, preg.KeyKindDomain, id)
}

func (r authorityRecords) Certification(id string) (preg.Certification, error) {
	return authorityRecord[preg.Certification](r, preg.KeyKindCertification, id)
}

func (r authorityRecords) Identity(id string) (preg.Identity, error) {
	return authorityRecord[preg.Identity](r, preg.KeyKindIdentity, id)
}

func authorityRecord[T any](r authorityRecords, kind, id string) (T, error) {
	rec, err := fabric.ReadLedgerRecord[T](r.ctx, r.peer, kind, id)
	if fabric.IsMissingRecord(err) {
		err = ledger.ErrRecordNotFound
	}
	return rec, err
}
