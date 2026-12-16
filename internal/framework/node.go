package framework

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"grad/internal/protocol"
)

// Capabilities selects the operations provided by a domain at assembly time.
type Capabilities struct {
	TrustRoot       bool
	IssuerDelegator bool
	WalletClient    bool
	AccessGateway   bool
}

// Node holds the capabilities provisioned for one domain. Public grant material
// is checked against its committed anchor before entering the local wallet.
type Node struct {
	Capabilities
	Domain   string
	Wallet   WalletStore
	Registry interface {
		Read(context.Context, string) ([]byte, error)
	}
}

func anchored[T any](ctx context.Context, n *Node, key string) (T, error) {
	return protocol.ReadRecord[T](func(key string) ([]byte, error) { return n.Registry.Read(ctx, key) }, key)
}

func (n *Node) ReceiveGrant(ctx context.Context, input protocol.GrantInput) error {
	id := input.Claims.ID
	if !protocol.ValidRecordID(id) {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	key := "grant/" + id
	grant, err := anchored[protocol.Grant](ctx, n, key)
	if err != nil {
		return err
	}
	incoming, err := protocol.Digest(input.Claims)
	if err != nil {
		return err
	}
	anchored, err := protocol.Digest(grant.GrantClaims)
	if err != nil {
		return err
	}
	if incoming != anchored || protocol.DigestBytes([]byte(input.Token)) != grant.Digest {
		return protocol.Reject(protocol.PathInvalid, id)
	}
	raw, err := protocol.MarshalCanonical(input)
	if err != nil {
		return err
	}
	return n.Wallet.PutMaterial(ctx, key, raw)
}

// PageCursor decodes an inclusive descending cursor. Empty selects the newest page.
func PageCursor(before string) (int64, error) {
	if before == "" {
		return math.MaxInt64, nil
	}
	value, err := strconv.ParseInt(before, 10, 64)
	if err != nil || value < 1 {
		return 0, protocol.Reject(protocol.InvalidSchema, "")
	}
	return value, nil
}

type RegisteredTasks struct {
	Tasks []protocol.Task `json:"tasks"`
	Next  string          `json:"next,omitempty"`
}

// CurrentTasks refreshes a bounded wallet page from the ledger, including cancelled tasks.
func (n *Node) CurrentTasks(ctx context.Context, after string) (RegisteredTasks, error) {
	cursor, err := PageCursor(after)
	if err != nil {
		return RegisteredTasks{}, err
	}
	page, err := n.Wallet.TaskPage(ctx, cursor, 20)
	if err != nil {
		return RegisteredTasks{}, err
	}
	current := RegisteredTasks{Tasks: []protocol.Task{}}
	// Reserve the JSON envelope and a decimal int64 cursor.
	remaining := protocol.MaxJSONBytes - 64
	for _, entry := range page.Tasks {
		task, err := anchored[protocol.Task](ctx, n, "task/"+entry.ID)
		if err != nil {
			return RegisteredTasks{}, err
		}
		raw, err := json.Marshal(task)
		if err != nil {
			return RegisteredTasks{}, err
		}
		if len(raw)+1 > remaining {
			if len(current.Tasks) == 0 {
				return RegisteredTasks{}, protocol.Reject(protocol.InvalidSchema, entry.ID)
			}
			page.Before = entry.Cursor
			break
		}
		remaining -= len(raw) + 1
		current.Tasks = append(current.Tasks, task)
	}
	if page.Before != 0 {
		current.Next = strconv.FormatInt(page.Before, 10)
	}
	return current, nil
}

type GrantPage struct {
	Grants []protocol.Grant `json:"grants"`
	Next   string           `json:"next,omitempty"`
}

// GrantPage bounds both ledger reads and response bytes. The cursor advances
// over missing anchors too, so a temporarily incomplete page cannot stall a scan.
func (n *Node) GrantPage(ctx context.Context, task, after string) (GrantPage, error) {
	const pageSize = 64
	if task != "" && !protocol.ValidRecordID(task) || after != "" && !protocol.ValidRecordID(after) {
		return GrantPage{}, protocol.Reject(protocol.InvalidSchema, "")
	}
	keys, err := n.Wallet.GrantKeys(ctx, task, "", after, pageSize+1)
	if err != nil {
		return GrantPage{}, err
	}
	page := GrantPage{Grants: []protocol.Grant{}}
	// Reserve space for the envelope and a fully JSON-escaped cursor.
	remaining := protocol.MaxJSONBytes - 6*protocol.MaxRecordIDBytes - 64
	for i, key := range keys {
		if i == pageSize {
			break
		}
		grant, err := anchored[protocol.Grant](ctx, n, key)
		if err != nil && protocol.CodeOf(err) != protocol.PathInvalid {
			return GrantPage{}, err
		}
		if err == nil && (task == "" || grant.TaskID == task) {
			raw, err := json.Marshal(grant)
			if err != nil {
				return GrantPage{}, err
			}
			if len(raw)+1 > remaining {
				if i == 0 {
					return GrantPage{}, protocol.Reject(protocol.InvalidSchema, grant.ID)
				}
				break
			}
			remaining -= len(raw) + 1
			page.Grants = append(page.Grants, grant)
		}
		if i+1 < len(keys) {
			page.Next = strings.TrimPrefix(key, "grant/")
		} else {
			page.Next = ""
		}
	}
	return page, nil
}

// PublicMaterial contains the signed public portion of a certification or identity.
type PublicMaterial struct{ Kind, ID, Token string }

// ReceiveIdentityMaterial verifies the ledger anchor before storing the public token.
func (n *Node) ReceiveIdentityMaterial(ctx context.Context, m PublicMaterial) error {
	if !protocol.ValidRecordID(m.ID) {
		return protocol.Reject(protocol.InvalidSchema, m.ID)
	}
	switch m.Kind {
	case "certification":
		cert, err := anchored[protocol.Certification](ctx, n, "certification/"+m.ID)
		if err != nil {
			return err
		}
		if cert.Digest != protocol.DigestBytes([]byte(m.Token)) {
			return protocol.Reject(protocol.Unauthorized, m.ID)
		}
	case "presentation":
		cred, err := anchored[protocol.Credential](ctx, n, "credential/"+m.ID)
		if err != nil {
			return err
		}
		if cred.Digest != protocol.DigestBytes([]byte(protocol.IssuerJWT(m.Token))) {
			return protocol.Reject(protocol.Unauthorized, m.ID)
		}
		issuer, err := anchored[protocol.Identity](ctx, n, "identity/"+cred.Issuer)
		if err != nil {
			return err
		}
		pub, err := protocol.ParsePublicKey(issuer.PublicKey)
		if err != nil {
			return err
		}
		scope := protocol.IssuerScope{Issuer: issuer.DID, KeyVersion: issuer.KeyVersion, Claims: []string{"domain", "role"}}
		presentation, err := protocol.VerifyIdentity(m.Token, issuer.ApplicationKey, pub, scope, nil)
		if err != nil {
			return err
		}
		if presentation.Claims.ID != m.ID || presentation.BindingJWT != "" {
			return protocol.Reject(protocol.Unauthorized, m.ID)
		}
	default:
		return protocol.Reject(protocol.InvalidSchema, m.Kind)
	}
	raw, err := protocol.MarshalCanonical(m.Token)
	if err != nil {
		return err
	}
	return n.Wallet.PutMaterial(ctx, m.Kind+"/"+m.ID, raw)
}
