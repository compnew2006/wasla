package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Canned responses (PR8, migration 007): Lite's canned_responses shape
// (server/db/schema.ts + server/db/canned-responses-repo.ts) PLUS a NOT
// NULL tenant_id (spec D15/R-T3). Timestamps are INTEGER unix seconds
// per the Go convention, not Lite's TEXT datetimes.

func TestCannedResponsesMigration(t *testing.T) {
	st := openTestDB(t)
	version, err := st.SchemaVersion(context.Background())
	require.NoError(t, err)
	require.Equal(t, 25, version)
}

func TestCannedResponseStoreCRUD(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)
	tenantB, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant B"})
	require.NoError(t, err)
	admin, err := st.CreateUser(ctx, &store.User{
		TenantID: &tenantA.ID, Username: "canned-admin", DisplayName: "Canned Admin",
		Role: "admin", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)

	created, err := st.CreateCannedResponse(ctx, store.TenantID(tenantA.ID), "Hello", "Hello, how can I help?", &admin.ID, admin.DisplayName)
	require.NoError(t, err)
	require.NotZero(t, created.ID)
	require.Equal(t, "Hello", created.Title)
	require.Equal(t, "Hello, how can I help?", created.Body)
	require.NotNil(t, created.CreatedBy)
	require.Equal(t, admin.ID, *created.CreatedBy)
	require.Equal(t, "Canned Admin", created.CreatedByName)
	require.False(t, created.CreatedAt.IsZero())
	require.False(t, created.UpdatedAt.IsZero())

	got, err := st.GetCannedResponse(ctx, store.TenantID(tenantA.ID), created.ID)
	require.NoError(t, err)
	require.Equal(t, created.ID, got.ID)
	require.Equal(t, "Hello", got.Title)

	list, err := st.ListCannedResponses(ctx, store.TenantID(tenantA.ID))
	require.NoError(t, err)
	require.Len(t, list, 1)

	// Tenant isolation at the store layer (spec D16/R-T4): tenant B
	// sees nothing of tenant A — Get is ErrNotFound, List is empty,
	// Delete reports nothing deleted.
	_, err = st.GetCannedResponse(ctx, store.TenantID(tenantB.ID), created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	listB, err := st.ListCannedResponses(ctx, store.TenantID(tenantB.ID))
	require.NoError(t, err)
	require.Empty(t, listB)
	deleted, err := st.DeleteCannedResponse(ctx, store.TenantID(tenantB.ID), created.ID)
	require.NoError(t, err)
	require.False(t, deleted)

	// Update with fully resolved values (the service resolves partial
	// patches first); body and author survive a title-only change.
	updated, err := st.UpdateCannedResponse(ctx, store.TenantID(tenantA.ID), created.ID, "Hi there", "Hello, how can I help?")
	require.NoError(t, err)
	require.Equal(t, "Hi there", updated.Title)
	require.Equal(t, "Hello, how can I help?", updated.Body)
	require.Equal(t, admin.ID, *updated.CreatedBy)
	require.True(t, !updated.UpdatedAt.Before(created.UpdatedAt))

	deleted, err = st.DeleteCannedResponse(ctx, store.TenantID(tenantA.ID), created.ID)
	require.NoError(t, err)
	require.True(t, deleted)
	_, err = st.GetCannedResponse(ctx, store.TenantID(tenantA.ID), created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	deleted, err = st.DeleteCannedResponse(ctx, store.TenantID(tenantA.ID), created.ID)
	require.NoError(t, err)
	require.False(t, deleted)
}
