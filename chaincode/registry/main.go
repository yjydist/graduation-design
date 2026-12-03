// Registry exposes the public Fabric registration operations.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	api "grad/protocol/registry"

	"github.com/hyperledger/fabric-chaincode-go/v2/pkg/cid"
	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
)

// These values are bound into the build approved by the channel members.
var (
	channelID       string
	bootstrapDigest string
	initializer     string
	probeOne        string
	probeTwo        string
)

type registry struct{}

type transaction struct {
	stub   shim.ChaincodeStubInterface
	caller api.Management
	at     time.Time
	boot   api.Bootstrap
}

type binding struct {
	Domain  string `json:"domainId"`
	Subject string `json:"subjectId"`
	Role    string `json:"role"`
}

func (registry) Init(shim.ChaincodeStubInterface) *pb.Response {
	return shim.Error(api.ErrCodeUnauthorized)
}

func (registry) Invoke(stub shim.ChaincodeStubInterface) *pb.Response {
	method, args := stub.GetFunctionAndParameters()
	if len(args) != 1 {
		return shim.Error(api.ErrCodeInvalidStructure)
	}
	result, err := invoke(stub, method, []byte(args[0]))
	if err != nil {
		return shim.Error(err.Error())
	}
	return shim.Success(result)
}

func invoke(stub shim.ChaincodeStubInterface, method string, arg []byte) ([]byte, error) {
	if channelID == "" || stub.GetChannelID() != channelID {
		return nil, api.Reject(api.ErrCodeInvalidStructure)
	}
	if len(arg) > api.MaxJSONBytes {
		return nil, api.Reject(api.ErrCodePayloadTooLarge)
	}
	// All methods including Read require an authenticated Fabric channel X.509 identity.
	identity, err := cid.New(stub)
	if err != nil {
		return nil, api.Reject(api.ErrCodeUnauthorized)
	}
	msp, err := identity.GetMSPID()
	if err != nil || msp == "" {
		return nil, api.Reject(api.ErrCodeUnauthorized)
	}
	cert, err := identity.GetX509Certificate()
	if err != nil || cert == nil {
		return nil, api.Reject(api.ErrCodeUnauthorized)
	}
	if method == "Read" {
		key := string(arg)
		if !api.IsPublicReadKey(key) {
			return nil, api.Reject(api.ErrCodeInvalidStructure)
		}
		value, err := stub.GetState(key)
		if err != nil {
			return nil, api.Reject(api.ErrCodeStateUnavailable)
		}
		if len(value) == 0 {
			return nil, api.Reject(api.ErrCodeMissingDependency)
		}
		return value, nil
	}
	ts, err := stub.GetTxTimestamp()
	if err != nil || ts.CheckValid() != nil {
		return nil, api.Reject(api.ErrCodeInvalidStructure)
	}
	tx := transaction{
		stub:   stub,
		caller: api.Management{MSPID: msp, CertificateSHA256: api.Digest(cert.Raw)},
		at:     ts.AsTime(),
	}
	if method == "Probe" {
		// A probe has no shared business-state reads or writes.
		if tx.caller.String() != probeOne && tx.caller.String() != probeTwo {
			return nil, api.Reject(api.ErrCodeUnauthorized)
		}
		if len(arg) != 0 {
			return nil, api.Reject(api.ErrCodeInvalidStructure)
		}
		return nil, tx.put(api.ProbeKey(tx.caller), api.Probe{TxID: stub.GetTxID(), Identity: tx.caller})
	}
	if method == "Initialize" {
		return nil, tx.initialize(arg)
	}
	tx.boot, err = get[api.Bootstrap](stub, api.BootstrapKey)
	if err != nil {
		return nil, err
	}
	switch method {
	case "BootstrapDomain":
		err = dispatch(arg, tx.bootstrapDomain)
	case "CertifyDomain":
		err = dispatch(arg, tx.certifyDomain)
	case "RevokeCertification":
		err = dispatch(arg, tx.revokeCertification)
	case "SetDomainStatus":
		err = dispatch(arg, tx.setDomainStatus)
	case "UpdateAuthorityIdentity":
		err = dispatch(arg, tx.updateAuthorityIdentity)
	case "SetDomainAuthority":
		err = dispatch(arg, tx.setDomainAuthority)
	case "RegisterIdentity":
		err = dispatch(arg, tx.registerIdentity)
	case "SetIdentityStatus":
		err = dispatch(arg, tx.setIdentityStatus)
	case "RotateIdentity":
		err = dispatch(arg, tx.rotateIdentity)
	case "RecoverIdentity":
		err = dispatch(arg, tx.recoverIdentity)
	case "ProposeIdentityLink":
		err = dispatch(arg, tx.proposeIdentityLink)
	case "ApproveIdentityLink":
		err = dispatch(arg, tx.approveIdentityLink)
	case "RevokeIdentityLink":
		err = dispatch(arg, tx.revokeIdentityLink)
	case "RegisterCredential":
		err = dispatch(arg, tx.registerCredential)
	case "RevokeCredential":
		err = dispatch(arg, tx.revokeCredential)
	case "RegisterTask":
		err = dispatch(arg, tx.registerTask)
	case "CancelTask":
		err = dispatch(arg, tx.cancelTask)
	case "RegisterGrant":
		err = dispatch(arg, tx.registerGrant)
	case "SuspendGrant":
		err = dispatch(arg, tx.suspendGrant)
	case "ResumeGrant":
		err = dispatch(arg, tx.resumeGrant)
	case "RevokeGrant":
		err = dispatch(arg, tx.revokeGrant)
	case "ReplaceGrant":
		err = dispatch(arg, tx.replaceGrant)
	default:
		err = api.Reject(api.ErrCodeInvalidStructure)
	}
	return nil, err
}

func dispatch[T any](arg []byte, f func(T) error) error {
	var value T
	err := api.DecodeStrictJSONWithOptions(arg, &value, api.StrictJSONOptions{
		AllowOmittedFields: true,
		AllowNullSlice:     true,
	})
	if err != nil {
		if api.HasCode(err, api.ErrCodePayloadTooLarge) {
			return api.Reject(api.ErrCodePayloadTooLarge)
		}
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	return f(value)
}

func get[T any](stub shim.ChaincodeStubInterface, key string) (T, error) {
	var value T
	b, err := stub.GetState(key)
	if err != nil {
		return value, api.Reject(api.ErrCodeStateUnavailable)
	}
	if b == nil {
		return value, api.Reject(api.ErrCodeMissingDependency)
	}
	if err := json.Unmarshal(b, &value); err != nil {
		return value, api.Reject(api.ErrCodeStateUnavailable)
	}
	return value, nil
}

func (tx transaction) put(key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	if err := tx.stub.PutState(key, b); err != nil {
		return api.Reject(api.ErrCodeStateUnavailable)
	}
	return nil
}

func (tx transaction) del(key string) error {
	if err := tx.stub.DelState(key); err != nil {
		return api.Reject(api.ErrCodeStateUnavailable)
	}
	return nil
}

func (tx transaction) vacant(key string) error {
	b, err := tx.stub.GetState(key)
	if err != nil {
		return api.Reject(api.ErrCodeStateUnavailable)
	}
	if b != nil {
		return api.Reject(api.ErrCodeIDAlreadyUsed)
	}
	return nil
}

func (tx transaction) bound(b api.Bound) bool { return b.DeploymentID == tx.boot.DeploymentID() }

func (tx transaction) current(i api.Interval) bool {
	return i.Current(tx.at, api.PeerTimeWindow+api.ClockError)
}

// requireTrustRoot enforces that the transaction caller is the deployment's pinned T root
// management identity, returning TRUST_MANAGEMENT_FORBIDDEN uniformly across all T-only methods.
func (tx transaction) requireTrustRoot() error {
	if tx.caller != tx.boot.Root.Management {
		return api.Reject(api.ErrCodeTrustManagementForbidden)
	}
	return nil
}

func (tx transaction) bind(m api.Management, b binding) error {
	if m == tx.boot.Initializer || m == tx.boot.Root.Management || m.String() == probeOne || m.String() == probeTwo {
		return api.Reject(api.ErrCodeUnauthorized)
	}
	// Bootstrap-approved enrollments belong exclusively to their named
	// subjects, even before those subjects are registered.
	if m == tx.boot.ResourceManagement && (b.Subject != tx.boot.ResourceOwner || b.Role != api.EntityService) {
		return api.Reject(api.ErrCodeUnauthorized)
	}
	for _, creator := range tx.boot.TaskCreators {
		if m == creator.Management && (b.Subject != creator.Subject || b.Domain != creator.Domain || b.Role != api.EntityUser) {
			return api.Reject(api.ErrCodeUnauthorized)
		}
	}
	key := api.Key(api.KeyKindBinding, m.String())
	if err := tx.vacant(key); err != nil {
		return err
	}
	return tx.put(key, b)
}

// matchesBinding reports whether tx.caller equals m and holds ledger binding b.
// Missing or mismatched bindings return (false, nil); underlying ledger read/decode failures
// return (false, STATE_UNAVAILABLE) so storage faults are never disguised as authorization denials.
func (tx transaction) matchesBinding(m api.Management, b binding) (bool, error) {
	if tx.caller != m {
		return false, nil
	}
	actual, err := get[binding](tx.stub, api.Key(api.KeyKindBinding, m.String()))
	if err != nil {
		if api.HasCode(err, api.ErrCodeMissingDependency) {
			return false, nil
		}
		return false, err
	}
	return actual == b, nil
}

// requireBinding verifies that tx.caller holds (m, b), returning denyCode on authorization denial
// while propagating storage errors unchanged.
func (tx transaction) requireBinding(m api.Management, b binding, denyCode string) error {
	ok, err := tx.matchesBinding(m, b)
	if err != nil {
		return err
	}
	if !ok {
		return api.Reject(denyCode)
	}
	return nil
}

func (tx transaction) initialize(arg []byte) error {
	if tx.caller.String() != initializer {
		return api.Reject(api.ErrCodeUnauthorized)
	}
	if api.Digest(arg) != bootstrapDigest {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	if err := tx.vacant(api.BootstrapKey); err != nil {
		return err
	}
	return dispatch(arg, func(b api.Bootstrap) error {
		if !b.Valid() || b.ChannelID != channelID || b.Initializer != tx.caller {
			return api.Reject(api.ErrCodeInvalidStructure)
		}
		for _, rule := range b.AuthModeRules {
			key := api.Key(api.KeyKindMode, rule.ModeID)
			if err := tx.put(key, rule); err != nil {
				return err
			}
		}
		return tx.put(api.BootstrapKey, b)
	})
}

func main() {
	const dir = "/registry"
	ccid, err := os.ReadFile(filepath.Join(dir, "package-id"))
	if err != nil {
		log.Fatal(err)
	}
	load := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			log.Fatal(err)
		}
		return b
	}
	if channelID == "" || !api.IsDigest(bootstrapDigest) || initializer == "" || probeOne == "" || probeTwo == "" {
		log.Fatal("missing approved chaincode build bindings")
	}
	server := shim.ChaincodeServer{
		CCID: string(bytes.TrimSpace(ccid)), Address: "0.0.0.0:9999", CC: registry{},
		TLSProps: shim.TLSProperties{Key: load("server.key"), Cert: load("server.crt")},
	}
	if err := server.Start(); err != nil {
		log.Fatal(fmt.Errorf("chaincode server: %w", err))
	}
}
