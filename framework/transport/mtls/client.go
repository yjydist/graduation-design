package mtls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"
)

// NewMTLSClient loads a service client certificate/key pair and a pinned server CA.
// Redirects are forbidden so service credentials are never forwarded across hops.
func NewMTLSClient(certPath, keyPath, caPath string) (*http.Client, error) {
	material, err := LoadMaterial(certPath, keyPath, caPath)
	if err != nil {
		return nil, err
	}
	return NewClient(&tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      material.RootCAs,
		Certificates: []tls.Certificate{material.Certificate},
	}, 30*time.Second), nil
}

// Material holds a local service identity and the CA roots for its peers.
type Material struct {
	Certificate tls.Certificate
	RootCAs     *x509.CertPool
}

// LoadMaterial loads the service key pair and trusted CA bundle from disk.
func LoadMaterial(certPath, keyPath, caPath string) (Material, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return Material{}, fmt.Errorf("load service TLS key pair: %w", err)
	}
	raw, err := os.ReadFile(caPath)
	if err != nil {
		return Material{}, fmt.Errorf("read service TLS CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(raw) {
		return Material{}, errors.New("invalid service TLS CA")
	}
	return Material{Certificate: cert, RootCAs: roots}, nil
}

// NewClient builds a bounded service client with no redirect forwarding.
// It takes ownership of config, which callers must not modify after construction.
func NewClient(config *tls.Config, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: &http.Transport{TLSClientConfig: config},
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("service channel redirects forbidden")
		},
	}
}
