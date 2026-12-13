package protocol

import (
	"errors"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestArchitecture checks production imports even when their build tags are inactive.
func TestArchitecture(t *testing.T) {
	boundaries := []struct {
		directory string
		allowed   []string
	}{
		{"protocol", []string{"github.com/go-jose/go-jose/v4"}},
		{"chaincode", []string{"grad/internal/protocol", "github.com/hyperledger/fabric-chaincode-go/v2",
			// The shim.Chaincode interface uses the peer response type directly.
			"github.com/hyperledger/fabric-protos-go-apiv2/peer"}},
		{"fabric", []string{"grad/internal/protocol", "grad/internal/framework", "github.com/hyperledger/fabric-gateway",
			"github.com/hyperledger/fabric-protos-go-apiv2", "google.golang.org/grpc", "google.golang.org/protobuf/proto"}},
		{"framework", []string{"grad/internal/protocol"}},
		{"accesshttp", []string{"grad/internal/protocol"}},
		{"procurement", []string{"grad/internal/accesshttp", "grad/internal/framework", "grad/internal/protocol"}},
		{"policy", []string{"grad/internal/protocol", "grad/internal/framework", "github.com/open-policy-agent/opa/v1/rego"}},
		{"store", []string{"grad/internal/protocol", "grad/internal/framework", "modernc.org/sqlite"}},
		{"mcp", []string{"grad/internal/protocol", "grad/internal/procurement", "grad/internal/framework", "github.com/modelcontextprotocol/go-sdk/mcp"}},
		{"web", []string{"grad/internal/accesshttp", "grad/internal/protocol", "grad/internal/procurement", "grad/internal/framework"}},
	}
	for _, boundary := range boundaries {
		root := filepath.Join("..", boundary.directory)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if path == root && boundary.directory != "protocol" && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, spec := range file.Imports {
				importPath, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				if boundary.directory == "protocol" && hasPrefix(importPath, "net/http") {
					t.Errorf("%s must resolve DID documents through DIDResolver", path)
					continue
				}
				if boundary.directory == "framework" && hasPrefix(importPath, "database/sql") {
					t.Errorf("%s must keep SQL in a storage adapter", path)
					continue
				}
				pkg, err := build.Default.Import(importPath, "", build.FindOnly)
				if err == nil && pkg.Goroot {
					continue
				}
				allowed := false
				for _, prefix := range boundary.allowed {
					allowed = allowed || hasPrefix(importPath, prefix)
				}
				if !allowed {
					t.Errorf("%s imports %s across its package boundary", path, importPath)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func hasPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}
