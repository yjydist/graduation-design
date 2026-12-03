import unittest
from pathlib import Path

from check_go_dependencies import source_violations


class ArchitectureRulesTest(unittest.TestCase):
    def test_boundaries(self):
        fixtures = [
            ("chaincode", "registry/main.go", 'import "grad/protocol/registry"', False),
            ("chaincode", "registry/main.go", 'import "grad/protocol"', True),
            ("protocol", "grant.go", 'const action = "document.read"', False),
            ("protocol", "grant.go", 'const action = "quote.read"', True),
            ("protocol", "wire.go", 'type OrderPayload struct{}', True),
            ("protocol", "client.go", 'import "net/http"', True),
            ("framework", "gateway/model/read.go", 'import "context"', True),
            ("framework", "wallet/send.go", 'import h `net/http`', True),
            ("framework", "ledger/port.go", 'import "grad/framework/storage/fabric"', True),
            ("framework", "storage/postgres/write.go", 'import "github.com/jackc/pgx/v5"', False),
            ("framework", "gateway/parse.go", 'import (alias "github.com/hyperledger/fabric-gateway/pkg/client")', True),
            ("framework", "transport/rpc.go", 'import "github.com/modelcontextprotocol/go-sdk/mcp"', True),
            ("procurement", "mcp/server.go", 'import "github.com/modelcontextprotocol/go-sdk/mcp"', False),
            ("procurement", "api/chat.go", 'import "github.com/openai/openai-go/v2"', True),
            ("agent", "mcpclient/client.go", 'import "grad/procurement/mcp"', True),
            ("agent", "llm/client.go", 'import "github.com/anthropics/anthropic-sdk-go"', False),
            ("agent", "llm/client.go", r'import "gr\x61d/protocol"', True),
            ("experiments", "exp/driver.go", 'import "grad/framework/gateway"', False),
            ("experiments", "exp/driver.go", 'import "grad/framework/internal/clock"', True),
            ("experiments", "exp/driver.go", 'import "github.com/jackc/pgx/v5/pgxpool"', True),
        ]
        for module, path, source, forbidden in fixtures:
            with self.subTest(module=module, path=path, source=source):
                self.assertEqual(bool(list(source_violations(module, Path(path), source))), forbidden)


if __name__ == "__main__":
    unittest.main()
