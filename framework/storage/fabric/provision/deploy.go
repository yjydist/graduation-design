// Package provision manages private deployment materials and the Fabric
// chaincode lifecycle. Runtime registry clients do not require this package.
package provision

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/postgres"
	"grad/protocol/registry"
)

// DeployOptions configures the approved initialization manifest and the local
// build. The first deployment needs explicit task creators and resource owner.
// Empty mode rules select the standard modes with the "delegation" scope.
type DeployOptions struct {
	RetryInit     bool                    `json:"-"`
	TargetArch    string                  `json:"-"`
	Initializer   string                  `json:"initializer,omitempty"`
	Root          string                  `json:"root,omitempty"`
	RootDID       string                  `json:"rootDid,omitempty"`
	TaskCreators  []TaskCreatorEnrollment `json:"taskCreators,omitempty"`
	AuthModeRules []registry.AuthModeRule `json:"authModeRules,omitempty"`
	ResourceOwner string                  `json:"resourceOwner,omitempty"`
	ResourceRole  string                  `json:"resourceRole,omitempty"`
	ProbeOneRole  string                  `json:"probeOneRole,omitempty"`
	ProbeTwoRole  string                  `json:"probeTwoRole,omitempty"`
}

// TaskCreatorEnrollment names the initial Fabric enrollment of a task creator.
type TaskCreatorEnrollment struct {
	Domain  string `json:"domainId"`
	Subject string `json:"subjectId"`
	Role    string `json:"role"`
}

func (o DeployOptions) withDefaults() DeployOptions {
	if o.Initializer == "" {
		o.Initializer = "a:User1"
	}
	if o.Root == "" {
		o.Root = "t:User1"
	}
	if o.AuthModeRules == nil {
		o.AuthModeRules = registry.StandardAuthModeRules("delegation")
	}
	if o.RootDID == "" {
		o.RootDID = "did:web:t.local"
	}
	if o.ResourceRole == "" {
		o.ResourceRole = "c:User5"
	}
	if o.ProbeOneRole == "" {
		o.ProbeOneRole = "c:User6"
	}
	if o.ProbeTwoRole == "" {
		o.ProbeTwoRole = "c:User7"
	}
	return o
}

// ResolveTargetArch resolves the Linux GOARCH for compiling the CCaaS chaincode binary.
// Precedence: explicit argument > CHAINCODE_GOARCH environment variable > runtime.GOARCH.
func ResolveTargetArch(explicit string) (string, error) {
	arch := strings.TrimSpace(explicit)
	if arch == "" {
		arch = strings.TrimSpace(os.Getenv("CHAINCODE_GOARCH"))
	}
	if arch == "" {
		arch = runtime.GOARCH
	}
	if arch == "" {
		return "", fmt.Errorf("empty target GOARCH")
	}
	for i := 0; i < len(arch); i++ {
		c := arch[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return "", fmt.Errorf("invalid target GOARCH %q", arch)
		}
	}
	return arch, nil
}

type registryApproval struct {
	DeploymentID    string                `json:"deploymentId"`
	BootstrapDigest string                `json:"bootstrapSha256"`
	BuildDigest     string                `json:"buildSha256"`
	SourceDigest    string                `json:"sourceSha256"`
	Initializer     registry.Management   `json:"initializer"`
	Probes          []registry.Management `json:"probes"`
}

// RunNetwork executes infra/fabric/network.sh from the repository root with FABRIC_INSTANCE bound.
func RunNetwork(ctx context.Context, inst *fabric.Instance, args ...string) ([]byte, error) {
	root, err := fabric.FindRepoRoot()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "FABRIC_INSTANCE="+inst.Dir())
	b, err := cmd.CombinedOutput()
	if err != nil {
		return b, fmt.Errorf("network %s: %w: %s", args[0], err, b)
	}
	return b, nil
}

// Deploy provisions, approves, commits, initializes, and validates the Fabric registry chaincode
// for inst. If already deployed, it refreshes the chaincode binary if source files changed
// and re-validates the pinned peer. Production Deploy performs only the approved initialization
// transaction (negative initialization rejection checks live in fabric_live_test.go).
func Deploy(ctx context.Context, inst *fabric.Instance, opts DeployOptions) (*fabric.Deployment, error) {
	opts = opts.withDefaults()
	arch, err := ResolveTargetArch(opts.TargetArch)
	if err != nil {
		return nil, err
	}
	opts.TargetArch = arch

	p, err := inst.ReadPeer()
	if err != nil {
		return nil, err
	}
	defer p.Close()

	if d, err := inst.LoadDeployment(); err == nil {
		if err := refreshChaincodeIfChanged(ctx, inst, d, opts); err != nil {
			return nil, err
		}
		return d, d.ValidatePeer(ctx, p)
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	pool, err := inst.Database(ctx)
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	if err := postgres.Up(ctx, pool); err != nil {
		return nil, err
	}

	var deployed *fabric.Deployment
	bootstrapJournal := fabric.NewJournal(inst, pool, "provision")
	// Serialize build, approvals and manifest creation for the same instance.
	err = bootstrapJournal.WithWorkflowLease(ctx, "provision", func(lockCtx context.Context) error {
		if d, err := inst.LoadDeployment(); err == nil {
			if err := d.ValidatePeer(lockCtx, p); err != nil {
				return err
			}
			deployed = d
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		d, raw, err := provisionRegistry(lockCtx, inst, p, opts)
		if err != nil {
			return err
		}
		j := fabric.NewJournal(inst, pool, d.DeploymentID)
		if err := initializeRegistry(lockCtx, inst, j, p, d, raw, opts); err != nil {
			return err
		}
		if err := d.ValidatePeer(lockCtx, p); err != nil {
			return err
		}
		if err := lockCtx.Err(); err != nil {
			return err
		}
		if err := WriteJSON(inst.RegistryPath("deployment.json"), d); err != nil {
			return err
		}
		deployed = d
		return nil
	})
	return deployed, err
}

func provisionRegistry(ctx context.Context, inst *fabric.Instance, p *fabric.PeerClient, opts DeployOptions) (*fabric.Deployment, []byte, error) {
	genesis, err := fabric.ReadBlockFile(filepath.Join(inst.Dir(), "genesis.pb"))
	if err != nil {
		return nil, nil, err
	}
	if genesis.ChannelID != inst.ChannelID() {
		return nil, nil, fmt.Errorf("%w: genesis channel %q, expected %q", ledger.ErrDeploymentMismatch, genesis.ChannelID, inst.ChannelID())
	}
	for _, org := range []string{"a", "b", "c"} {
		peer, err := inst.Peer(org, "c:User8")
		if err != nil {
			// Fallback to instance configured read role if c:User8 not applicable.
			peer, err = inst.Peer(org, opts.ProbeOneRole)
		}
		if err != nil {
			return nil, nil, err
		}
		observed, err := peer.GetBlock(ctx, 0)
		peer.Close()
		if err != nil || observed.Hash != genesis.Hash {
			return nil, nil, fmt.Errorf("peer %s genesis mismatch: %v", org, err)
		}
	}
	if err := os.MkdirAll(inst.RegistryPath("."), 0700); err != nil {
		return nil, nil, err
	}
	boot, raw, err := loadOrCreateBootstrap(inst, genesis, opts)
	if err != nil {
		return nil, nil, err
	}
	d := &fabric.Deployment{
		DeploymentFields: boot.DeploymentFields,
		DeploymentID:     boot.DeploymentFields.DeploymentID(),
		Bootstrap:        boot,
		BootstrapDigest:  registry.Digest(raw),
		ConfigDigest:     genesis.ConfigDigest,
		PackageIDs:       map[string]string{},
	}
	_, err = os.Stat(inst.RegistryPath("definition.json"))
	switch {
	case err == nil:
		err = reuseApprovedBuild(inst, d)
	case os.IsNotExist(err):
		err = ChaincodeBuild(ctx, inst, d, opts)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := approveAndCommit(ctx, inst, p, d); err != nil {
		return nil, nil, err
	}
	if err := recordDefinition(ctx, inst, p, d); err != nil {
		return nil, nil, err
	}
	if err := waitRegistryEndorsement(ctx, inst, opts.ProbeOneRole); err != nil {
		return nil, nil, err
	}
	return d, raw, nil
}

// ChaincodeBuild compiles the registry chaincode from <repoRoot>/chaincode with pinned ldflags
// for opts.TargetArch (defaulting to runtime.GOARCH) and packages CCaaS archives for organizations a, b, and c.
func ChaincodeBuild(ctx context.Context, inst *fabric.Instance, d *fabric.Deployment, opts DeployOptions) error {
	opts = opts.withDefaults()
	arch, err := ResolveTargetArch(opts.TargetArch)
	if err != nil {
		return err
	}
	p1, _, err := inst.Role(opts.ProbeOneRole)
	if err != nil {
		return err
	}
	p2, _, err := inst.Role(opts.ProbeTwoRole)
	if err != nil {
		return err
	}
	sourceDigest, err := RegistrySourceDigest()
	if err != nil {
		return err
	}
	d.SourceDigest = sourceDigest
	binary := inst.RegistryPath("registry")
	buildDigest, err := buildChaincodeBinary(ctx, binary, arch, d.ChannelID, d.BootstrapDigest, d.Bootstrap.Initializer, p1, p2)
	if err != nil {
		return err
	}
	d.BuildDigest = buildDigest
	approval, err := json.Marshal(registryApproval{
		DeploymentID:    d.DeploymentID,
		BootstrapDigest: d.BootstrapDigest,
		BuildDigest:     d.BuildDigest,
		SourceDigest:    d.SourceDigest,
		Initializer:     d.Bootstrap.Initializer,
		Probes:          []registry.Management{p1, p2},
	})
	if err != nil {
		return err
	}
	if err := WriteAtomic(inst.RegistryPath("approval.json"), approval, 0600); err != nil {
		return err
	}
	for _, org := range []string{"a", "b", "c"} {
		id, err := PackageChaincode(ctx, inst, org, approval)
		if err != nil {
			return err
		}
		d.PackageIDs[org] = id
	}
	return nil
}

func buildChaincodeBinary(ctx context.Context, outPath, targetArch, channelID, bootstrapDigest string, initializer, probeOne, probeTwo registry.Management) (string, error) {
	root, err := fabric.FindRepoRoot()
	if err != nil {
		return "", err
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return "", err
	}
	tmpOut := absOut + ".new"
	defer os.Remove(tmpOut)
	flags := fmt.Sprintf("-X main.channelID=%s -X main.bootstrapDigest=%s -X main.initializer=%s -X main.probeOne=%s -X main.probeTwo=%s",
		channelID, bootstrapDigest, initializer, probeOne, probeTwo)
	cmd := exec.CommandContext(ctx, "go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-ldflags", flags, "-o", tmpOut, "./registry")
	cmd.Dir = filepath.Join(root, "chaincode")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+targetArch, "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build chaincode: %w: %s", err, out)
	}
	b, err := os.ReadFile(tmpOut)
	if err != nil {
		return "", err
	}
	if err := WriteAtomic(absOut, b, 0755); err != nil {
		return "", err
	}
	return registry.Digest(b), nil
}

func reuseApprovedBuild(inst *fabric.Instance, d *fabric.Deployment) error {
	raw, err := os.ReadFile(inst.RegistryPath("approval.json"))
	if err != nil {
		return err
	}
	var approval registryApproval
	if err := json.Unmarshal(raw, &approval); err != nil {
		return err
	}
	if approval.DeploymentID != d.DeploymentID || approval.BootstrapDigest != d.BootstrapDigest ||
		approval.Initializer != d.Bootstrap.Initializer || !registry.IsDigest(approval.SourceDigest) {
		return fmt.Errorf("%w: chaincode approval does not match the bootstrap", ledger.ErrDeploymentMismatch)
	}
	binary, err := os.ReadFile(inst.RegistryPath("registry"))
	if err != nil {
		return err
	}
	if registry.Digest(binary) != approval.BuildDigest {
		return fmt.Errorf("%w: chaincode binary does not match its approved build", ledger.ErrDeploymentMismatch)
	}
	for _, org := range []string{"a", "b", "c"} {
		dir := filepath.Join(inst.Dir(), "cc-"+org)
		cert, err := os.ReadFile(filepath.Join(dir, "server.crt"))
		if err != nil {
			return err
		}
		id, expected, err := BuildChaincodePackage(org, cert, raw)
		if err != nil {
			return err
		}
		stored, err := os.ReadFile(inst.RegistryPath(org + ".tar.gz"))
		if err != nil {
			return err
		}
		storedID, err := os.ReadFile(filepath.Join(dir, "package-id"))
		if err != nil {
			return err
		}
		if !bytes.Equal(stored, expected) || strings.TrimSpace(string(storedID)) != id {
			return fmt.Errorf("%w: chaincode package for %s does not match its approval", ledger.ErrDeploymentMismatch, org)
		}
		d.PackageIDs[org] = id
	}
	d.BuildDigest, d.SourceDigest = approval.BuildDigest, approval.SourceDigest
	return nil
}

// RegistrySourceDigest hashes only chaincode/go.mod, chaincode/go.sum,
// chaincode/registry/*.go (excluding tests), and protocol/registry/*.go (excluding tests).
func RegistrySourceDigest() (string, error) {
	root, err := fabric.FindRepoRoot()
	if err != nil {
		return "", err
	}
	return registrySourceDigestAt(root)
}

func registrySourceDigestAt(root string) (string, error) {
	relNames := []string{"chaincode/go.mod", "chaincode/go.sum"}
	for _, pattern := range []string{"chaincode/registry/*.go", "protocol/registry/*.go"} {
		found, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
		if err != nil {
			return "", err
		}
		for _, abs := range found {
			if strings.HasSuffix(abs, "_test.go") {
				continue
			}
			rel, err := filepath.Rel(root, abs)
			if err != nil {
				return "", err
			}
			relNames = append(relNames, filepath.ToSlash(rel))
		}
	}
	slices.Sort(relNames)
	h := sha256.New()
	for _, rel := range relNames {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %s\n", rel, registry.Digest(b))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type packageFile struct {
	name string
	data []byte
}

func packageArchive(files ...packageFile) ([]byte, error) {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0644, Size: int64(len(f.data))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// PackageChaincode generates a CCaaS TLS certificate (if absent) and deterministically writes
// <instance>/registry/<org>.tar.gz and <instance>/cc-<org>/package-id.
func PackageChaincode(ctx context.Context, inst *fabric.Instance, org string, approval []byte) (string, error) {
	name := "cc-" + org
	dir := filepath.Join(inst.Dir(), name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	certPath, keyPath := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	if _, err := os.Stat(certPath); os.IsNotExist(err) {
		cmd := exec.CommandContext(ctx, "openssl", "req", "-new", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
			"-nodes", "-days", "365", "-subj", "/CN="+name, "-addext", "subjectAltName=DNS:"+name, "-keyout", keyPath, "-out", certPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("chaincode TLS: %w: %s", err, out)
		}
	}
	cert, err := os.ReadFile(certPath)
	if err != nil {
		return "", err
	}
	id, data, err := BuildChaincodePackage(org, cert, approval)
	if err != nil {
		return "", err
	}
	if err := WriteAtomic(inst.RegistryPath(org+".tar.gz"), data, 0600); err != nil {
		return "", err
	}
	return id, WriteAtomic(filepath.Join(dir, "package-id"), []byte(id+"\n"), 0600)
}

// BuildChaincodePackage deterministically builds a CCaaS tar.gz archive and its Fabric package ID.
func BuildChaincodePackage(org string, cert, approval []byte) (string, []byte, error) {
	conn, err := json.Marshal(map[string]any{
		"address":              "cc-" + org + ":9999",
		"dial_timeout":         "4s",
		"tls_required":         true,
		"client_auth_required": false,
		"root_cert":            string(cert),
	})
	if err != nil {
		return "", nil, err
	}
	code, err := packageArchive(packageFile{"connection.json", conn}, packageFile{"approval.json", approval})
	if err != nil {
		return "", nil, err
	}
	label := registry.Registry + "_" + org + "_" + registry.Digest(approval)[:12]
	meta, err := json.Marshal(map[string]string{"type": "ccaas", "label": label})
	if err != nil {
		return "", nil, err
	}
	data, err := packageArchive(packageFile{"metadata.json", meta}, packageFile{"code.tar.gz", code})
	if err != nil {
		return "", nil, err
	}
	return label + ":" + registry.Digest(data), data, nil
}

func ordererArgs(inst *fabric.Instance) ([]string, error) {
	address, err := inst.Port("FABRIC_ORDERER_A")
	if err != nil {
		return nil, err
	}
	ca := filepath.Join(inst.Dir(), "crypto", "ordererOrganizations", "oa.local", "orderers", "orderer-a.oa.local", "tls", "ca.crt")
	return []string{"-o", address, "--tls", "--cafile", ca, "--ordererTLSHostnameOverride", "orderer-a", "--connTimeout", "4s"}, nil
}

func approveAndCommit(ctx context.Context, inst *fabric.Instance, reader *fabric.PeerClient, d *fabric.Deployment) error {
	orderer, err := ordererArgs(inst)
	if err != nil {
		return err
	}
	defArgs := []string{"-C", d.ChannelID, "-n", registry.Registry, "-v", fabric.RegistryVersion, "--sequence", "1", "--signature-policy", fabric.SignaturePolicy}
	for _, org := range []string{"a", "b", "c"} {
		list, err := RunNetwork(ctx, inst, "peer", org, "Admin", "lifecycle", "chaincode", "queryinstalled", "--output", "json")
		if err != nil {
			return err
		}
		if !bytes.Contains(list, []byte(d.PackageIDs[org])) {
			if _, err := RunNetwork(ctx, inst, "peer", org, "Admin", "lifecycle", "chaincode", "install", inst.RegistryPath(org+".tar.gz")); err != nil {
				return err
			}
		}
		args := []string{"peer", org, "Admin", "lifecycle", "chaincode", "queryapproved", "-C", d.ChannelID, "-n", registry.Registry, "--sequence", "1", "--output", "json"}
		list, err = RunNetwork(ctx, inst, args...)
		if err == nil {
			if !bytes.Contains(list, []byte(d.PackageIDs[org])) {
				return fmt.Errorf("%s has an approval for a different chaincode package", org)
			}
			continue
		}
		args = []string{"peer", org, "Admin", "lifecycle", "chaincode", "approveformyorg", "--package-id", d.PackageIDs[org], "--waitForEventTimeout", "15s"}
		args = append(args, defArgs...)
		if _, err := RunNetwork(ctx, inst, append(args, orderer...)...); err != nil {
			return err
		}
	}
	if _, err := RunNetwork(ctx, inst, "compose", "--profile", "registry", "up", "-d", "--wait", "--wait-timeout", "25", "cc-a", "cc-b", "cc-c"); err != nil {
		return err
	}
	if _, _, err := reader.CommittedDefinition(ctx); err == nil {
		return nil
	} else if errors.Is(err, ledger.ErrDeploymentMismatch) {
		return err
	}
	args := append([]string{"peer", "c", "Admin", "lifecycle", "chaincode", "commit", "--waitForEventTimeout", "20s"}, defArgs...)
	for _, org := range []string{"a", "b", "c"} {
		address, err := inst.Port("FABRIC_PEER_" + strings.ToUpper(org))
		if err != nil {
			return err
		}
		args = append(args, "--peerAddresses", address, "--tlsRootCertFiles", inst.PeerTLS(org))
	}
	_, err = RunNetwork(ctx, inst, append(args, orderer...)...)
	return err
}

func recordDefinition(ctx context.Context, inst *fabric.Instance, p *fabric.PeerClient, d *fabric.Deployment) error {
	digest, defJSON, err := p.CommittedDefinition(ctx)
	if err != nil {
		return err
	}
	d.DefinitionDigest = digest
	height, err := p.Height(ctx)
	if err != nil {
		return err
	}
	for n := uint64(1); n < height; n++ {
		b, err := p.GetBlock(ctx, n)
		if err != nil {
			return err
		}
		for _, t := range b.Transactions {
			if t.DefinitionChange {
				if d.DefinitionTxID != "" {
					return fmt.Errorf("multiple registry definition changes")
				}
				d.DefinitionBlock, d.DefinitionTxID = b.Point, t.ID
			}
		}
	}
	if d.DefinitionTxID == "" {
		return fmt.Errorf("no committed definition transaction")
	}
	return WritePrivateFile(inst.RegistryPath("definition.json"), defJSON)
}

func initializeRegistry(ctx context.Context, inst *fabric.Instance, j fabric.Journal, p *fabric.PeerClient, d *fabric.Deployment, raw []byte, opts DeployOptions) error {
	observations := map[string]*fabric.Operation{}
	const baseKey = "initialize/approved"
	key := baseKey
	op, err := j.Load(ctx, key)
	for err == nil && op != nil {
		if op.Role != opts.Initializer || op.Method != "Initialize" {
			return fmt.Errorf("%s: unexpected initialization operation", key)
		}
		op, err = j.Write(ctx, key, opts.Initializer, "Initialize", raw)
		if err != nil || !op.RejectedBeforeSigning() {
			break
		}
		previous := op
		key = baseKey + "/retry/" + previous.TxID
		if key == previous.Key {
			return fmt.Errorf("%s: initialization retry reused its predecessor's transaction ID", key)
		}
		op, err = j.Load(ctx, key)
		if err != nil {
			return err
		}
		observations[previous.Key] = previous
		if op == nil {
			if !opts.RetryInit {
				return fmt.Errorf("%s returned %s. Run deploy --retry-initialization to request a new operation. Original response was %s",
					previous.Key, *previous.FailureCode, previous.Observation)
			}
			if err := p.RequireEmptyBootstrap(ctx); err != nil {
				return fmt.Errorf("%s: cannot retry initialization: %w", previous.Key, err)
			}
		}
	}
	if err != nil {
		return err
	}
	if op == nil {
		op, err = j.Write(ctx, key, opts.Initializer, "Initialize", raw)
		if err != nil {
			return err
		}
	}
	observations["approved"] = op
	if op.Status != "CONFIRMED" || op.Commit == nil || op.Commit.Code != "VALID" {
		return fmt.Errorf("initialization %s: %s", op.Status, op.Observation)
	}
	confirmed, err := j.VerifyOriginalCommit(ctx, p, op)
	if err != nil {
		return err
	}
	if *confirmed != *op.Commit {
		return fmt.Errorf("%w: original initialization commit changed", ledger.ErrDeploymentMismatch)
	}
	d.InitBlock = confirmed.Point
	return WriteJSON(inst.RegistryPath("initialization.json"), observations)
}

func waitRegistryEndorsement(ctx context.Context, inst *fabric.Instance, probeRole string) error {
	p, err := inst.Peer("c", probeRole)
	if err != nil {
		return err
	}
	defer p.Close()
	var last error
	err = fabric.Poll(ctx, 45*time.Second, func() (bool, error) {
		last = p.ProbeEndorsement(ctx)
		return last == nil, nil
	})
	if err != nil {
		return fmt.Errorf("registry endorsement discovery not ready: %w (%v)", err, last)
	}
	return nil
}

func refreshChaincodeIfChanged(ctx context.Context, inst *fabric.Instance, d *fabric.Deployment, opts DeployOptions) error {
	curSource, err := RegistrySourceDigest()
	if err != nil {
		return err
	}
	if curSource == d.SourceDigest {
		return nil
	}
	p1, _, err := inst.Role(opts.ProbeOneRole)
	if err != nil {
		return err
	}
	p2, _, err := inst.Role(opts.ProbeTwoRole)
	if err != nil {
		return err
	}
	buildDigest, err := buildChaincodeBinary(ctx, inst.RegistryPath("registry"), opts.TargetArch, d.ChannelID, d.BootstrapDigest, d.Bootstrap.Initializer, p1, p2)
	if err != nil {
		return err
	}
	d.BuildDigest = buildDigest
	d.SourceDigest = curSource
	if err := WriteJSON(inst.RegistryPath("deployment.json"), d); err != nil {
		return err
	}
	if _, err := RunNetwork(ctx, inst, "compose", "--profile", "registry", "restart", "cc-a", "cc-b", "cc-c"); err != nil {
		return fmt.Errorf("restart chaincode containers: %w", err)
	}
	if _, err := RunNetwork(ctx, inst, "compose", "--profile", "registry", "up", "-d", "--wait", "--wait-timeout", "25", "cc-a", "cc-b", "cc-c"); err != nil {
		return fmt.Errorf("wait restarted chaincode containers: %w", err)
	}
	return waitRegistryEndorsement(ctx, inst, opts.ProbeOneRole)
}

func randomHexID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("provision: crypto/rand.Read failed: %v", err))
	}
	return hex.EncodeToString(b)
}

func loadOrCreateBootstrap(inst *fabric.Instance, genesis *fabric.Block, opts DeployOptions) (registry.Bootstrap, []byte, error) {
	var boot registry.Bootstrap
	path := inst.RegistryPath("bootstrap.json")
	if data, err := os.ReadFile(path); err == nil {
		if err := registry.DecodeStrictJSON(data, &boot); err != nil {
			return boot, nil, err
		}
		if !boot.Valid() || boot.GenesisHash != genesis.Hash || boot.ChannelID != inst.ChannelID() ||
			boot.Root.KeyID != boot.Root.DID+"#key-1" {
			return boot, nil, fmt.Errorf("%w: invalid persisted initialization manifest", ledger.ErrDeploymentMismatch)
		}
		mat, err := EnsureBootstrapMaterials(inst, boot.Root.DID)
		if err != nil {
			return boot, nil, err
		}
		if mat.RootPubHex != boot.Root.PublicKey || mat.RootDIDDigest != boot.Root.DocumentDigest {
			return boot, nil, fmt.Errorf("%w: persisted root protocol materials mismatch bootstrap.json", ledger.ErrDeploymentMismatch)
		}
		return boot, data, nil
	} else if !os.IsNotExist(err) {
		return boot, nil, err
	}
	if opts.ResourceOwner == "" || len(opts.TaskCreators) == 0 {
		return boot, nil, fmt.Errorf("initial deployment requires a resource owner and at least one approved task creator")
	}
	initMgmt, _, err := inst.Role(opts.Initializer)
	if err != nil {
		return boot, nil, err
	}
	rootMgmt, _, err := inst.Role(opts.Root)
	if err != nil {
		return boot, nil, err
	}
	creators := make([]registry.TaskAuthority, len(opts.TaskCreators))
	for n, creator := range opts.TaskCreators {
		taskMgmt, _, err := inst.Role(creator.Role)
		if err != nil {
			return boot, nil, err
		}
		creators[n] = registry.TaskAuthority{Domain: creator.Domain, Subject: creator.Subject, Management: taskMgmt}
	}
	resMgmt, _, err := inst.Role(opts.ResourceRole)
	if err != nil {
		return boot, nil, err
	}
	mat, err := EnsureBootstrapMaterials(inst, opts.RootDID)
	if err != nil {
		return boot, nil, err
	}
	boot = registry.Bootstrap{
		DeploymentFields: registry.DeploymentFields{
			ChannelID:    inst.ChannelID(),
			GenesisHash:  genesis.Hash,
			InstanceID:   randomHexID(),
			RegistryName: registry.Registry,
		},
		Root: registry.RootRecord{
			DID:            opts.RootDID,
			Management:     rootMgmt,
			DocumentDigest: mat.RootDIDDigest,
			KeyID:          opts.RootDID + "#key-1",
			KeyVersion:     1,
			PublicKey:      mat.RootPubHex,
		},
		Initializer:        initMgmt,
		TaskCreators:       creators,
		AuthModeRules:      opts.AuthModeRules,
		ResourceID:         registry.Digest([]byte("resource:" + opts.ResourceOwner)),
		ResourceOwner:      opts.ResourceOwner,
		ResourceManagement: resMgmt,
	}
	if !boot.Valid() {
		return boot, nil, fmt.Errorf("invalid initialization manifest")
	}
	data, err := json.Marshal(boot)
	if err != nil {
		return boot, nil, err
	}
	return boot, data, WritePublicFile(path, data)
}
