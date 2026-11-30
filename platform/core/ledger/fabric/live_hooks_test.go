//go:build fabriclive

package fabric

import (
	"context"
	"time"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	cb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	gw "github.com/hyperledger/fabric-protos-go-apiv2/gateway"
	"github.com/hyperledger/fabric-protos-go-apiv2/ledger/rwset/kvrwset"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Test-only hooks compiled exclusively under -tags=fabriclive so production code
// in package fabric never exports Fabric SDK or gRPC types.

func LiveDialTLS(address, serverName, rootPath string, options ...grpc.DialOption) (*grpc.ClientConn, error) {
	return dialTLS(address, serverName, rootPath, options...)
}

func LiveDigestBytes(b []byte) []byte { return digestBytes(b) }

func LiveDecodeProto[T proto.Message](b []byte, dst T) (T, error) { return decodeProto(b, dst) }

func LiveEnvelopeHeader(b *Block, txIndex int) (*cb.Payload, *cb.ChannelHeader, error) {
	return envelopeHeader(b.Transactions[txIndex].envelope)
}

func LiveDeliverAndReceiveOnce(ctx context.Context, p *PeerClient, start, stop uint64) (*Block, error) {
	stream, err := p.deliver(ctx, start, stop)
	if err != nil {
		return nil, err
	}
	return receiveBlock(stream)
}

func LiveSendTimedProposal(ctx context.Context, p *PeerClient, method string, arg []byte, timestamp time.Time) (*pb.ProposalResponse, error) {
	_, raw, err := p.proposal(method, arg, nil)
	if err != nil {
		return nil, err
	}
	w, err := decodeProto(raw, &gw.ProposedTransaction{})
	if err != nil {
		return nil, err
	}
	prop, err := decodeProto(w.Proposal.ProposalBytes, &pb.Proposal{})
	if err != nil {
		return nil, err
	}
	hdr, err := decodeProto(prop.Header, &cb.Header{})
	if err != nil {
		return nil, err
	}
	ch, err := decodeProto(hdr.ChannelHeader, &cb.ChannelHeader{})
	if err != nil {
		return nil, err
	}
	ch.Timestamp = timestamppb.New(timestamp)
	hdr.ChannelHeader, err = proto.Marshal(ch)
	if err != nil {
		return nil, err
	}
	prop.Header, err = proto.Marshal(hdr)
	if err != nil {
		return nil, err
	}
	body, err := proto.Marshal(prop)
	if err != nil {
		return nil, err
	}
	sig, err := p.signer(digestBytes(body))
	if err != nil {
		return nil, err
	}
	return pb.NewEndorserClient(p.conn).ProcessProposal(ctx, &pb.SignedProposal{ProposalBytes: body, Signature: sig})
}

func LiveRecoverWithSubmit(ctx context.Context, j Journal, key string, override func(context.Context, *client.Transaction) error) (*Operation, error) {
	return j.recoverWithSubmit(ctx, key, override)
}

func LiveParseCorruptDataHash(b *Block) error {
	corrupt := proto.CloneOf(b.raw)
	corrupt.Header.DataHash[0] ^= 1
	_, err := parseBlock(corrupt)
	return err
}

func LiveCloneBlockWithInjectedKV(b *Block, key string) *Block {
	injected := *b
	write := func(val string) []*kvrwset.KVWrite { return []*kvrwset.KVWrite{{Key: key, Value: []byte(val)}} }
	injected.Transactions = []BlockTx{
		{ID: "first", Index: 0, code: pb.TxValidationCode_VALID, ValidationCode: pb.TxValidationCode_VALID.String(), writes: write("one")},
		{ID: "invalid", Index: 1, code: pb.TxValidationCode_MVCC_READ_CONFLICT, ValidationCode: pb.TxValidationCode_MVCC_READ_CONFLICT.String(), writes: write("wrong")},
		{ID: "last", Index: 2, code: pb.TxValidationCode_VALID, ValidationCode: pb.TxValidationCode_VALID.String(), writes: write("two")},
	}
	return &injected
}

func LiveFollowOnceWithConn(ctx context.Context, rt *Online, base *PeerClient, conn *grpc.ClientConn) error {
	reader := *base
	reader.conn = conn
	return rt.followOnce(ctx, &reader)
}
