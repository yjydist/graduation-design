// Package chaincode implements the Fabric authorization registry.
package chaincode

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-chaincode-go/v2/pkg/cid"
	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
)

// Registry restricts initialization to the root identity provisioned for this channel.
type Registry struct {
	Root    protocol.Root
	Channel string
}

func (r Registry) Init(shim.ChaincodeStubInterface) *pb.Response {
	return shim.Error(protocol.Unauthorized)
}

func (r Registry) Invoke(stub shim.ChaincodeStubInterface) *pb.Response {
	if r.Channel == "" || stub.GetChannelID() != r.Channel {
		return shim.Error(protocol.Unauthorized)
	}
	method, args := stub.GetFunctionAndParameters()
	for _, arg := range args {
		if len(arg) > protocol.MaxJSONBytes {
			return shim.Error(protocol.InvalidSchema)
		}
	}
	client, err := cid.New(stub)
	if err != nil {
		return shim.Error(protocol.Unauthorized)
	}
	cert, err := client.GetX509Certificate()
	if err != nil || cert == nil {
		return shim.Error(protocol.Unauthorized)
	}
	msp, err := client.GetMSPID()
	if err != nil {
		return shim.Error(protocol.Unauthorized)
	}
	caller := protocol.Management{Organization: msp, SubjectDigest: protocol.DigestBytes(cert.Raw)}
	if !caller.Valid() {
		return shim.Error(protocol.Unauthorized)
	}
	result, err := r.invoke(stub, caller, method, args)
	if err != nil {
		rejection, ok := err.(*protocol.Error)
		if !ok {
			return shim.Error(protocol.StateUnavailable)
		}
		message := rejection.Error()
		if rejection.Reason != "" {
			message = rejection.Code + ": " + rejection.Object + ": " + rejection.Reason
		}
		return shim.Error(message)
	}
	return shim.Success(result)
}

type transaction struct {
	stub    shim.ChaincodeStubInterface
	caller  protocol.Management
	root    protocol.Root
	at      int64
	changes []protocol.RegistryChange
}

func (r Registry) invoke(stub shim.ChaincodeStubInterface, caller protocol.Management, method string, args []string) ([]byte, error) {
	if method == "Read" {
		if len(args) != 1 || !PublicKey(args[0]) {
			return nil, protocol.Reject(protocol.InvalidSchema, "")
		}
		raw, err := stub.GetState(args[0])
		if err != nil {
			return nil, protocol.Reject(protocol.StateUnavailable, args[0])
		}
		if len(raw) == 0 {
			return nil, protocol.Reject(protocol.PathInvalid, args[0])
		}
		if strings.HasPrefix(args[0], "link/") {
			var link protocol.IdentityLink
			if err := protocol.Decode(raw, &link); err != nil {
				return nil, err
			}
			if link.Status == protocol.Active || link.Status == protocol.Pending {
				ts, err := stub.GetTxTimestamp()
				if err != nil || ts.CheckValid() != nil {
					return nil, protocol.Reject(protocol.InvalidSchema, "")
				}
				tx := transaction{stub: stub, at: ts.Seconds}
				if _, _, err := tx.linkParticipants(link); err != nil {
					if protocol.CodeOf(err) == protocol.StateUnavailable {
						return nil, err
					}
					link.Status = protocol.Revoked
				}
			}
			return protocol.MarshalCanonical(link)
		}
		return raw, nil
	}
	ts, err := stub.GetTxTimestamp()
	if err != nil || ts.CheckValid() != nil {
		return nil, protocol.Reject(protocol.InvalidSchema, "")
	}
	tx := transaction{stub: stub, caller: caller, root: r.Root, at: ts.Seconds}
	if method == "Initialize" {
		if len(args) != 0 {
			return nil, protocol.Reject(protocol.InvalidSchema, "")
		}
		return nil, tx.initialize()
	}

	if method == "VerifyChainState" {
		if len(args) != 2 || args[0] == "" {
			return nil, protocol.Reject(protocol.InvalidSchema, "")
		}
		now, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || now <= 0 {
			return nil, protocol.Reject(protocol.InvalidSchema, "")
		}
		snapshot, err := protocol.ReadChainSnapshot(stub.GetState, args[0], now)
		if err != nil {
			return nil, err
		}
		return protocol.MarshalCanonical(snapshot)
	}
	tx.root, err = read[protocol.Root](stub, protocol.RootKey)
	if err != nil {
		return nil, err
	}
	if method == "GetHistoryForKey" {
		if len(args) < 1 || len(args) > 2 || !PublicKey(args[0]) {
			return nil, protocol.Reject(protocol.InvalidSchema, "")
		}
		var before string
		if len(args) == 2 {
			before = args[1]
		}
		return tx.history(args[0], before)
	}
	if len(args) != 1 {
		return nil, protocol.Reject(protocol.InvalidSchema, "")
	}
	raw := []byte(args[0])
	switch method {
	case "RegisterDomain":
		err = dispatch(raw, tx.registerDomain)
	case "CertifyDomain":
		err = dispatch(raw, tx.certifyDomain)
	case "RevokeCertification":
		err = dispatch(raw, tx.revokeCertification)
	case "SetDomainStatus":
		err = dispatch(raw, tx.domainStatus)
	case "SetDomainAuthority":
		err = dispatch(raw, tx.domainAuthority)
	case "RegisterIdentity":
		err = dispatch(raw, tx.registerIdentity)
	case "SetIdentityStatus":
		err = dispatch(raw, tx.identityStatus)
	case "RotateKey":
		err = dispatch(raw, tx.rotateKey)
	case "ProposeIdentityLink":
		err = dispatch(raw, tx.proposeLink)
	case "RevokeIdentityLink":
		err = dispatch(raw, tx.revokeLink)
	case "ApproveIdentityLink":
		err = dispatch(raw, tx.approveLink)
	case "RegisterCredential":
		err = dispatch(raw, tx.registerCredential)
	case "RevokeCredential":
		err = dispatch(raw, tx.revokeCredential)
	case "RegisterTask":
		err = dispatch(raw, tx.registerTask)
	case "CancelTask":
		err = dispatch(raw, tx.cancelTask)
	case "RegisterGrant":
		err = dispatch(raw, tx.registerGrant)
	case "RevokeGrant", "SuspendGrant", "ResumeGrant":
		err = dispatch(raw, func(m protocol.Mutation) error { return tx.grantStatus(method, m) })
	case "ReplaceGrant":
		err = dispatch(raw, tx.replaceGrant)
	default:
		err = protocol.Reject(protocol.InvalidSchema, "")
	}
	if err != nil {
		return nil, err
	}
	return nil, tx.emit()
}

func dispatch[T any](raw []byte, fn func(T) error) error {
	var value T
	if err := protocol.Decode(raw, &value); err != nil {
		return err
	}
	return fn(value)
}

func PublicKey(key string) bool {
	if key == protocol.RootKey {
		return true
	}
	kind, id, ok := strings.Cut(key, "/")
	return ok && protocol.ValidRecordID(id) && slices.Contains(
		[]string{"domain", "certification", "identity", "credential", "task", "grant", "link"}, kind)
}

func read[T any](stub shim.ChaincodeStubInterface, key string) (T, error) {
	return protocol.ReadRecord[T](stub.GetState, key)
}

func (tx *transaction) vacant(key string) error {
	value, err := tx.stub.GetState(key)
	if err != nil {
		return protocol.Reject(protocol.StateUnavailable, key)
	}
	if len(value) != 0 {
		return protocol.Reject(protocol.StateConflict, key)
	}
	return nil
}

// Reserve room for the history envelope, timestamp and two 64-byte Fabric
// transaction IDs (entry and cursor), also covering the wallet page envelope.
const maxRecordBytes = protocol.MaxJSONBytes - 256

// stateGrowth accounts for future status changes with no change in payload.
// A task can be cancelled only once. Mutable authorities can cycle repeatedly.
func stateGrowth(record any) int {
	var state protocol.State
	switch r := record.(type) {
	case protocol.Task:
		return len(protocol.Cancelled) - len(r.Status)
	case protocol.Certification:
		return len(protocol.Revoked) - len(r.Status)
	case protocol.Credential:
		return len(protocol.Revoked) - len(r.Status)
	case protocol.IdentityLink:
		return len(protocol.Revoked) - len(r.Status)
	case protocol.Domain:
		state = r.State
	case protocol.Identity:
		state = r.State
	case protocol.Grant:
		state = r.State
	default:
		return 0
	}
	return len(protocol.Suspended) - len(state.Status) + 20 - len(strconv.FormatUint(state.Revision, 10))
}

func (tx *transaction) write(kind, id, status string, value any) error {
	key := kind
	if kind != protocol.RootKey {
		if !protocol.ValidRecordID(id) {
			return protocol.Reject(protocol.InvalidSchema, id)
		}
		key += "/" + id
	}
	// JSON for history and wallet pages can be larger than the canonical
	// ledger bytes, in particular when HTML characters are escaped.
	wire, err := json.Marshal(value)
	if err != nil || len(wire)+stateGrowth(value) > maxRecordBytes {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	raw, err := protocol.CanonicalJSON(wire)
	if err != nil {
		return err
	}
	if err := tx.stub.PutState(key, raw); err != nil {
		return protocol.Reject(protocol.StateUnavailable, id)
	}
	tx.changes = append(tx.changes, protocol.RegistryChange{Kind: kind, ID: id, Status: status})
	return nil
}

func (tx *transaction) emit() error {
	if len(tx.changes) == 0 {
		return nil
	}
	payload, err := json.Marshal(protocol.RegistryEvent{Changes: tx.changes})
	if err != nil {
		return err
	}
	return tx.stub.SetEvent(protocol.RegistryChanged, payload)
}

func (tx *transaction) initialize() error {
	if tx.caller != tx.root.Manager || !tx.root.Manager.Valid() {
		return protocol.Reject(protocol.Unauthorized, "")
	}
	if err := tx.vacant(protocol.RootKey); err != nil {
		return err
	}
	if !tx.root.ApplicationKey.Valid() || tx.root.KeyVersion != 1 {
		return protocol.Reject(protocol.InvalidSchema, "")
	}
	tx.root.Modes = protocol.RootModes()
	if err := tx.write(protocol.RootKey, "", protocol.Active, tx.root); err != nil {
		return err
	}
	return tx.emit()
}

// Fabric yields newest first. Resume strictly before the last page's
// oldest transaction so concurrent new commits cannot shift the cursor.
func (tx *transaction) history(key, before string) ([]byte, error) {
	iterator, err := tx.stub.GetHistoryForKey(key)
	if err != nil {
		return nil, protocol.Reject(protocol.StateUnavailable, key)
	}
	defer iterator.Close()
	page := protocol.HistoryPage{Entries: []protocol.HistoryEntry{}}
	// Envelope with a 64-byte transaction ID and the comma before each entry.
	remaining := protocol.MaxJSONBytes - 96
	for iterator.HasNext() {
		change, err := iterator.Next()
		if err != nil || change.GetTimestamp().CheckValid() != nil {
			return nil, protocol.Reject(protocol.StateUnavailable, key)
		}
		if before != "" {
			if change.TxId == before {
				before = ""
			}
			continue
		}
		entry := protocol.HistoryEntry{TxID: change.TxId, Unix: change.Timestamp.Seconds, Value: change.Value, Deleted: change.IsDelete}
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, protocol.Reject(protocol.StateUnavailable, key)
		}
		remaining -= len(encoded) + 1
		if remaining < 0 {
			if len(page.Entries) == 0 {
				return nil, protocol.Reject(protocol.InvalidSchema, key)
			}
			page.Before = page.Entries[len(page.Entries)-1].TxID
			break
		}
		page.Entries = append(page.Entries, entry)
	}
	if before != "" {
		return nil, protocol.Reject(protocol.InvalidSchema, key)
	}
	slices.Reverse(page.Entries)
	return protocol.MarshalCanonical(page)
}
