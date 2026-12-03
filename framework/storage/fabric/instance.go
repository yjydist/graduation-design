// Package fabric implements the Hyperledger Fabric runtime client: peer gRPC/Gateway
// connections, block parsing and Deliver streaming, fixed-height PostgreSQL state views,
// monotonic liveness probes, and durable original-txID operation journaling.
package fabric

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	"github.com/hyperledger/fabric-gateway/pkg/identity"
	cb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	gw "github.com/hyperledger/fabric-protos-go-apiv2/gateway"
	msp "github.com/hyperledger/fabric-protos-go-apiv2/msp"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
	lb "github.com/hyperledger/fabric-protos-go-apiv2/peer/lifecycle"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/proto"

	"grad/framework/ledger"
	"grad/protocol/registry"
)

const (
	// RegistryVersion is the pinned Fabric lifecycle version of the registry chaincode.
	RegistryVersion = "1.0"
	// RegistrySequence is the pinned Fabric lifecycle sequence of the registry chaincode.
	RegistrySequence = 1
	// SignaturePolicy is the canonical 2-of-3 endorsement policy for the registry chaincode.
	SignaturePolicy = "OutOf(2,'AMsp.peer','BMsp.peer','CMsp.peer')"
)

// RoleSpec identifies a Fabric MSP user enrollment (<User>@<Org>.local under peerOrganizations/<Org>.local).
type RoleSpec struct {
	Org  string `json:"org"`
	User string `json:"user"`
}

// InstanceOption customizes an Instance loaded by OpenInstance.
type InstanceOption func(*Instance)

// WithRoles merges named role bindings into the Instance's role table.
func WithRoles(roles map[string]RoleSpec) InstanceOption {
	return func(i *Instance) {
		if i.roles == nil {
			i.roles = make(map[string]RoleSpec, len(roles))
		}
		for k, v := range roles {
			i.roles[k] = v
		}
	}
}

// WithReadRole sets the default peer organization and role used by ReadPeer.
func WithReadRole(org, role string) InstanceOption {
	return func(i *Instance) {
		if org != "" {
			i.clientOrg = strings.ToLower(org)
		}
		if role != "" {
			i.readRole = role
		}
	}
}

// Instance represents a local isolated Fabric network directory and its runtime peer configuration.
type Instance struct {
	dir        string
	env        map[string]string
	roles      map[string]RoleSpec
	clientOrg  string
	clientAddr string
	readRole   string
}

// Deployment captures the immutable, verified Fabric channel, chaincode definition,
// and bootstrap anchors bound to a single deploymentId.
type Deployment struct {
	registry.DeploymentFields
	DeploymentID     string             `json:"deploymentId"`
	ConfigDigest     string             `json:"channelConfigSha256"`
	BootstrapDigest  string             `json:"bootstrapSha256"`
	BuildDigest      string             `json:"chaincodeBuildSha256"`
	SourceDigest     string             `json:"chaincodeSourceSha256"`
	PackageIDs       map[string]string  `json:"packageIds"`
	DefinitionDigest string             `json:"definitionSha256"`
	DefinitionBlock  Point              `json:"definitionBlock"`
	DefinitionTxID   string             `json:"definitionTxId"`
	InitBlock        Point              `json:"initializationBlock"`
	Bootstrap        registry.Bootstrap `json:"bootstrap"`
}

// PeerClient wraps an authenticated gRPC connection and Fabric Gateway client pinned to one peer.
// Underlying Fabric SDK and gRPC types are encapsulated and never exposed in exported signatures.
type PeerClient struct {
	name    string
	channel string
	conn    *grpc.ClientConn
	gateway *client.Gateway
	signer  identity.Sign
	role    registry.Management
}

// PeerResponseError records a non-200 chaincode endorsement response from a direct peer call.
type PeerResponseError struct {
	Status  int32
	Message string
}

func (e *PeerResponseError) Error() string {
	return fmt.Sprintf("peer response %d: %s", e.Status, e.Message)
}

// IsMissingRecord reports whether err is a canonical MISSING_DEPENDENCY response from the registry chaincode.
func IsMissingRecord(err error) bool {
	var response *PeerResponseError
	return errors.As(err, &response) && response.Status == 500 && response.Message == registry.ErrCodeMissingDependency
}

// OpenInstance loads a Fabric instance directory containing network.env and optional roles.json.
// Named roles may be supplied via roles.json or WithRoles; explicit "<org>:<user>" role specs
// (e.g. "c:User8") are always supported without a pre-populated role table.
func OpenInstance(dir string, opts ...InstanceOption) (*Instance, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(abs, "network.env"))
	if err != nil && errors.Is(err, os.ErrNotExist) && !filepath.IsAbs(dir) {
		if root, rErr := FindRepoRoot(); rErr == nil {
			cand := filepath.Join(root, dir)
			if cb, cErr := os.ReadFile(filepath.Join(cand, "network.env")); cErr == nil {
				abs, b, err = cand, cb, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	inst := &Instance{
		dir:       abs,
		env:       map[string]string{},
		roles:     map[string]RoleSpec{},
		clientOrg: "c",
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid network setting %q", line)
		}
		inst.env[key] = value
	}
	rolesPath := filepath.Join(abs, "roles.json")
	if rb, rErr := os.ReadFile(rolesPath); rErr == nil {
		var fileRoles map[string]RoleSpec
		if err := json.Unmarshal(rb, &fileRoles); err != nil {
			return nil, fmt.Errorf("decode %s: %w", rolesPath, err)
		}
		for k, v := range fileRoles {
			inst.roles[k] = v
		}
	} else if !errors.Is(rErr, os.ErrNotExist) {
		return nil, rErr
	}
	for _, opt := range opts {
		if opt != nil {
			opt(inst)
		}
	}
	if inst.readRole == "" {
		if _, ok := inst.roles["read"]; ok {
			inst.readRole = "read"
		} else {
			inst.readRole = "c:User8"
		}
	}
	return inst, nil
}

// WithRoles returns a shallow copy of i with additional named role bindings merged in.
func (i *Instance) WithRoles(roles map[string]RoleSpec) *Instance {
	cp := *i
	cp.roles = make(map[string]RoleSpec, len(i.roles)+len(roles))
	for k, v := range i.roles {
		cp.roles[k] = v
	}
	for k, v := range roles {
		cp.roles[k] = v
	}
	return &cp
}

func (i *Instance) resolveRoleSpec(role string) (RoleSpec, bool) {
	if i != nil {
		if spec, ok := i.roles[role]; ok && validRoleSpec(spec) {
			return spec, true
		}
	}
	org, user, ok := strings.Cut(role, ":")
	if ok {
		spec := RoleSpec{Org: strings.ToLower(strings.TrimSpace(org)), User: strings.TrimSpace(user)}
		if validRoleSpec(spec) {
			return spec, true
		}
	}
	return RoleSpec{}, false
}

func validRoleSpec(spec RoleSpec) bool {
	if spec.Org == "" || spec.User == "" {
		return false
	}
	if strings.ContainsAny(spec.Org, "/\\.:") || strings.ContainsAny(spec.User, "/\\:") || strings.Contains(spec.User, "..") {
		return false
	}
	return true
}

// ForDomain returns an instance client configured to use only the domain's peer
// and a local enrollment for ledger reads.
func (i *Instance) ForDomain(domain, readRole, address string) (*Instance, error) {
	org := strings.ToLower(domain)
	role, ok := i.resolveRoleSpec(readRole)
	if !ok || role.Org != org {
		return nil, fmt.Errorf("invalid local Fabric reader for domain %q", domain)
	}
	if address != "" {
		host, port, err := net.SplitHostPort(address)
		n, portErr := strconv.Atoi(port)
		if err != nil || portErr != nil || host == "" || n < 1 || n > 65535 {
			return nil, fmt.Errorf("invalid local peer address")
		}
	}
	cp := *i
	cp.clientOrg, cp.clientAddr, cp.readRole = org, address, readRole
	return &cp, nil
}

// ReadPeer connects with the enrollment configured for committed registry reads.
func (i *Instance) ReadPeer() (*PeerClient, error) {
	return i.Peer(i.clientOrg, i.readRole)
}

// Dir returns the absolute path of the Fabric instance directory.
func (i *Instance) Dir() string { return i.dir }

// ChannelID returns the channel selected by this instance's generated settings.
func (i *Instance) ChannelID() string {
	if i != nil && i.env["FABRIC_CHANNEL"] != "" {
		return i.env["FABRIC_CHANNEL"]
	}
	return registry.DefaultChannel
}

// Env returns a setting loaded from network.env.
func (i *Instance) Env(key string) string { return i.env[key] }

// EnvMap returns a copy of all network.env settings.
func (i *Instance) EnvMap() map[string]string {
	out := make(map[string]string, len(i.env))
	for k, v := range i.env {
		out[k] = v
	}
	return out
}

// OrgDir returns the MSP/TLS crypto root directory for peer organization org.
func (i *Instance) OrgDir(org string) string {
	return filepath.Join(i.dir, "crypto", "peerOrganizations", org+".local")
}

// PeerTLS returns the TLS root CA path for peer-<org>.
func (i *Instance) PeerTLS(org string) string {
	return filepath.Join(i.OrgDir(org), "peers", "peer-"+org+"."+org+".local", "tls", "ca.crt")
}

// RegistryPath joins parts under <instance>/registry.
func (i *Instance) RegistryPath(parts ...string) string {
	return filepath.Join(append([]string{i.dir, "registry"}, parts...)...)
}

// PrivatePath joins parts under <instance>/private.
func (i *Instance) PrivatePath(parts ...string) string {
	return filepath.Join(append([]string{i.dir, "private"}, parts...)...)
}

// Port resolves a local 127.0.0.1:<port> endpoint from network.env.
func (i *Instance) Port(name string) (string, error) {
	v := i.env[name]
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid port %s", name)
	}
	return net.JoinHostPort("127.0.0.1", v), nil
}

// Database opens and pings the instance's PostgreSQL view/journal pool.
func (i *Instance) Database(ctx context.Context) (*pgxpool.Pool, error) {
	host, err := i.Port("FABRIC_DB")
	if err != nil {
		return nil, err
	}
	pw, err := os.ReadFile(filepath.Join(i.dir, "view-password"))
	if err != nil {
		return nil, err
	}
	dsn := url.URL{
		Scheme:   "postgres",
		Host:     host,
		User:     url.UserPassword("view", strings.TrimSpace(string(pw))),
		Path:     "/fabric",
		RawQuery: "sslmode=disable",
	}
	cfg, err := pgxpool.ParseConfig(dsn.String())
	if err != nil {
		return nil, errors.New("invalid local view database configuration")
	}
	cfg.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func (i *Instance) loadX509Role(role string) (*identity.X509Identity, registry.Management, string, error) {
	r, ok := i.resolveRoleSpec(role)
	if !ok {
		return nil, registry.Management{}, "", fmt.Errorf("unknown client role %q", role)
	}
	user := r.User + "@" + r.Org + ".local"
	mspDir := filepath.Join(i.OrgDir(r.Org), "users", user, "msp")
	certPEM, err := os.ReadFile(filepath.Join(mspDir, "signcerts", user+"-cert.pem"))
	if err != nil {
		return nil, registry.Management{}, "", err
	}
	cert, err := identity.CertificateFromPEM(certPEM)
	if err != nil {
		return nil, registry.Management{}, "", err
	}
	mspID := strings.ToUpper(r.Org) + "Msp"
	id, err := identity.NewX509Identity(mspID, cert)
	return id, registry.Management{MSPID: mspID, CertificateSHA256: registry.Digest(cert.Raw)}, mspDir, err
}

// Role loads the canonical Management binding and MSP directory for role without exposing SDK identity types.
func (i *Instance) Role(role string) (registry.Management, string, error) {
	_, binding, mspDir, err := i.loadX509Role(role)
	return binding, mspDir, err
}

// Roles returns all named roles configured on this Instance in sorted order.
func (i *Instance) Roles() []string {
	if i == nil {
		return nil
	}
	out := make([]string, 0, len(i.roles))
	for k := range i.roles {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// RoleForManagement resolves a Management identity (mspId + SHA-256 DER fingerprint) back to its local Fabric role name.
func (i *Instance) RoleForManagement(m registry.Management) (string, bool) {
	for _, role := range i.Roles() {
		binding, _, err := i.Role(role)
		if err == nil && binding == m {
			return role, true
		}
	}
	return "", false
}

// Peer connects a pinned gRPC + Fabric Gateway client to peer-<org> authenticated as role.
func (i *Instance) Peer(org, role string) (*PeerClient, error) {
	address := i.clientAddr
	if org != i.clientOrg || address == "" {
		var err error
		address, err = i.Port("FABRIC_PEER_" + strings.ToUpper(org))
		if err != nil {
			return nil, err
		}
	}
	id, binding, mspDir, err := i.loadX509Role(role)
	if err != nil {
		return nil, err
	}
	keys, err := filepath.Glob(filepath.Join(mspDir, "keystore", "*"))
	if err != nil || len(keys) != 1 {
		return nil, fmt.Errorf("expected one enrollment signing key for %s", role)
	}
	b, err := os.ReadFile(keys[0])
	if err != nil {
		return nil, err
	}
	key, err := identity.PrivateKeyFromPEM(b)
	if err != nil {
		return nil, err
	}
	sign, err := identity.NewPrivateKeySign(key)
	if err != nil {
		return nil, err
	}
	peerName := "peer-" + org
	conn, err := dialTLS(address, peerName, i.PeerTLS(org))
	if err != nil {
		return nil, err
	}
	g, err := client.Connect(
		id,
		client.WithSign(sign),
		client.WithClientConnection(conn),
		client.WithEndorseTimeout(6*time.Second),
		client.WithEvaluateTimeout(3*time.Second),
		client.WithSubmitTimeout(4*time.Second),
		client.WithCommitStatusTimeout(4*time.Second),
	)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &PeerClient{name: peerName, channel: i.ChannelID(), conn: conn, gateway: g, signer: sign, role: binding}, nil
}

func dialTLS(address, serverName, rootPath string, options ...grpc.DialOption) (*grpc.ClientConn, error) {
	ca, err := os.ReadFile(rootPath)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("invalid TLS root: %s", rootPath)
	}
	creds := credentials.NewTLS(&tls.Config{RootCAs: roots, ServerName: serverName, MinVersion: tls.VersionTLS12})
	options = append(options, grpc.WithTransportCredentials(creds), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(16<<20)))
	return grpc.NewClient(address, options...)
}

// Close closes the underlying Gateway and gRPC connection.
func (p *PeerClient) Close() {
	if p == nil {
		return
	}
	if p.gateway != nil {
		p.gateway.Close()
	}
	if p.conn != nil {
		p.conn.Close()
	}
}

// Role returns the Management identity bound to this PeerClient.
func (p *PeerClient) Role() registry.Management { return p.role }

func (p *PeerClient) contract(name string) *client.Contract {
	return p.gateway.GetNetwork(p.channel).GetContract(name)
}

// Direct invokes the pinned Peer Endorser endpoint directly without Gateway peer selection.
func (p *PeerClient) Direct(ctx context.Context, chaincode, method string, args ...string) ([]byte, error) {
	proposal, err := p.contract(chaincode).NewProposal(method, client.WithArguments(args...))
	if err != nil {
		return nil, err
	}
	b, err := proposal.Bytes()
	if err != nil {
		return nil, err
	}
	wire := &gw.ProposedTransaction{}
	if err := proto.Unmarshal(b, wire); err != nil {
		return nil, err
	}
	wire.Proposal.Signature, err = p.signer(proposal.Digest())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	res, err := pb.NewEndorserClient(p.conn).ProcessProposal(ctx, wire.Proposal)
	if err != nil {
		return nil, err
	}
	response := res.GetResponse()
	if response.GetStatus() != 200 {
		return nil, &PeerResponseError{Status: response.GetStatus(), Message: response.GetMessage()}
	}
	return response.GetPayload(), nil
}

// ProbeEndorsement verifies that the registry chaincode can collect endorsements for a Probe proposal.
func (p *PeerClient) ProbeEndorsement(ctx context.Context) error {
	proposal, _, err := p.proposal("Probe", nil, nil)
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, err = proposal.EndorseWithContext(c)
	return err
}

func (p *PeerClient) definition(ctx context.Context) (*lb.QueryChaincodeDefinitionResult, error) {
	b, err := proto.Marshal(&lb.QueryChaincodeDefinitionArgs{Name: registry.Registry})
	if err != nil {
		return nil, err
	}
	data, err := p.Direct(ctx, "_lifecycle", "QueryChaincodeDefinition", string(b))
	if err != nil {
		return nil, err
	}
	definition, err := decodeProto(data, &lb.QueryChaincodeDefinitionResult{})
	if err != nil {
		return nil, fmt.Errorf("%w: invalid committed registry definition: %w", ledger.ErrDeploymentMismatch, err)
	}
	return definition, nil
}

// CommittedDefinition queries _lifecycle on the pinned peer, validates the registry chaincode
// definition policy, and returns its canonical digest and JSON representation.
func (p *PeerClient) CommittedDefinition(ctx context.Context) (string, []byte, error) {
	def, err := p.definition(ctx)
	if err != nil {
		return "", nil, err
	}
	h, err := definitionHash(def)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", ledger.ErrDeploymentMismatch, err)
	}
	raw, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		return "", nil, err
	}
	return h, append(raw, '\n'), nil
}

// RequireEmptyBootstrap confirms that the ledger bootstrap key has not been written yet.
func (p *PeerClient) RequireEmptyBootstrap(ctx context.Context) error {
	_, err := p.Direct(ctx, registry.Registry, "Read", registry.BootstrapKey)
	if IsMissingRecord(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot verify registry root is empty: %w", err)
	}
	return fmt.Errorf("registry root is already initialized")
}

// ReadLedgerRecord queries a single JSON ledger record directly from the pinned peer.
func ReadLedgerRecord[T any](ctx context.Context, p *PeerClient, kind, id string) (T, error) {
	var v T
	b, err := p.Direct(ctx, registry.Registry, "Read", registry.Key(kind, id))
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	return v, err
}

// AwaitEndorsers waits for committed to be observed identically across all three endorsing peers (a, b, c).
func (i *Instance) AwaitEndorsers(ctx context.Context, committed Outcome) error {
	for _, org := range []string{"a", "b", "c"} {
		p, err := i.Peer(org, i.readRole)
		if err != nil {
			return err
		}
		err = Poll(ctx, 8*time.Second, func() (bool, error) {
			b, err := p.GetBlock(ctx, committed.Number)
			if err != nil {
				return false, nil
			}
			if b.Hash != committed.Hash || committed.Index < 0 || committed.Index >= len(b.Transactions) ||
				b.Transactions[committed.Index].ValidationCode != committed.Code {
				return false, fmt.Errorf("Peer %s has a conflicting dependency at block %d", org, committed.Number)
			}
			return true, nil
		})
		p.Close()
		if err != nil {
			return fmt.Errorf("wait for dependency at Peer %s: %w", org, err)
		}
	}
	return nil
}

// Poll invokes f periodically until it returns true, returns an error, or d/ctx expires.
func Poll(ctx context.Context, d time.Duration, f func() (bool, error)) error {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for c.Err() == nil {
		ok, err := f()
		if err != nil || ok {
			return err
		}
		select {
		case <-c.Done():
		case <-time.After(80 * time.Millisecond):
		}
	}
	return c.Err()
}

// LoadDeployment reads and validates the instance's persisted deployment.json manifest.
func (i *Instance) LoadDeployment() (*Deployment, error) {
	raw, err := os.ReadFile(i.RegistryPath("deployment.json"))
	if err != nil {
		return nil, err
	}
	var d Deployment
	if err := registry.DecodeStrictJSONWithOptions(raw, &d, registry.StrictJSONOptions{AllowOmittedFields: true}); err != nil {
		return nil, err
	}
	if !d.Bootstrap.Valid() || d.ChannelID != i.ChannelID() || d.DeploymentID != d.DeploymentFields.DeploymentID() || d.Bootstrap.DeploymentFields != d.DeploymentFields ||
		len(d.PackageIDs) != 3 || !registry.IsDigest(d.ConfigDigest) || !registry.IsDigest(d.DefinitionDigest) ||
		!registry.IsDigest(d.BootstrapDigest) || !registry.IsDigest(d.DefinitionBlock.Hash) || !registry.IsDigest(d.InitBlock.Hash) ||
		d.DefinitionBlock.Number >= d.InitBlock.Number || !registry.IsDigest(d.DefinitionTxID) {
		return nil, fmt.Errorf("%w: malformed trusted deployment", ledger.ErrDeploymentMismatch)
	}
	for _, org := range []string{"a", "b", "c"} {
		label, sum, ok := strings.Cut(d.PackageIDs[org], ":")
		if !ok || label == "" || !registry.IsDigest(sum) {
			return nil, fmt.Errorf("%w: missing package ID for %s", ledger.ErrDeploymentMismatch, org)
		}
	}
	return &d, nil
}

// ValidatePeer verifies that peer serves the exact genesis, channel config, chaincode definition,
// and immutable bootstrap record pinned in d.
func (d *Deployment) ValidatePeer(ctx context.Context, peer *PeerClient) error {
	if !d.Bootstrap.Valid() || peer.channel != d.ChannelID || d.DeploymentFields.DeploymentID() != d.DeploymentID || d.Bootstrap.DeploymentFields != d.DeploymentFields {
		return fmt.Errorf("%w: trusted deployment fields are inconsistent", ledger.ErrDeploymentMismatch)
	}
	genesis, err := peer.GetBlock(ctx, 0)
	if errors.Is(err, ErrInvalidPeerBlock) {
		return fmt.Errorf("%w: Peer genesis: %w", ledger.ErrDeploymentMismatch, err)
	}
	if err != nil {
		return fmt.Errorf("read Peer genesis: %w", err)
	}
	if genesis.Hash != d.GenesisHash || genesis.ConfigDigest != d.ConfigDigest {
		return fmt.Errorf("%w: genesis/config does not match the trusted channel", ledger.ErrDeploymentMismatch)
	}
	cfg, err := peer.Direct(ctx, "cscc", "GetConfigBlock", peer.channel)
	if err != nil {
		return fmt.Errorf("read active channel configuration: %w", err)
	}
	latestConfig, err := DecodeBlock(cfg)
	if err != nil {
		return fmt.Errorf("%w: invalid active channel configuration: %w", ledger.ErrDeploymentMismatch, err)
	}
	if latestConfig.ChannelID != d.ChannelID || latestConfig.ConfigDigest != d.ConfigDigest {
		return fmt.Errorf("%w: active channel configuration changed", ledger.ErrDeploymentMismatch)
	}
	def, err := peer.definition(ctx)
	if err != nil {
		return fmt.Errorf("read committed registry definition: %w", err)
	}
	h, err := definitionHash(def)
	if err != nil {
		return fmt.Errorf("%w: invalid committed registry definition: %w", ledger.ErrDeploymentMismatch, err)
	}
	if h != d.DefinitionDigest {
		return fmt.Errorf("%w: committed registry definition changed", ledger.ErrDeploymentMismatch)
	}
	boot, err := peer.Direct(ctx, registry.Registry, "Read", registry.BootstrapKey)
	if IsMissingRecord(err) {
		return fmt.Errorf("%w: committed bootstrap record is missing", ledger.ErrDeploymentMismatch)
	}
	if err != nil {
		return fmt.Errorf("read committed bootstrap record: %w", err)
	}
	var b registry.Bootstrap
	if err := json.Unmarshal(boot, &b); err != nil {
		return fmt.Errorf("%w: invalid committed bootstrap record: %w", ledger.ErrDeploymentMismatch, err)
	}
	if !reflect.DeepEqual(b, d.Bootstrap) || registry.Digest(boot) != d.BootstrapDigest {
		return fmt.Errorf("%w: immutable root, instance or qualification mismatch", ledger.ErrDeploymentMismatch)
	}
	for _, expected := range d.Bootstrap.AuthModeRules {
		mode, err := ReadLedgerRecord[registry.AuthModeRule](ctx, peer, registry.KeyKindMode, expected.ModeID)
		if IsMissingRecord(err) || (err == nil && !reflect.DeepEqual(mode, expected)) {
			return fmt.Errorf("%w: approved mode %q missing or changed", ledger.ErrDeploymentMismatch, expected.ModeID)
		}
		if err != nil {
			return fmt.Errorf("read approved mode %q: %w", expected.ModeID, err)
		}
	}
	return nil
}

func definitionHash(d *lb.QueryChaincodeDefinitionResult) (string, error) {
	if d.Sequence != RegistrySequence || d.Version != RegistryVersion || d.EndorsementPlugin != "escc" ||
		d.ValidationPlugin != "vscc" || d.InitRequired || len(d.GetCollections().GetConfig()) != 0 {
		return "", fmt.Errorf("unexpected chaincode definition")
	}
	policy, err := decodeProto(d.ValidationParameter, &pb.ApplicationPolicy{})
	if err != nil {
		return "", err
	}
	sig := policy.GetSignaturePolicy()
	n := sig.GetRule().GetNOutOf()
	if n.GetN() != 2 || len(n.GetRules()) != 3 || len(sig.GetIdentities()) != 3 {
		return "", fmt.Errorf("unexpected chaincode endorsement threshold")
	}
	members := make([]string, 0, 3)
	for _, r := range n.Rules {
		idx, ok := r.Type.(*cb.SignaturePolicy_SignedBy)
		if !ok || idx.SignedBy < 0 || int(idx.SignedBy) >= len(sig.Identities) {
			return "", fmt.Errorf("unexpected endorsement policy principal")
		}
		principal := sig.Identities[idx.SignedBy]
		role, err := decodeProto(principal.Principal, &msp.MSPRole{})
		if err != nil || principal.PrincipalClassification != msp.MSPPrincipal_ROLE || role.Role != msp.MSPRole_PEER {
			return "", fmt.Errorf("unexpected endorsement identity: %v", err)
		}
		members = append(members, role.MspIdentifier)
	}
	slices.Sort(members)
	if !slices.Equal(members, []string{"AMsp", "BMsp", "CMsp"}) {
		return "", fmt.Errorf("unexpected endorsement organizations %v", members)
	}
	canonical := proto.CloneOf(d)
	canonical.Approvals = nil
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(canonical)
	if err != nil {
		return "", err
	}
	return registry.Digest(raw), nil
}

// FindRepoRoot locates the graduation-design repository root containing chaincode/go.mod and protocol/registry.
func FindRepoRoot() (string, error) {
	isRoot := func(dir string) bool {
		if _, err := os.Stat(filepath.Join(dir, "chaincode", "go.mod")); err != nil {
			return false
		}
		if _, err := os.Stat(filepath.Join(dir, "protocol", "registry", "types.go")); err != nil {
			return false
		}
		return true
	}
	walkUp := func(start string) (string, bool) {
		cur, err := filepath.Abs(start)
		if err != nil {
			return "", false
		}
		for {
			if isRoot(cur) {
				return cur, true
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				return "", false
			}
			cur = parent
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if root, ok := walkUp(wd); ok {
			return root, nil
		}
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		if root, ok := walkUp(filepath.Dir(file)); ok {
			return root, nil
		}
	}
	return "", fmt.Errorf("cannot locate repository root containing chaincode/go.mod and protocol/registry")
}
