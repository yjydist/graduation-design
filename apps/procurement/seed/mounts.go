// Package prepare provisions isolated configuration and transport credentials for the three workbenches.
package seed

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/transport/didweb"
	"grad/framework/transport/mtls"
	"grad/procurement/auth"
	"grad/protocol/registry"
)

type PeerBinding struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint"`
}

// RegistryClientRole identifies the client-only transport certificates used for management.
const RegistryClientRole = "REGISTRY_MANAGEMENT"

func TransportRole(domain string) (role, did string) {
	switch domain {
	case "B":
		return "B_RECOVERY", "did:web:b.local:services:recovery"
	case "C":
		return "C_AUDIT_SERVICE", "did:web:c.local:services:audit"
	default:
		return "WORKBENCH_A", "did:web:a.local:services:workbench"
	}
}

// Config describes one workbench runtime mount and its restricted local credentials.
type Config struct {
	DomainID           string                 `json:"domainId"`
	DeploymentID       string                 `json:"deploymentId"`
	FabricDir          string                 `json:"fabricDir"`
	BrowserAddr        string                 `json:"browserAddr"`
	InternalAddr       string                 `json:"internalAddr"`
	DatabaseHost       string                 `json:"databaseHost"`
	Peers              map[string]PeerBinding `json:"peers"`
	AuditorFingerprint string                 `json:"auditorFingerprint,omitempty"`
	RegistryClients    map[string]string      `json:"registryClients,omitempty"`
	Accounts           []Account              `json:"accounts"`
	Actors             map[string]Actor       `json:"actors"`
}

type Actor struct {
	DID          string `json:"did"`
	CredentialID string `json:"credentialId"`
}

type Account struct {
	Username     string    `json:"username"`
	Role         auth.Role `json:"role"`
	Subject      string    `json:"subjectId"`
	FabricRole   string    `json:"fabricRole"`
	PasswordFile string    `json:"passwordFile"`
}

// LocalRoles lists the Fabric enrollments mounted for a domain.
func LocalRoles(domain string) []string {
	switch domain {
	case "A":
		return []string{"domainA", "registrarA", "U", "PA", "A1"}
	case "B":
		return []string{"domainB", "registrarB", "B1", "B2"}
	case "C":
		return []string{"domainC", "registrarC", "C", "read", "probe1"}
	default:
		return nil
	}
}

// LocalActors lists the application signers mounted for a domain.
func LocalActors(domain string) []string {
	switch domain {
	case "A":
		return []string{"U", "PA", "A1"}
	case "B":
		return []string{"B1", "B2"}
	case "C":
		return []string{"C"}
	default:
		return nil
	}
}

func workbenchAccountNames(domain string) []Account {
	admin := Account{
		Username: "admin", Role: auth.RoleAdmin, Subject: "did:web:" + strings.ToLower(domain) + ".local",
		FabricRole: "domain" + domain, PasswordFile: "admin-password",
	}
	switch domain {
	case "A":
		return []Account{admin, {Username: "u", Role: auth.RoleBuyer, Subject: SubjectU, FabricRole: "U", PasswordFile: "buyer-password"}}
	case "C":
		auditor := admin
		auditor.Username, auditor.Role, auditor.PasswordFile = "auditor", auth.RoleAuditor, "auditor-password"
		return []Account{admin, auditor}
	default:
		return []Account{admin}
	}
}

// PrepareWorkbench provisions isolated demo mounts from a dedicated, already seeded Fabric instance.
func PrepareWorkbench(_ context.Context, fabricPath, output string) error {
	inst, err := OpenInstance(fabricPath)
	if err != nil {
		return err
	}
	dep, err := inst.LoadDeployment()
	if err != nil {
		return err
	}
	fixtures, err := LoadFixtures(inst)
	if err != nil {
		return err
	}
	if fixtures.DeploymentID != dep.DeploymentID {
		return fmt.Errorf("fixture deployment mismatch")
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		return err
	}
	ca, err := didweb.NewCertificateAuthority("grad-procurement-mtls-root", time.Now())
	if err != nil {
		return err
	}
	peers := make(map[string]PeerBinding, 3)
	for _, domain := range []string{"A", "B", "C"} {
		dir := filepath.Join(output, strings.ToLower(domain))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		peer, err := prepareWorkbenchTLS(ca, dir, domain)
		if err != nil {
			return err
		}
		peers[domain] = peer
	}
	for _, domain := range []string{"A", "B", "C"} {
		dir := filepath.Join(output, strings.ToLower(domain))
		cfg := Config{DomainID: domain, Peers: peers}
		cfg.RegistryClients, err = prepareRegistryClients(ca, output, domain, fixtures)
		if err != nil {
			return err
		}
		if domain == "C" {
			auditorDir := filepath.Join(output, "auditor")
			if err := os.Mkdir(auditorDir, 0o700); err != nil {
				return err
			}
			cfg.AuditorFingerprint, err = issueTransportCertificate(ca, auditorDir, "C", "procurement-auditor",
				string(auth.RoleAuditor), fixtures.Domains["C"].Domain.DID, false)
			if err != nil {
				return err
			}
		}
		if err := prepareWorkbenchDomain(inst, dep, fixtures, dir, cfg); err != nil {
			return err
		}
	}
	return nil
}

// prepareRegistryClients keeps operator transport keys outside all domain mounts.
func prepareRegistryClients(ca *didweb.CertificateAuthority, output, domain string, fixtures *Fixtures) (map[string]string, error) {
	domainDID := fixtures.Domains[domain].Domain.DID
	subjects := map[string]string{"domain" + domain: domainDID, "registrar" + domain: domainDID}
	if domain == "A" {
		subjects["U"] = SubjectU
	}
	clients := make(map[string]string, len(subjects))
	for role, did := range subjects {
		dir := filepath.Join(output, "registry-clients", strings.ToLower(domain), role)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		fingerprint, err := issueTransportCertificate(ca, dir, domain, role, RegistryClientRole, did, false)
		if err != nil {
			return nil, err
		}
		clients[role] = fingerprint
	}
	return clients, nil
}

func prepareWorkbenchTLS(ca *didweb.CertificateAuthority, dir, domain string) (PeerBinding, error) {
	org := strings.ToLower(domain)
	name := "workbench-" + org
	role, did := TransportRole(domain)
	fingerprint, err := issueTransportCertificate(ca, dir, domain, name, role, did, true)
	if err != nil {
		return PeerBinding{}, err
	}
	return PeerBinding{URL: "https://" + name + ":8081", Fingerprint: fingerprint}, nil
}

// issueTransportCertificate writes a leaf and its TLS trust bundle to the
// identity's own mount. Auditor leaves are restricted to client authentication.
func issueTransportCertificate(ca *didweb.CertificateAuthority, dir, domain, name, role, did string, server bool) (string, error) {
	didURL, err := url.Parse(did)
	if err != nil {
		return "", err
	}
	mspURL, err := url.Parse(mtls.MSPIDURIPrefix + domain + "Msp")
	if err != nil {
		return "", err
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return "", err
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name, OrganizationalUnit: []string{role}},
		URIs:      []*url.URL{didURL, mspURL},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if server {
		cert.DNSNames = []string{name, strings.ToLower(domain) + ".local", "localhost"}
		cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		cert.ExtKeyUsage = append(cert.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca.Cert, &priv.PublicKey, ca.Key)
	if err != nil {
		return "", err
	}
	key, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", err
	}
	for _, file := range []struct {
		name string
		raw  []byte
	}{
		{"internal.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})},
		{"internal.key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: key})},
		{"internal-ca.crt", ca.CertPEM},
	} {
		if err := provision.WritePrivateFile(filepath.Join(dir, file.name), file.raw); err != nil {
			return "", err
		}
	}
	return registry.Digest(der), nil
}

func prepareWorkbenchDomain(inst *fabric.Instance, dep *fabric.Deployment, fixtures *Fixtures, dir string, cfg Config) error {
	domain := cfg.DomainID
	cfg.DeploymentID, cfg.FabricDir = dep.DeploymentID, "fabric"
	cfg.BrowserAddr, cfg.InternalAddr, cfg.DatabaseHost = ":8080", ":8081", "127.0.0.1:5432"
	cfg.Accounts, cfg.Actors = workbenchAccountNames(domain), make(map[string]Actor)
	for actor := range fixtures.Credentials {
		cfg.Actors[actor] = Actor{DID: fixtures.Identities[actor].ID, CredentialID: fixtures.Credentials[actor].ID}
	}
	for _, role := range LocalRoles(domain) {
		binding, path, err := inst.Role(role)
		if err != nil {
			return err
		}
		if binding.MSPID != domain+"Msp" {
			return fmt.Errorf("non-local provisioning signer")
		}
		if err := filepath.WalkDir(path, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("unexpected file type in Fabric enrollment")
			}
			return copyWorkbenchFile(inst.Dir(), filepath.Join(dir, cfg.FabricDir), path)
		}); err != nil {
			return err
		}
	}
	files := []string{
		filepath.Join(inst.Dir(), "network.env"),
		inst.PeerTLS(strings.ToLower(domain)),
		inst.RegistryPath("deployment.json"),
		inst.RegistryPath("did", "index.json"),
	}
	docs, err := provision.LoadAllDIDDocs(inst)
	if err != nil {
		return err
	}
	for did := range docs {
		files = append(files, inst.RegistryPath(provision.DIDRelPath(did)))
	}
	for _, dom := range []string{"A", "B", "C"} {
		files = append(files, inst.RegistryPath("certifications", dom+".jws"))
	}
	for _, actor := range LocalActors(domain) {
		files = append(files, inst.PrivatePath("app", actor+".key.pem"))
	}
	files = append(files, inst.RegistryPath("fixtures.json"))
	for actor := range fixtures.Credentials {
		files = append(files, inst.PrivatePath("credentials", actor+".sdjwt"))
	}

	for _, path := range files {
		if err := copyWorkbenchFile(inst.Dir(), filepath.Join(dir, cfg.FabricDir), path); err != nil {
			return err
		}
	}
	passwords := []string{"postgres-password"}
	for _, acct := range cfg.Accounts {
		passwords = append(passwords, acct.PasswordFile)
	}
	for _, name := range passwords {
		var random [24]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		if err := provision.WritePrivateFile(filepath.Join(dir, name), []byte(hex.EncodeToString(random[:])+"\n")); err != nil {
			return err
		}
	}
	return provision.WriteJSON(filepath.Join(dir, "config.json"), cfg)
}

func copyWorkbenchFile(sourceRoot, targetRoot, source string) error {
	rel, err := filepath.Rel(sourceRoot, source)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return provision.WritePrivateFile(filepath.Join(targetRoot, rel), raw)
}
