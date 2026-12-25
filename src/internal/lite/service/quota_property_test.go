package service

import (
	"context"
	"math"
	"math/big"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Property tests for the pure quota decisions (store.Decide*Quota,
// shared by the advisory service checks and the atomic store
// writes) and the Blast cap predicates. Deterministic: fixed PCG
// seed, stdlib only, big.Int as the arithmetic oracle so overflow
// behaviour is checked against exact math, not against the same
// int64 arithmetic under test. The Fuzz* functions below run the
// same oracles over Go's fuzzing corpus.

const quotaPropertyCases = 20000

func quotaRand() *rand.Rand {
	return rand.New(rand.NewPCG(0x51ab, 0x9e37))
}

// interestingInt64 draws from boundary values half the time and the
// full int64 range otherwise.
func interestingInt64(r *rand.Rand) int64 {
	boundaries := []int64{
		0, 1, -1, 2, -2, 100, -100,
		math.MaxInt64, math.MaxInt64 - 1, math.MinInt64, math.MinInt64 + 1,
		1 << 62, -(1 << 62), (1 << 62) + 1,
	}
	if r.IntN(2) == 0 {
		return boundaries[r.IntN(len(boundaries))]
	}
	return int64(r.Uint64())
}

func TestDecideCountQuotaProperties(t *testing.T) {
	r := quotaRand()
	for i := 0; i < quotaPropertyCases; i++ {
		hasPlan := r.IntN(4) != 0
		limit := interestingInt64(r)
		count := interestingInt64(r)
		got := store.DecideCountQuota(hasPlan, limit, count)
		switch {
		case !hasPlan:
			require.Equal(t, store.QuotaNoPlan, got,
				"no plan refuses whatever the limit: limit=%d count=%d", limit, count)
		case limit == 0:
			require.Equal(t, store.QuotaAllow, got,
				"0 limit is unlimited: count=%d", count)
		case count < 0 || count >= limit:
			require.Equal(t, store.QuotaExceeded, got,
				"limit=%d count=%d", limit, count)
		default:
			require.Equal(t, store.QuotaAllow, got,
				"limit=%d count=%d", limit, count)
		}
		// Monotonicity: admitting count implies admitting count-1
		// (for a finite positive limit and a sane count).
		if hasPlan && limit > 0 && count > 0 && got == store.QuotaAllow {
			require.Equal(t, store.QuotaAllow,
				store.DecideCountQuota(true, limit, count-1),
				"limit=%d count=%d", limit, count)
		}
	}
	// Exact boundary: count == limit refuses, count == limit-1 admits.
	for _, limit := range []int64{1, 2, 100, math.MaxInt64} {
		require.Equal(t, store.QuotaExceeded, store.DecideCountQuota(true, limit, limit))
		require.Equal(t, store.QuotaAllow, store.DecideCountQuota(true, limit, limit-1))
	}
}

func bytesQuotaOracle(hasPlan bool, limit, used, bytes int64) store.QuotaVerdict {
	if !hasPlan {
		return store.QuotaNoPlan
	}
	if limit == 0 {
		return store.QuotaAllow
	}
	if bytes < 0 {
		return store.QuotaExceeded
	}
	if used < 0 {
		used = 0
	}
	sum := new(big.Int).Add(big.NewInt(used), big.NewInt(bytes))
	if sum.Cmp(big.NewInt(limit)) > 0 {
		return store.QuotaExceeded
	}
	return store.QuotaAllow
}

func TestDecideBytesQuotaProperties(t *testing.T) {
	r := quotaRand()
	for i := 0; i < quotaPropertyCases; i++ {
		hasPlan := r.IntN(4) != 0
		limit := interestingInt64(r)
		used := interestingInt64(r)
		bytes := interestingInt64(r)
		require.Equal(t, bytesQuotaOracle(hasPlan, limit, used, bytes),
			store.DecideBytesQuota(hasPlan, limit, used, bytes),
			"hasPlan=%v limit=%d used=%d bytes=%d", hasPlan, limit, used, bytes)
	}
	// Exact boundaries, including the overflow shapes the old
	// used+bytes comparison admitted by wrapping negative.
	require.Equal(t, store.QuotaAllow, store.DecideBytesQuota(true, 100, 60, 40))
	require.Equal(t, store.QuotaExceeded, store.DecideBytesQuota(true, 100, 60, 41))
	require.Equal(t, store.QuotaExceeded,
		store.DecideBytesQuota(true, 100, math.MaxInt64-10, 100))
	require.Equal(t, store.QuotaExceeded,
		store.DecideBytesQuota(true, math.MaxInt64, math.MaxInt64, 1))
	require.Equal(t, store.QuotaAllow,
		store.DecideBytesQuota(true, math.MaxInt64, math.MaxInt64-1, 1))
	require.Equal(t, store.QuotaExceeded,
		store.DecideBytesQuota(true, 100, 0, -1),
		"negative announced size (uint64 overflow) refuses under a finite limit")
	require.Equal(t, store.QuotaAllow,
		store.DecideBytesQuota(true, 0, math.MaxInt64, math.MaxInt64),
		"0 limit is unlimited even at int64 extremes")
	require.Equal(t, store.QuotaNoPlan,
		store.DecideBytesQuota(false, 0, 0, 0),
		"no plan refuses even though 0 would mean unlimited")
	// Unknown size (bytes == 0): only already-over refuses.
	require.Equal(t, store.QuotaAllow, store.DecideBytesQuota(true, 100, 100, 0))
	require.Equal(t, store.QuotaExceeded, store.DecideBytesQuota(true, 100, 101, 0))
}

func TestSaturatingAddProperties(t *testing.T) {
	r := quotaRand()
	max := big.NewInt(math.MaxInt64)
	min := big.NewInt(math.MinInt64)
	for i := 0; i < quotaPropertyCases; i++ {
		a, b := interestingInt64(r), interestingInt64(r)
		sum := new(big.Int).Add(big.NewInt(a), big.NewInt(b))
		want := sum.Int64()
		if sum.Cmp(max) > 0 {
			want = math.MaxInt64
		} else if sum.Cmp(min) < 0 {
			want = math.MinInt64
		}
		require.Equal(t, want, store.SaturatingAdd(a, b), "a=%d b=%d", a, b)
	}
}

// Blast caps keep the OPPOSITE zero convention: 0 = forbidden,
// never unlimited. These properties pin it so a future "unify the
// quota helpers" refactor cannot silently open Blast.
func TestBlastCapProperties(t *testing.T) {
	r := quotaRand()
	capOf := func() int {
		vals := []int{0, 1, -1, 2, 499, 500, 501, 1999, 2000, 2001, math.MaxInt32}
		if r.IntN(2) == 0 {
			return vals[r.IntN(len(vals))]
		}
		return int(r.Int64N(4000)) - 100
	}

	// Gate closed: nothing is enabled, whatever the plan says.
	t.Setenv(BlastFeatureGateEnv, "")
	for i := 0; i < 1000; i++ {
		p := &store.Plan{BlastEnabled: true,
			BlastDailyCapPerDevice: capOf(), BlastDailyCapTenant: capOf(),
			BlastMaxRecipientsPerCampaign: capOf()}
		require.False(t, blastPlanEnabled(p), "gate closed must stay closed: %+v", p)
	}

	t.Setenv(BlastFeatureGateEnv, "open")
	for i := 0; i < quotaPropertyCases; i++ {
		p := &store.Plan{
			BlastEnabled:                  r.IntN(2) == 0,
			BlastDailyCapPerDevice:        capOf(),
			BlastDailyCapTenant:           capOf(),
			BlastMaxRecipientsPerCampaign: capOf(),
		}
		want := p.BlastEnabled &&
			p.BlastDailyCapPerDevice > 0 && p.BlastDailyCapTenant > 0 &&
			p.BlastMaxRecipientsPerCampaign > 0
		require.Equal(t, want, blastPlanEnabled(p), "plan=%+v", p)

		dev, ten, camp := blastEffectiveCaps(p)
		require.Equal(t, min(p.BlastDailyCapPerDevice, BlastHardCapDeviceDaily), dev)
		require.Equal(t, min(p.BlastDailyCapTenant, BlastHardCapTenantDaily), ten)
		require.Equal(t, min(p.BlastMaxRecipientsPerCampaign, BlastHardCapCampaignRecipients), camp)
		// A zero cap stays zero (forbidden) after clamping — it can
		// never become unlimited, and no effective cap passes its
		// hard ceiling.
		if p.BlastDailyCapPerDevice == 0 {
			require.Zero(t, dev)
		}
		require.LessOrEqual(t, dev, BlastHardCapDeviceDaily)
		require.LessOrEqual(t, ten, BlastHardCapTenantDaily)
		require.LessOrEqual(t, camp, BlastHardCapCampaignRecipients)
	}
	require.False(t, blastPlanEnabled(nil))
	dev, ten, camp := blastEffectiveCaps(nil)
	require.Zero(t, dev+ten+camp)

	// Plan validation: enabled with any zero cap is refused to
	// store; negative or over-ceiling caps are refused always.
	for _, p := range []*store.Plan{
		{BlastEnabled: true, BlastDailyCapPerDevice: 0, BlastDailyCapTenant: 10, BlastMaxRecipientsPerCampaign: 10},
		{BlastEnabled: true, BlastDailyCapPerDevice: 10, BlastDailyCapTenant: 0, BlastMaxRecipientsPerCampaign: 10},
		{BlastEnabled: true, BlastDailyCapPerDevice: 10, BlastDailyCapTenant: 10, BlastMaxRecipientsPerCampaign: 0},
		{BlastDailyCapPerDevice: -1},
		{BlastDailyCapTenant: -1},
		{BlastMaxRecipientsPerCampaign: -1},
		{BlastDailyCapPerDevice: BlastHardCapDeviceDaily + 1},
		{BlastDailyCapTenant: BlastHardCapTenantDaily + 1},
		{BlastMaxRecipientsPerCampaign: BlastHardCapCampaignRecipients + 1},
	} {
		require.Error(t, validateBlastPlan(p), "plan=%+v", p)
	}
	require.NoError(t, validateBlastPlan(&store.Plan{}),
		"disabled with zero caps is the closed default and stores fine")
}

func FuzzDecideBytesQuota(f *testing.F) {
	f.Add(true, int64(100), int64(60), int64(40))
	f.Add(true, int64(100), int64(math.MaxInt64-10), int64(100))
	f.Add(false, int64(0), int64(0), int64(0))
	f.Add(true, int64(0), int64(math.MaxInt64), int64(math.MaxInt64))
	f.Add(true, int64(100), int64(0), int64(-1))
	f.Fuzz(func(t *testing.T, hasPlan bool, limit, used, bytes int64) {
		require.Equal(t, bytesQuotaOracle(hasPlan, limit, used, bytes),
			store.DecideBytesQuota(hasPlan, limit, used, bytes),
			"hasPlan=%v limit=%d used=%d bytes=%d", hasPlan, limit, used, bytes)
	})
}

func FuzzDecideCountQuota(f *testing.F) {
	f.Add(true, int64(1), int64(1))
	f.Add(true, int64(0), int64(math.MaxInt64))
	f.Add(false, int64(0), int64(0))
	f.Fuzz(func(t *testing.T, hasPlan bool, limit, count int64) {
		got := store.DecideCountQuota(hasPlan, limit, count)
		switch {
		case !hasPlan:
			require.Equal(t, store.QuotaNoPlan, got)
		case limit == 0:
			require.Equal(t, store.QuotaAllow, got)
		case count < 0 || count >= limit:
			require.Equal(t, store.QuotaExceeded, got)
		default:
			require.Equal(t, store.QuotaAllow, got)
		}
	})
}

func FuzzSaturatingAdd(f *testing.F) {
	f.Add(int64(math.MaxInt64), int64(1))
	f.Add(int64(math.MinInt64), int64(-1))
	f.Add(int64(60), int64(40))
	f.Fuzz(func(t *testing.T, a, b int64) {
		sum := new(big.Int).Add(big.NewInt(a), big.NewInt(b))
		want := sum.Int64()
		if sum.Cmp(big.NewInt(math.MaxInt64)) > 0 {
			want = math.MaxInt64
		} else if sum.Cmp(big.NewInt(math.MinInt64)) < 0 {
			want = math.MinInt64
		}
		require.Equal(t, want, store.SaturatingAdd(a, b), "a=%d b=%d", a, b)
	})
}

// Disk reservations: an admitted download holds its headroom until
// it records or the TTL expires; a recorded download releases its
// reservation into recorded usage exactly once.
func TestDiskReservationExpiryAndRelease(t *testing.T) {
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	tenants := NewTenantService(st)
	plan, err := NewPlanService(st).CreatePlan(ctx, &store.Plan{
		Name: "disk-ttl", DiskQuotaBytes: 100,
	})
	require.NoError(t, err)
	tenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "TTL Co", plan.ID, nil, "ttl-admin", "pw123456", "TTL Admin")
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "628555@s.whatsapp.net", tenant.ID, ""))

	clock := time.Now()
	tenants.now = func() time.Time { return clock }
	tenants.diskReservationTTL = time.Minute

	// Admit 60 of 100; a second 60 no longer fits.
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628555@s.whatsapp.net", 60))
	require.Error(t, tenants.GuardMediaDownload(ctx, "628555@s.whatsapp.net", 60))

	// The download never records (failed downstream): after the TTL
	// its headroom returns.
	clock = clock.Add(2 * time.Minute)
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628555@s.whatsapp.net", 60))

	// Recording releases the reservation into usage: 60 recorded,
	// exactly 40 of headroom remains, and the released reservation
	// is not double-counted.
	require.NoError(t, tenants.RecordMediaDownload(ctx, "628555@s.whatsapp.net", "/media/a.jpg", 60))
	require.NoError(t, tenants.GuardMediaDownload(ctx, "628555@s.whatsapp.net", 40))
	require.Error(t, tenants.GuardMediaDownload(ctx, "628555@s.whatsapp.net", 41))
}

// Storage reservation contract at the service boundary: reserve
// charges immediately, a second overshooting reserve refuses,
// release refunds (floored at 0), no plan refuses, unlimited still
// counts usage.
func TestReserveStorageQuotaContract(t *testing.T) {
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	tenants := NewTenantService(st)
	plans := NewPlanService(st)

	plan, err := plans.CreatePlan(ctx, &store.Plan{Name: "store-100", StorageQuotaBytes: 100})
	require.NoError(t, err)
	tenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Store Co", plan.ID, nil, "store-admin", "pw123456", "Store Admin")
	require.NoError(t, err)

	require.NoError(t, tenants.ReserveStorageQuota(ctx, tenant.ID, 60))
	used, err := st.StorageUsage(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, int64(60), used, "reservation is the accounting")

	err = tenants.ReserveStorageQuota(ctx, tenant.ID, 60)
	var qErr *QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, "storage", qErr.Resource)
	require.Equal(t, int64(100), qErr.Limit)

	require.NoError(t, tenants.ReleaseStorageQuota(ctx, tenant.ID, 60))
	require.NoError(t, tenants.ReserveStorageQuota(ctx, tenant.ID, 100))
	// Over-refund floors at 0 instead of erroring on the CHECK.
	require.NoError(t, tenants.ReleaseStorageQuota(ctx, tenant.ID, 1000))
	used, err = st.StorageUsage(ctx, tenant.ID)
	require.NoError(t, err)
	require.Zero(t, used)

	// No plan: refused, nothing charged.
	planless, err := tenants.CreateTenant(ctx, "Planless", "", nil)
	require.NoError(t, err)
	require.ErrorIs(t, tenants.ReserveStorageQuota(ctx, planless.ID, 1), ErrNoPlan)

	// Unlimited (0): admitted and still counted.
	free, err := plans.CreatePlan(ctx, &store.Plan{Name: "store-free"})
	require.NoError(t, err)
	freeTenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Free Co", free.ID, nil, "free-admin", "pw123456", "Free Admin")
	require.NoError(t, err)
	require.NoError(t, tenants.ReserveStorageQuota(ctx, freeTenant.ID, 1<<40))
	used, err = st.StorageUsage(ctx, freeTenant.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1<<40), used)
}
