//go:build db

package dao_test

import (
	"testing"
	"time"

	"grad/platform/core/dao"
	"grad/platform/internal/testutil"
	"grad/protocol/registry"
)

func TestPostgresActionRepositoryParity(t *testing.T) {
	pool := testutil.OpenMigratedPool(t)
	depID := registry.Digest([]byte("dao-pg-dep"))
	now := time.Unix(1770000000, 0).UTC()
	repo := dao.NewPostgresActionRepository(pool, depID, func() time.Time { return now })
	assertActionRepositoryParity(t, repo, depID, now)
}
