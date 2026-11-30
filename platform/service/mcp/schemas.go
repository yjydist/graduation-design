package mcp

type inspectWalletInput struct {
	Actor             string `json:"actor" jsonschema:"Logical actor name such as A1 or B1 whose wallet grants and intent actions should be inspected."`
	TaskID            string `json:"taskId,omitempty" jsonschema:"Optional task ID filter."`
	AuthorizationMode string `json:"authorizationMode,omitempty" jsonschema:"Optional authorization mode filter (RESOURCE_PREAUTHORIZED or BUYER_MANDATE)."`
}

type delegateGrantInput struct {
	IssuerActor       string `json:"issuerActor" jsonschema:"Actor issuing the child grant, for example A1."`
	SubjectActor      string `json:"subjectActor,omitempty" jsonschema:"Logical recipient actor name (for example B1) if subjectDid is omitted."`
	SubjectDID        string `json:"subjectDid,omitempty" jsonschema:"Recipient DID (grantee). Resolved from subjectActor if omitted."`
	ParentGrantID     string `json:"parentGrantId" jsonschema:"Parent grant ID held by issuerActor (for example G1)."`
	GrantID           string `json:"grantId,omitempty" jsonschema:"Child grant ID to issue; auto-generated if omitted."`
	TaskID            string `json:"taskId,omitempty" jsonschema:"Task ID bound to this delegation; defaults to parent grant taskId."`
	AuthorizationMode string `json:"authorizationMode,omitempty" jsonschema:"Authorization mode; defaults to parent grant mode."`
	MaxAmountMinor    int64  `json:"maxAmountMinor" jsonschema:"Narrowed minor currency ceiling for the child grant."`
	RemainingDepth    int    `json:"remainingDepth" jsonschema:"Remaining delegation depth (must be strictly less than parent remainingDepth)."`
	ExpiresInSeconds  int64  `json:"expiresInSeconds,omitempty" jsonschema:"Optional lifetime in seconds clamped to parent exp."`
}

type replaceGrantInput struct {
	IssuerActor      string `json:"issuerActor" jsonschema:"Actor revoking and replacing the old child grant, for example A1."`
	OldGrantID       string `json:"oldGrantId" jsonschema:"Existing child grant ID to atomically revoke and replace (for example G2 issued to B1)."`
	NewSubjectActor  string `json:"newSubjectActor,omitempty" jsonschema:"New logical recipient actor (for example B2) if newSubjectDid is omitted."`
	NewSubjectDID    string `json:"newSubjectDid,omitempty" jsonschema:"New recipient DID (grantee). Resolved from newSubjectActor if omitted."`
	NewGrantID       string `json:"newGrantId,omitempty" jsonschema:"Replacement child grant ID; auto-generated if omitted."`
	MaxAmountMinor   int64  `json:"maxAmountMinor" jsonschema:"Positive replacement ceiling in minor currency units."`
	RemainingDepth   int    `json:"remainingDepth" jsonschema:"Remaining delegation depth (must be strictly less than parent remainingDepth)."`
	ExpiresInSeconds int64  `json:"expiresInSeconds,omitempty" jsonschema:"Optional lifetime in seconds clamped to parent exp."`
	Reason           string `json:"reason,omitempty" jsonschema:"Optional replacement reason."`
}

type requestQuoteInput struct {
	Actor             string  `json:"actor" jsonschema:"Acting wallet agent (for example B1)."`
	GrantID           string  `json:"grantId,omitempty" jsonschema:"Optional explicit grant ID held by actor; automatically selects matching leaf grant when omitted."`
	TaskID            string  `json:"taskId" jsonschema:"Target procurement task ID."`
	AuthorizationMode string  `json:"authorizationMode" jsonschema:"RESOURCE_PREAUTHORIZED or BUYER_MANDATE."`
	ProductID         string  `json:"productId" jsonschema:"Product identifier such as urn:grad:product:P1."`
	Quantity          int64   `json:"quantity" jsonschema:"Requested integer quantity >= 1."`
	IdempotencyKey    string  `json:"idempotencyKey,omitempty" jsonschema:"Optional caller idempotency key; generated if empty."`
	BlockHeight       *uint64 `json:"blockHeight,omitempty" jsonschema:"Optional Fabric block height pinned in the access request."`
}

type createOrderInput struct {
	Actor             string  `json:"actor" jsonschema:"Acting wallet agent (for example B1)."`
	GrantID           string  `json:"grantId,omitempty" jsonschema:"Optional explicit grant ID held by actor."`
	TaskID            string  `json:"taskId" jsonschema:"Target procurement task ID."`
	AuthorizationMode string  `json:"authorizationMode" jsonschema:"RESOURCE_PREAUTHORIZED or BUYER_MANDATE."`
	QuoteID           string  `json:"quoteId" jsonschema:"Quote ID returned by request_quote."`
	ProductID         string  `json:"productId,omitempty" jsonschema:"Product ID matching the quote; filled from cached quote if omitted."`
	Quantity          int64   `json:"quantity,omitempty" jsonschema:"Quantity matching the quote; filled from cached quote if omitted."`
	AmountMinor       int64   `json:"amountMinor" jsonschema:"Order amount in minor currency units presented for authorization and quote verification."`
	Currency          string  `json:"currency,omitempty" jsonschema:"ISO currency code (defaults to CNY)."`
	IdempotencyKey    string  `json:"idempotencyKey" jsonschema:"Deterministic caller idempotency key persisted in client_actions before gateway submission."`
	BlockHeight       *uint64 `json:"blockHeight,omitempty" jsonschema:"Optional Fabric block height pinned in the access request."`
}

type reconcileOrderInput struct {
	Actor          string `json:"actor" jsonschema:"Original acting wallet agent (for example B1) whose unknown order intent should be stopped and reconciled."`
	TaskID         string `json:"taskId" jsonschema:"Procurement task ID."`
	IdempotencyKey string `json:"idempotencyKey" jsonschema:"Original order idempotencyKey persisted in client_actions."`
	CaseID         string `json:"caseId,omitempty" jsonschema:"Optional deterministic case ID."`
	Action         string `json:"action,omitempty" jsonschema:"Action name (defaults to order.create)."`
}
