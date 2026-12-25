package service_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// Quota check-then-act races: every limit decision must be atomic
// with the write it guards. Each test fires concurrent operations
// that each individually fit the limit but together exceed it, and
// asserts the invariant (count/usage never passes the limit, a
// tenant never loses its last active admin) rather than a schedule.

// runConcurrent starts n goroutines behind one barrier and collects
// their errors.
func runConcurrent(n int, fn func(i int) error) []error {
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
	return errs
}

func countOK(errs []error) int {
	n := 0
	for _, err := range errs {
		if err == nil {
			n++
		}
	}
	return n
}

// max_users=2 (admin + one slot): 16 concurrent creates must admit
// exactly one. The bcrypt hash between the old check and the insert
// made this window wide; production cost widens it further.
func TestCreateUserQuotaRace(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 2, 0)
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Race Co", plan.ID, nil, "race-admin", "password123", "Race Admin")
	require.NoError(t, err)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, tenants)

	service.BcryptCost = bcrypt.DefaultCost
	t.Cleanup(func() { service.BcryptCost = bcrypt.MinCost })

	errs := runConcurrent(16, func(i int) error {
		_, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
			Username:    fmt.Sprintf("racer-%02d", i),
			DisplayName: "Racer",
			Password:    "password123",
		})
		return err
	})
	require.Equal(t, 1, countOK(errs), "exactly one create fits max_users=2, errs=%v", errs)
	for _, err := range errs {
		if err != nil {
			var qErr *service.QuotaError
			require.ErrorAs(t, err, &qErr, "losers must get the quota refusal, got %v", err)
		}
	}
	n, err := st.CountUsersByTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 2, n)
}

// Two active admins, concurrent removal of both (deactivate, demote,
// and delete variants): exactly one operation may land and the
// tenant must keep at least one active admin.
func TestLastAdminConcurrentRemovalRace(t *testing.T) {
	for round := 0; round < 30; round++ {
		st := openTestStore(t)
		ctx := context.Background()
		tenant, adminA := mustTenantAdmin(t, st, "Admins Co",
			fmt.Sprintf("admin-a-%d", round), nil)
		adminSU := mustSessionUser(t, st, adminA)
		tctx := service.WithTenant(ctx, tenant.ID, false)
		users := service.NewUserService(st, service.NewTenantService(st))
		second, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
			Username: "admin-b", DisplayName: "Admin B", Password: "password123",
			Role: strPtr("admin"),
		})
		require.NoError(t, err)
		secondSU := mustSessionUser(t, st, second.User)
		agentRole, err := st.GetRoleBySlug(ctx, "agent")
		require.NoError(t, err)

		remove := func(caller *store.SessionUser, targetID int64) error {
			switch round % 3 {
			case 0: // deactivate
				_, err := users.UpdateUser(tctx, caller, targetID,
					service.UserUpdateInput{IsActive: boolPtr(false)})
				return err
			case 1: // demote
				_, err := users.UpdateUser(tctx, caller, targetID,
					service.UserUpdateInput{RoleID: &agentRole.ID})
				return err
			default: // delete
				return users.DeleteUser(tctx, caller, targetID)
			}
		}
		errs := runConcurrent(2, func(i int) error {
			if i == 0 {
				return remove(secondSU, adminA.ID)
			}
			return remove(adminSU, second.User.ID)
		})
		require.Equal(t, 1, countOK(errs),
			"round %d: exactly one removal may land, errs=%v", round, errs)
		for _, err := range errs {
			if err != nil {
				require.ErrorIs(t, err, service.ErrLastAdminProtected,
					"round %d: loser must get last-admin protection", round)
			}
		}
		n, err := st.CountActiveAdmins(ctx, tenant.ID)
		require.NoError(t, err)
		require.GreaterOrEqual(t, n, 1, "round %d: tenant left with no active admin", round)
	}
}

// The store-level twin: deactivating the last two super-admins
// concurrently must leave at least one active.
func TestLastSuperAdminConcurrentDeactivateRace(t *testing.T) {
	for round := 0; round < 20; round++ {
		st := openTestStore(t)
		ctx := context.Background()
		first := mustSuperAdmin(t, st)
		second, err := st.CreateUser(ctx, &store.User{
			Username: "super-2", DisplayName: "super-2", Role: "super_admin",
			PasswordHash: "x", IsActive: true,
		})
		require.NoError(t, err)
		errs := runConcurrent(2, func(i int) error {
			if i == 0 {
				return st.SetUserActive(ctx, first.ID, false)
			}
			return st.SetUserActive(ctx, second.ID, false)
		})
		require.Equal(t, 1, countOK(errs), "round %d errs=%v", round, errs)
		n, err := st.CountSuperAdmins(ctx)
		require.NoError(t, err)
		require.GreaterOrEqual(t, n, 1, "round %d: no active super-admin left", round)
	}
}

// max_devices=1: concurrent embedded creates must map exactly one
// device, and the losers' external slots must not linger.
func TestCreateDeviceQuotaRace(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 1)
	fake := newFakeDeviceUsecase()
	fake.addDelay = 20 * time.Millisecond
	svc := testDeviceService(t, st, fake)

	errs := runConcurrent(8, func(i int) error {
		_, err := svc.CreateDevice(ctx, &store.SessionUser{},
			fmt.Sprintf("slot-%d", i), "", "")
		return err
	})
	require.Equal(t, 1, countOK(errs), "exactly one device fits max_devices=1, errs=%v", errs)
	for _, err := range errs {
		if err != nil {
			var qErr *service.QuotaError
			require.ErrorAs(t, err, &qErr, "losers must get the quota refusal, got %v", err)
		}
	}
	n, err := st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	fake.mu.Lock()
	slots := len(fake.devices)
	fake.mu.Unlock()
	require.Equal(t, 1, slots, "quota losers must not leave orphan device slots")
}

// max_devices=1 with four adoptable remote devices: concurrent
// adoptions must map exactly one.
func TestAdoptDeviceQuotaRace(t *testing.T) {
	mock := newMockGowaServer(t)
	mock.mu.Lock()
	for i := 2; i <= 4; i++ {
		mock.devices = append(mock.devices, map[string]any{
			"id":           fmt.Sprintf("remote-%d", i),
			"phone_number": fmt.Sprintf("96650000000%d", i),
			"state":        "logged_in",
			"jid":          fmt.Sprintf("96650000000%d@s.whatsapp.net", i),
			"created_at":   "2026-12-11T00:00:00Z",
		})
	}
	mock.mu.Unlock()
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 1)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")

	errs := runConcurrent(4, func(i int) error {
		_, _, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID,
			fmt.Sprintf("remote-%d", i+1), "")
		return err
	})
	require.Equal(t, 1, countOK(errs), "exactly one adoption fits max_devices=1, errs=%v", errs)
	for _, err := range errs {
		if err != nil {
			var qErr *service.QuotaError
			require.ErrorAs(t, err, &qErr, "losers must get the quota refusal, got %v", err)
		}
	}
	n, err := st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

// Storage quota 100, concurrent 60-byte media sends: exactly one may
// dispatch, and counted usage must equal the dispatched bytes.
func TestSendMediaStorageQuotaRace(t *testing.T) {
	env := newSendEnv(t)
	env.sender.delay = 20 * time.Millisecond
	plan := mustPlan(t, env.st, 0, 0, 100)
	require.NoError(t, env.st.UpdateTenant(context.Background(), &store.Tenant{
		ID: env.tenantB.ID, Name: env.tenantB.Name, PlanID: plan.ID,
	}))

	errs := runConcurrent(8, func(i int) error {
		file := realFileHeader(t, "a.png", "image/png", sizedBytes(60, byte(i+1)))
		_, err := env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "",
			service.MediaUpload{File: file, Filename: "a.png", MIMEType: "image/png"},
			fmt.Sprintf("key-race-%d", i))
		return err
	})
	require.Equal(t, 1, countOK(errs), "exactly one 60-byte send fits a 100-byte quota, errs=%v", errs)
	for _, err := range errs {
		if err != nil {
			var qErr *service.QuotaError
			require.ErrorAs(t, err, &qErr, "losers must get the quota refusal, got %v", err)
		}
	}
	_, media, _ := env.sender.calls()
	require.Equal(t, 1, media, "only the admitted send may dispatch")
	used, err := env.st.StorageUsage(context.Background(), env.tenantB.ID)
	require.NoError(t, err)
	require.Equal(t, int64(60), used)
}

// Disk quota 100: concurrent inbound downloads announcing 60 bytes
// each — the guard must admit only one before any of them records,
// so recorded usage can never pass the quota through the guard.
func TestGuardMediaDownloadDiskQuotaRace(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	tenant := mustDiskTenant(t, st, "race-co", "628444@s.whatsapp.net", 100)

	errs := runConcurrent(8, func(i int) error {
		return tenants.GuardMediaDownload(ctx, "628444@s.whatsapp.net", 60)
	})
	require.Equal(t, 1, countOK(errs),
		"exactly one 60-byte download fits a 100-byte disk quota, errs=%v", errs)

	// The admitted download records its actual size; afterwards the
	// remaining headroom is exactly 40 bytes.
	require.NoError(t, tenants.RecordMediaDownload(ctx, "628444@s.whatsapp.net", "/media/a.jpg", 60))
	used, err := st.TenantDiskUsage(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, int64(60), used)
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628444@s.whatsapp.net", 40))
	require.Error(t, tenants.GuardMediaDownload(ctx, "628444@s.whatsapp.net", 41))
}
