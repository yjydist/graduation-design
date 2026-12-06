package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestCanonicalJSON(t *testing.T) {
	left, err := CanonicalJSON([]byte(` {"z":2,"a":9007199254740993} `))
	if err != nil || string(left) != `{"a":9007199254740993,"z":2}` {
		t.Fatalf("canonical JSON = %s, %v", left, err)
	}
	for _, raw := range [][]byte{[]byte(`{"a":1,"a":2}`), []byte(`{}{}`), bytes.Repeat([]byte(" "), MaxJSONBytes+1)} {
		if _, err := CanonicalJSON(raw); CodeOf(err) != InvalidSchema {
			t.Fatalf("expected INVALID_SCHEMA, got %v", err)
		}
	}
}

func TestAccountCommitment(t *testing.T) {
	salt := []byte("1234567890abcdef")
	first, err := AccountCommitment("A", "one", salt)
	if err != nil || !ValidDigest(first) {
		t.Fatalf("commitment = %q, %v", first, err)
	}
	if again, _ := AccountCommitment("A", "one", salt); again != first {
		t.Fatal("commitment changed for identical input")
	}
	if other, _ := AccountCommitment("B", "one", salt); other == first {
		t.Fatal("commitment does not bind domain")
	}
	if _, err := AccountCommitment("A", "one", salt[:15]); CodeOf(err) != InvalidSchema {
		t.Fatalf("short salt returned %v", err)
	}
}

func TestP256AndNonce(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := EncodePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := ParsePrivateKey(raw)
	if err != nil || !key.Equal(private) {
		t.Fatalf("private key round trip: %v", err)
	}
	if _, err := ParsePrivateKey(make([]byte, 32)); CodeOf(err) != InvalidSchema {
		t.Fatalf("zero scalar returned %v", err)
	}
	encoded, err := EncodePublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ParsePublicKey(encoded)
	if err != nil || !key.PublicKey.Equal(public) {
		t.Fatalf("public key round trip: %v", err)
	}
	if _, err := ParsePublicKey("04" + strings.Repeat("0", 128)); CodeOf(err) != InvalidSchema {
		t.Fatalf("off-curve point returned %v", err)
	}
	nonce := GenerateNonce()
	if err := ValidateNonce(nonce); err != nil || nonce == GenerateNonce() {
		t.Fatalf("nonce generation failed: %v", err)
	}
	for _, bad := range []string{nonce + "=", nonce + "\n", nonce[:42], strings.Repeat("A", 42) + "B"} {
		if err := ValidateNonce(bad); CodeOf(err) != InvalidSchema {
			t.Fatalf("expected INVALID_SCHEMA for %q, got %v", bad, err)
		}
	}
}
