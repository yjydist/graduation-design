package protocol

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

type documentResolver func(context.Context, string) ([]byte, error)

func (f documentResolver) ResolveDID(ctx context.Context, did string) ([]byte, error) {
	return f(ctx, did)
}

func TestDIDCache(t *testing.T) {
	_, first, raw := fixtureKey(t, "first")
	_, second, other := fixtureKey(t, "second")
	var calls atomic.Int32
	resolver := documentResolver(func(_ context.Context, did string) ([]byte, error) {
		calls.Add(1)
		if did == first.DID {
			return raw, nil
		}
		return other, nil
	})
	cache := NewDIDCache(1)
	for _, record := range []ApplicationKey{first, first, second, first} {
		if _, err := cache.resolve(t.Context(), resolver, record, AssertionMethod); err != nil {
			t.Fatal(err)
		}
	}
	assertion, err := cache.resolve(t.Context(), resolver, first, AssertionMethod)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := cache.resolve(t.Context(), resolver, first, Authentication)
	if err != nil || holder != assertion {
		t.Fatalf("expected the verified public key to be reused: %v", err)
	}
	mismatch := first
	mismatch.PublicKey = second.PublicKey
	if _, err := cache.resolve(t.Context(), resolver, mismatch, Authentication); CodeOf(err) != DIDDocumentMismatch {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected three resolutions, got %d", calls.Load())
	}
	if _, err := cache.resolve(t.Context(), resolver, first, "unknown"); CodeOf(err) != DIDKeyPurposeInvalid {
		t.Fatal(err)
	}
	cache.Clear()
	denied := documentResolver(func(context.Context, string) ([]byte, error) { return nil, Reject(Unauthorized, first.DID) })
	if _, err := cache.resolve(t.Context(), denied, first, Authentication); CodeOf(err) != Unauthorized {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			cache.Clear()
			if _, err := cache.resolve(t.Context(), resolver, first, Authentication); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
}

// A changed digest selects a new document even when the DID and key ID stay the same.
func TestDIDCacheChangedDigestAndPurposes(t *testing.T) {
	_, first, raw := fixtureKey(t, "rotating")
	_, rotated, next := fixtureKey(t, "rotating")
	var doc DIDDocument
	if err := Decode(next, &doc); err != nil {
		t.Fatal(err)
	}
	doc.Authentication = nil
	next, err := MarshalCanonical(doc)
	if err != nil {
		t.Fatal(err)
	}
	rotated.DocumentDigest = DigestBytes(next)
	calls := 0
	resolver := documentResolver(func(context.Context, string) ([]byte, error) { calls++; return raw, nil })
	cache := NewDIDCache(2)
	before, err := cache.resolve(t.Context(), resolver, first, Authentication)
	if err != nil {
		t.Fatal(err)
	}
	raw = next
	after, err := cache.resolve(t.Context(), resolver, rotated, AssertionMethod)
	if err != nil || after.Equal(before) {
		t.Fatalf("expected a rotated key: %v", err)
	}
	if _, err := cache.resolve(t.Context(), resolver, rotated, Authentication); CodeOf(err) != DIDKeyPurposeInvalid {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("resolved %d documents", calls)
	}
}

func TestDIDWebURLRejectsUnsafeSegments(t *testing.T) {
	for _, did := range []string{"did:web:", "did:web:example.org:..", "did:web:example.org:%2f", "did:web:user%40example.org", "did:web:example.org:a%5Cb", "did:web:example.org:%252f", "did:web:example.org:%23fragment", "did:web:example.org:%3Fquery"} {
		if _, err := DIDWebURL(did); CodeOf(err) != InvalidSchema {
			t.Errorf("accepted %q", did)
		}
	}
}
