package chaincode

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	"github.com/hyperledger/fabric-protos-go-apiv2/ledger/queryresult"
	"github.com/hyperledger/fabric-protos-go-apiv2/msp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type ledgerStub struct {
	shim.ChaincodeStubInterface
	t            *testing.T
	state        map[string][]byte
	history      map[string][]*queryresult.KeyModification
	at           int64
	method       string
	args         []string
	creator      []byte
	failRead     string
	rootReads    int
	event        []byte
	writes       map[string][]byte
	pendingEvent []byte
	failEvent    bool
}

func (s *ledgerStub) GetChannelID() string                         { return "test-channel" }
func (s *ledgerStub) GetCreator() ([]byte, error)                  { return s.creator, nil }
func (s *ledgerStub) GetFunctionAndParameters() (string, []string) { return s.method, s.args }
func (s *ledgerStub) GetTxTimestamp() (*timestamppb.Timestamp, error) {
	return timestamppb.New(time.Unix(s.at, 0)), nil
}
func (s *ledgerStub) GetState(key string) ([]byte, error) {
	if key == s.failRead {
		return nil, errors.New("ledger unavailable")
	}
	if key == protocol.RootKey {
		s.rootReads++
	}
	return s.state[key], nil
}

// Only a successful invocation publishes its writes, history and event together.
func (s *ledgerStub) commit() {
	for key, value := range s.writes {
		s.state[key] = value
		s.history[key] = append(s.history[key], &queryresult.KeyModification{TxId: s.method, Value: value, Timestamp: &timestamppb.Timestamp{Seconds: s.at}})
	}
	if s.pendingEvent != nil {
		s.event = s.pendingEvent
	}
}

func (s *ledgerStub) PutState(key string, value []byte) error {
	s.writes[key] = value
	return nil
}
func (s *ledgerStub) SetEvent(name string, payload []byte) error {
	if name != protocol.RegistryChanged {
		s.t.Fatalf("event name %s", name)
	}
	if s.failEvent {
		return errors.New("event unavailable")
	}
	s.pendingEvent = payload
	return nil
}
func (s *ledgerStub) GetHistoryForKey(key string) (shim.HistoryQueryIteratorInterface, error) {
	return &historyIterator{changes: s.history[key]}, nil
}

type historyIterator struct {
	changes []*queryresult.KeyModification
}

func (h *historyIterator) HasNext() bool { return len(h.changes) > 0 }
func (h *historyIterator) Close() error  { return nil }
func (h *historyIterator) Next() (*queryresult.KeyModification, error) {
	last := len(h.changes) - 1
	next := h.changes[last]
	h.changes = h.changes[:last]
	return next, nil
}

type actor struct {
	identity protocol.Identity
	key      *ecdsa.PrivateKey
	creator  []byte
}

func newActor(t *testing.T, domain, id, role string) actor {
	t.Helper()
	key, err := protocol.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: id}}
	pub := &key.PublicKey
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	manager := protocol.Management{Organization: domain + "Msp", SubjectDigest: protocol.DigestBytes(der)}
	raw, err := proto.Marshal(&msp.SerializedIdentity{Mspid: manager.Organization, IdBytes: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})})
	if err != nil {
		t.Fatal(err)
	}
	did := "did:web:" + strings.ToLower(domain) + ".local:subjects:" + id
	encoded, err := protocol.EncodePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return actor{key: key, creator: raw, identity: protocol.Identity{
		ApplicationKey: protocol.ApplicationKey{DID: did, KeyID: did + "#key-1", KeyVersion: 1, DocumentDigest: protocol.DigestBytes([]byte(id)), PublicKey: encoded},
		Domain:         domain, Role: role, Manager: manager, AccountCommitment: protocol.DigestBytes([]byte("commit/" + id)),
	}}
}
