//go:build db

package postgres_test

import (
	"os"
	"testing"

	"grad/framework/testkit"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestToolTraceBoundToDeploymentAndRun(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenTestPool(t)
	if err := postgres.ApplySchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	traces := postgres.NewToolTraceStore(pool, "deploy", "B")
	actor := auth.MCPIdentity{DeploymentID: "deploy", DomainID: "B", SubjectDID: "did:web:b.example:actor", Kind: auth.TokenActor}
	id, err := traces.StartToolTrace(ctx, actor, "request_quote")
	if err != nil {
		t.Fatal(err)
	}
	if err := traces.FinishToolTrace(ctx, id, domain.ToolTraceOutcome{TaskID: "task-1", RunID: "run-1", Code: "OK"}); err != nil {
		t.Fatal(err)
	}
	if err := traces.FinishToolTrace(ctx, id, domain.ToolTraceOutcome{Code: "RETRY"}); err != nil {
		t.Fatal(err)
	}
	rows, err := traces.ToolTraces(ctx, "run-1")
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Code != "OK" || rows[0].FinishedAt == nil {
		t.Fatalf("unexpected persisted trace: %+v, %v", rows, err)
	}
	other := postgres.NewToolTraceStore(pool, "different-deployment", "B")
	if leaked, err := other.ToolTraces(ctx, "run-1"); err != nil || len(leaked) != 0 {
		t.Fatalf("foreign deployment could see trace: %+v, %v", leaked, err)
	}
}
