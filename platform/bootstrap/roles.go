package bootstrap

import (
	"context"
	"crypto/x509"
	"os"

	"grad/platform/core/ledger/fabric"
	"grad/platform/core/ledger/provision"
	"grad/platform/internal/didweb"
	"grad/protocol"
)

const (
	// SubjectU is the default Domain A purchasing user DID in the three-domain procurement fixture.
	SubjectU = "did:web:a.local:u"
	// SubjectC is the default Domain C supplier service DID in the three-domain procurement fixture.
	SubjectC = "did:web:c.local:supplier"
)

// FixtureRoles returns the 29 named Fabric MSP role bindings used by the three-domain
// procurement fixture, workbench, and evaluation topology. Keeping this test/fixture
// role map in bootstrap keeps core/ledger/fabric free of scenario-specific role tables.
func FixtureRoles() map[string]fabric.RoleSpec {
	return map[string]fabric.RoleSpec{
		"init":       {Org: "a", User: "User1"},
		"T":          {Org: "t", User: "User1"},
		"domainA":    {Org: "a", User: "User2"},
		"registrarA": {Org: "a", User: "User3"},
		"IA":         {Org: "a", User: "User4"},
		"U":          {Org: "a", User: "User5"},
		"A1":         {Org: "a", User: "User6"},
		"alt":        {Org: "a", User: "User7"},
		"wrongA":     {Org: "a", User: "User8"},
		"PA":         {Org: "a", User: "User9"},
		"domainB":    {Org: "b", User: "User2"},
		"registrarB": {Org: "b", User: "User3"},
		"IB":         {Org: "b", User: "User4"},
		"B1":         {Org: "b", User: "User5"},
		"U-in-B":     {Org: "b", User: "User6"},
		"wrongB":     {Org: "b", User: "User7"},
		"B2":         {Org: "b", User: "User8"},
		"recoverB":   {Org: "b", User: "User9"},
		"domainC":    {Org: "c", User: "User2"},
		"registrarC": {Org: "c", User: "User3"},
		"IC":         {Org: "c", User: "User4"},
		"C":          {Org: "c", User: "User5"},
		"probe1":     {Org: "c", User: "User6"},
		"probe2":     {Org: "c", User: "User7"},
		"read":       {Org: "c", User: "User8"},
		"rogue":      {Org: "x", User: "User1"},
		"adminA":     {Org: "a", User: "Admin"},
		"adminB":     {Org: "b", User: "Admin"},
		"adminC":     {Org: "c", User: "Admin"},
	}
}

// OpenInstance opens a Fabric instance directory with the three-domain procurement role bindings.
func OpenInstance(dir string) (*fabric.Instance, error) {
	return fabric.OpenInstance(dir, fabric.WithRoles(FixtureRoles()), fabric.WithReadRole("c", "read"))
}

// DefaultDeployOptions returns provision.DeployOptions configured for the three-domain procurement topology.
func DefaultDeployOptions(retryInit bool) provision.DeployOptions {
	return provision.DeployOptions{
		RetryInit:     retryInit,
		Initializer:   "init",
		Root:          "T",
		TaskCreator:   "U",
		TaskDomain:    "A",
		TaskSubject:   SubjectU,
		ResourceOwner: SubjectC,
		ResourceRole:  "C",
		ProbeOneRole:  "probe1",
		ProbeTwoRole:  "probe2",
	}
}

// DeployInstance provisions, approves, commits, and initializes the Fabric registry chaincode
// on inst using the default three-domain procurement deployment options.
func DeployInstance(ctx context.Context, inst *fabric.Instance, retryInit bool) (*fabric.Deployment, error) {
	return provision.Deploy(ctx, inst, DefaultDeployOptions(retryInit))
}

// RegistryDIDServer wraps the controlled local HTTPS did:web server for callers outside grad/platform.
type RegistryDIDServer struct {
	inner *didweb.DIDWebServer
}

// Close shuts down the controlled local HTTPS did:web listeners.
func (s *RegistryDIDServer) Close() error {
	if s == nil || s.inner == nil {
		return nil
	}
	return s.inner.Close()
}

// Routes returns a copy of the host -> address route table served by s.
func (s *RegistryDIDServer) Routes() map[string]string {
	if s == nil || s.inner == nil {
		return nil
	}
	return s.inner.Routes()
}

// SetDocument dynamically replaces or publishes the raw DID document served for did.
func (s *RegistryDIDServer) SetDocument(did string, raw []byte) error {
	return s.inner.SetDocument(did, raw)
}

// RegistryDIDResolver wraps the controlled HTTPS did:web resolver while satisfying protocol.DIDResolver.
type RegistryDIDResolver struct {
	*didweb.Resolver
}

var _ protocol.DIDResolver = (*RegistryDIDResolver)(nil)

// NewRegistryDIDResolver creates a controlled HTTPS did:web resolver pinned to caPool and routes.
func NewRegistryDIDResolver(caPool *x509.CertPool, routes map[string]string) (*RegistryDIDResolver, error) {
	r, err := didweb.NewResolver(caPool, routes)
	if err != nil {
		return nil, err
	}
	return &RegistryDIDResolver{Resolver: r}, nil
}

// StartRegistryDIDResolver loads the instance's CA, host certs, and DID documents, starts a local
// HTTPS did:web server, and pre-seeds the immutable root DID T on the returned resolver.
func StartRegistryDIDResolver(inst *fabric.Instance, d *fabric.Deployment) (*RegistryDIDServer, *RegistryDIDResolver, error) {
	caPool, certs, err := provision.LoadTestCAAndHostCerts(inst)
	if err != nil {
		return nil, nil, err
	}
	docs, err := provision.LoadAllDIDDocs(inst)
	if err != nil {
		return nil, nil, err
	}
	server, err := didweb.NewDIDWebServer(certs, docs)
	if err != nil {
		return nil, nil, err
	}
	resolver, err := didweb.NewResolver(caPool, server.Routes())
	if err != nil {
		_ = server.Close()
		return nil, nil, err
	}
	root := d.Bootstrap.Root
	document, err := os.ReadFile(inst.RegistryPath(provision.DIDRelPath(root.DID)))
	if err == nil {
		_, err = resolver.RegisterPreseed(protocol.RootPreseed{
			DID:               root.DID,
			KeyID:             root.KeyID,
			KeyVersion:        root.KeyVersion,
			PublicKeyHex:      root.PublicKey,
			DIDDocumentDigest: root.DocumentDigest,
			RawDocument:       document,
		})
	}
	if err != nil {
		_ = server.Close()
		return nil, nil, err
	}
	return &RegistryDIDServer{inner: server}, &RegistryDIDResolver{Resolver: resolver}, nil
}
