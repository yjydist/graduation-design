// Package fabric connects the registry to native Fabric Gateway APIs.
package fabric

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	"github.com/hyperledger/fabric-gateway/pkg/identity"
	gatewaypb "github.com/hyperledger/fabric-protos-go-apiv2/gateway"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

type Connection struct {
	Endpoint      string
	TLSServerName string
	TLSRoot       string
	MSP           string
	Certificate   string
	PrivateKey    string
}

type Client struct {
	gateway  *client.Gateway
	conn     *grpc.ClientConn
	network  *client.Network
	contract *client.Contract
	msp      string
}

// Open creates a Gateway client with a private TLS connection for the given
// Fabric identity. Evaluate is restricted to the gateway's own organization.
func Open(cfg Connection) (*Client, error) {
	rootPEM, err := os.ReadFile(cfg.TLSRoot)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(rootPEM) {
		return nil, fmt.Errorf("invalid Fabric TLS root")
	}
	certPEM, err := os.ReadFile(cfg.Certificate)
	if err != nil {
		return nil, err
	}
	cert, err := identity.CertificateFromPEM(certPEM)
	if err != nil {
		return nil, err
	}
	who, err := identity.NewX509Identity(cfg.MSP, cert)
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(cfg.PrivateKey)
	if err != nil {
		return nil, err
	}
	key, err := identity.PrivateKeyFromPEM(keyPEM)
	if err != nil {
		return nil, err
	}
	sign, err := identity.NewPrivateKeySign(key)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(cfg.Endpoint,
		grpc.WithTransportCredentials(credentials.NewClientTLSFromCert(roots, cfg.TLSServerName)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 5 * time.Second}))
	if err != nil {
		return nil, err
	}
	gw, err := client.Connect(who, client.WithSign(sign), client.WithClientConnection(conn),
		client.WithEvaluateTimeout(8*time.Second), client.WithEndorseTimeout(10*time.Second),
		client.WithSubmitTimeout(15*time.Second), client.WithCommitStatusTimeout(20*time.Second))
	if err != nil {
		conn.Close()
		return nil, err
	}
	network := gw.GetNetwork(protocol.Channel)
	return &Client{gw, conn, network, network.GetContract(protocol.Registry), cfg.MSP}, nil
}

func (c *Client) Close() error { return errors.Join(c.gateway.Close(), c.conn.Close()) }

// Submit waits for Fabric commit status before returning the chaincode result.
func (c *Client) Submit(ctx context.Context, method string, input any) ([]byte, error) {
	var options []client.ProposalOption
	if input != nil {
		raw, err := protocol.MarshalCanonical(input)
		if err != nil {
			return nil, err
		}
		options = append(options, client.WithBytesArguments(raw))
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := c.contract.SubmitWithContext(ctx, method, options...)
	return raw, registryError(err)
}

func (c *Client) evaluate(ctx context.Context, method string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := c.contract.EvaluateWithContext(ctx, method,
		client.WithArguments(args...), client.WithEndorsingOrganizations(c.msp))
	return raw, registryError(err)
}

func (c *Client) Read(ctx context.Context, key string) ([]byte, error) {
	return c.evaluate(ctx, "Read", key)
}

func (c *Client) Snapshot(ctx context.Context, leaf string, now int64) (protocol.VerifiedChainSnapshot, error) {
	var snapshot protocol.VerifiedChainSnapshot
	raw, err := c.evaluate(ctx, "VerifyChainState", leaf, strconv.FormatInt(now, 10))
	if err != nil {
		return snapshot, err
	}
	err = protocol.Decode(raw, &snapshot)
	return snapshot, err
}

func (c *Client) History(ctx context.Context, key string) ([]protocol.HistoryEntry, error) {
	raw, err := c.evaluate(ctx, "GetHistoryForKey", key)
	if err != nil {
		return nil, err
	}
	var history []protocol.HistoryEntry
	err = protocol.Decode(raw, &history)
	return history, err
}

func (c *Client) events(ctx context.Context, from uint64) (<-chan *client.ChaincodeEvent, error) {
	return c.network.ChaincodeEvents(ctx, protocol.Registry, client.WithStartBlock(from))
}

func registryError(err error) error {
	if err == nil {
		return nil
	}
	for _, detail := range status.Convert(err).Details() {
		if peer, ok := detail.(*gatewaypb.ErrorDetail); ok {
			if rejection := parseRejection(peer.Message); rejection != nil {
				return rejection
			}
		}
	}
	var commit *client.CommitError
	if errors.As(err, &commit) {
		if commit.Code.String() == "MVCC_READ_CONFLICT" {
			return protocol.Reject(protocol.StateConflict, "")
		}
	}
	if rejection := parseRejection(status.Convert(err).Message()); rejection != nil {
		return rejection
	}
	return err
}

func parseRejection(message string) error {
	for _, code := range []string{protocol.InvalidSchema, protocol.Unauthorized, protocol.StateConflict,
		protocol.StateUnavailable, protocol.DomainInactive, protocol.KeyVersionStale, protocol.AncestorInactive,
		protocol.PathInvalid, protocol.DelegationExpansion, protocol.GrantExpired, protocol.IssuerScopeInvalid} {
		// Fabric wraps chaincode errors as endorsement failures. The suffix is
		// the application's public rejection code and optional object ID.
		_, suffix, ok := strings.Cut(message, code)
		if ok && suffix == "" {
			return protocol.Reject(code, "")
		}
		if ok && strings.HasPrefix(suffix, ": ") {
			return protocol.Reject(code, strings.TrimPrefix(suffix, ": "))
		}
	}
	return nil
}

// DiscoveryPending reports a pre-endorsement failure while peers join gossip.
func DiscoveryPending(err error) bool {
	return status.Code(err) == codes.FailedPrecondition &&
		strings.Contains(status.Convert(err).Message(), "endorsement policy")
}
