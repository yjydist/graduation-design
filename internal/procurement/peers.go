package procurement

import (
	"context"

	"grad/internal/protocol"
)

// assigned reads only this domain's delivered wallet path. Current authorization
// is checked independently by the gateway on each access.
func (d *Domain) assigned(ctx context.Context, actor, task string) (assignedPath, error) {
	profile, ok := d.actorProfileOf(actor)
	if !ok || profile.domain != d.Local.Domain || profile.role != "buyer" || !protocol.ValidRecordID(task) {
		return assignedPath{}, protocol.Reject(protocol.InvalidSchema, actor)
	}
	return loadMaterial[assignedPath](ctx, d.Local.Wallet, "path/"+actor+"/"+task)
}

// installPath rebuilds the chain from the recipient's own committed anchors
// and public tokens. A partial delivery never installs a usable path.
func (d *Domain) installPath(ctx context.Context, actor actorProfile, task, leaf string) error {
	view, err := d.Ledger.Snapshot(ctx, leaf, d.now().Unix())
	if err != nil {
		return err
	}
	if actor.domain != d.Local.Domain || view.Task.ID != task || len(view.Grants) == 0 {
		return protocol.Reject(protocol.PathInvalid, leaf)
	}
	last := view.Grants[len(view.Grants)-1]
	if last.ID != leaf || last.Subject != d.actorDID(actor) {
		return protocol.Reject(protocol.PathInvalid, leaf)
	}
	path := assignedPath{Leaf: leaf, Grants: make([]string, 0, len(view.Grants))}
	for _, grant := range view.Grants {
		material, err := loadMaterial[protocol.GrantInput](ctx, d.Local.Wallet, "grant/"+grant.ID)
		if err != nil {
			return err
		}
		if protocol.DigestBytes([]byte(material.Token)) != grant.Digest {
			return protocol.Reject(protocol.PathInvalid, grant.ID)
		}
		path.Grants = append(path.Grants, material.Token)
	}
	return saveMaterial(ctx, d.Local.Wallet, "path/"+actor.name+"/"+task, path)
}
