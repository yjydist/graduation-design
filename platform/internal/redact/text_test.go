package redact

import "testing"

func TestText(t *testing.T) {
	t.Parallel()
	const marker = "[REDACTED_SECRET]"
	const jws = "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJkaWQifQ.abcdefghijklmnopqrstuvwxyz_-"
	for _, tc := range []struct {
		name    string
		input   string
		secrets []string
		want    string
	}{
		{
			name:  "private and public PEM",
			input: "-----BEGIN EC PRIVATE KEY-----\nmaterial\n-----END EC PRIVATE KEY-----\n-----BEGIN PUBLIC KEY-----\npublic\n-----END PUBLIC KEY-----",
			want:  "[REDACTED_PRIVATE_KEY]\n-----BEGIN PUBLIC KEY-----\npublic\n-----END PUBLIC KEY-----",
		},
		{
			name:  "SD-JWT with key binding and trailing base64url punctuation",
			input: jws + "~WyJzYWx0MTIzNCIsImRvbWFpbiIsIkEiXQ~" + jws,
			want:  "[REDACTED_TOKEN]~[REDACTED_DISCLOSURE]~[REDACTED_TOKEN]",
		},
		{
			name:    "literal length and shared prefix",
			input:   "abcde abcdef abcdefghi",
			secrets: []string{"", "abcde", "abcdef", "abcdefghi"},
			want:    "abcde " + marker + " " + marker,
		},
		{name: "plain text", input: "status ~ready", want: "status ~ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Text(tc.input, marker, tc.secrets...); got != tc.want {
				t.Errorf("Text() = %q, want %q", got, tc.want)
			}
		})
	}
}
