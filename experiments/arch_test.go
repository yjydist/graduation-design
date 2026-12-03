package experiments_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var forbiddenExperimentImports = []struct {
	prefix string
	reason string
}{
	{"grad/platform", "retired module"},
	{"grad/framework/internal", "framework internal package"},
	{"grad/procurement/internal", "application internal package"},
	{"grad/agent/internal", "agent internal package"},
	{"grad/chaincode", "chaincode package"},
	{"github.com/jackc/pgx/v5", "PostgreSQL driver"},
	{"github.com/hyperledger/fabric-protos-go-apiv2", "Fabric wire types"},
	{"google.golang.org/protobuf", "Protobuf runtime"},
}

type expFileSpec struct {
	RelPath string
	Imports []string
}

func hasImportPrefix(imp, prefix string) bool {
	return imp == prefix || strings.HasPrefix(imp, prefix+"/")
}

func checkExperimentsFileBoundary(f expFileSpec) []string {
	var violations []string
	for _, imp := range f.Imports {
		for _, rule := range forbiddenExperimentImports {
			if hasImportPrefix(imp, rule.prefix) {
				violations = append(violations, f.RelPath+": experiments must not import "+rule.reason+" "+imp)
			}
		}
	}
	return violations
}

func scanExperimentsFiles(root string) ([]expFileSpec, error) {
	fset := token.NewFileSet()
	var specs []expFileSpec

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
		specs = append(specs, expFileSpec{
			RelPath: filepath.ToSlash(rel),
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

func TestExperimentsImportRulesEngine(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		spec      expFileSpec
		wantError bool
	}{
		{
			name: "public framework and protocol imports are allowed",
			spec: expFileSpec{
				RelPath: "exp1_functional/run.go",
				Imports: []string{"grad/protocol", "grad/procurement/seed", "grad/framework/wallet"},
			},
			wantError: false,
		},
		{
			name: "framework internal import is rejected",
			spec: expFileSpec{
				RelPath: "harness/client.go",
				Imports: []string{"grad/framework/internal/mtls"},
			},
			wantError: true,
		},
		{
			name: "framework internal root import is rejected",
			spec: expFileSpec{
				RelPath: "harness/client_test.go",
				Imports: []string{"grad/framework/internal/testutil"},
			},
			wantError: true,
		},
		{
			name: "chaincode direct import is rejected",
			spec: expFileSpec{
				RelPath: "exp3_dynamic/run.go",
				Imports: []string{"grad/chaincode/registry"},
			},
			wantError: true,
		},
		{
			name: "database driver root and subpackages are rejected",
			spec: expFileSpec{
				RelPath: "baseline/driver.go",
				Imports: []string{"github.com/jackc/pgx/v5", "github.com/jackc/pgx/v5/pgxpool"},
			},
			wantError: true,
		},
		{
			name: "Fabric Protobuf types are rejected",
			spec: expFileSpec{
				RelPath: "exp1_functional/evidence.go",
				Imports: []string{"github.com/hyperledger/fabric-protos-go-apiv2/common"},
			},
			wantError: true,
		},
		{
			name: "Protobuf runtime is rejected even in tests",
			spec: expFileSpec{
				RelPath: "exp1_functional/evidence_test.go",
				Imports: []string{"google.golang.org/protobuf/proto"},
			},
			wantError: true,
		},
		{
			name: "public ledger observation and similar package names are allowed",
			spec: expFileSpec{
				RelPath: "exp1_functional/evidence.go",
				Imports: []string{"grad/framework/storage/fabric", "google.golang.org/protobuf-example"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			violations := checkExperimentsFileBoundary(tc.spec)
			if tc.wantError && len(violations) == 0 {
				t.Fatalf("expected boundary violation, got none")
			}
			if !tc.wantError && len(violations) > 0 {
				t.Fatalf("expected no boundary violation, got: %v", violations)
			}
		})
	}
}

func TestExperimentsModuleBoundary(t *testing.T) {
	t.Parallel()

	specs, err := scanExperimentsFiles(".")
	if err != nil {
		t.Fatalf("scan experiments files: %v", err)
	}
	if len(specs) == 0 {
		t.Fatalf("expected Go files under experiments/")
	}

	var violations []string
	for _, spec := range specs {
		violations = append(violations, checkExperimentsFileBoundary(spec)...)
	}
	if len(violations) > 0 {
		t.Fatalf("experiments module boundary violations (%d):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}

// TestModuleArchitecture applies the repository architecture rules to this module.
func TestModuleArchitecture(t *testing.T) {
	command := exec.Command("python3", "../infra/check_go_dependencies.py", "experiments")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("architecture check: %v\n%s", err, output)
	}
}
