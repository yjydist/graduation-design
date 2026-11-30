package interdomain

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"grad/platform/internal/httpx"
	"grad/platform/internal/mtls"
	"grad/protocol"
	"grad/protocol/registry"
)

// Bindings pins the peers and DID documents for one inter-domain listener.
type Bindings struct {
	Peers   map[string]PeerBinding
	DIDDocs map[string][]byte
}

type peerPins map[string]PeerBinding

func (pins peerPins) fromDomain(domain string, next http.HandlerFunc) http.HandlerFunc {
	role, did := TransportRole(domain)
	peer, hasPeer := pins[domain]
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := mtls.Caller(r)
		if !ok || !hasPeer || peer.Fingerprint == "" || id.Fingerprint != peer.Fingerprint || id.Role != role || id.DID != did {
			httpx.WriteDomainError(w, r, registry.NewError(registry.ErrCodeBindingMismatch, "internal service binding rejected"))
			return
		}
		next(w, r)
	}
}

// NewDIDDocHandler exposes the local DID documents to the pinned supplier peer.
func NewDIDDocHandler(domain string, cfg Bindings) (http.Handler, error) {
	mux, _, err := domainMux(domain, cfg)
	if err != nil {
		return nil, err
	}
	return httpx.JSONRoutes(mux), nil
}

func domainMux(domain string, cfg Bindings) (*http.ServeMux, peerPins, error) {
	if domain != "A" && domain != "B" && domain != "C" {
		return nil, nil, fmt.Errorf("interdomain listener requires domain A, B, or C")
	}
	mux := http.NewServeMux()
	pins := peerPins(maps.Clone(cfg.Peers))
	host := strings.ToLower(domain) + ".local"
	for did, doc := range cfg.DIDDocs {
		u, err := protocol.ParseDIDWebURL(did)
		if err != nil {
			return nil, nil, err
		}
		if u.Host != host {
			continue
		}
		raw := bytes.Clone(doc)
		mux.HandleFunc("GET "+host+u.Path, pins.fromDomain("C", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/did+json")
			_, _ = w.Write(raw)
		}))
	}
	return mux, pins, nil
}
