package store

import (
	"slices"
	"testing"
)

func TestDomainSchemas(t *testing.T) {
	for _, domain := range []struct {
		name string
		open func(string) (*DB, error)
		want []string
	}{
		{"wallet", OpenWallet, []string{"mcp_tokens", "tasks_local", "wallet_materials"}},
		{"gateway", Open, []string{"challenges", "decisions", "mcp_tokens", "orders", "quotes", "risk_contexts", "tasks_local", "wallet_materials"}},
	} {
		t.Run(domain.name, func(t *testing.T) {
			db, err := domain.open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			rows, err := db.conn.QueryContext(t.Context(), "SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var tables []string
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					t.Fatal(err)
				}
				tables = append(tables, name)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(tables, domain.want) {
				t.Fatalf("tables = %v, want %v", tables, domain.want)
			}
		})
	}
}
