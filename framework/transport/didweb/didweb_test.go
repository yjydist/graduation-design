package didweb_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/transport/didweb"
	"grad/protocol"
	"grad/protocol/registry"
)

func mustGenKeyPair(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	priv, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	pubHex, err := protocol.FormatAppPublicKey(&priv.PublicKey)
	require.NoError(t, err)
	return priv, pubHex
}

func TestDIDWebControlledHTTPSAndNegatives(t *testing.T) {
	now := time.Now().UTC()
	ca, err := didweb.NewCertificateAuthority("didweb-test-root", now)
	require.NoError(t, err)
	caPool, err := didweb.ParseTestCAPublic(ca.CertPEM)
	require.NoError(t, err)

	certs := make(map[string]*didweb.HostTLSCert, len(didweb.ControlledTestDomains))
	for _, host := range didweb.ControlledTestDomains {
		hc, err := ca.IssueHostCert(host, now)
		require.NoError(t, err)
		certs[host] = hc
	}

	privT, pubTHex := mustGenKeyPair(t)
	privU, pubUHex := mustGenKeyPair(t)
	privB, pubBHex := mustGenKeyPair(t)
	privC, pubCHex := mustGenKeyPair(t)

	docT, err := protocol.NewDIDDocument("did:web:t.local", "did:web:t.local#key-1", &privT.PublicKey, protocol.KeyPurposeAssertionMethod)
	require.NoError(t, err)
	rawT, err := protocol.MarshalJCS(docT)
	require.NoError(t, err)
	digestT, err := docT.Digest()
	require.NoError(t, err)

	docU, err := protocol.NewDIDDocument("did:web:a.local:u", "did:web:a.local:u#key-1", &privU.PublicKey, protocol.KeyPurposeAuthentication)
	require.NoError(t, err)
	rawU, err := protocol.MarshalJCS(docU)
	require.NoError(t, err)
	digestU, err := docU.Digest()
	require.NoError(t, err)

	docB, err := protocol.NewDIDDocument("did:web:b.local:b1", "did:web:b.local:b1#key-1", &privB.PublicKey)
	require.NoError(t, err)
	rawB, err := protocol.MarshalJCS(docB)
	require.NoError(t, err)
	digestB, err := docB.Digest()
	require.NoError(t, err)

	docC, err := protocol.NewDIDDocument("did:web:c.local", "did:web:c.local#key-1", &privC.PublicKey)
	require.NoError(t, err)
	rawC, err := protocol.MarshalJCS(docC)
	require.NoError(t, err)
	digestC, err := docC.Digest()
	require.NoError(t, err)

	srv, err := didweb.NewDIDWebServer(certs, map[string][]byte{
		"did:web:t.local":    rawT,
		"did:web:a.local:u":  rawU,
		"did:web:b.local:b1": rawB,
		"did:web:c.local":    rawC,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = srv.Close() })

	resolver, err := didweb.NewResolver(caPool, srv.Routes())
	require.NoError(t, err)

	preT := protocol.RootPreseed{
		DID:               "did:web:t.local",
		KeyID:             "did:web:t.local#key-1",
		KeyVersion:        1,
		PublicKeyHex:      pubTHex,
		DIDDocumentDigest: digestT,
		RawDocument:       rawT,
	}
	_, err = resolver.RegisterPreseed(preT)
	require.NoError(t, err)

	ctx := context.Background()

	// Positive offline preseed & online resolution checks.
	_, _, err = resolver.ResolvePreseededKey("did:web:t.local", "did:web:t.local#key-1", 1, protocol.KeyPurposeAssertionMethod, pubTHex)
	require.NoError(t, err)

	_, _, gotDigest, err := resolver.ResolveDID(ctx, "did:web:t.local", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestT,
		ExpectedKeyID:        "did:web:t.local#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubTHex,
		RequiredPurpose:      protocol.KeyPurposeAssertionMethod,
	})
	require.NoError(t, err)
	assert.Equal(t, digestT, gotDigest)

	_, _, _, err = resolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      protocol.KeyPurposeAuthentication,
	})
	require.NoError(t, err)

	_, _, _, err = resolver.ResolveDID(ctx, "did:web:b.local:b1", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestB,
		ExpectedKeyID:        "did:web:b.local:b1#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubBHex,
		RequiredPurpose:      protocol.KeyPurposeAssertionMethod,
	})
	require.NoError(t, err)

	_, _, _, err = resolver.ResolveDID(ctx, "did:web:c.local", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestC,
		ExpectedKeyID:        "did:web:c.local#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubCHex,
		RequiredPurpose:      protocol.KeyPurposeAuthentication,
	})
	require.NoError(t, err)

	// Concurrent RegisterPreseed + ResolvePreseededKey + ResolveDID under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := resolver.RegisterPreseed(preT)
			assert.NoError(t, err)
			_, _, err = resolver.ResolvePreseededKey("did:web:t.local", "did:web:t.local#key-1", 1, protocol.KeyPurposeAssertionMethod, pubTHex)
			assert.NoError(t, err)
			_, _, _, err = resolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{
				ExpectedDigest:       digestU,
				ExpectedKeyID:        "did:web:a.local:u#key-1",
				ExpectedKeyVersion:   1,
				ExpectedPublicKeyHex: pubUHex,
				RequiredPurpose:      protocol.KeyPurposeAuthentication,
			})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()

	// Negative 1: untrusted CA must reject TLS handshake.
	otherCA, err := didweb.NewCertificateAuthority("didweb-test-root", now)
	require.NoError(t, err)
	otherPool, err := didweb.ParseTestCAPublic(otherCA.CertPEM)
	require.NoError(t, err)
	untrustedResolver, err := didweb.NewResolver(otherPool, srv.Routes())
	require.NoError(t, err)
	_, _, _, err = untrustedResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{ExpectedDigest: digestU})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 2: hostname mismatch (server holds cert for b.local, dialed as a.local).
	wrongHostSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/did+json")
		_, _ = w.Write(rawU)
	}))
	wrongHostSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{certs["b.local"].TLSCert},
		MinVersion:   tls.VersionTLS13,
	}
	wrongHostSrv.StartTLS()
	t.Cleanup(wrongHostSrv.Close)
	wrongHostResolver, err := didweb.NewResolver(caPool, map[string]string{
		"a.local:443": strings.TrimPrefix(wrongHostSrv.URL, "https://"),
	})
	require.NoError(t, err)
	_, _, _, err = wrongHostResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 3: plaintext HTTP rejected.
	plainLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = plainLn.Close() })
	_, err = resolver.ResolveRawURL(ctx, "http://a.local/u/did.json")
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 4: tampered document digest rejected.
	_, _, _, err = resolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{
		ExpectedDigest: strings.Repeat("a", 64),
	})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 5: missing required key purpose rejected (u#key-1 lacks assertionMethod).
	_, _, _, err = resolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      protocol.KeyPurposeAssertionMethod,
	})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDKeyPurposeInvalid), "got %v", err)

	// Negative 6: keyVersion mismatch (#key-1 with version 2).
	_, _, _, err = resolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   2,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      protocol.KeyPurposeAuthentication,
	})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 7: wrong Content-Type header rejected.
	badCTServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(rawU)
	}))
	badCTServer.TLS = &tls.Config{
		Certificates: []tls.Certificate{certs["a.local"].TLSCert},
		MinVersion:   tls.VersionTLS13,
	}
	badCTServer.StartTLS()
	t.Cleanup(badCTServer.Close)
	badCTResolver, err := didweb.NewResolver(caPool, map[string]string{
		"a.local:443": strings.TrimPrefix(badCTServer.URL, "https://"),
	})
	require.NoError(t, err)
	_, _, _, err = badCTResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 8: HTTP 302 redirect rejected without following.
	redirectSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://b.local/u/did.json", http.StatusFound)
	}))
	redirectSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{certs["a.local"].TLSCert},
		MinVersion:   tls.VersionTLS13,
	}
	redirectSrv.StartTLS()
	t.Cleanup(redirectSrv.Close)
	redirectResolver, err := didweb.NewResolver(caPool, map[string]string{
		"a.local:443": strings.TrimPrefix(redirectSrv.URL, "https://"),
	})
	require.NoError(t, err)
	_, _, _, err = redirectResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Negative 9: response > 256 KiB returns PAYLOAD_TOO_LARGE.
	bigSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/did+json")
		_, _ = w.Write([]byte(strings.Repeat(" ", protocol.MaxJSONBytes+16)))
	}))
	bigSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{certs["a.local"].TLSCert},
		MinVersion:   tls.VersionTLS13,
	}
	bigSrv.StartTLS()
	t.Cleanup(bigSrv.Close)
	bigResolver, err := didweb.NewResolver(caPool, map[string]string{
		"a.local:443": strings.TrimPrefix(bigSrv.URL, "https://"),
	})
	require.NoError(t, err)
	_, _, _, err = bigResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, protocol.ErrCodePayloadTooLarge), "got %v", err)

	// Negative 10: unrouted external host refused without external network dial.
	_, _, _, err = resolver.ResolveDID(ctx, "did:web:external.example.com:u", protocol.DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "got %v", err)

	// Positive + Negative 11: NewMTLSResolver presents client cert to RequireAndVerifyClientCert server.
	mtlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/did+json")
		_, _ = w.Write(rawU)
	}))
	mtlsSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{certs["a.local"].TLSCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caPool,
		MinVersion:   tls.VersionTLS13,
	}
	mtlsSrv.StartTLS()
	t.Cleanup(mtlsSrv.Close)
	mtlsRoutes := map[string]string{"a.local:443": strings.TrimPrefix(mtlsSrv.URL, "https://")}
	noClientCertResolver, err := didweb.NewResolver(caPool, mtlsRoutes)
	require.NoError(t, err)
	_, _, _, err = noClientCertResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{ExpectedDigest: digestU})
	assert.True(t, registry.HasCode(err, protocol.ErrCodeDIDDocumentMismatch), "expected mTLS failure without client cert, got %v", err)

	clientPriv, _ := mustGenKeyPair(t)
	clientTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(9001),
		Subject:      pkix.Name{CommonName: "client.b.local"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTmpl, ca.Cert, &clientPriv.PublicKey, ca.Key)
	require.NoError(t, err)
	clientCert := tls.Certificate{
		Certificate: [][]byte{clientDER},
		PrivateKey:  clientPriv,
	}
	mtlsResolver, err := didweb.NewMTLSResolver(caPool, mtlsRoutes, clientCert)
	require.NoError(t, err)
	_, _, gotMTLSDig, err := mtlsResolver.ResolveDID(ctx, "did:web:a.local:u", protocol.DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      protocol.KeyPurposeAuthentication,
	})
	require.NoError(t, err)
	assert.Equal(t, digestU, gotMTLSDig)

	// Nil receiver and zero-value Resolver must not panic on RegisterPreseed.
	var nilResolver *didweb.Resolver
	_, err = nilResolver.RegisterPreseed(preT)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeInvalidSchema))
	zeroRes := &didweb.Resolver{}
	_, err = zeroRes.RegisterPreseed(preT)
	require.NoError(t, err)
}
