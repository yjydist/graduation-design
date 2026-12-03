// Package policy verifies and evaluates deterministic, deployment-bound policy bundles.
package policy

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"

	"grad/protocol"
	"grad/protocol/registry"
)

const (
	RiskNormal   = "NORMAL"
	RiskElevated = "ELEVATED"
	RiskBlocked  = "BLOCKED"

	ManifestFile    = "manifest.json"
	InputSchemaFile = "input.schema.json"
	baselineFile    = "base.rego"
)

//go:embed base.rego
var baseline string

// Input contains server-verified identity, execution context, and action facts.
// The request is the original signed envelope. Business policy must use Facts
// for values established by the authoritative resource service.
type Input struct {
	DeploymentID      string                     `json:"deploymentId"`
	ServiceDID        string                     `json:"serviceDid"`
	AuthorizationMode string                     `json:"authorizationMode"`
	Actor             string                     `json:"actor"`
	Principal         string                     `json:"principal"`
	PrincipalDomain   string                     `json:"principalDomain"`
	AuthorityRole     string                     `json:"authorityRole"`
	ActorRole         string                     `json:"actorRole"`
	ServiceRole       string                     `json:"serviceRole"`
	Request           protocol.AccessRequest     `json:"request"`
	Context           Context                    `json:"context"`
	Facts             map[string]json.RawMessage `json:"facts"`
	Verification      Verification               `json:"verification"`
	Now               int64                      `json:"now"`
}

type Context struct {
	Fresh     bool   `json:"fresh"`
	RiskLevel string `json:"riskLevel"`
}

type Verification struct {
	Identity       bool `json:"identity"`
	Task           bool `json:"task"`
	Path           bool `json:"path"`
	Constraints    bool `json:"constraints"`
	BeforeDeadline bool `json:"beforeDeadline"`
}

var requiredInput = []string{
	"actor", "actorRole", "authorityRole", "authorizationMode", "context",
	"deploymentId", "facts", "now", "principal", "principalDomain", "request",
	"serviceDid", "serviceRole", "verification",
}

// TrustRoot identifies the exact on-chain root whose credentials the policy accepts.
type TrustRoot struct {
	DID            string `json:"rootDid"`
	KeyID          string `json:"appKeyId"`
	KeyVersion     uint64 `json:"appKeyVersion"`
	PublicKey      string `json:"appPublicKey"`
	DocumentDigest string `json:"didDocumentDigest"`
}

func pinnedRoot(root registry.RootRecord) TrustRoot {
	return TrustRoot{
		DID: root.DID, KeyID: root.KeyID, KeyVersion: root.KeyVersion,
		PublicKey: root.PublicKey, DocumentDigest: root.DocumentDigest,
	}
}

type FileDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	DeploymentID  string            `json:"deploymentId"`
	ServiceDID    string            `json:"serviceDid"`
	PolicyID      string            `json:"policyId"`
	PolicyVersion string            `json:"policyVersion"`
	TrustRoots    []TrustRoot       `json:"trustRoots"`
	Files         []FileDigest      `json:"files"`
	ModeModules   map[string]string `json:"modeModules,omitempty"`
	Deadline      int64             `json:"deadline,omitempty"`
}

// Engine evaluates the baseline, business module, and the sealed module for the requested mode. An Engine is immutable and safe for concurrent evaluation.
type Engine struct {
	manifest    Manifest
	digest      string
	business    rego.PreparedEvalQuery
	modeQueries map[string]rego.PreparedEvalQuery
}

type Decision struct {
	Allow        bool   `json:"allow"`
	Code         string `json:"code"`
	PolicyDigest string `json:"policyDigest"`
}

// BuildBundle seals the embedded baseline, provided modules and the canonical input contract.
// A business module must define data.application.allow. Modes may add rules
// under package mode.<lower_case_mode_id>; they cannot modify the baseline.
func BuildBundle(manifest Manifest, root registry.RootRecord, modules map[string][]byte) (map[string][]byte, string, error) {
	files := make(map[string][]byte, len(modules)+3)
	for name, module := range modules {
		if !validModulePath(name) {
			return nil, "", schemaError("invalid policy module filename %q", name)
		}
		files[name] = slices.Clone(module)
	}
	schema, err := protocol.MarshalJCS(struct {
		Required []string `json:"requiredFields"`
	}{requiredInput})
	if err != nil {
		return nil, "", err
	}
	files[InputSchemaFile] = schema
	files[baselineFile] = []byte(baseline)
	manifest.TrustRoots = []TrustRoot{pinnedRoot(root)}
	manifest.Files = listDigests(files)
	raw, err := protocol.MarshalJCS(manifest)
	if err != nil {
		return nil, "", err
	}
	files[ManifestFile] = raw
	return files, protocol.DigestBytes(raw), nil
}

func validModulePath(name string) bool {
	return len(name) > len(".rego") && strings.HasSuffix(name, ".rego") && !strings.ContainsAny(name, "/\\") && name != baselineFile
}

func listDigests(files map[string][]byte) []FileDigest {
	digests := make([]FileDigest, 0, len(files))
	for path, content := range files {
		if path != ManifestFile {
			digests = append(digests, FileDigest{Path: path, SHA256: protocol.DigestBytes(content)})
		}
	}
	slices.SortFunc(digests, func(a, b FileDigest) int { return strings.Compare(a.Path, b.Path) })
	return digests
}

// Load verifies every file digest and the expected bundle digest. The expected
// deployment, service and root are pinned by the host and checked on each use.
func Load(ctx context.Context, files map[string][]byte, digest, deployment, service string, root registry.RootRecord) (*Engine, error) {
	if string(files[baselineFile]) != baseline {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "policy baseline does not match the framework")
	}
	return LoadArchived(ctx, files, digest, deployment, service, root)
}

// LoadArchived reconstructs a historical engine from a complete bundle.
// The host must obtain digest from a trusted original decision record.
func LoadArchived(ctx context.Context, files map[string][]byte, digest, deployment, service string, root registry.RootRecord) (*Engine, error) {
	var manifest Manifest
	if err := protocol.DecodeStrictJSON(files[ManifestFile], &manifest); err != nil {
		return nil, err
	}
	raw, err := protocol.MarshalJCS(manifest)
	if err != nil {
		return nil, err
	}
	if digest == "" || protocol.DigestBytes(raw) != digest || !slices.Equal(manifest.Files, listDigests(files)) {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "policy bundle digest mismatch")
	}
	if len(files[baselineFile]) == 0 {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "policy baseline is missing")
	}
	if manifest.PolicyID == "" || manifest.PolicyVersion == "" || manifest.Deadline < 0 {
		return nil, schemaError("invalid policy manifest")
	}
	engine := &Engine{manifest: manifest, digest: digest, modeQueries: make(map[string]rego.PreparedEvalQuery)}
	if err := engine.ValidateBinding(deployment, service, root); err != nil {
		return nil, err
	}
	var schema struct {
		Required []string `json:"requiredFields"`
	}
	if err := protocol.DecodeStrictJSON(files[InputSchemaFile], &schema); err != nil {
		return nil, err
	}
	if !slices.Equal(schema.Required, requiredInput) {
		return nil, schemaError("policy input schema does not match required fields")
	}

	modePackages := make(map[string]string, len(manifest.ModeModules))
	for id, filename := range manifest.ModeModules {
		if !registry.ValidModeID(id) || !validModulePath(filename) || files[filename] == nil || modePackages[filename] != "" {
			return nil, schemaError("invalid module configured for authorization mode %q", id)
		}
		modePackages[filename] = "data.mode." + strings.ToLower(id)
	}
	options := []func(*rego.Rego){
		rego.Capabilities(deterministicCapabilities()),
		rego.SetRegoVersion(ast.RegoV1),
		rego.StrictBuiltinErrors(true),
		rego.Module(baselineFile, string(files[baselineFile])),
	}
	for _, file := range manifest.Files {
		if file.Path == InputSchemaFile || file.Path == baselineFile {
			continue
		}
		if !validModulePath(file.Path) {
			return nil, schemaError("invalid policy module filename %q", file.Path)
		}
		module, err := ast.ParseModuleWithOpts(file.Path, string(files[file.Path]), ast.ParserOptions{RegoVersion: ast.RegoV1})
		if err != nil {
			return nil, registry.WrapError(protocol.ErrCodePolicyDenied, "parse policy module", err)
		}
		expectedPackage := modePackages[file.Path]
		if expectedPackage == "" {
			expectedPackage = "data.application"
		}
		if module.Package.Path.String() != expectedPackage {
			return nil, schemaError("policy module %q must use package %s", file.Path, expectedPackage)
		}
		// A with-modifier could otherwise substitute lock-time input or rules.
		hasWith := false
		ast.WalkExprs(module, func(expr *ast.Expr) bool {
			hasWith = len(expr.With) > 0
			return hasWith
		})
		if hasWith {
			return nil, schemaError("policy module %q uses a with modifier", file.Path)
		}
		options = append(options, rego.ParsedModule(module))
	}
	engine.business, err = prepare(ctx, options, "data.framework.allow; data.application.allow")
	if err != nil {
		return nil, err
	}
	for mode := range manifest.ModeModules {
		query, err := prepare(ctx, options, "data.mode."+strings.ToLower(mode)+".allow")
		if err != nil {
			return nil, err
		}
		engine.modeQueries[mode] = query
	}
	return engine, nil
}

func prepare(ctx context.Context, options []func(*rego.Rego), query string) (rego.PreparedEvalQuery, error) {
	rules := append(slices.Clone(options), rego.Query(query))
	prepared, err := rego.New(rules...).PrepareForEval(ctx)
	if err != nil {
		return rego.PreparedEvalQuery{}, registry.WrapError(protocol.ErrCodePolicyDenied, "compile deterministic policy", err)
	}
	return prepared, nil
}

func deterministicCapabilities() *ast.Capabilities {
	caps := ast.CapabilitiesForThisVersion()
	caps.AllowNet = []string{}
	caps.Builtins = slices.DeleteFunc(caps.Builtins, func(b *ast.Builtin) bool {
		return b.IsNondeterministic() || strings.HasPrefix(b.Name, "net.") || b.Name == "opa.runtime"
	})
	return caps
}

func (e *Engine) Digest() string { return e.digest }

// ValidateModeModules verifies that the loaded bundle contains the exact policy
// modules supplied with the host's custom verifiers.
func (e *Engine) ValidateModeModules(mapping map[string]string, modules map[string][]byte) error {
	for id, expectedPath := range mapping {
		path := e.manifest.ModeModules[id]
		_, compiled := e.modeQueries[id]
		if !compiled || !slices.Contains(e.manifest.Files, FileDigest{Path: path, SHA256: protocol.DigestBytes(modules[expectedPath])}) {
			return schemaError("sealed policy module for mode %q is missing or differs from the verifier registration", id)
		}
	}
	return nil
}

func (e *Engine) Deadline() int64 { return e.manifest.Deadline }

func (e *Engine) ValidateBinding(deployment, service string, root registry.RootRecord) error {
	if e == nil || !registry.IsDigest(deployment) || service == "" || e.manifest.DeploymentID != deployment || e.manifest.ServiceDID != service {
		return registry.NewError(protocol.ErrCodeBindingMismatch, "policy deployment or service binding mismatch")
	}
	if !slices.Equal(e.manifest.TrustRoots, []TrustRoot{pinnedRoot(root)}) {
		return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "policy trust root binding mismatch")
	}
	return nil
}

// Evaluate permits only when every applicable query returns one unambiguous
// true result. History replay supplies the original decision time.
func (e *Engine) Evaluate(ctx context.Context, input Input) (Decision, error) {
	decision := Decision{Code: protocol.ErrCodePolicyDenied}
	if e == nil {
		return decision, registry.NewError(decision.Code, "policy unavailable")
	}
	decision.PolicyDigest = e.digest
	if input.DeploymentID != e.manifest.DeploymentID || input.ServiceDID != e.manifest.ServiceDID ||
		input.Now <= 0 || (e.Deadline() > 0 && input.Now >= e.Deadline()) {
		return decision, registry.NewError(decision.Code, "policy binding or deadline rejected")
	}
	if input.Context.RiskLevel != RiskNormal && input.Context.RiskLevel != RiskElevated && input.Context.RiskLevel != RiskBlocked {
		return decision, schemaError("invalid trusted risk level")
	}
	if err := evalQuery(ctx, e.business, input); err != nil {
		return decision, err
	}
	if mode, ok := e.modeQueries[input.AuthorizationMode]; ok {
		if err := evalQuery(ctx, mode, input); err != nil {
			return decision, err
		}
	}
	decision.Allow = true
	decision.Code = "ALLOW"
	return decision, nil
}

func evalQuery(ctx context.Context, query rego.PreparedEvalQuery, input Input) error {
	results, err := query.Eval(ctx, rego.EvalInput(input))
	if err != nil {
		return registry.WrapError(protocol.ErrCodePolicyDenied, "evaluate deterministic policy", err)
	}
	if len(results) != 1 || len(results[0].Expressions) == 0 {
		return registry.NewError(protocol.ErrCodePolicyDenied, "policy denied or undefined")
	}
	for _, expression := range results[0].Expressions {
		if value, ok := expression.Value.(bool); !ok || !value {
			return registry.NewError(protocol.ErrCodePolicyDenied, "policy denied")
		}
	}
	return nil
}

func schemaError(format string, args ...any) error {
	return registry.NewError(protocol.ErrCodeInvalidSchema, fmt.Sprintf(format, args...))
}
