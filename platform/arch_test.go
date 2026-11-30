package platform_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	platformModule    = "grad/platform"
	experimentsModule = "grad/experiments"
)

// archLayer classifies a package path relative to platform/ into one of the
// five-layer architecture zones.
type archLayer string

const (
	layerRoot         archLayer = "root"
	layerInternal     archLayer = "internal"
	layerCoreDAO      archLayer = "core/dao"
	layerCoreLedger   archLayer = "core/ledger"
	layerCoreDomain   archLayer = "core/domain"
	layerAdapter      archLayer = "adapter"
	layerServiceAPI   archLayer = "service/api"
	layerServiceMCP   archLayer = "service/mcp"
	layerAgent        archLayer = "agent"
	layerBootstrap    archLayer = "bootstrap"
	layerPrepare      archLayer = "bootstrap/prepare"
	layerSeed         archLayer = "seed"
	layerCmd          archLayer = "cmd"
	layerLegacyOrUnkn archLayer = "legacy/unknown"
)

type archFileSpec struct {
	RelPath string   // path relative to platform/, slash-separated
	PkgRel  string   // package dir relative to platform/, "" for root
	IsTest  bool     // true if *_test.go
	Imports []string // quoted import paths stripped of quotes
}

// classifyPackage maps a directory path relative to platform/ (slash-separated)
// to its architectural layer.
func classifyPackage(pkgRel string) archLayer {
	pkgRel = strings.Trim(filepath.ToSlash(pkgRel), "/")
	switch {
	case pkgRel == "" || pkgRel == ".":
		return layerRoot
	case pkgRel == "internal" || strings.HasPrefix(pkgRel, "internal/"):
		return layerInternal
	case pkgRel == "core/dao" || strings.HasPrefix(pkgRel, "core/dao/"):
		return layerCoreDAO
	case pkgRel == "core/ledger" || strings.HasPrefix(pkgRel, "core/ledger/"):
		return layerCoreLedger
	case pkgRel == "core/domain" || strings.HasPrefix(pkgRel, "core/domain/"):
		return layerCoreDomain
	case pkgRel == "adapter" || strings.HasPrefix(pkgRel, "adapter/"):
		return layerAdapter
	case pkgRel == "service/api" || strings.HasPrefix(pkgRel, "service/api/"):
		return layerServiceAPI
	case pkgRel == "service/mcp" || strings.HasPrefix(pkgRel, "service/mcp/"):
		return layerServiceMCP
	case pkgRel == "agent" || strings.HasPrefix(pkgRel, "agent/"):
		return layerAgent
	case hasImportPrefix(pkgRel, "bootstrap/prepare"):
		return layerPrepare
	case hasImportPrefix(pkgRel, "seed"):
		return layerSeed
	case pkgRel == "bootstrap" || strings.HasPrefix(pkgRel, "bootstrap/"):
		return layerBootstrap
	case pkgRel == "cmd" || strings.HasPrefix(pkgRel, "cmd/"):
		return layerCmd
	default:
		return layerLegacyOrUnkn
	}
}

func hasImportPrefix(imp, prefix string) bool {
	return imp == prefix || strings.HasPrefix(imp, prefix+"/")
}

func hasAnyPrefix(imp string, prefixes ...string) bool {
	for _, p := range prefixes {
		if hasImportPrefix(imp, p) {
			return true
		}
	}
	return false
}

var (
	llmSDKPrefixes = []string{
		"github.com/openai/openai-go",
		"github.com/anthropics/anthropic-sdk-go",
	}
	pgxPrefixes = []string{
		"github.com/jackc/pgx/v5",
		"github.com/pressly/goose/v3",
	}
	fabricPrefixes = []string{
		"github.com/hyperledger/fabric-gateway",
		"github.com/hyperledger/fabric-protos-go-apiv2",
	}
	mcpPrefixes = []string{
		"github.com/modelcontextprotocol/go-sdk",
	}
	opaPrefixes = []string{
		"github.com/open-policy-agent/opa",
	}
)

// checkFileArchitecture validates a single parsed Go file against the
// five-layer unidirectional dependency rules.
func checkFileArchitecture(f archFileSpec) []string {
	var violations []string
	layer := classifyPackage(f.PkgRel)

	addViolation := func(msg string) {
		violations = append(violations, f.RelPath+": "+msg)
	}

	if layer == layerLegacyOrUnkn {
		addViolation("package outside five-layer layout (" + f.PkgRel + ")")
		return violations
	}

	for _, imp := range f.Imports {
		// Global rule: grad/platform must never depend on grad/experiments.
		if hasImportPrefix(imp, experimentsModule) {
			addViolation("forbidden reverse dependency on " + imp)
		}
		// Global rule: production code outside internal/testutil must not import net/http/httptest.
		if !f.IsTest && !hasImportPrefix(f.PkgRel, "internal/testutil") && imp == "net/http/httptest" {
			addViolation("production code must not import " + imp)
		}

		if !f.IsTest && hasImportPrefix(imp, platformModule+"/internal/testutil") {
			addViolation("production code must not import test support " + imp)
		}
		if hasImportPrefix(imp, platformModule+"/seed") {
			switch layer {
			case layerBootstrap, layerPrepare, layerSeed:
			default:
				if !f.IsTest && !hasImportPrefix(f.PkgRel, "internal/testutil") {
					addViolation("only composition and test support may import seed: " + imp)
				}
			}
		}

		switch layer {
		case layerInternal:
			if hasAnyPrefix(imp,
				platformModule+"/core/domain",
				platformModule+"/service",
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
			) {
				addViolation("internal package must not import upper layer " + imp)
			}

		case layerCoreDAO:
			if hasAnyPrefix(imp,
				platformModule+"/core/ledger",
				platformModule+"/core/domain",
				platformModule+"/service",
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
			) {
				addViolation("L2 core/dao must not import " + imp)
			}
			if hasAnyPrefix(imp, fabricPrefixes...) ||
				hasAnyPrefix(imp, llmSDKPrefixes...) ||
				hasAnyPrefix(imp, mcpPrefixes...) ||
				hasAnyPrefix(imp, opaPrefixes...) {
				addViolation("L2 core/dao must not import " + imp)
			}

		case layerCoreLedger:
			if hasAnyPrefix(imp,
				platformModule+"/core/domain",
				platformModule+"/service",
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
			) {
				addViolation("L2 core/ledger must not import " + imp)
			}
			if hasAnyPrefix(imp, llmSDKPrefixes...) ||
				hasAnyPrefix(imp, mcpPrefixes...) ||
				hasAnyPrefix(imp, opaPrefixes...) {
				addViolation("L2 core/ledger must not import " + imp)
			}
			if f.PkgRel == "core/ledger" && hasAnyPrefix(imp, pgxPrefixes...) {
				addViolation("L2 core/ledger root contract must not import database driver " + imp)
			}
			if f.PkgRel != "core/ledger/fabric" && hasAnyPrefix(imp, fabricPrefixes...) {
				addViolation("L2 " + f.PkgRel + " must not import Fabric SDK " + imp)
			}

		case layerCoreDomain:
			if !f.IsTest && (hasAnyPrefix(imp, pgxPrefixes...) || hasAnyPrefix(imp,
				"net/http", "os", platformModule+"/internal/httpx",
				platformModule+"/core/dao", platformModule+"/adapter",
			) || strings.HasPrefix(imp, platformModule+"/core/ledger/")) {
				addViolation("L2 core/domain production code must use a domain port instead of " + imp)
			}
			if hasAnyPrefix(imp,
				platformModule+"/service",
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
				platformModule+"/core/ledger/provision",
			) {
				addViolation("L2 core/domain must not import " + imp)
			}
			if hasAnyPrefix(imp, llmSDKPrefixes...) ||
				hasAnyPrefix(imp, mcpPrefixes...) ||
				hasAnyPrefix(imp, fabricPrefixes...) {
				addViolation("L2 core/domain must not import " + imp)
			}
			if hasImportPrefix(f.PkgRel, "core/domain/gateway") &&
				hasImportPrefix(imp, platformModule+"/core/domain/wallet") {
				addViolation("L2 core/domain/gateway must not import " + imp)
			}
			if hasImportPrefix(f.PkgRel, "core/domain/wallet") &&
				hasImportPrefix(imp, platformModule+"/core/domain/gateway") {
				addViolation("L2 core/domain/wallet must not import " + imp)
			}

		case layerAdapter:
			if hasAnyPrefix(imp,
				platformModule+"/service",
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
			) {
				addViolation("outbound adapter must not import " + imp)
			}

		case layerServiceAPI:
			if hasImportPrefix(imp, platformModule+"/service/api") {
				addViolation("L3 service/api packages must not import peers: " + imp)
			}
			if hasAnyPrefix(imp,
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
			) {
				addViolation("L3 service/api must not import upper/wiring layer " + imp)
			}
			if hasAnyPrefix(imp, llmSDKPrefixes...) || hasAnyPrefix(imp, fabricPrefixes...) {
				addViolation("L3 service/api must not import " + imp)
			}
			if !f.IsTest {
				if hasAnyPrefix(imp,
					platformModule+"/core/dao",
					platformModule+"/core/ledger",
				) {
					addViolation("L3 service/api production code must call core/domain instead of " + imp)
				}
				if hasAnyPrefix(imp, pgxPrefixes...) {
					addViolation("L3 service/api production code must not import database driver " + imp)
				}
			}

		case layerServiceMCP:
			if hasAnyPrefix(imp,
				platformModule+"/agent",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
				platformModule+"/service/api",
			) {
				addViolation("L3 service/mcp must not import " + imp)
			}
			if hasAnyPrefix(imp, llmSDKPrefixes...) || hasAnyPrefix(imp, fabricPrefixes...) {
				addViolation("L3 service/mcp must not import " + imp)
			}
			if !f.IsTest {
				if hasAnyPrefix(imp,
					platformModule+"/core/dao",
					platformModule+"/core/ledger",
				) {
					addViolation("L3 service/mcp production code must call core/domain/wallet instead of " + imp)
				}
				if hasImportPrefix(imp, platformModule+"/core/domain") &&
					!hasImportPrefix(imp, platformModule+"/core/domain/wallet") {
					addViolation("L3 service/mcp production code must only call core/domain/wallet instead of " + imp)
				}
				if hasAnyPrefix(imp, pgxPrefixes...) {
					addViolation("L3 service/mcp production code must not import database driver " + imp)
				}
			}

		case layerAgent:
			if hasAnyPrefix(imp,
				platformModule+"/core",
				platformModule+"/service",
				platformModule+"/adapter",
				platformModule+"/bootstrap",
				platformModule+"/cmd",
				platformModule+"/internal/testutil",
			) {
				addViolation("L4 agent must not import " + imp)
			}
			if hasAnyPrefix(imp, pgxPrefixes...) ||
				hasAnyPrefix(imp, fabricPrefixes...) ||
				hasAnyPrefix(imp, opaPrefixes...) {
				addViolation("L4 agent must not import infrastructure package " + imp)
			}

		case layerBootstrap:
			if hasImportPrefix(imp, platformModule+"/cmd") {
				addViolation("bootstrap must not import " + imp)
			}

		case layerSeed:
			if hasAnyPrefix(imp, platformModule+"/bootstrap", platformModule+"/cmd",
				platformModule+"/service", platformModule+"/agent", platformModule+"/adapter") {
				addViolation("seed must not import runtime or command packages: " + imp)
			}

		case layerPrepare:
			if hasAnyPrefix(imp, platformModule+"/bootstrap", platformModule+"/cmd", platformModule+"/agent") {
				addViolation("workbench preparation must not import runtime or command packages: " + imp)
			}

		case layerCmd:
			if hasImportPrefix(imp, platformModule+"/core") {
				addViolation("L5 cmd must wire through bootstrap instead of importing " + imp)
			}
			if hasAnyPrefix(imp, pgxPrefixes...) ||
				hasAnyPrefix(imp, fabricPrefixes...) ||
				hasAnyPrefix(imp, llmSDKPrefixes...) ||
				hasAnyPrefix(imp, opaPrefixes...) {
				addViolation("L5 cmd must not directly import infrastructure or LLM SDK " + imp)
			}
		}
	}

	return violations
}

func scanPlatformFiles(root string) ([]archFileSpec, error) {
	fset := token.NewFileSet()
	var specs []archFileSpec

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		pkgRel := filepath.ToSlash(filepath.Dir(rel))
		if pkgRel == "." {
			pkgRel = ""
		}

		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}

		var imports []string
		for _, spec := range parsed.Imports {
			unquoted, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			imports = append(imports, unquoted)
		}

		specs = append(specs, archFileSpec{
			RelPath: relSlash,
			PkgRel:  pkgRel,
			IsTest:  strings.HasSuffix(d.Name(), "_test.go"),
			Imports: imports,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(specs, func(i, j int) bool {
		return specs[i].RelPath < specs[j].RelPath
	})
	return specs, nil
}

func TestArchRulesEngine(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name      string
		spec      archFileSpec
		wantError bool
	}
	cases := []testCase{
		{
			name: "agent importing core/domain is rejected",
			spec: archFileSpec{
				RelPath: "agent/orchestrator/flow.go",
				PkgRel:  "agent/orchestrator",
				Imports: []string{"grad/platform/core/domain/wallet"},
			},
			wantError: true,
		},
		{
			name: "agent test importing pgxpool is rejected",
			spec: archFileSpec{
				RelPath: "agent/orchestrator/flow_test.go",
				PkgRel:  "agent/orchestrator",
				IsTest:  true,
				Imports: []string{"github.com/jackc/pgx/v5/pgxpool"},
			},
			wantError: true,
		},
		{
			name: "agent importing official mcp and llm sdk is allowed",
			spec: archFileSpec{
				RelPath: "agent/orchestrator/flow.go",
				PkgRel:  "agent/orchestrator",
				Imports: []string{
					"grad/protocol",
					"grad/platform/agent/llm",
					"github.com/modelcontextprotocol/go-sdk/mcp",
				},
			},
			wantError: false,
		},
		{
			name: "service/api production importing pgxpool is rejected",
			spec: archFileSpec{
				RelPath: "service/api/gateway/server.go",
				PkgRel:  "service/api/gateway",
				Imports: []string{"github.com/jackc/pgx/v5/pgxpool"},
			},
			wantError: true,
		},
		{
			name: "service/api importing core/domain is allowed",
			spec: archFileSpec{
				RelPath: "service/api/gateway/server.go",
				PkgRel:  "service/api/gateway",
				Imports: []string{
					"net/http",
					"grad/protocol",
					"grad/platform/core/domain/gateway",
					"grad/platform/internal/httpx",
				},
			},
			wantError: false,
		},
		{
			name: "service/mcp importing agent is rejected",
			spec: archFileSpec{
				RelPath: "service/mcp/server.go",
				PkgRel:  "service/mcp",
				Imports: []string{"grad/platform/agent/llm"},
			},
			wantError: true,
		},
		{
			name: "service/mcp production importing non-wallet core/domain is rejected",
			spec: archFileSpec{
				RelPath: "service/mcp/server.go",
				PkgRel:  "service/mcp",
				Imports: []string{"grad/platform/core/domain/gateway"},
			},
			wantError: true,
		},
		{
			name: "service/mcp importing core/domain/wallet is allowed",
			spec: archFileSpec{
				RelPath: "service/mcp/server.go",
				PkgRel:  "service/mcp",
				Imports: []string{
					"github.com/modelcontextprotocol/go-sdk/mcp",
					"grad/platform/core/domain/wallet",
					"grad/protocol",
				},
			},
			wantError: false,
		},
		{
			name: "core/domain/gateway importing core/domain/wallet is rejected",
			spec: archFileSpec{
				RelPath: "core/domain/gateway/execute.go",
				PkgRel:  "core/domain/gateway",
				Imports: []string{"grad/platform/core/domain/wallet"},
			},
			wantError: true,
		},
		{
			name: "core/domain/wallet importing core/domain/gateway is rejected",
			spec: archFileSpec{
				RelPath: "core/domain/wallet/operations.go",
				PkgRel:  "core/domain/wallet",
				Imports: []string{"grad/platform/core/domain/gateway"},
			},
			wantError: true,
		},
		{
			name: "core/dao root importing core/ledger is rejected",
			spec: archFileSpec{
				RelPath: "core/dao/tx.go",
				PkgRel:  "core/dao",
				Imports: []string{"grad/platform/core/ledger"},
			},
			wantError: true,
		},
		{
			name: "core/dao subpackage importing core/ledger is rejected",
			spec: archFileSpec{
				RelPath: "core/dao/central/source.go",
				PkgRel:  "core/dao/central",
				Imports: []string{"grad/platform/core/dao", "grad/platform/core/ledger"},
			},
			wantError: true,
		},
		{
			name: "core/ledger/central implementing ledger.StateSource is allowed",
			spec: archFileSpec{
				RelPath: "core/ledger/central/source.go",
				PkgRel:  "core/ledger/central",
				Imports: []string{"grad/platform/core/dao", "grad/platform/core/ledger"},
			},
			wantError: false,
		},
		{
			name: "core/ledger root contract importing pgxpool is rejected",
			spec: archFileSpec{
				RelPath: "core/ledger/state.go",
				PkgRel:  "core/ledger",
				Imports: []string{"github.com/jackc/pgx/v5/pgxpool"},
			},
			wantError: true,
		},
		{
			name: "core/ledger/central importing fabric-gateway is rejected",
			spec: archFileSpec{
				RelPath: "core/ledger/central/source.go",
				PkgRel:  "core/ledger/central",
				Imports: []string{"github.com/hyperledger/fabric-gateway/pkg/client"},
			},
			wantError: true,
		},
		{
			name: "core/domain importing core/ledger/provision is rejected",
			spec: archFileSpec{
				RelPath: "core/domain/registry/operations.go",
				PkgRel:  "core/domain/registry",
				Imports: []string{"grad/platform/core/ledger/provision"},
			},
			wantError: true,
		},
		{
			name: "production wallet code importing net/http/httptest is rejected",
			spec: archFileSpec{
				RelPath: "core/domain/wallet/client.go",
				PkgRel:  "core/domain/wallet",
				Imports: []string{"net/http", "net/http/httptest"},
			},
			wantError: true,
		},
		{
			name: "legacy top-level package is rejected",
			spec: archFileSpec{
				RelPath: "runtime/stack.go",
				PkgRel:  "runtime",
				Imports: []string{"context"},
			},
			wantError: true,
		},
		{
			name: "cmd importing pgxpool is rejected",
			spec: archFileSpec{
				RelPath: "cmd/workbench/main.go",
				PkgRel:  "cmd/workbench",
				Imports: []string{"github.com/jackc/pgx/v5/pgxpool"},
			},
			wantError: true,
		},
		{
			name: "cmd importing core/dao is rejected",
			spec: archFileSpec{
				RelPath: "cmd/ledgerctl/main.go",
				PkgRel:  "cmd/ledgerctl",
				Imports: []string{"grad/platform/core/dao"},
			},
			wantError: true,
		},
		{
			name: "cmd importing core/domain is rejected",
			spec: archFileSpec{
				RelPath: "cmd/workbench/main.go",
				PkgRel:  "cmd/workbench",
				Imports: []string{"grad/platform/core/domain/wallet"},
			},
			wantError: true,
		},
		{
			name: "cmd importing fabric-gateway is rejected",
			spec: archFileSpec{
				RelPath: "cmd/ledgerctl/main.go",
				PkgRel:  "cmd/ledgerctl",
				Imports: []string{"github.com/hyperledger/fabric-gateway/pkg/client"},
			},
			wantError: true,
		},
		{
			name: "cmd importing llm sdk is rejected",
			spec: archFileSpec{
				RelPath: "cmd/workbench/main.go",
				PkgRel:  "cmd/workbench",
				Imports: []string{"github.com/openai/openai-go"},
			},
			wantError: true,
		},
		{
			name: "cmd importing bootstrap is allowed",
			spec: archFileSpec{
				RelPath: "cmd/ledgerctl/main.go",
				PkgRel:  "cmd/ledgerctl",
				Imports: []string{
					"grad/platform/bootstrap",
					"grad/protocol/registry",
				},
			},
			wantError: false,
		},
	}

	restrictedImports := []struct {
		dir string
		imp string
	}{
		{"core/domain/wallet", "net/http"},
		{"core/domain/procurement", "github.com/jackc/pgx/v5"},
		{"core/domain/registry", "github.com/jackc/pgx/v5/pgxpool"},
		{"core/domain/gateway", "grad/platform/internal/httpx"},
		{"core/domain/registry", "os"},
		{"core/domain/auth", "grad/platform/core/dao"},
		{"core/domain/wallet", "grad/platform/adapter/gatewayclient"},
		{"core/domain/procurement", "grad/platform/core/ledger/fabric"},
		{"core/domain/gateway", "grad/platform/core/ledger/central"},
		{"service/api/interdomain", "grad/platform/service/api/gateway"},
		{"agent/orchestrator", "grad/platform/service/mcp"},
		{"agent/orchestrator", "grad/platform/adapter/gatewayclient"},
		{"bootstrap", "grad/platform/internal/testutil"},
		{"bootstrap", "grad/platform/internal/testutil/fabricfixture"},
		{"cmd/ledgerctl", "grad/platform/core/ledger/fabric"},
		{"seed", "grad/platform/bootstrap"},
		{"bootstrap/prepare", "grad/platform/bootstrap"},
	}
	for _, restriction := range restrictedImports {
		cases = append(cases, testCase{
			name: restriction.dir + " importing " + restriction.imp + " is rejected",
			spec: archFileSpec{
				RelPath: restriction.dir + "/file.go", PkgRel: restriction.dir,
				Imports: []string{restriction.imp},
			},
			wantError: true,
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			violations := checkFileArchitecture(tc.spec)
			if tc.wantError && len(violations) == 0 {
				t.Fatalf("expected architecture violation, got none")
			}
			if !tc.wantError && len(violations) > 0 {
				t.Fatalf("expected no architecture violation, got: %v", violations)
			}
		})
	}
}

func TestFiveLayerArchitecture(t *testing.T) {
	t.Parallel()

	specs, err := scanPlatformFiles(".")
	if err != nil {
		t.Fatalf("scan platform files: %v", err)
	}
	if len(specs) == 0 {
		t.Fatalf("expected Go files under platform/")
	}

	var violations []string
	for _, spec := range specs {
		violations = append(violations, checkFileArchitecture(spec)...)
	}
	if len(violations) > 0 {
		t.Fatalf("five-layer architecture violations (%d):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}
