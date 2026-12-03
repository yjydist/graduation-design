package provision

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/renameio/v2"

	"grad/framework/storage/fabric"
	"grad/framework/transport/didweb"
	"grad/protocol"
	"grad/protocol/registry"
)

// BootstrapProtocolMaterials holds the root T public key, DID document digest, and pinned context manifest.
type BootstrapProtocolMaterials struct {
	RootPubHex    string
	RootDIDDigest string
	RootDIDRaw    []byte
	Manifest      protocol.ContextManifestEntry
}

// WriteAtomic writes data to path atomically using github.com/google/renameio/v2.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	return renameio.WriteFile(path, data, mode)
}

// WriteJSON marshals value with indentation and writes it atomically with 0600 permissions.
func WriteJSON(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return WriteAtomic(path, append(b, '\n'), 0600)
}

// WritePrivateFile writes private key or sensitive material atomically with 0600 permissions.
func WritePrivateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return WriteAtomic(path, data, 0600)
}

// WritePublicFile writes public registry material atomically with 0644 permissions.
func WritePublicFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return WriteAtomic(path, data, 0644)
}

// WritePublicJSON encodes value with HTML escaping disabled and writes it publicly and atomically.
func WritePublicJSON(path string, value any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return err
	}
	return WritePublicFile(path, buf.Bytes())
}

// ReadJSON reads and unmarshals JSON from path into into.
func ReadJSON(path string, into any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

// DIDRelPath returns the relative path under <instance>/registry for a did:web document.
func DIDRelPath(did string) string {
	rest := strings.TrimPrefix(did, "did:web:")
	return filepath.Join("did", strings.ReplaceAll(rest, ":", "_")+".did.json")
}

// SaveECPrivateKeyPEM marshals a P-256 EC private key to PEM and writes it under 0600 permissions.
func SaveECPrivateKeyPEM(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return WritePrivateFile(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

// LoadECPrivateKeyPEM loads a P-256 EC private key (SEC 1 or PKCS#8 PEM) from path.
func LoadECPrivateKeyPEM(path string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("invalid EC private key PEM at %s", path)
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		if key.Curve != elliptic.P256() {
			return nil, fmt.Errorf("expected P-256 key at %s", path)
		}
		return key, nil
	}
	pkcs8, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := pkcs8.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("expected P-256 PKCS8 key at %s", path)
	}
	return key, nil
}

// EnsureAppKey loads or generates a persisted P-256 application keypair in <instance>/private/app/<role>.key.pem
// and its corresponding public DID Document in <instance>/registry/did/<slug>.did.json.
func EnsureAppKey(inst *fabric.Instance, role, did, keyID string, purposes ...string) (*ecdsa.PrivateKey, string, string, []byte, error) {
	keyPath := inst.PrivatePath("app", role+".key.pem")
	docPath := inst.RegistryPath(DIDRelPath(did))

	keyBytes, keyErr := os.ReadFile(keyPath)
	docBytes, docErr := os.ReadFile(docPath)
	if keyErr == nil && docErr == nil {
		priv, err := LoadECPrivateKeyPEM(keyPath)
		if err != nil {
			return nil, "", "", nil, err
		}
		doc, digest, err := protocol.ParseDIDDocument(docBytes)
		if err != nil {
			return nil, "", "", nil, fmt.Errorf("invalid persisted DID doc for %s: %w", did, err)
		}
		pubHex, err := protocol.FormatAppPublicKey(&priv.PublicKey)
		if err != nil {
			return nil, "", "", nil, err
		}
		if doc.ID != did {
			return nil, "", "", nil, fmt.Errorf("persisted DID doc %s id %q != %q", docPath, doc.ID, did)
		}
		for _, p := range purposes {
			resolved, err := doc.ResolveKey(keyID, p)
			if err != nil {
				return nil, "", "", nil, fmt.Errorf("persisted DID doc %s key mismatch: %w", docPath, err)
			}
			gotHex, err := protocol.FormatAppPublicKey(resolved)
			if err != nil || gotHex != pubHex {
				return nil, "", "", nil, fmt.Errorf("persisted DID doc %s public key mismatch", docPath)
			}
		}
		return priv, pubHex, digest, docBytes, nil
	}
	if len(keyBytes) > 0 && os.IsNotExist(docErr) {
		return nil, "", "", nil, fmt.Errorf("private app key exists at %s without public DID doc at %s", keyPath, docPath)
	}
	if len(docBytes) > 0 && os.IsNotExist(keyErr) {
		return nil, "", "", nil, fmt.Errorf("public DID doc exists at %s without private key at %s", docPath, keyPath)
	}

	priv, err := protocol.GenerateP256Key()
	if err != nil {
		return nil, "", "", nil, err
	}
	pubHex, err := protocol.FormatAppPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, "", "", nil, err
	}
	doc, err := protocol.NewDIDDocument(did, keyID, &priv.PublicKey, purposes...)
	if err != nil {
		return nil, "", "", nil, err
	}
	rawDoc, err := protocol.MarshalJCS(doc)
	if err != nil {
		return nil, "", "", nil, err
	}
	digest, err := doc.Digest()
	if err != nil {
		return nil, "", "", nil, err
	}
	if err := SaveECPrivateKeyPEM(keyPath, priv); err != nil {
		return nil, "", "", nil, err
	}
	if err := WritePublicFile(docPath, rawDoc); err != nil {
		return nil, "", "", nil, err
	}
	return priv, pubHex, digest, rawDoc, nil
}

// EnsureTestCAAndHostCerts generates or reloads the offline test CA and host TLS server certificates
// for t.local, a.local, b.local, and c.local while isolating private keys under <instance>/private/tls/.
func EnsureTestCAAndHostCerts(inst *fabric.Instance, now time.Time) (*x509.CertPool, map[string]*didweb.HostTLSCert, error) {
	caKeyPath := inst.PrivatePath("tls", "root-ca.key.pem")
	caCertPath := inst.RegistryPath("ca", "root-ca.pem")

	allPresent := true
	for _, p := range []string{caKeyPath, caCertPath} {
		if _, err := os.Stat(p); err != nil {
			allPresent = false
			break
		}
	}
	if allPresent {
		for _, host := range didweb.ControlledTestDomains {
			if _, err := os.Stat(inst.PrivatePath("tls", host+".key.pem")); err != nil {
				allPresent = false
				break
			}
			if _, err := os.Stat(inst.RegistryPath("tls", host+".cert.pem")); err != nil {
				allPresent = false
				break
			}
		}
	}
	if allPresent {
		return LoadTestCAAndHostCerts(inst)
	}

	ca, err := didweb.NewCertificateAuthority("grad-registry-didweb-root", now)
	if err != nil {
		return nil, nil, err
	}
	if err := SaveECPrivateKeyPEM(caKeyPath, ca.Key); err != nil {
		return nil, nil, err
	}
	if err := WritePublicFile(caCertPath, ca.CertPEM); err != nil {
		return nil, nil, err
	}

	certs := make(map[string]*didweb.HostTLSCert, len(didweb.ControlledTestDomains))
	for _, host := range didweb.ControlledTestDomains {
		hc, err := ca.IssueHostCert(host, now)
		if err != nil {
			return nil, nil, err
		}
		if err := WritePrivateFile(inst.PrivatePath("tls", host+".key.pem"), hc.KeyPEM); err != nil {
			return nil, nil, err
		}
		if err := WritePublicFile(inst.RegistryPath("tls", host+".cert.pem"), hc.CertPEM); err != nil {
			return nil, nil, err
		}
		certs[host] = hc
	}
	pool, err := didweb.ParseTestCAPublic(ca.CertPEM)
	if err != nil {
		return nil, nil, err
	}
	return pool, certs, nil
}

// LoadTestCAAndHostCerts reloads the offline test CA pool and per-host TLS keypairs.
func LoadTestCAAndHostCerts(inst *fabric.Instance) (*x509.CertPool, map[string]*didweb.HostTLSCert, error) {
	caCertPEM, err := os.ReadFile(inst.RegistryPath("ca", "root-ca.pem"))
	if err != nil {
		return nil, nil, err
	}
	pool, err := didweb.ParseTestCAPublic(caCertPEM)
	if err != nil {
		return nil, nil, err
	}
	certs := make(map[string]*didweb.HostTLSCert, len(didweb.ControlledTestDomains))
	for _, host := range didweb.ControlledTestDomains {
		certPEM, err := os.ReadFile(inst.RegistryPath("tls", host+".cert.pem"))
		if err != nil {
			return nil, nil, err
		}
		keyPEM, err := os.ReadFile(inst.PrivatePath("tls", host+".key.pem"))
		if err != nil {
			return nil, nil, err
		}
		tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, nil, fmt.Errorf("host %s TLS keypair mismatch: %w", host, err)
		}
		certs[host] = &didweb.HostTLSCert{
			Host:    host,
			CertPEM: certPEM,
			KeyPEM:  keyPEM,
			TLSCert: tlsCert,
		}
	}
	return pool, certs, nil
}

// LoadTestCAPool reloads only the public offline test CA root pool for external callers
// without exposing internal/didweb types.
func LoadTestCAPool(inst *fabric.Instance) (*x509.CertPool, error) {
	pool, _, err := LoadTestCAAndHostCerts(inst)
	return pool, err
}

// EnsureBootstrapMaterials prepares the pinned W3C VC context and isolated root signing material.
func EnsureBootstrapMaterials(inst *fabric.Instance, rootDID string) (*BootstrapProtocolMaterials, error) {
	rawCtx, manifest, err := protocol.LocalVCv2Context()
	if err != nil {
		return nil, err
	}
	if err := WritePublicFile(inst.RegistryPath("vc-v2.context.json"), rawCtx); err != nil {
		return nil, err
	}
	manifestBytes, err := protocol.MarshalJCS(manifest)
	if err != nil {
		return nil, err
	}
	if err := WritePublicFile(inst.RegistryPath("context-manifest.json"), append(manifestBytes, '\n')); err != nil {
		return nil, err
	}
	_, pubT, digT, rawT, err := EnsureAppKey(inst, "T", rootDID, rootDID+"#key-1", protocol.KeyPurposeAssertionMethod)
	if err != nil {
		return nil, err
	}
	if err := UpdateDIDIndex(inst, map[string]string{rootDID: DIDRelPath(rootDID)}); err != nil {
		return nil, err
	}
	return &BootstrapProtocolMaterials{
		RootPubHex:    pubT,
		RootDIDDigest: digT,
		RootDIDRaw:    rawT,
		Manifest:      manifest,
	}, nil
}

// UpdateDIDIndex merges entries into <instance>/registry/did/index.json atomically.
// If index.json already exists and cannot be read or strictly parsed, UpdateDIDIndex fails
// closed without overwriting or wiping the existing index.
func UpdateDIDIndex(inst *fabric.Instance, entries map[string]string) error {
	indexPath := inst.RegistryPath("did", "index.json")
	current := map[string]string{}
	b, err := os.ReadFile(indexPath)
	if err == nil {
		if decErr := protocol.DecodeStrictJSON(b, &current); decErr != nil {
			return fmt.Errorf("corrupt DID index %s: %w", indexPath, decErr)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read DID index %s: %w", indexPath, err)
	}
	for k, v := range entries {
		if _, err := resolveSafeDIDPath(inst.RegistryPath(), v); err != nil {
			return err
		}
		current[k] = v
	}
	return WritePublicJSON(indexPath, current)
}

// resolveSafeDIDPath validates that rel resolves strictly inside <registryRoot>/did/
// after cleaning, blocking absolute paths and ".." directory traversal escapes.
func resolveSafeDIDPath(registryRoot, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", fmt.Errorf("invalid relative DID path %q in index", rel)
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path traversal rejected in DID path %q", rel)
	}
	didRoot := filepath.Clean(filepath.Join(registryRoot, "did"))
	full := filepath.Clean(filepath.Join(registryRoot, cleaned))
	withinDID, err := filepath.Rel(didRoot, full)
	if err != nil || withinDID == "." || withinDID == ".." ||
		strings.HasPrefix(withinDID, ".."+string(filepath.Separator)) || filepath.IsAbs(withinDID) {
		return "", fmt.Errorf("DID path %q escapes %s", rel, didRoot)
	}
	return full, nil
}

// LoadAllDIDDocs reads all DID documents listed in <instance>/registry/did/index.json
// after strictly verifying every relative path stays inside <instance>/registry/did/.
func LoadAllDIDDocs(inst *fabric.Instance) (map[string][]byte, error) {
	var index map[string]string
	indexBytes, err := os.ReadFile(inst.RegistryPath("did", "index.json"))
	if err != nil {
		return nil, err
	}
	if err := protocol.DecodeStrictJSON(indexBytes, &index); err != nil {
		return nil, err
	}
	docs := make(map[string][]byte, len(index))
	regRoot := inst.RegistryPath()
	for did, rel := range index {
		full, err := resolveSafeDIDPath(regRoot, rel)
		if err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		docs[did] = raw
	}
	return docs, nil
}

// LoadDIDArchive loads the locally pinned root and archived DID documents.
func LoadDIDArchive(inst *fabric.Instance, root registry.RootRecord) (protocol.DIDResolver, error) {
	raw, err := LoadAllDIDDocs(inst)
	if err != nil {
		return nil, err
	}
	docs := make(map[string]json.RawMessage, len(raw))
	for did, data := range raw {
		docs[did] = data
	}
	return protocol.NewArchivedDIDResolver(docs, protocol.RootPreseed{
		DID: root.DID, KeyID: root.KeyID, KeyVersion: root.KeyVersion,
		PublicKeyHex: root.PublicKey, DIDDocumentDigest: root.DocumentDigest, RawDocument: docs[root.DID],
	})
}
