package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"grad/platform/internal/walletmodel"
	"grad/protocol"
	"grad/protocol/registry"
)

// InspectWalletInput filters wallet metadata returned to a caller without exposing private keys or salts.
type InspectWalletInput struct {
	Actor             string `json:"actor"`
	TaskID            string `json:"taskId,omitempty"`
	AuthorizationMode string `json:"authorizationMode,omitempty"`
}

// InspectWalletOutput exposes safe actor identity metadata, active grants, quotes, orders, and persisted client actions.
type InspectWalletOutput struct {
	DeploymentID  string               `json:"deploymentId"`
	Actor         string               `json:"actor"`
	DID           string               `json:"did,omitempty"`
	DomainID      string               `json:"domainId,omitempty"`
	Roles         []string             `json:"roles,omitempty"`
	Grants        []SanitizedGrantView `json:"grants"`
	Quotes        []QuoteRecord        `json:"quotes,omitempty"`
	Orders        []OrderRecord        `json:"orders,omitempty"`
	ClientActions []ClientActionView   `json:"clientActions,omitempty"`
}

// DelegateGrantInput describes child grant creation (for example A1 issuing G2 to B1).
type DelegateGrantInput struct {
	IssuerActor       string `json:"issuerActor"`
	SubjectActor      string `json:"subjectActor,omitempty"`
	SubjectDID        string `json:"subjectDid,omitempty"`
	ParentGrantID     string `json:"parentGrantId"`
	GrantID           string `json:"grantId,omitempty"`
	TaskID            string `json:"taskId,omitempty"`
	AuthorizationMode string `json:"authorizationMode,omitempty"`
	MaxAmountMinor    int64  `json:"maxAmountMinor"`
	RemainingDepth    int    `json:"remainingDepth"`
	ExpiresInSeconds  int64  `json:"expiresInSeconds,omitempty"`
}

// DelegateGrantOutput returns sanitized metadata for the newly issued child grant.
type DelegateGrantOutput struct {
	Grant    SanitizedGrantView `json:"grant"`
	Anchored bool               `json:"anchored"`
	Note     string             `json:"note,omitempty"`
}

// ReplaceGrantInput atomically revokes an old child grant and issues a narrowed replacement to a new delegate.
type ReplaceGrantInput struct {
	IssuerActor      string `json:"issuerActor"`
	OldGrantID       string `json:"oldGrantId"`
	NewSubjectActor  string `json:"newSubjectActor,omitempty"`
	NewSubjectDID    string `json:"newSubjectDid,omitempty"`
	NewGrantID       string `json:"newGrantId,omitempty"`
	MaxAmountMinor   int64  `json:"maxAmountMinor"`
	RemainingDepth   int    `json:"remainingDepth"`
	ExpiresInSeconds int64  `json:"expiresInSeconds,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// ReplaceGrantOutput returns sanitized metadata for the revoked grant ID and newly delivered replacement grant.
type ReplaceGrantOutput struct {
	RevokedGrantID   string             `json:"revokedGrantId"`
	ReplacementGrant SanitizedGrantView `json:"replacementGrant"`
	Anchored         bool               `json:"anchored"`
	Note             string             `json:"note,omitempty"`
}

// RequestQuoteInput triggers quote.read against supplier gateway C using the actor's active wallet grant.
type RequestQuoteInput struct {
	Actor             string  `json:"actor"`
	GrantID           string  `json:"grantId,omitempty"`
	TaskID            string  `json:"taskId"`
	AuthorizationMode string  `json:"authorizationMode"`
	ProductID         string  `json:"productId"`
	Quantity          int64   `json:"quantity"`
	IdempotencyKey    string  `json:"idempotencyKey,omitempty"`
	BlockHeight       *uint64 `json:"blockHeight,omitempty"`
}

// RequestQuoteOutput returns gateway quote.read decision details and quoted pricing.
type RequestQuoteOutput struct {
	Decision string `json:"decision"`

	DecisionID       string `json:"decisionId,omitempty"`
	QuoteID          string `json:"quoteId,omitempty"`
	TaskID           string `json:"taskId"`
	ProductID        string `json:"productId"`
	Quantity         int64  `json:"quantity"`
	UnitPriceMinor   int64  `json:"unitPriceMinor,omitempty"`
	TotalAmountMinor int64  `json:"totalAmountMinor,omitempty"`
	Currency         string `json:"currency,omitempty"`
	ValidUntil       int64  `json:"validUntil,omitempty"`
	ErrorCode        string `json:"errorCode,omitempty"`
	ErrorMessage     string `json:"errorMessage,omitempty"`
}

// CreateOrderInput triggers order.create after persisting an intent lock into client_actions.
type CreateOrderInput struct {
	Actor             string  `json:"actor"`
	GrantID           string  `json:"grantId,omitempty"`
	TaskID            string  `json:"taskId"`
	AuthorizationMode string  `json:"authorizationMode"`
	QuoteID           string  `json:"quoteId"`
	ProductID         string  `json:"productId,omitempty"`
	Quantity          int64   `json:"quantity,omitempty"`
	AmountMinor       int64   `json:"amountMinor"`
	Currency          string  `json:"currency,omitempty"`
	IdempotencyKey    string  `json:"idempotencyKey"`
	BlockHeight       *uint64 `json:"blockHeight,omitempty"`
}

// CreateOrderOutput returns gateway order.create decision details plus intent lock tracking metadata.
type CreateOrderOutput struct {
	Decision string `json:"decision"`

	ActionID         string `json:"actionId,omitempty"`
	ActionStatus     string `json:"actionStatus,omitempty"`
	SendRevision     int64  `json:"sendRevision,omitempty"`
	DecisionID       string `json:"decisionId,omitempty"`
	OrderID          string `json:"orderId,omitempty"`
	QuoteID          string `json:"quoteId"`
	ProductID        string `json:"productId,omitempty"`
	Quantity         int64  `json:"quantity,omitempty"`
	TotalAmountMinor int64  `json:"totalAmountMinor,omitempty"`
	Currency         string `json:"currency,omitempty"`
	ErrorCode        string `json:"errorCode,omitempty"`
	ErrorMessage     string `json:"errorMessage,omitempty"`
}

// ReconcileOrderInput stops retrying an unknown order intent and reconciles its ground-truth outcome via C audit.
type ReconcileOrderInput struct {
	Actor          string `json:"actor"`
	TaskID         string `json:"taskId"`
	IdempotencyKey string `json:"idempotencyKey"`
	CaseID         string `json:"caseId,omitempty"`
	Action         string `json:"action,omitempty"`
}

// ReconcileOrderOutput returns sanitized reconciliation outcome and historical audit result without exposing secrets.
type ReconcileOrderOutput struct {
	CaseID             string   `json:"caseId"`
	SendRevision       int64    `json:"sendRevision"`
	Outcome            string   `json:"outcome"`
	HistoricalStatus   string   `json:"historicalStatus,omitempty"`
	HistoricalReason   string   `json:"historicalReason,omitempty"`
	OrderID            string   `json:"orderId,omitempty"`
	CreationDecisionID string   `json:"creationDecisionId,omitempty"`
	ActionStatus       string   `json:"actionStatus"`
	CheckNo            int64    `json:"checkNo"`
	ChallengeIDs       []string `json:"challengeIds,omitempty"`
	ErrorCode          string   `json:"errorCode,omitempty"`
	ErrorMessage       string   `json:"errorMessage,omitempty"`
}

// InspectWallet returns sanitized wallet state for direct callers and MCP tool adapters.
func (w *WalletContext) InspectWallet(ctx context.Context, in InspectWalletInput) (InspectWalletOutput, error) {
	w.mu.Lock()
	out := InspectWalletOutput{
		DeploymentID: w.cfg.DeploymentID,
		Actor:        in.Actor,
		Grants:       []SanitizedGrantView{},
	}
	var actorDID string
	if in.Actor != "" {
		signer, ok := w.signers[in.Actor]
		if !ok {
			w.mu.Unlock()
			return InspectWalletOutput{}, registry.NewError(protocol.ErrCodeInvalidSchema, "unknown wallet actor")
		}
		actorDID = signer.DID
		out.DID = signer.DID
		out.DomainID = signer.DomainID
		out.Roles = slices.Clone(signer.Roles)
	}
	for _, g := range w.grants {
		if actorDID != "" && g.Claims.Grantee != actorDID {
			continue
		}
		if in.TaskID != "" && g.Claims.TaskID != in.TaskID {
			continue
		}
		if in.AuthorizationMode != "" && g.Claims.AuthorizationMode != in.AuthorizationMode {
			continue
		}
		out.Grants = append(out.Grants, g.view())
	}
	for _, q := range w.quotes {
		if in.Actor != "" && q.Actor != in.Actor && q.Actor != actorDID {
			continue
		}
		if in.TaskID != "" && q.TaskID != in.TaskID {
			continue
		}
		out.Quotes = append(out.Quotes, q)
	}
	for _, ord := range w.orders {
		if in.Actor != "" && ord.Actor != in.Actor && ord.Actor != actorDID {
			continue
		}
		if in.TaskID != "" && ord.TaskID != in.TaskID {
			continue
		}
		out.Orders = append(out.Orders, ord)
	}
	w.mu.Unlock()

	slices.SortFunc(out.Quotes, func(a, b QuoteRecord) int {
		return strings.Compare(a.QuoteID, b.QuoteID)
	})
	slices.SortFunc(out.Orders, func(a, b OrderRecord) int {
		return strings.Compare(a.OrderID, b.OrderID)
	})

	actions, err := w.repo.ListClientActions(ctx, actorDID, in.TaskID)
	if err != nil {
		return InspectWalletOutput{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "read wallet intents", err)
	}
	if len(actions) > 0 {
		out.ClientActions = make([]ClientActionView, len(actions))
		for i, a := range actions {
			out.ClientActions[i] = clientActionView(a)
		}
	}
	return out, nil
}

// DelegateGrant signs and optionally anchors a narrowed child delegation grant.
func (w *WalletContext) DelegateGrant(ctx context.Context, in DelegateGrantInput) (DelegateGrantOutput, error) {
	if in.IssuerActor == "" || in.ParentGrantID == "" {
		return DelegateGrantOutput{}, registry.NewError(protocol.ErrCodeInvalidSchema, "issuerActor and parentGrantId are required")
	}
	if err := validateGrantTerms(in.MaxAmountMinor, in.RemainingDepth, in.ExpiresInSeconds); err != nil {
		return DelegateGrantOutput{}, err
	}

	var recipient *GrantRecipient
	if w.cfg.ResolveGrantRecipient != nil && in.SubjectDID != "" && in.SubjectActor == "" {
		resolved, err := w.cfg.ResolveGrantRecipient(ctx, in.SubjectDID)
		if err != nil {
			return DelegateGrantOutput{}, err
		}
		if resolved.DID != in.SubjectDID || resolved.KeyVersion == 0 || resolved.CredentialID == "" {
			return DelegateGrantOutput{}, executionMismatch("resolved recipient differs from delegation")
		}
		recipient = &resolved
	}

	w.mu.Lock()
	issuer, ok := w.signers[in.IssuerActor]
	if !ok {
		w.mu.Unlock()
		return DelegateGrantOutput{}, registry.NewError(protocol.ErrCodeInvalidSchema, "unknown issuerActor")
	}
	parent, err := w.findGrantLocked(issuer.DID, in.ParentGrantID, in.TaskID, in.AuthorizationMode)
	if err != nil {
		w.mu.Unlock()
		return DelegateGrantOutput{}, err
	}
	subjectDID, granteeSigner, err := w.resolveSubjectLocked(in.SubjectActor, in.SubjectDID)
	if err != nil {
		w.mu.Unlock()
		return DelegateGrantOutput{}, err
	}
	if recipient != nil {
		granteeSigner = &Signer{DID: recipient.DID, KeyVersion: recipient.KeyVersion, CredentialID: recipient.CredentialID}
	}
	signed, err := w.signChildGrantLocked(issuer, parent, granteeSigner, subjectDID, in.GrantID, in.TaskID, in.AuthorizationMode, in.MaxAmountMinor, in.RemainingDepth, in.ExpiresInSeconds)
	if err != nil {
		w.mu.Unlock()
		return DelegateGrantOutput{}, err
	}
	parentID := parent.Claims.ID
	anchorHook := w.cfg.AnchorChildFunc
	w.mu.Unlock()

	anchored := false
	note := "signed locally with isolated actor key"
	if anchorHook != nil {
		res, err := anchorHook(ctx, AnchorChildGrantRequest{
			Claims:                   signed.claims,
			RawGrantJWS:              signed.rawJWS,
			GrantDigest:              signed.digest,
			ParentID:                 parentID,
			IssuerActor:              in.IssuerActor,
			GranteeDID:               subjectDID,
			RequestedLifetimeSeconds: in.ExpiresInSeconds,
		})
		if err != nil {
			if code := registry.CodeOf(err); code != "" {
				return DelegateGrantOutput{}, registry.NewError(code, w.SanitizeString(err.Error()))
			}
			return DelegateGrantOutput{}, fmt.Errorf("anchor child grant: %s", w.SanitizeString(err.Error()))
		}
		if res != nil {
			anchored = res.Anchored
			if res.Grant != nil {
				signed.claims = res.Grant.Claims
				signed.rawJWS = res.Grant.RawGrantJWS
				signed.digest = res.Grant.Digest
				signed.chain = slices.Clone(res.Grant.ChainRawGrants)
				signed.ancestors = slices.Clone(res.Grant.AncestorCredentials)
				signed.trustPaths = slices.Clone(res.Grant.TrustPaths)
				signed.taskSpec = res.Grant.TaskSpec
			}
			if len(res.TrustPaths) > 0 {
				signed.trustPaths = slices.Clone(res.TrustPaths)
			}
			if len(res.AncestorCredentials) > 0 {
				signed.ancestors = slices.Clone(res.AncestorCredentials)
			}
		}
		if anchored {
			note = "signed and anchored onto registry"
		}
	}

	childBundle := GrantBundle{
		Claims:              signed.claims,
		TaskSpec:            signed.taskSpec,
		RawGrantJWS:         signed.rawJWS,
		Digest:              signed.digest,
		ChainRawGrants:      signed.chain,
		AncestorCredentials: signed.ancestors,
		TrustPaths:          signed.trustPaths,
		Anchored:            anchored,
		Revision:            1,
	}
	if err := w.AddGrantBundle(childBundle); err != nil {
		return DelegateGrantOutput{}, err
	}
	return DelegateGrantOutput{
		Grant:    childBundle.view(),
		Anchored: anchored,
		Note:     note,
	}, nil
}

// ReplaceGrant atomically revokes an old child grant and issues/delivers a narrowed replacement to a new delegate.
func (w *WalletContext) ReplaceGrant(ctx context.Context, in ReplaceGrantInput) (ReplaceGrantOutput, error) {
	if in.IssuerActor == "" || in.OldGrantID == "" {
		return ReplaceGrantOutput{}, registry.NewError(protocol.ErrCodeInvalidSchema, "issuerActor and oldGrantId are required")
	}
	if err := validateGrantTerms(in.MaxAmountMinor, in.RemainingDepth, in.ExpiresInSeconds); err != nil {
		return ReplaceGrantOutput{}, err
	}

	w.mu.Lock()
	issuer, ok := w.signers[in.IssuerActor]
	if !ok {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, registry.NewError(protocol.ErrCodeInvalidSchema, "unknown issuerActor")
	}
	oldBundle, err := w.findGrantLocked("", in.OldGrantID, "", "")
	if err != nil {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, err
	}
	if oldBundle.Claims.Issuer != issuer.DID {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, registry.NewError(protocol.ErrCodeBindingMismatch, "replacement issuer does not own the old grant")
	}
	if oldBundle.Replaced {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, fmt.Errorf("old grant %q already replaced", in.OldGrantID)
	}
	if oldBundle.Claims.ParentID == nil || *oldBundle.Claims.ParentID == "" {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, fmt.Errorf("old grant %q missing parentId", in.OldGrantID)
	}
	parent, err := w.findGrantLocked(issuer.DID, *oldBundle.Claims.ParentID, oldBundle.Claims.TaskID, oldBundle.Claims.AuthorizationMode)
	if err != nil {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, fmt.Errorf("parent grant %q for replacement not held by %s: %w", *oldBundle.Claims.ParentID, in.IssuerActor, err)
	}
	subjectDID, granteeSigner, err := w.resolveSubjectLocked(in.NewSubjectActor, in.NewSubjectDID)
	if err != nil {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, err
	}
	oldRev := oldBundle.Revision
	if oldRev == 0 {
		oldRev = 1
	}
	oldDigest := oldBundle.Digest
	replacementID := in.NewGrantID
	if replacementID == "" {
		// An old grant can only be replaced once. Keep its default successor ID
		// stable across retries, even when the first response was lost.
		replacementID = registry.Digest([]byte(w.cfg.DeploymentID + "/replace-grant/" + in.OldGrantID))
	}
	signed, err := w.signChildGrantLocked(issuer, parent, granteeSigner, subjectDID, replacementID, oldBundle.Claims.TaskID, oldBundle.Claims.AuthorizationMode, in.MaxAmountMinor, in.RemainingDepth, in.ExpiresInSeconds)
	if err != nil {
		w.mu.Unlock()
		return ReplaceGrantOutput{}, err
	}
	replaceHook := w.cfg.ReplaceGrantFunc
	w.mu.Unlock()

	anchored := false
	note := "replaced locally with isolated actor key"
	if replaceHook != nil {
		res, err := replaceHook(ctx, ReplaceGrantRequest{
			OldGrantID:               in.OldGrantID,
			OldGrantRevision:         oldRev,
			OldGrantDigest:           oldDigest,
			NewClaims:                signed.claims,
			NewRawGrantJWS:           signed.rawJWS,
			NewGrantDigest:           signed.digest,
			IssuerActor:              in.IssuerActor,
			NewGranteeDID:            subjectDID,
			RequestedLifetimeSeconds: in.ExpiresInSeconds,
			Reason:                   in.Reason,
		})
		if err != nil {
			if code := registry.CodeOf(err); code != "" {
				return ReplaceGrantOutput{}, registry.NewError(code, "replace grant on registry failed")
			}
			return ReplaceGrantOutput{}, registry.NewError(protocol.ErrCodeStateUnavailable, "replace grant on registry failed")
		}
		if res != nil {
			anchored = res.Anchored
			if replacement := res.Replacement; replacement != nil {
				signed.claims, signed.rawJWS, signed.digest = replacement.Claims, replacement.Raw, replacement.Digest
				signed.chain[len(signed.chain)-1] = replacement.Raw
			}
			if len(res.TrustPaths) > 0 {
				signed.trustPaths = slices.Clone(res.TrustPaths)
			}
			if len(res.AncestorCredentials) > 0 {
				signed.ancestors = slices.Clone(res.AncestorCredentials)
			}
		}
		if anchored {
			note = "atomically revoked old grant and delivered replacement onto registry"
		}
	}

	w.mu.Lock()
	if ob, err := w.findGrantLocked("", in.OldGrantID, "", ""); err == nil {
		ob.Replaced = true
	}
	w.mu.Unlock()

	newBundle := GrantBundle{
		Claims:              signed.claims,
		TaskSpec:            signed.taskSpec,
		RawGrantJWS:         signed.rawJWS,
		Digest:              signed.digest,
		ChainRawGrants:      signed.chain,
		AncestorCredentials: signed.ancestors,
		TrustPaths:          signed.trustPaths,
		Anchored:            anchored,
		Revision:            1,
	}
	if err := w.AddGrantBundle(newBundle); err != nil {
		return ReplaceGrantOutput{}, err
	}
	return ReplaceGrantOutput{
		RevokedGrantID:   in.OldGrantID,
		ReplacementGrant: newBundle.view(),
		Anchored:         anchored,
		Note:             note,
	}, nil
}

// RequestQuote obtains a binding supplier quote via gateway quote.read using canonical urn:grad:resource:C:quotes.
func (w *WalletContext) RequestQuote(ctx context.Context, in RequestQuoteInput) (RequestQuoteOutput, error) {
	return w.requestQuote(ctx, in, false)
}

func (w *WalletContext) requestQuote(ctx context.Context, in RequestQuoteInput, persistBoundQuote bool) (RequestQuoteOutput, error) {
	if in.Actor == "" || in.TaskID == "" || in.ProductID == "" || in.Quantity <= 0 {
		return RequestQuoteOutput{}, errors.New("actor, taskId, productId, and quantity > 0 are required")
	}
	idem := in.IdempotencyKey
	if idem == "" {
		idem = "quote-" + randomHex(6)
	}

	w.mu.Lock()
	signer, ok := w.signers[in.Actor]
	if !ok {
		w.mu.Unlock()
		return RequestQuoteOutput{}, fmt.Errorf("unknown actor %q in wallet", in.Actor)
	}
	grant, err := w.findGrantLocked(signer.DID, in.GrantID, in.TaskID, in.AuthorizationMode)
	if err != nil {
		w.mu.Unlock()
		return RequestQuoteOutput{}, err
	}
	currency := grant.Claims.Currency
	if currency == "" {
		currency = w.cfg.Currency
	}
	req := protocol.AccessRequest{
		SchemaVersion:     protocol.SchemaVersion,
		DeploymentID:      w.cfg.DeploymentID,
		Actor:             signer.DID,
		PrincipalDomain:   grant.Claims.PrincipalDomain,
		AuthorizationMode: grant.Claims.AuthorizationMode,
		TaskID:            in.TaskID,
		Audience:          w.cfg.Audience,
		Resource:          protocol.ResourceQuotes,
		Action:            protocol.ActionQuoteRead,
		SupplierID:        w.cfg.SupplierID,
		QuoteID:           nil,
		ProductID:         in.ProductID,
		Quantity:          in.Quantity,
		Currency:          currency,
		AmountMinor:       0,
		IdempotencyKey:    idem,
	}
	grantCopy := cloneGrantBundle(grant)
	signerCopy := *signer
	w.mu.Unlock()

	reqHash, err := req.Hash(false)
	if err != nil {
		return RequestQuoteOutput{}, err
	}
	submission, err := w.submitAccessExecute(ctx, &signerCopy, &grantCopy, req, reqHash, nil)

	out := RequestQuoteOutput{
		TaskID:    in.TaskID,
		ProductID: in.ProductID,
		Quantity:  in.Quantity,
		Currency:  req.Currency,
	}
	var failure *GatewayFailure
	if errors.As(err, &failure) {
		out.Decision = "DENY"
		out.DecisionID = failure.DecisionID
		out.ErrorCode = failure.Problem.Code
		out.ErrorMessage = w.SanitizeString(failure.Problem.Message)
		return out, nil
	}
	if err != nil {
		return RequestQuoteOutput{}, errors.New(w.SanitizeString(err.Error()))
	}
	execResp := submission.Response
	if execResp == nil || execResp.Quote == nil {
		return RequestQuoteOutput{}, registry.NewError(protocol.ErrCodeStateUnavailable, "gateway did not return a quote")
	}
	quote := execResp.Quote
	if persistBoundQuote {
		if err := w.saveBoundQuote(ctx, req, quote); err != nil {
			return RequestQuoteOutput{}, err
		}
	}
	out.Decision = "ALLOW"
	out.DecisionID = execResp.DecisionID
	out.QuoteID = quote.QuoteID
	out.UnitPriceMinor = quote.UnitPriceMinor
	out.TotalAmountMinor = quote.TotalAmountMinor
	out.Currency = quote.Currency
	out.ValidUntil = quote.ValidUntil
	record := QuoteRecord{QuotePayload: *quote, IdempotencyKey: idem}
	record.Actor = in.Actor
	w.mu.Lock()
	w.quotes[quote.QuoteID] = record
	w.mu.Unlock()
	return out, nil
}

// CreateOrder persists a durable OUTCOME_UNKNOWN client_actions intent lock BEFORE contacting gateway,
// binds the challenge nonce verbatim into a deterministic KB-JWT, and submits order.create against urn:grad:resource:C:orders.
func (w *WalletContext) CreateOrder(ctx context.Context, in CreateOrderInput) (CreateOrderOutput, error) {
	if in.Actor == "" || in.TaskID == "" || in.QuoteID == "" || in.IdempotencyKey == "" || in.AmountMinor <= 0 {
		return CreateOrderOutput{}, errors.New("actor, taskId, quoteId, idempotencyKey, and amountMinor > 0 are required")
	}

	w.mu.Lock()
	signer, ok := w.signers[in.Actor]
	if !ok {
		w.mu.Unlock()
		return CreateOrderOutput{}, fmt.Errorf("unknown actor %q in wallet", in.Actor)
	}
	grant, err := w.findGrantLocked(signer.DID, in.GrantID, in.TaskID, in.AuthorizationMode)
	if err != nil {
		w.mu.Unlock()
		return CreateOrderOutput{}, err
	}
	quote, hasQuote := w.quotes[in.QuoteID]
	productID := in.ProductID
	quantity := in.Quantity
	if productID == "" && hasQuote {
		productID = quote.ProductID
	}
	if quantity <= 0 && hasQuote {
		quantity = quote.Quantity
	}
	if productID == "" {
		productID = "urn:grad:product:P1"
	}
	if quantity <= 0 {
		quantity = 1
	}
	currency := in.Currency
	if currency == "" {
		currency = grant.Claims.Currency
	}
	if currency == "" {
		currency = w.cfg.Currency
	}
	quoteID := in.QuoteID
	req := protocol.AccessRequest{
		SchemaVersion:     protocol.SchemaVersion,
		DeploymentID:      w.cfg.DeploymentID,
		Actor:             signer.DID,
		PrincipalDomain:   grant.Claims.PrincipalDomain,
		AuthorizationMode: grant.Claims.AuthorizationMode,
		TaskID:            in.TaskID,
		Audience:          w.cfg.Audience,
		Resource:          protocol.ResourceOrders,
		Action:            protocol.ActionOrderCreate,
		SupplierID:        w.cfg.SupplierID,
		QuoteID:           &quoteID,
		ProductID:         productID,
		Quantity:          quantity,
		Currency:          currency,
		AmountMinor:       in.AmountMinor,
		IdempotencyKey:    in.IdempotencyKey,
	}
	grantCopy := cloneGrantBundle(grant)
	signerCopy := *signer
	w.mu.Unlock()

	reqHash, err := req.Hash(false)
	if err != nil {
		return CreateOrderOutput{}, err
	}
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return CreateOrderOutput{}, err
	}

	// Persist durable OUTCOME_UNKNOWN intent lock BEFORE contacting gateway.
	actionRec, err := w.repo.BeginClientAction(ctx, signerCopy.DID, in.TaskID, protocol.ActionOrderCreate, in.IdempotencyKey, reqHash, string(reqBytes))
	if err != nil {
		return CreateOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
	}
	w.mu.Lock()
	w.actionRequests[actionRec.ActionID] = req
	w.mu.Unlock()

	if actionRec.Status == walletmodel.ActionStatusCompleted || (actionRec.Status == walletmodel.ActionStatusReconciled && actionRec.Outcome == "CREATED") {
		return CreateOrderOutput{
			Decision: "ALLOW",

			ActionID:     actionRec.ActionID,
			ActionStatus: actionRec.Status,
			SendRevision: actionRec.SendRevision,
			DecisionID:   actionRec.DecisionID,
			OrderID:      actionRec.OrderID,
			QuoteID:      in.QuoteID,
			ProductID:    productID,
			Quantity:     quantity,
			Currency:     currency,
		}, nil
	}
	if actionRec.CaseID != "" || actionRec.Status == walletmodel.ActionStatusReconciled {
		return CreateOrderOutput{
			Decision: "UNKNOWN",

			ActionID:     actionRec.ActionID,
			ActionStatus: actionRec.Status,
			SendRevision: actionRec.SendRevision,
			QuoteID:      in.QuoteID,
			ProductID:    productID,
			Quantity:     quantity,
			Currency:     currency,
			ErrorCode:    protocol.ErrCodeStateChanged,
			ErrorMessage: "intent is stopped for reconciliation",
		}, nil
	}

	submission, callErr := w.submitAccessExecute(ctx, &signerCopy, &grantCopy, req, reqHash, actionRec)
	out := CreateOrderOutput{
		ActionID:     actionRec.ActionID,
		SendRevision: actionRec.SendRevision,
		QuoteID:      in.QuoteID,
		ProductID:    productID,
		Quantity:     quantity,
		Currency:     currency,
	}
	execResp, chalID := submission.Response, submission.ChallengeID
	var failure *GatewayFailure
	rejected := errors.As(callErr, &failure) && failure.Rejected && failure.Problem.Code != protocol.ErrCodeStateChanged
	confirmed := callErr == nil && execResp != nil && execResp.Order != nil
	if !rejected && !confirmed {
		out.Decision = "UNKNOWN"
		out.ActionStatus = walletmodel.ActionStatusOutcomeUnknown
		out.ErrorCode = walletmodel.ActionStatusOutcomeUnknown
		out.ErrorMessage = "gateway did not confirm an order"
		if callErr != nil {
			if code := registry.CodeOf(callErr); code != "" {
				out.ErrorCode = code
			}
			out.ErrorMessage = w.SanitizeString(callErr.Error())
		}
		return out, nil
	}

	if confirmed {
		out.Decision = "ALLOW"
		out.ActionStatus = walletmodel.ActionStatusCompleted
		out.DecisionID = execResp.DecisionID
		out.OrderID = execResp.Order.OrderID
		out.ProductID = execResp.Order.ProductID
		out.Quantity = execResp.Order.Quantity
		out.TotalAmountMinor = execResp.Order.TotalAmountMinor
		out.Currency = execResp.Order.Currency
		if err := w.repo.UpdateClientAction(ctx, actionRec.ActionID, walletmodel.ActionUpdate{
			Status: walletmodel.ActionStatusCompleted, ChallengeID: chalID, QuoteID: in.QuoteID,
			OrderID: execResp.Order.OrderID, DecisionID: execResp.DecisionID,
		}); err != nil {
			return CreateOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
		}
		oRec := *execResp.Order
		oRec.Actor = in.Actor
		w.mu.Lock()
		w.orders[execResp.Order.OrderID] = oRec
		w.mu.Unlock()
		return out, nil
	}

	out.Decision = "DENY"
	out.ActionStatus = walletmodel.ActionStatusFailed
	out.DecisionID = failure.DecisionID
	out.ErrorCode = failure.Problem.Code
	out.ErrorMessage = w.SanitizeString(failure.Problem.Message)
	if err := w.repo.UpdateClientAction(ctx, actionRec.ActionID, walletmodel.ActionUpdate{
		Status: walletmodel.ActionStatusFailed, ChallengeID: chalID, QuoteID: in.QuoteID,
		DecisionID: out.DecisionID, FailureCode: out.ErrorCode,
	}); err != nil {
		return CreateOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
	}
	return out, nil
}

// ReconcileOrder atomically increments sendRevision to stop delayed retries, registers the order-outcome case
// through the gateway port, applies its audit receipt, and returns the sanitized recovery result.
func (w *WalletContext) ReconcileOrder(ctx context.Context, in ReconcileOrderInput) (ReconcileOrderOutput, error) {
	if in.Actor == "" || in.TaskID == "" || in.IdempotencyKey == "" {
		return ReconcileOrderOutput{}, errors.New("actor, taskId, and idempotencyKey are required")
	}
	action := in.Action
	if action == "" {
		action = protocol.ActionOrderCreate
	}

	w.mu.Lock()
	signer, ok := w.signers[in.Actor]
	if !ok {
		w.mu.Unlock()
		return ReconcileOrderOutput{}, fmt.Errorf("unknown actor %q in wallet", in.Actor)
	}
	actorDID := signer.DID
	w.mu.Unlock()

	existing, err := w.repo.GetClientActionByKey(ctx, actorDID, in.TaskID, action, in.IdempotencyKey)
	if err != nil {
		return ReconcileOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
	}
	if existing.Status == walletmodel.ActionStatusReconciled || existing.Status == walletmodel.ActionStatusCompleted {
		outcome := existing.Outcome
		if outcome == "" && existing.OrderID != "" {
			outcome = "CREATED"
		}
		return ReconcileOrderOutput{
			CaseID:             existing.CaseID,
			SendRevision:       existing.SendRevision,
			Outcome:            outcome,
			OrderID:            existing.OrderID,
			CreationDecisionID: existing.DecisionID,
			ActionStatus:       existing.Status,
			ChallengeIDs:       slices.Clone(existing.ChallengeIDs),
		}, nil
	}

	var fallbackJSON string
	w.mu.Lock()
	if cachedReq, ok := w.actionRequests[existing.ActionID]; ok {
		if b, mErr := json.Marshal(cachedReq); mErr == nil {
			fallbackJSON = string(b)
		}
	}
	w.mu.Unlock()

	stopped, err := w.repo.StopClientActionSend(ctx, actorDID, in.TaskID, action, in.IdempotencyKey, in.CaseID, fallbackJSON)
	if errors.Is(err, walletmodel.ErrNotFound) {
		return ReconcileOrderOutput{}, registry.NewError(protocol.ErrCodeInvalidSchema, "client action not found")
	}
	if err != nil {
		return ReconcileOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
	}

	reqObj, err := w.resolveActionRequest(stopped, fallbackJSON)
	if err != nil {
		return ReconcileOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
	}
	reqHash, err := reqObj.Hash(false)
	if err != nil {
		return ReconcileOrderOutput{}, errors.New(w.SanitizeString(err.Error()))
	}

	caseReq := protocol.OrderOutcomeCaseRequest{
		CaseID:       stopped.CaseID,
		SendRevision: stopped.SendRevision,
		DeploymentID: w.cfg.DeploymentID,
		Request:      reqObj,
		RequestHash:  reqHash,
		ChallengeIDs: slices.Clone(stopped.ChallengeIDs),
	}
	if w.gateway == nil {
		return w.unknownOrderOutcome(stopped, registry.NewError(protocol.ErrCodeStateUnavailable, "gateway is unavailable"), protocol.ErrCodeStateUnavailable), nil
	}
	if _, err := w.gateway.RegisterOrderOutcomeCase(ctx, caseReq); err != nil {
		return w.unknownOrderOutcome(stopped, err, protocol.ErrCodeStateUnavailable), nil
	}

	auditReq := protocol.AuditOrderOutcomeRequest{
		CaseID:       stopped.CaseID,
		DeploymentID: w.cfg.DeploymentID,
		Request:      &reqObj,
		RequestHash:  reqHash,
		ChallengeIDs: slices.Clone(stopped.ChallengeIDs),
	}
	auditResp, err := w.gateway.AuditOrderOutcome(ctx, auditReq)
	if err != nil {
		return w.unknownOrderOutcome(stopped, err, protocol.ErrCodeStateUnavailable), nil
	}
	if auditResp == nil {
		err := registry.NewError(protocol.ErrCodeStateUnavailable, "gateway did not return audit evidence")
		return w.unknownOrderOutcome(stopped, err, protocol.ErrCodeStateUnavailable), nil
	}

	deliver := w.cfg.ReceiptDelivery
	if deliver == nil {
		deliver = w.ApplyOrderOutcomeReceipt
	}
	recResp, err := deliver(ctx, auditResp.Receipt)
	if err != nil {
		return w.unknownOrderOutcome(stopped, err, "RECEIPT_DELIVERY_FAILED"), nil
	}

	finalActionStatus := ""
	if recResp != nil {
		finalActionStatus = recResp.ClientActionStatus
	}
	if finalActionStatus == "" {
		if auditResp.Outcome == "CREATED" || auditResp.Outcome == "NOT_CREATED" {
			finalActionStatus = walletmodel.ActionStatusReconciled
		} else {
			finalActionStatus = walletmodel.ActionStatusOutcomeUnknown
		}
	}

	return ReconcileOrderOutput{
		CaseID:             auditResp.CaseID,
		SendRevision:       auditResp.SendRevision,
		Outcome:            auditResp.Outcome,
		HistoricalStatus:   auditResp.HistoricalStatus,
		HistoricalReason:   auditResp.HistoricalReason,
		OrderID:            derefString(auditResp.OrderID),
		CreationDecisionID: derefString(auditResp.CreationDecisionID),
		ActionStatus:       finalActionStatus,
		CheckNo:            auditResp.CheckNo,
		ChallengeIDs:       slices.Clone(auditResp.LockedChallengeIDs),
	}, nil
}

func (w *WalletContext) unknownOrderOutcome(stopped *walletmodel.ClientAction, err error, fallbackCode string) ReconcileOrderOutput {
	code := registry.CodeOf(err)
	if code == "" {
		code = fallbackCode
	}
	return ReconcileOrderOutput{
		CaseID:       stopped.CaseID,
		SendRevision: stopped.SendRevision,
		Outcome:      "UNKNOWN",
		ActionStatus: walletmodel.ActionStatusOutcomeUnknown,
		ChallengeIDs: slices.Clone(stopped.ChallengeIDs),
		ErrorCode:    code,
		ErrorMessage: w.SanitizeString(err.Error()),
	}
}

func (w *WalletContext) resolveActionRequest(act *walletmodel.ClientAction, fallbackJSON string) (protocol.AccessRequest, error) {
	rawJSON := act.RequestJSON
	if rawJSON == "" {
		rawJSON = fallbackJSON
	}
	if rawJSON != "" {
		var reqObj protocol.AccessRequest
		if err := json.Unmarshal([]byte(rawJSON), &reqObj); err != nil {
			return protocol.AccessRequest{}, fmt.Errorf("decode stored request_json: %w", err)
		}
		return reqObj, nil
	}
	w.mu.Lock()
	cached, ok := w.actionRequests[act.ActionID]
	w.mu.Unlock()
	if !ok {
		return protocol.AccessRequest{}, errors.New("stored request payload unavailable for reconciliation")
	}
	return cached, nil
}

type accessSubmission struct {
	Response    *protocol.ExecuteResponse
	ChallengeID string
}

func (w *WalletContext) submitAccessExecute(
	ctx context.Context,
	signer *Signer,
	grant *GrantBundle,
	req protocol.AccessRequest,
	reqHash string,
	intent *walletmodel.ClientAction,
) (accessSubmission, error) {
	if w.gateway == nil {
		return accessSubmission{}, registry.NewError(protocol.ErrCodeStateUnavailable, "gateway is unavailable")
	}
	chal, err := w.gateway.CreateChallenge(ctx, protocol.ChallengeRequest{
		Actor: req.Actor, TaskID: req.TaskID, RequestHash: reqHash,
	})
	if err != nil {
		return accessSubmission{}, err
	}
	if chal == nil || chal.ChallengeID == "" {
		return accessSubmission{}, registry.NewError(protocol.ErrCodeStateUnavailable, "gateway did not return a challenge")
	}
	submission := accessSubmission{ChallengeID: chal.ChallengeID}
	if intent != nil {
		if _, err := w.repo.RecordClientActionChallenge(ctx, intent.ActionID, intent.SendRevision, chal.ChallengeID, intent.RequestJSON); err != nil {
			return submission, err
		}
	}

	taskSpec := grant.TaskSpec
	if taskSpec.SupplierID == "" {
		taskSpec = w.cfg.DefaultTaskSpec
	}
	pkg := protocol.AccessEvidencePackage{
		Request:             req,
		TaskSpec:            taskSpec,
		ChallengeID:         chal.ChallengeID,
		AncestorCredentials: slices.Clone(grant.AncestorCredentials),
		Grants:              slices.Clone(grant.ChainRawGrants),
		TrustPaths:          slices.Clone(grant.TrustPaths),
	}
	if _, _, err := protocol.AssembleAccessEvidencePackage(
		&pkg,
		signer.SDJWTPresentation,
		signer.KeyID,
		signer.PrivateKey,
		protocol.ChallengeContext{
			ChallengeID: chal.ChallengeID,
			Nonce:       chal.Nonce,
			Audience:    chal.Audience,
			IssuedAt:    chal.IssuedAt,
			ExpiresAt:   chal.ExpiresAt,
		},
		w.cfg.Now().UTC().Unix(),
		false,
	); err != nil {
		return submission, fmt.Errorf("assemble AccessEvidencePackage: %w", err)
	}
	send := func() error {
		submission.Response, err = w.gateway.ExecuteAccess(ctx, pkg)
		return err
	}
	if intent == nil {
		err = send()
	} else {
		err = w.DispatchClientAction(ctx, intent.ActionID, intent.SendRevision, send)
	}
	return submission, err
}

func (w *WalletContext) resolveSubjectLocked(subjectActor, subjectDID string) (string, *Signer, error) {
	var granteeSigner *Signer
	if subjectActor != "" {
		s, ok := w.signers[subjectActor]
		if !ok {
			return "", nil, registry.NewError(protocol.ErrCodeInvalidSchema, "unknown subjectActor")
		}
		granteeSigner = s
		if subjectDID == "" {
			subjectDID = s.DID
		}
	} else if subjectDID != "" {
		for _, s := range w.signers {
			if s.DID == subjectDID {
				granteeSigner = s
				break
			}
		}
	}
	if subjectDID == "" {
		return "", nil, registry.NewError(protocol.ErrCodeInvalidSchema, "subjectDid or subjectActor is required")
	}
	return subjectDID, granteeSigner, nil
}

func validateGrantTerms(amount int64, depth int, lifetime int64) error {
	if amount <= 0 || depth < 0 || lifetime < 0 {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "invalid delegation amount, depth or duration")
	}
	return nil
}

type signedChildGrant struct {
	claims     protocol.GrantClaims
	rawJWS     string
	digest     string
	chain      []string
	ancestors  []protocol.AncestorCredential
	trustPaths []protocol.TrustPathEntry
	taskSpec   protocol.TaskSpec
}

func (w *WalletContext) signChildGrantLocked(
	issuer *Signer,
	parent *GrantBundle,
	granteeSigner *Signer,
	subjectDID, childID, taskID, mode string,
	maxAmountMinor int64,
	remainingDepth int,
	expiresInSeconds int64,
) (*signedChildGrant, error) {
	if remainingDepth < 0 || remainingDepth >= int(parent.Claims.RemainingDepth) {
		return nil, registry.NewError(protocol.ErrCodeDelegationExpansion, "remainingDepth must be less than the parent depth")
	}
	if maxAmountMinor > parent.Claims.MaxAmountMinor {
		return nil, registry.NewError(protocol.ErrCodeDelegationExpansion, "maxAmountMinor exceeds the parent ceiling")
	}
	granteeKeyVersion := uint64(1)
	granteeCredentialID := "cred:" + subjectDID
	if granteeSigner != nil {
		granteeKeyVersion = granteeSigner.KeyVersion
		if granteeSigner.CredentialID != "" {
			granteeCredentialID = granteeSigner.CredentialID
		}
	}
	if taskID == "" {
		taskID = parent.Claims.TaskID
	}
	if taskID != parent.Claims.TaskID {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "taskId differs from parent")
	}
	if mode == "" {
		mode = parent.Claims.AuthorizationMode
	}
	if mode != parent.Claims.AuthorizationMode {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "authorizationMode differs from parent")
	}
	if childID == "" {
		childID = fmt.Sprintf("G-%s-%s", taskID, randomHex(4))
	}
	now := w.cfg.Now().UTC().Unix()
	nbf := parent.Claims.NBF
	if now > nbf {
		nbf = max(parent.Claims.NBF, now-5)
	}
	exp := parent.Claims.EXP
	if expiresInSeconds > 0 && expiresInSeconds < exp-now {
		exp = now + expiresInSeconds
	}
	if exp <= nbf {
		return nil, registry.NewError(protocol.ErrCodeGrantExpired, "child grant expiration window is empty")
	}

	parentIDCopy := parent.Claims.ID
	parentDigestCopy := parent.Digest
	issuerCredID := issuer.CredentialID
	if issuerCredID == "" {
		issuerCredID = "cred:" + issuer.DID
	}

	claims := protocol.GrantClaims{
		ID:                  childID,
		SchemaVersion:       parent.Claims.SchemaVersion,
		DeploymentID:        w.cfg.DeploymentID,
		ParentID:            &parentIDCopy,
		ParentDigest:        &parentDigestCopy,
		RootID:              parent.Claims.RootID,
		TaskID:              taskID,
		AuthorizationMode:   mode,
		PrincipalDomain:     parent.Claims.PrincipalDomain,
		ResourceID:          parent.Claims.ResourceID,
		Issuer:              issuer.DID,
		Grantee:             subjectDID,
		IssuerKeyVersion:    issuer.KeyVersion,
		GranteeKeyVersion:   granteeKeyVersion,
		IssuerCredentialID:  issuerCredID,
		GranteeCredentialID: granteeCredentialID,
		Resources:           slices.Clone(parent.Claims.Resources),
		Actions:             slices.Clone(parent.Claims.Actions),
		Suppliers:           slices.Clone(parent.Claims.Suppliers),
		Aud:                 parent.Claims.Aud,
		Currency:            parent.Claims.Currency,
		MaxAmountMinor:      maxAmountMinor,
		NBF:                 nbf,
		EXP:                 exp,
		RemainingDepth:      uint8(remainingDepth),
	}
	rawJWS, digest, err := protocol.SignGrant(issuer.PrivateKey, issuer.KeyID, &claims)
	if err != nil {
		if code := registry.CodeOf(err); code != "" {
			return nil, registry.NewError(code, "unable to sign child grant")
		}
		return nil, registry.NewError(protocol.ErrCodeStateUnavailable, "unable to sign child grant")
	}
	return &signedChildGrant{
		claims:     claims,
		rawJWS:     rawJWS,
		digest:     digest,
		chain:      append(slices.Clone(parent.ChainRawGrants), rawJWS),
		ancestors:  append(slices.Clone(parent.AncestorCredentials), protocol.AncestorCredential{CredentialID: issuerCredID, Presentation: issuer.SDJWTPresentation}),
		trustPaths: slices.Clone(parent.TrustPaths),
		taskSpec:   parent.TaskSpec,
	}, nil
}

func cloneGrantBundle(g *GrantBundle) GrantBundle {
	cp := *g
	cp.ChainRawGrants = slices.Clone(g.ChainRawGrants)
	cp.AncestorCredentials = slices.Clone(g.AncestorCredentials)
	cp.TrustPaths = slices.Clone(g.TrustPaths)
	cp.TaskSpec.Resources = slices.Clone(g.TaskSpec.Resources)
	cp.TaskSpec.Actions = slices.Clone(g.TaskSpec.Actions)
	return cp
}
