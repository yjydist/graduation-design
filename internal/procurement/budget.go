package procurement

import (
	"encoding/base64"
	"encoding/json"

	"grad/internal/protocol"
)

// fitsEvidence reserves space for the built-in procurement wallet before the
// request becomes immutable. It must not depend on which peer has caught up.
func (request pathRequest) fitsEvidence(rights protocol.Rights) bool {
	// Allow 3 KiB for domain certifications, 7 KiB for the four distinct
	// holder presentations and 2 KiB for the request, task metadata and KB-JWT.
	const envelope = 12 * 1024
	// Per grant, include the ES256 header, signature, DIDs, renewed credential
	// IDs, digests, timestamps and JSON framing, excluding the variable fields.
	const grantOverhead = 1280

	scope, err := json.Marshal(rights)
	if err != nil {
		return false
	}
	id, err := json.Marshal(request.ID)
	if err != nil {
		return false
	}
	// The ID appears in the task, request and leaf, then in each signed
	// grant's task ID, grant ID and (except at the root) parent ID.
	variable := len(scope) + 3*len(id)
	grant := grantOverhead + base64.RawURLEncoding.EncodedLen(variable)
	return envelope+variable+request.Depth*grant <= protocol.MaxJSONBytes
}
