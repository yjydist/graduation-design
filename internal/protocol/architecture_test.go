package protocol

import (
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var allowedImports = map[string][]string{
	"protocol": {"github.com/go-jose/go-jose/v4"},
	"chaincode": {"grad/internal/protocol", "github.com/hyperledger/fabric-chaincode-go/v2",
		// The shim.Chaincode interface uses the peer response type directly.
		"github.com/hyperledger/fabric-protos-go-apiv2/peer"},
	"fabric": {"grad/internal/protocol", "grad/internal/framework", "github.com/hyperledger/fabric-gateway",
		"github.com/hyperledger/fabric-protos-go-apiv2", "google.golang.org/grpc", "google.golang.org/protobuf/proto"},
	"framework":   {"grad/internal/protocol"},
	"accesshttp":  {"grad/internal/protocol"},
	"procurement": {"grad/internal/accesshttp", "grad/internal/framework", "grad/internal/protocol"},
	"policy":      {"grad/internal/protocol", "grad/internal/framework", "github.com/open-policy-agent/opa/v1/rego"},
	"store":       {"grad/internal/protocol", "grad/internal/framework", "modernc.org/sqlite"},
	"demoagent":   {"grad/internal/accesshttp", "grad/internal/protocol", "grad/internal/procurement"},
	"web":         {"grad/internal/accesshttp", "grad/internal/protocol", "grad/internal/procurement", "grad/internal/framework", "grad/internal/demoagent"},
	"lifecycle": {"grad/internal/demoagent", "grad/internal/fabric", "grad/internal/framework", "grad/internal/policy",
		"grad/internal/procurement", "grad/internal/protocol", "grad/internal/store", "grad/internal/web", "grad/internal/workspace"},
	"exp": {"grad/internal/demoagent", "grad/internal/fabric", "grad/internal/framework", "grad/internal/lifecycle",
		"grad/internal/procurement", "grad/internal/protocol", "grad/internal/store"},
	"workspace":      {},
	"cmd/grad-clean": {"grad/internal/workspace"},
	"cmd/grad":       {"grad/internal/workspace", "grad/internal/exp", "grad/internal/lifecycle", "grad/internal/protocol", "github.com/spf13/cobra"},
	"cmd/chaincode":  {"grad/internal/chaincode", "grad/internal/protocol", "github.com/hyperledger/fabric-chaincode-go/v2/shim"},
}

// Parse all production files so inactive build tags cannot hide dependencies.
func TestArchitecture(t *testing.T) {
	root := filepath.Join("..", "..")
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mod), "github.com/modelcontextprotocol/go-sdk") {
		t.Error("the demo must use built-in functions only")
	}
	for _, tree := range []string{"cmd", "internal"} {
		base := filepath.Join(root, tree)
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			relative, err := filepath.Rel(base, path)
			if err != nil {
				return err
			}
			directory, _, _ := strings.Cut(filepath.ToSlash(relative), "/")
			if tree == "cmd" {
				directory = "cmd/" + directory
			}
			if _, ok := allowedImports[directory]; !ok {
				return fmt.Errorf("missing import rules for %s", directory)
			}
			return checkImports(directory, path, nil)
		})
		if err != nil {
			t.Error(err)
		}
	}
}

func checkImports(directory, path string, source any) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.ImportsOnly)
	if err != nil {
		return err
	}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		if directory == "protocol" && hasPrefix(imported, "net/http") {
			return fmt.Errorf("%s must resolve DID documents through DIDResolver", path)
		}
		if directory == "framework" && hasPrefix(imported, "database/sql") {
			return fmt.Errorf("%s must keep SQL in a storage adapter", path)
		}
		if pkg, err := build.Default.Import(imported, "", build.FindOnly); err == nil && pkg.Goroot {
			continue
		}
		if !slices.ContainsFunc(allowedImports[directory], func(prefix string) bool { return hasPrefix(imported, prefix) }) {
			return fmt.Errorf("%s imports %s across its package boundary", path, imported)
		}
	}
	return nil
}

func TestForbiddenImports(t *testing.T) {
	for _, pair := range [][2]string{
		{"workspace", "lifecycle"}, {"workspace", "protocol"}, {"cmd/grad-clean", "lifecycle"},
		{"protocol", "procurement"}, {"framework", "procurement"}, {"framework", "fabric"},
		{"procurement", "fabric"}, {"procurement", "store"}, {"procurement", "policy"},
		{"fabric", "procurement"}, {"store", "procurement"}, {"policy", "procurement"}, {"chaincode", "procurement"},
	} {
		source := fmt.Sprintf("//go:build alternate\n\npackage testpkg\nimport _ %q", "grad/internal/"+pair[1])
		if err := checkImports(pair[0], "alternate.go", source); err == nil || !strings.Contains(err.Error(), "across its package boundary") {
			t.Errorf("expected %s importing %s to violate the boundary, got %v", pair[0], pair[1], err)
		}
	}
}

func hasPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}
