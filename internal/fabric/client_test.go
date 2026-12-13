package fabric

import (
	"testing"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type endorsementStatus struct{ error }

func (e endorsementStatus) GRPCStatus() *status.Status { return status.Convert(e.error) }

func (e endorsementStatus) As(target any) bool {
	endorsement, ok := target.(**client.EndorseError)
	if ok {
		*endorsement = &client.EndorseError{}
	}
	return ok
}

func TestSubmitRetriesOnlyBeforeBroadcast(t *testing.T) {
	pending := status.Error(codes.FailedPrecondition, "no peer combination can satisfy the endorsement policy")
	for _, test := range []struct {
		failure      error
		wantAttempts int
	}{{endorsementStatus{pending}, 2}, {pending, 1}, {endorsementStatus{status.Error(codes.Aborted, "UNAUTHORIZED")}, 1}} {
		attempts := 0
		_, err := submitWhenDiscoverable(t.Context(), func() ([]byte, error) {
			attempts++
			if attempts == 1 {
				return nil, test.failure
			}
			return nil, nil
		})
		if attempts != test.wantAttempts || (err == nil) != (test.wantAttempts == 2) {
			t.Fatalf("%v attempts=%d error=%v", test.failure, attempts, err)
		}
	}
}

func TestRegistryError(t *testing.T) {
	for _, code := range []string{protocol.TaskCancelled, protocol.Unauthorized, protocol.DIDKeyPurposeInvalid} {
		err := registryError(status.Error(codes.Aborted, "endorsement failure: "+code+": task"))
		failure, ok := err.(*protocol.Error)
		if !ok || failure.Code != code || failure.Object != "task" {
			t.Fatalf("unexpected rejection %v", err)
		}
	}
	if parseRejection("NO_UNAUTHORIZED") != nil {
		t.Fatal("matched a partial code")
	}
	err := registryError(status.Error(codes.Aborted, "endorsement failure: ANCESTOR_INACTIVE: G1: REVOKED"))
	want := protocol.Error{Code: protocol.AncestorInactive, Object: "G1", Reason: protocol.Revoked}
	if rejection, ok := err.(*protocol.Error); !ok || *rejection != want {
		t.Fatalf("lost the grant rejection reason: %#v", err)
	}
}
