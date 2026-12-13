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

	"grad/internal/framework"
	"grad/internal/protocol"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	"github.com/hyperledger/fabric-gateway/pkg/identity"
	commonpb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	gatewaypb "github.com/hyperledger/fabric-protos-go-apiv2/gateway"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var _ framework.Ledger = (*Client)(nil)

type Connection struct {
	PeerMSP       string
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
	peerMSP := cfg.PeerMSP
	if peerMSP == "" {
		peerMSP = cfg.MSP
	}
	return &Client{gw, conn, network, network.GetContract(protocol.Registry), peerMSP}, nil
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
	raw, err := submitWhenDiscoverable(ctx, func() ([]byte, error) {
		return c.contract.SubmitWithContext(ctx, method, options...)
	})
	return raw, registryError(err)
}

// Peer discovery can lag a restart. Only retry failures known to precede submission.
func submitWhenDiscoverable(ctx context.Context, submit func() ([]byte, error)) ([]byte, error) {
	for {
		raw, err := submit()
		var endorsement *client.EndorseError
		if status.Code(err) != codes.FailedPrecondition || !errors.As(err, &endorsement) ||
			!strings.Contains(status.Convert(err).Message(), "no peer combination can satisfy the endorsement policy") {
			return raw, err
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) evaluate(ctx context.Context, method string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := c.contract.EvaluateWithContext(ctx, method,
		client.WithArguments(args...), client.WithEndorsingOrganizations(c.msp))
	return raw, registryError(err)
}

// Height reads the configured peer's committed block count.
func (c *Client) Height(ctx context.Context) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := c.network.GetContract("qscc").EvaluateWithContext(ctx, "GetChainInfo",
		client.WithArguments(protocol.Channel), client.WithEndorsingOrganizations(c.msp))
	if err != nil {
		return 0, err
	}
	var chain commonpb.BlockchainInfo
	if err := proto.Unmarshal(raw, &chain); err != nil {
		return 0, err
	}
	if chain.Height == 0 {
		return 0, fmt.Errorf("empty channel %s", protocol.Channel)
	}
	return chain.Height, nil
}

// OrderingStalled identifies an acknowledged broadcast without a commit, or a Fabric ordering quorum refusal.
func OrderingStalled(err error) bool {
	var pending *client.CommitStatusError
	if errors.As(err, &pending) {
		return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
	}
	var submitted *client.SubmitError
	return errors.As(err, &submitted) && status.Code(err) == codes.Unavailable &&
		status.Convert(err).Message() == "insufficient number of orderers could successfully process transaction to satisfy quorum requirement"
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
	// Gateway messages prefix the chaincode rejection with transport details.
	for len(message) > 0 {
		field, rest, more := strings.Cut(message, " ")
		code := strings.TrimSuffix(field, ":")
		if protocol.IsRejectionCode(code) && (field != code || !more) {
			object, reason, _ := strings.Cut(rest, ": ")
			return &protocol.Error{Code: code, Object: object, Reason: reason}
		}
		message = rest
	}
	return nil
}
