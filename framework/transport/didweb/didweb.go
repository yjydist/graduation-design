// Package didweb provides the platform HTTPS/mTLS transport adapter for did:web resolution,
// local loopback DIDWebServer, and controlled certificate issuance outside grad/protocol.
package didweb

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"grad/protocol"
	"grad/protocol/registry"
)

// ControlledTestDomains lists the four local trust/domain hosts used for controlled verification.
var ControlledTestDomains = []string{"t.local", "a.local", "b.local", "c.local"}

// CertificateAuthority holds a self-signed P-256 CA for a controlled deployment.
type CertificateAuthority struct {
	Cert    *x509.Certificate
	CertPEM []byte
	Key     *ecdsa.PrivateKey
	KeyPEM  []byte
}

// HostTLSCert holds a leaf TLS certificate and private key signed by a CertificateAuthority.
type HostTLSCert struct {
	Host    string
	CertPEM []byte
	KeyPEM  []byte
	TLSCert tls.Certificate
}

// NewCertificateAuthority generates a named, single-tier P-256 root CA in memory.
func NewCertificateAuthority(commonName string, now time.Time) (*CertificateAuthority, error) {
	if strings.TrimSpace(commonName) == "" {
		return nil, errors.New("certificate authority name is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"grad-framework"},
		},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return &CertificateAuthority{
		Cert:    cert,
		CertPEM: certPEM,
		Key:     priv,
		KeyPEM:  keyPEM,
	}, nil
}

// ParseTestCAPublic reconstructs a CA CertPool from public PEM bytes (no private key required).
func ParseTestCAPublic(certPEM []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid test CA PEM certificate")
	}
	return pool, nil
}

// IssueHostCert issues a leaf TLS server certificate for host signed by ca.
func (ca *CertificateAuthority) IssueHostCert(host string, now time.Time) (*HostTLSCert, error) {
	if ca == nil || ca.Cert == nil || ca.Key == nil {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "missing certificate authority")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   host,
			Organization: []string{"grad-framework"},
		},
		DNSNames:              []string{host},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &priv.PublicKey, ca.Key)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	return &HostTLSCert{
		Host:    host,
		CertPEM: certPEM,
		KeyPEM:  keyPEM,
		TLSCert: tlsCert,
	}, nil
}

func randomSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

// DIDWebServer serves registered application/did+json documents over local loopback HTTPS
// with SNI-selected certificates issued for controlled hosts.
type DIDWebServer struct {
	mu       sync.RWMutex
	certs    map[string]tls.Certificate
	docs     map[string][]byte // key: "<host><path>" -> raw JSON bytes
	listener net.Listener
	server   *http.Server
	addr     string
}

// NewDIDWebServer starts a local HTTPS server on 127.0.0.1:0 hosting certByHost and initial docs.
// Each doc key is a full DID ("did:web:a.local:u") automatically mapped via protocol.ParseDIDWebURL.
func NewDIDWebServer(certByHost map[string]*HostTLSCert, docsByDID map[string][]byte) (*DIDWebServer, error) {
	s := &DIDWebServer{
		certs: make(map[string]tls.Certificate, len(certByHost)),
		docs:  make(map[string][]byte, len(docsByDID)),
	}
	for host, hc := range certByHost {
		if hc == nil {
			continue
		}
		s.certs[host] = hc.TLSCert
	}
	for did, body := range docsByDID {
		if err := s.SetDocument(did, body); err != nil {
			return nil, err
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: s.getCertificate,
	})
	s.listener = tlsLn
	s.addr = ln.Addr().String()
	s.server = &http.Server{
		Handler:           http.HandlerFunc(s.handle),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = s.server.Serve(tlsLn)
	}()
	return s, nil
}

// Addr returns the local TCP address (e.g. "127.0.0.1:54321") bound by the server.
func (s *DIDWebServer) Addr() string {
	return s.addr
}

// Routes returns a host:port -> Addr mapping for all TLS hosts configured on this server.
func (s *DIDWebServer) Routes() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	routes := make(map[string]string, len(s.certs))
	for host := range s.certs {
		routes[net.JoinHostPort(host, "443")] = s.addr
	}
	return routes
}

// SetDocument mounts raw DID JSON at the URL path derived from did.
func (s *DIDWebServer) SetDocument(did string, raw []byte) error {
	u, err := protocol.ParseDIDWebURL(did)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.docs[u.Host+u.Path] = bytes.Clone(raw)
	return nil
}

// Close stops the local HTTPS did:web server.
func (s *DIDWebServer) Close() error {
	if s == nil || s.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.server.Shutdown(ctx)
}

func (s *DIDWebServer) getCertificate(chi *tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cert, ok := s.certs[chi.ServerName]
	if !ok {
		return nil, fmt.Errorf("no certificate configured for SNI host %q", chi.ServerName)
	}
	return &cert, nil
}

func (s *DIDWebServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	host := r.Host
	if h, port, err := net.SplitHostPort(host); err == nil && port == "443" {
		host = h
	}
	s.mu.RLock()
	body, ok := s.docs[host+r.URL.Path]
	s.mu.RUnlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/did+json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// Resolver resolves controlled did:web HTTPS documents using a pinned CA pool and
// controlled DialContext host mapping (no OS DNS or /etc/hosts mutations).
// It is concurrency-safe and implements protocol.DIDResolver.
type Resolver struct {
	client     *http.Client
	hostRoutes map[string]string

	mu        sync.RWMutex
	preseeded map[string]protocol.RootPreseed
}

var _ protocol.DIDResolver = (*Resolver)(nil)

// NewResolver creates a concurrency-safe HTTPS did:web resolver pinned to caPool and hostRoutes.
func NewResolver(caPool *x509.CertPool, hostRoutes map[string]string) (*Resolver, error) {
	return newResolver(caPool, hostRoutes, nil)
}

// NewMTLSResolver resolves pinned DID hosts over a mutually authenticated service network.
func NewMTLSResolver(caPool *x509.CertPool, hostRoutes map[string]string, cert tls.Certificate) (*Resolver, error) {
	return newResolver(caPool, hostRoutes, []tls.Certificate{cert})
}

func newResolver(caPool *x509.CertPool, hostRoutes map[string]string, certs []tls.Certificate) (*Resolver, error) {
	if caPool == nil {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "DIDWebResolver requires non-nil RootCAs")
	}
	routes := maps.Clone(hostRoutes)
	if routes == nil {
		routes = make(map[string]string)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:      caPool,
			MinVersion:   tls.VersionTLS12,
			Certificates: certs,
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if target, ok := routes[addr]; ok {
				return dialer.DialContext(ctx, network, target)
			}
			return nil, registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("refusing dial to unrouted external host %q", addr))
		},
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return registry.NewError(protocol.ErrCodeDIDDocumentMismatch, "HTTP redirects are forbidden during did:web resolution")
		},
	}
	return &Resolver{
		client:     client,
		hostRoutes: routes,
		preseeded:  make(map[string]protocol.RootPreseed),
	}, nil
}

// RegisterPreseed validates and stores a deep copy of an offline pre-seeded trust root DID document.
func (r *Resolver) RegisterPreseed(pre protocol.RootPreseed) (*protocol.DIDDocument, error) {
	if r == nil {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "nil didweb.Resolver")
	}
	cloned := pre
	cloned.RawDocument = bytes.Clone(pre.RawDocument)
	doc, _, err := protocol.VerifyPreseededRootDID(cloned)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.preseeded == nil {
		r.preseeded = make(map[string]protocol.RootPreseed)
	}
	r.preseeded[cloned.DID] = cloned
	r.mu.Unlock()
	return doc, nil
}

// ResolvePreseededKey verifies keyID against the offline pre-seeded trust root document.
func (r *Resolver) ResolvePreseededKey(did, keyID string, keyVersion uint64, purpose, expectedPubHex string) (*protocol.DIDDocument, *ecdsa.PublicKey, error) {
	if r == nil {
		return nil, nil, registry.NewError(protocol.ErrCodeInvalidSchema, "nil didweb.Resolver")
	}
	r.mu.RLock()
	pre, ok := r.preseeded[did]
	r.mu.RUnlock()
	if !ok {
		return nil, nil, registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("no preseeded root document registered for %q", did))
	}
	return protocol.ResolvePreseededKey(pre, did, keyID, keyVersion, purpose, expectedPubHex)
}

// ResolveRawURL fetches a raw URL using the pinned client, enforcing HTTPS-only scheme,
// controlled routes, application/did+json Content-Type, and 256 KiB payload limit.
func (r *Resolver) ResolveRawURL(ctx context.Context, rawURL string) ([]byte, error) {
	if r == nil || r.client == nil {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "nil didweb.Resolver")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeInvalidSchema, "invalid URL", err)
	}
	if u.Scheme != "https" {
		return nil, registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("plaintext or non-HTTPS scheme %q rejected", u.Scheme))
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(rawURL, "#") || u.Hostname() == "" {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "DID document URL must omit user info, query, and fragment")
	}
	hostPort := u.Host
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		hostPort = net.JoinHostPort(u.Hostname(), "443")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeInvalidSchema, "build HTTP request", err)
	}
	req.Header.Set("Accept", "application/did+json")
	if _, ok := r.hostRoutes[hostPort]; !ok {
		return nil, registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("host %q not in controlled test CA routes", hostPort))
	}

	resp, err := r.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, registry.WrapError(protocol.ErrCodeDIDDocumentMismatch, "HTTPS did:web fetch failed", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("HTTP status %d from %s", resp.StatusCode, u.String()))
	}
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/did+json" {
		return nil, registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("unexpected Content-Type %q (expected application/did+json)", resp.Header.Get("Content-Type")))
	}
	if cs, ok := params["charset"]; ok && !strings.EqualFold(cs, "utf-8") {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, fmt.Sprintf("unsupported charset %q", cs))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxJSONBytes+1))
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeDIDDocumentMismatch, "read did:web response body", err)
	}
	if len(body) > protocol.MaxJSONBytes {
		return nil, registry.NewError(protocol.ErrCodePayloadTooLarge, "did:web response exceeds 256 KiB")
	}
	return body, nil
}

// ResolveDID resolves did via HTTPS using pinned CA and host routes, then verifies the document
// against anchored registry expectations and any offline pre-seeded trust root digest.
func (r *Resolver) ResolveDID(ctx context.Context, did string, exp protocol.DIDResolutionExpectation) (*protocol.DIDDocument, *ecdsa.PublicKey, string, error) {
	u, err := protocol.ParseDIDWebURL(did)
	if err != nil {
		return nil, nil, "", err
	}
	if exp.ExpectedKeyVersion == 0 && exp.ExpectedKeyID != "" {
		return nil, nil, "", registry.NewError(protocol.ErrCodeInvalidSchema, "expected key version must be >= 1")
	}
	raw, err := r.ResolveRawURL(ctx, u.String())
	if err != nil {
		return nil, nil, "", err
	}
	doc, pub, digest, err := protocol.VerifyResolvedDIDDocument(raw, did, exp)
	if err != nil {
		return nil, nil, "", err
	}
	r.mu.RLock()
	pre, hasPreseed := r.preseeded[did]
	r.mu.RUnlock()
	if hasPreseed && pre.DIDDocumentDigest != "" && digest != pre.DIDDocumentDigest {
		return nil, nil, "", registry.NewError(protocol.ErrCodeDIDDocumentMismatch, fmt.Sprintf("remote DID doc digest %s disagrees with preseeded %s", digest, pre.DIDDocumentDigest))
	}
	return doc, pub, digest, nil
}
