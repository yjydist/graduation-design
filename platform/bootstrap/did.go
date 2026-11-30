package bootstrap

import (
	"crypto/x509"
	"os"

	"grad/platform/core/ledger/fabric"
	"grad/platform/core/ledger/provision"
	"grad/platform/internal/didweb"
	"grad/protocol"
)

// RegistryDIDServer serves controlled local HTTPS DID documents for the composed stack.
type RegistryDIDServer = didweb.DIDWebServer

// RegistryDIDResolver resolves DID documents over the controlled HTTPS transport.
type RegistryDIDResolver = didweb.Resolver

var _ protocol.DIDResolver = (*RegistryDIDResolver)(nil)

// NewRegistryDIDResolver creates a controlled HTTPS did:web resolver pinned to caPool and routes.
func NewRegistryDIDResolver(caPool *x509.CertPool, routes map[string]string) (*RegistryDIDResolver, error) {
	return didweb.NewResolver(caPool, routes)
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
	return server, resolver, nil
}
