package fabric

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strconv"

	"github.com/hyperledger/fabric-gateway/pkg/identity"
	cb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	"github.com/hyperledger/fabric-protos-go-apiv2/ledger/rwset"
	"github.com/hyperledger/fabric-protos-go-apiv2/ledger/rwset/kvrwset"
	msp "github.com/hyperledger/fabric-protos-go-apiv2/msp"
	ab "github.com/hyperledger/fabric-protos-go-apiv2/orderer"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"grad/framework/ledger"
	"grad/protocol/registry"
)

// ErrInvalidPeerBlock indicates a malformed or integrity-failed block returned by a Fabric Peer.
var ErrInvalidPeerBlock = errors.New("invalid block from Peer")

// Point identifies a Fabric block by height and ASN.1 header hash.
type Point = ledger.Point

// Block represents a parsed and integrity-checked Fabric block without exposing protobuf types.
type Block struct {
	Point
	ChannelID    string
	Parent       string
	ConfigDigest string
	Transactions []BlockTx

	raw *cb.Block
}

// BlockTx represents one transaction inside a Fabric block along with its validation code and write count.
type BlockTx struct {
	Index            int                 `json:"transactionIndex"`
	ID               string              `json:"txId"`
	ValidationCode   string              `json:"validationCode"`
	Chaincode        string              `json:"chaincode"`
	Creator          registry.Management `json:"creator"`
	DefinitionChange bool                `json:"-"`

	code     pb.TxValidationCode
	envelope *cb.Envelope
	writes   []*kvrwset.KVWrite
}

// WriteCount returns the number of registry KV writes recorded in this transaction.
func (t BlockTx) WriteCount() int { return len(t.writes) }

// RegistryWrite records a registry key written or deleted by a transaction.
type RegistryWrite struct {
	Key     string
	Value   []byte
	Deleted bool
}

// ProposedRegistryWrites returns copies of the registry writes in the transaction.
// Writes from rejected transactions are evidence only. Only VALID transactions
// contribute writes to the applied version history.
func (t BlockTx) ProposedRegistryWrites() ([]RegistryWrite, error) {
	writes := t.writes
	if t.code != pb.TxValidationCode_VALID && t.envelope != nil {
		payload, header, err := envelopeHeader(t.envelope)
		if err != nil {
			return nil, err
		}
		if cb.HeaderType(header.Type) == cb.HeaderType_ENDORSER_TRANSACTION {
			transaction, err := decodeProto(payload.Data, &pb.Transaction{})
			if err != nil {
				return nil, err
			}
			for _, action := range transaction.Actions {
				chaincodeAction, err := decodeChaincodeAction(action.GetPayload())
				if err != nil {
					return nil, err
				}
				set, err := decodeWriteSet(chaincodeAction.Results, t.ID)
				if err != nil {
					return nil, err
				}
				for _, ns := range set.NsRwset {
					if ns.Namespace == registry.Registry {
						kv, err := decodeProto(ns.Rwset, &kvrwset.KVRWSet{})
						if err != nil {
							return nil, err
						}
						writes = append(writes, kv.Writes...)
					}
				}
			}
		}
	}
	var out []RegistryWrite
	for _, write := range writes {
		out = append(out, RegistryWrite{Key: write.Key, Value: bytes.Clone(write.Value), Deleted: write.IsDelete})
	}
	return out, nil
}

func digestBytes(b []byte) []byte {
	d := sha256.Sum256(b)
	return d[:]
}

func decodeProto[T proto.Message](b []byte, dst T) (T, error) {
	err := proto.Unmarshal(b, dst)
	return dst, err
}

func headerHash(h *cb.BlockHeader) string {
	der, _ := asn1.Marshal(struct {
		Number       *big.Int
		PreviousHash []byte
		DataHash     []byte
	}{new(big.Int).SetUint64(h.Number), h.PreviousHash, h.DataHash})
	return registry.Digest(der)
}

func envelopeHeader(envelope *cb.Envelope) (*cb.Payload, *cb.ChannelHeader, error) {
	payload, err := decodeProto(envelope.GetPayload(), &cb.Payload{})
	if err != nil || payload.GetHeader() == nil {
		return nil, nil, fmt.Errorf("invalid transaction payload or header: %v", err)
	}
	ch, err := decodeProto(payload.Header.ChannelHeader, &cb.ChannelHeader{})
	return payload, ch, err
}

// ReadBlockFile reads a serialized Fabric block file (such as genesis.pb) and verifies its integrity.
func ReadBlockFile(path string) (*Block, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeBlock(b)
}

// DecodeBlock unmarshals a serialized common.Block and verifies its integrity.
func DecodeBlock(data []byte) (*Block, error) {
	raw, err := decodeProto(data, &cb.Block{})
	if err != nil {
		return nil, err
	}
	return parseBlock(raw)
}

func parseBlock(raw *cb.Block) (*Block, error) {
	h := raw.GetHeader()
	if h == nil || raw.GetData() == nil || len(raw.Data.Data) == 0 ||
		(h.Number == 0 && len(h.PreviousHash) != 0) || (h.Number > 0 && len(h.PreviousHash) != 32) {
		return nil, fmt.Errorf("incomplete Fabric block")
	}
	digest := sha256.New()
	for _, data := range raw.Data.Data {
		digest.Write(data)
	}
	if hex.EncodeToString(digest.Sum(nil)) != hex.EncodeToString(h.DataHash) {
		return nil, fmt.Errorf("block %d data hash mismatch", h.Number)
	}
	b := &Block{
		Point:  Point{Number: h.Number, Hash: headerHash(h)},
		Parent: hex.EncodeToString(h.PreviousHash),
		raw:    raw,
	}
	index := int(cb.BlockMetadataIndex_TRANSACTIONS_FILTER)
	var filter []byte
	if len(raw.GetMetadata().GetMetadata()) > index {
		filter = raw.Metadata.Metadata[index]
	}
	// configtxgen's genesis has no validation filter before a Peer joins.
	if !(h.Number == 0 && len(filter) == 0 && len(raw.Data.Data) == 1) && len(filter) != len(raw.Data.Data) {
		return nil, fmt.Errorf("block %d transaction validation metadata length mismatch", h.Number)
	}
	for n, data := range raw.Data.Data {
		t := BlockTx{Index: n}
		if len(filter) > 0 {
			t.code = pb.TxValidationCode(filter[n])
			if _, ok := pb.TxValidationCode_name[int32(t.code)]; !ok || t.code == pb.TxValidationCode_NOT_VALIDATED {
				return nil, fmt.Errorf("block %d transaction %d has unknown validation code %d", h.Number, n, t.code)
			}
			t.ValidationCode = t.code.String()
		} else {
			t.ValidationCode = pb.TxValidationCode_VALID.String()
		}
		env, err := decodeProto(data, &cb.Envelope{})
		if err != nil {
			if t.code != pb.TxValidationCode_VALID {
				b.Transactions = append(b.Transactions, t)
				continue
			}
			return nil, err
		}
		t.envelope = env
		payload, ch, err := envelopeHeader(env)
		if err != nil {
			if t.code != pb.TxValidationCode_VALID {
				b.Transactions = append(b.Transactions, t)
				continue
			}
			return nil, err
		}
		if ch.ChannelId == "" || (b.ChannelID != "" && ch.ChannelId != b.ChannelID) {
			return nil, fmt.Errorf("block %d unexpected channel %q", h.Number, ch.ChannelId)
		}
		b.ChannelID = ch.ChannelId
		t.ID = ch.TxId
		switch cb.HeaderType(ch.Type) {
		case cb.HeaderType_CONFIG:
			if t.code != pb.TxValidationCode_VALID || len(raw.Data.Data) != 1 {
				return nil, fmt.Errorf("block %d invalid config transaction", h.Number)
			}
			config, err := decodeProto(payload.Data, &cb.ConfigEnvelope{})
			if err != nil || config.GetConfig().GetChannelGroup() == nil {
				return nil, fmt.Errorf("block %d missing config: %v", h.Number, err)
			}
			c, err := proto.MarshalOptions{Deterministic: true}.Marshal(config.Config)
			if err != nil {
				return nil, err
			}
			b.ConfigDigest = registry.Digest(c)
		case cb.HeaderType_ENDORSER_TRANSACTION:
			t.Creator, t.Chaincode, err = transactionIdentity(payload, ch)
			if err != nil && t.code == pb.TxValidationCode_VALID {
				return nil, err
			}
			if t.code == pb.TxValidationCode_VALID {
				if err := parseWrites(payload.Data, &t); err != nil {
					return nil, err
				}
			}
		default:
			if t.code == pb.TxValidationCode_VALID {
				return nil, fmt.Errorf("block %d unexpected valid transaction type %d", h.Number, ch.Type)
			}
		}
		b.Transactions = append(b.Transactions, t)
	}
	if h.Number == 0 && b.ConfigDigest == "" {
		return nil, fmt.Errorf("genesis is missing channel config")
	}
	return b, nil
}

func transactionIdentity(payload *cb.Payload, ch *cb.ChannelHeader) (registry.Management, string, error) {
	sh, err := decodeProto(payload.GetHeader().GetSignatureHeader(), &cb.SignatureHeader{})
	if err != nil {
		return registry.Management{}, "", err
	}
	id, err := decodeProto(sh.Creator, &msp.SerializedIdentity{})
	if err != nil {
		return registry.Management{}, "", err
	}
	cert, err := identity.CertificateFromPEM(id.IdBytes)
	if err != nil {
		return registry.Management{}, "", err
	}
	digest := sha256.New()
	digest.Write(sh.Nonce)
	digest.Write(sh.Creator)
	if ch.TxId != hex.EncodeToString(digest.Sum(nil)) {
		return registry.Management{}, "", fmt.Errorf("transaction %s ID does not bind the creator and nonce", ch.TxId)
	}
	ext, err := decodeProto(ch.Extension, &pb.ChaincodeHeaderExtension{})
	if err != nil || ext.GetChaincodeId().GetName() == "" {
		return registry.Management{}, "", fmt.Errorf("transaction %s has no chaincode: %v", ch.TxId, err)
	}
	return registry.Management{MSPID: id.Mspid, CertificateSHA256: registry.Digest(cert.Raw)}, ext.ChaincodeId.Name, nil
}

func parseWrites(data []byte, t *BlockTx) error {
	tx, err := decodeProto(data, &pb.Transaction{})
	if err != nil || len(tx.Actions) != 1 {
		return fmt.Errorf("transaction %s invalid actions: %v", t.ID, err)
	}
	cc, err := decodeChaincodeAction(tx.Actions[0].GetPayload())
	if err != nil || cc.GetChaincodeId().GetName() != t.Chaincode {
		return fmt.Errorf("transaction %s has inconsistent chaincode action: %v", t.ID, err)
	}
	set, err := decodeWriteSet(cc.Results, t.ID)
	if err != nil {
		return err
	}
	for _, ns := range set.NsRwset {
		if ns.Namespace != registry.Registry && ns.Namespace != "_lifecycle" {
			continue
		}
		kv, err := decodeProto(ns.Rwset, &kvrwset.KVRWSet{})
		if err != nil {
			return err
		}
		if ns.Namespace == registry.Registry {
			t.writes = append(t.writes, kv.Writes...)
		} else {
			for _, w := range kv.Writes {
				if w.Key == "namespaces/metadata/"+registry.Registry ||
					w.Key == "namespaces/fields/"+registry.Registry+"/Sequence" ||
					w.Key == "namespaces/fields/"+registry.Registry+"/ValidationInfo" ||
					w.Key == "namespaces/fields/"+registry.Registry+"/EndorsementInfo" ||
					w.Key == "namespaces/fields/"+registry.Registry+"/Collections" {
					t.DefinitionChange = true
				}
			}
		}
	}
	return nil
}

func decodeChaincodeAction(raw []byte) (*pb.ChaincodeAction, error) {
	action, err := decodeProto(raw, &pb.ChaincodeActionPayload{})
	if err != nil {
		return nil, err
	}
	response, err := decodeProto(action.GetAction().GetProposalResponsePayload(), &pb.ProposalResponsePayload{})
	if err != nil {
		return nil, err
	}
	return decodeProto(response.Extension, &pb.ChaincodeAction{})
}

func decodeWriteSet(raw []byte, txID string) (*rwset.TxReadWriteSet, error) {
	set, err := decodeProto(raw, &rwset.TxReadWriteSet{})
	if err != nil || set.DataModel != rwset.TxReadWriteSet_KV {
		return nil, fmt.Errorf("transaction %s invalid read/write set: %v", txID, err)
	}
	return set, nil
}

// Height queries qscc GetChainInfo directly on the pinned peer.
func (p *PeerClient) Height(ctx context.Context) (uint64, error) {
	b, err := p.Direct(ctx, "qscc", "GetChainInfo", p.channel)
	if err != nil {
		return 0, err
	}
	info, err := decodeProto(b, &cb.BlockchainInfo{})
	return info.GetHeight(), err
}

// GetBlock queries qscc GetBlockByNumber directly on the pinned peer and parses it.
func (p *PeerClient) GetBlock(ctx context.Context, n uint64) (*Block, error) {
	return p.QueryBlock(ctx, "GetBlockByNumber", strconv.FormatUint(n, 10))
}

// QueryBlock executes a qscc block query (GetBlockByNumber / GetBlockByTxID) and validates the block.
func (p *PeerClient) QueryBlock(ctx context.Context, method, value string) (*Block, error) {
	b, err := p.Direct(ctx, "qscc", method, p.channel, value)
	if err != nil {
		return nil, err
	}
	result, err := DecodeBlock(b)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPeerBlock, err)
	}
	if result.ChannelID != "" && result.ChannelID != p.channel {
		return nil, fmt.Errorf("%w: unexpected block channel %q", ErrInvalidPeerBlock, result.ChannelID)
	}
	return result, nil
}

func (p *PeerClient) signedEnvelope(kind cb.HeaderType, data []byte) (*cb.Envelope, error) {
	id := p.gateway.Identity()
	creator, err := proto.Marshal(&msp.SerializedIdentity{Mspid: id.MspID(), IdBytes: id.Credentials()})
	if err != nil {
		return nil, err
	}
	sh, err := proto.Marshal(&cb.SignatureHeader{Creator: creator})
	if err != nil {
		return nil, err
	}
	ch, err := proto.Marshal(&cb.ChannelHeader{Type: int32(kind), ChannelId: p.channel, Timestamp: timestamppb.Now()})
	if err != nil {
		return nil, err
	}
	payload, err := proto.Marshal(&cb.Payload{Header: &cb.Header{SignatureHeader: sh, ChannelHeader: ch}, Data: data})
	if err != nil {
		return nil, err
	}
	sig, err := p.signer(digestBytes(payload))
	if err != nil {
		return nil, err
	}
	return &cb.Envelope{Payload: payload, Signature: sig}, nil
}

func (p *PeerClient) deliver(ctx context.Context, start, stop uint64) (pb.Deliver_DeliverClient, error) {
	pos := func(n uint64) *ab.SeekPosition {
		return &ab.SeekPosition{Type: &ab.SeekPosition_Specified{Specified: &ab.SeekSpecified{Number: n}}}
	}
	seek, err := proto.Marshal(&ab.SeekInfo{Start: pos(start), Stop: pos(stop), Behavior: ab.SeekInfo_BLOCK_UNTIL_READY})
	if err != nil {
		return nil, err
	}
	env, err := p.signedEnvelope(cb.HeaderType_DELIVER_SEEK_INFO, seek)
	if err != nil {
		return nil, err
	}
	stream, err := pb.NewDeliverClient(p.conn).Deliver(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(env); err != nil {
		return nil, err
	}
	if err := stream.CloseSend(); err != nil {
		return nil, err
	}
	return stream, nil
}

func receiveBlock(stream pb.Deliver_DeliverClient) (*Block, error) {
	result, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	switch v := result.Type.(type) {
	case *pb.DeliverResponse_Block:
		return parseBlock(v.Block)
	case *pb.DeliverResponse_Status:
		return nil, fmt.Errorf("Peer Deliver status %s", v.Status)
	default:
		return nil, fmt.Errorf("unexpected Peer Deliver response %T", v)
	}
}
