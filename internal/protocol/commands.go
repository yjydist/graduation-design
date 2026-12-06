package protocol

type CertifyDomainInput struct {
	Domain           string `json:"domain"`
	Token            string `json:"token"`
	ExpectedRevision uint64 `json:"expectedRevision"`
}

type StatusInput struct {
	Mutation
	Status string `json:"status"`
}

type AuthorityInput struct {
	Mutation
	Scope   string `json:"scope"`
	Subject string `json:"subject"`
}

type RotateInput struct {
	Mutation
	Key ApplicationKey `json:"key"`
}

type LinkApproval struct {
	Mutation
	Digest string `json:"proposalDigest"`
}

type GrantInput struct {
	Claims GrantClaims `json:"claims"`
	Token  string      `json:"token"`
}

type ReplaceGrantInput struct {
	Mutation
	Replacement GrantInput `json:"replacement"`
}
