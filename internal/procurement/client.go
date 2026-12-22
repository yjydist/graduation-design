package procurement

import (
	"context"
	"errors"
	"strconv"
	"time"

	"grad/internal/protocol"
)

type Access interface {
	Challenge(context.Context, protocol.ChallengeRequest) (protocol.Challenge, error)
	Execute(context.Context, protocol.AccessEvidence) (Execution, error)
}

// Topology describes public participants and DID addresses. Domains do not
// receive references to one another's wallets or signing clients.
type Topology struct {
	Roster
	Ports map[string]int
}

// Client coordinates the procurement use cases. Only the assembly supplies
// domain handles. The access gateway can be replaced for paired measurements.
type Client struct {
	Topology
	nodes  map[string]*Domain
	Access Access
}

func NewClient(nodes map[string]*Domain, access Access) *Client {
	return &Client{Topology: nodes["C"].Topology, nodes: nodes, Access: access}
}

type actorProfile struct {
	name   string
	domain string
	role   string
}

// Roster selects the participants provisioned for one allocation. Only tests
// and experiments comparing two independent buyers add a second wallet.
type Roster uint8

const (
	SingleBuyer Roster = 1
	TwoBuyers   Roster = 2
)

func (r Roster) profiles() []actorProfile {
	actors := []actorProfile{
		{"T", "T", "root"}, {"IA", "A", "issuer"}, {"IB", "B", "issuer"}, {"IC", "C", "issuer"},
		{"A0", "A", "owner"}, {"A1", "A", "delegate"}, {"B0", "B", "broker"},
		{"B1", "B", "buyer"}, {"C0", "C", "owner"},
	}
	if r == TwoBuyers {
		actors = append(actors, actorProfile{"B2", "B", "buyer"})
	}
	return actors
}

func (r Roster) actorProfileOf(name string) (actorProfile, bool) {
	for _, profile := range r.profiles() {
		if profile.name == name {
			return profile, true
		}
	}
	return actorProfile{}, false
}

// Actors lists the identities a domain needs, including its issuer.
func (r Roster) Actors(domain string) []string {
	var names []string
	for _, actor := range r.profiles() {
		if actor.domain == domain {
			names = append(names, actor.name)
		}
	}
	return names
}

const (
	Catalog       = "urn:grad:resource:procurement:catalog"
	PurchaseScope = "procurement"
)

type WalletView struct {
	Actor string `json:"actor"`
	DID   string `json:"did"`
	Role  string `json:"role"`
}

func (c Topology) actorDID(profile actorProfile) string {
	did := c.did(profile.domain)
	if profile.role != "issuer" && profile.role != "root" {
		did += ":subjects:" + profile.name
	}
	return did
}

func (c Topology) did(domain string) string {
	return "did:web:127.0.0.1%3A" + strconv.Itoa(c.Ports[domain])
}

func (c Topology) WalletView(ctx context.Context, name string) (WalletView, error) {
	profile, ok := c.actorProfileOf(name)
	if !ok {
		return WalletView{}, protocol.Reject(protocol.InvalidSchema, name)
	}
	return WalletView{Actor: name, DID: c.actorDID(profile), Role: profile.role}, nil
}

func missingAnchor(err error, key string) bool {
	var missing *protocol.Error
	return errors.As(err, &missing) && missing.Code == protocol.PathInvalid && missing.Object == key
}

// A receiving peer may lag the submitting gateway. Retry only a missing
// committed anchor, never an unrelated lookup or an uncertain submission.
func waitForAnchor(ctx context.Context, key string, check func() error) error {
	for delay := 50 * time.Millisecond; ; delay *= 2 {
		err := check()
		if delay > 400*time.Millisecond || !missingAnchor(err, key) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func distribute(ctx context.Context, key string, deliver func(string) error) error {
	for _, domain := range []string{"A", "B", "C"} {
		if err := waitForAnchor(ctx, key, func() error { return deliver(domain) }); err != nil {
			return err
		}
	}
	return nil
}
