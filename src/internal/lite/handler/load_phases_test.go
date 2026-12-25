package handler_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

var canaryRe = regexp.MustCompile(`CANARY-TENANT-(\d+)-`)

func canaryLeaks(raw []byte, ownTenant int) int {
	leaks := 0
	for _, m := range canaryRe.FindAllSubmatch(raw, -1) {
		n, err := strconv.Atoi(string(m[1]))
		if err == nil && n != ownTenant {
			leaks++
		}
	}
	return leaks
}

func (e *loadEnv) sqlDB() *sql.DB {
	db, err := sql.Open("sqlite3", "file:"+e.cfg.DBPath+"?mode=ro")
	require.NoError(e.t, err)
	db.SetMaxOpenConns(1)
	return db
}

func (e *loadEnv) countRows(query string, args ...any) int64 {
	db := e.sqlDB()
	defer func() { _ = db.Close() }()
	var n int64
	require.NoError(e.t, db.QueryRow(query, args...).Scan(&n))
	return n
}

func (e *loadEnv) runUsersLoad() {
	start := time.Now()
	cpu0 := cpuSeconds()
	rss0 := rssMB()
	type task struct{ user loadUser }
	tasks := make(chan loadUser, 256)
	var wg sync.WaitGroup
	var reqs, okCount, deniedExpected, unexpected, leaks atomic.Int64
	var mu sync.Mutex
	durs := make([]time.Duration, 0, len(e.users)*2)
	statusCounts := map[int]int64{}

	workers := e.cfg.Concurrency
	if workers > 64 {
		workers = 64
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range tasks {
				// 1) session check, 2) chat list (permission-dependent)
				for _, path := range []string{"/api/auth/me", "/api/unified/chats?limit=20"} {
					st, raw, dur, err := e.do(http.MethodGet, path, nil, u.Token, nil)
					reqs.Add(1)
					mu.Lock()
					durs = append(durs, dur)
					statusCounts[st]++
					mu.Unlock()
					if err != nil {
						unexpected.Add(1)
						continue
					}
					if lk := canaryLeaks(raw, u.Tenant); lk > 0 {
						leaks.Add(int64(lk))
					}
					expectDenied := path != "/api/auth/me" && u.Role == "load-no-perm"
					switch {
					case expectDenied && st == http.StatusForbidden:
						deniedExpected.Add(1)
					case !expectDenied && st == http.StatusOK:
						okCount.Add(1)
					default:
						unexpected.Add(1)
					}
				}
			}
		}()
	}
	for _, u := range e.users {
		tasks <- u
	}
	close(tasks)
	wg.Wait()
	dur := time.Since(start)
	e.result.UsersLoad = map[string]any{
		"users": len(e.users), "requests": reqs.Load(), "duration_ms": dur.Milliseconds(),
		"requests_per_second": float64(reqs.Load()) / dur.Seconds(),
		"ok":                  okCount.Load(), "denied_expected": deniedExpected.Load(),
		"unexpected": unexpected.Load(), "canary_leaks": leaks.Load(),
		"status_counts": statusCounts, "latency": latencyStats(durs),
		"cpu_seconds_delta": cpuSeconds() - cpu0, "rss_mb_start": rss0, "rss_mb_end": rssMB(),
		"db_bytes": e.dbBytes(),
	}
	if unexpected.Load() > 0 {
		e.fail("users load: %d unexpected responses", unexpected.Load())
	}
	if leaks.Load() > 0 {
		e.fail("users load: %d canary leaks", leaks.Load())
	}
	e.t.Logf("users load: users=%d reqs=%d dur=%s rps=%.1f unexpected=%d leaks=%d",
		len(e.users), reqs.Load(), dur, float64(reqs.Load())/dur.Seconds(), unexpected.Load(), leaks.Load())
}

type messageRun struct {
	ValidUnique int64
	Fuzz        map[string]int64
	Duplicates  int64
	Statuses    map[int]int64
	Durs        []time.Duration
	Duration    time.Duration
	Stopped     bool
}

// runMessageBatch drives total attempted messages whose global
// indices are [offset, offset+total): tenant/chat/fuzz/duplicate/ID
// all derive from the global index, so chunks compose into one
// stage and a re-run chunk dedups by fingerprint.
func (e *loadEnv) runMessageBatch(total, offset int, idPrefix string, mixed bool) *messageRun {
	run := &messageRun{Fuzz: map[string]int64{}, Statuses: map[int]int64{}}
	run.Durs = make([]time.Duration, total)
	var idx atomic.Int64
	var valid, dups atomic.Int64
	var fuzzMu sync.Mutex
	var statusMu sync.Mutex
	var stop atomic.Bool
	base := time.Now().UTC().Add(-time.Duration(offset+total) * time.Second)

	// Resource monitor.
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				n := idx.Load()
				e.t.Logf("messages progress prefix=%s n=%d/%d offset=%d db=%dMB rss=%.0fMB free=%dMB",
					idPrefix, n, total, offset, e.dbBytes()>>20, rssMB(), diskFreeBytes(e.cfg.DBPath)>>20)
				// Durable checkpoint: if the cell restarts, the
				// chunk is re-run from its offset and dedup makes
				// the overlap exact; this file records how far
				// dispatch had reached.
				if raw, err := json.Marshal(map[string]any{
					"stage": e.cfg.Stage, "prefix": idPrefix, "offset": offset,
					"dispatched": n, "total": total, "db_bytes": e.dbBytes(),
					"at": time.Now().UTC().Format(time.RFC3339),
				}); err == nil {
					_ = os.WriteFile(e.cfg.OutPath+".checkpoint.json", append(raw, '\n'), 0o600)
				}
				if e.dbBytes() > e.cfg.MaxDBBytes || (diskFreeBytes(e.cfg.DBPath) > 0 && diskFreeBytes(e.cfg.DBPath) < e.cfg.MinFreeBytes) {
					stop.Store(true)
				}
			}
		}
	}()

	start := time.Now()
	var wg sync.WaitGroup
	workers := e.cfg.Concurrency
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				local := int(idx.Add(1) - 1)
				if local >= total || stop.Load() {
					return
				}
				i := offset + local
				lt := e.tenants[i%len(e.tenants)]
				chatIdx := (i / len(e.tenants)) % e.cfg.ChatsPerTen
				chat := e.chatJID(lt.Index, chatIdx)
				msgID := fmt.Sprintf("%s-%d", idPrefix, i)
				content := fmt.Sprintf("%s msg %d %s", lt.Canary, i, strings.Repeat("x", i%97))
				ts := base.Add(time.Duration(i) * time.Second)
				if ts.After(time.Now().UTC()) {
					ts = time.Now().UTC()
				}
				body := e.webhookBody(lt, msgID, chat, content, ts)
				secret := lt.Secret
				kind := "valid"
				if e.cfg.FuzzPercent > 0 && i%100 < e.cfg.FuzzPercent {
					switch (i / 100) % 5 {
					case 0:
						kind = "invalid_json"
						body = []byte("{not-json")
					case 1:
						kind = "wrong_secret"
						secret = "wrong-secret"
					case 2:
						kind = "missing_id"
						body = e.webhookBody(lt, "", chat, content, ts)
					case 3:
						kind = "unknown_event"
						body = []byte(fmt.Sprintf(`{"event":"unknown.thing","device_id":%q,"payload":{}}`, lt.DeviceID))
					case 4:
						kind = "cross_tenant_device"
						other := e.tenants[(lt.Index+1)%len(e.tenants)]
						body = e.webhookBody(&loadTenant{Index: lt.Index, DeviceID: other.DeviceID},
							msgID+"-cross", e.chatJID(other.Index, chatIdx), lt.Canary+" cross-poison", ts)
					}
				}
				st, _, dur, err := e.postWebhook(lt, body, secret)
				run.Durs[local] = dur
				statusMu.Lock()
				run.Statuses[st]++
				statusMu.Unlock()
				if err != nil {
					statusMu.Lock()
					run.Statuses[-1]++
					statusMu.Unlock()
					continue
				}
				if kind == "valid" {
					if st == http.StatusOK {
						valid.Add(1)
						// 1% duplicate redelivery (outside fuzz slots).
						if i%100 == 50 {
							st2, _, _, err2 := e.postWebhook(lt, body, secret)
							if err2 == nil && st2 == http.StatusOK {
								dups.Add(1)
							}
						}
					}
				} else {
					fuzzMu.Lock()
					run.Fuzz[kind]++
					fuzzMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	close(done)
	run.Duration = time.Since(start)
	run.ValidUnique = valid.Load()
	run.Duplicates = dups.Load()
	run.Stopped = stop.Load()
	return run
}

// countExistingLoadMessages counts already-stored valid messages of
// this stage in [offset, offset+total) — the overlap when a chunk is
// re-run after a restart. Fuzz slots never store, so they are not
// counted even if a cross-tenant poison row somehow existed.
func (e *loadEnv) countExistingLoadMessages(offset, total int) int64 {
	db := e.sqlDB()
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT id FROM cached_messages WHERE id LIKE ?", "load-"+e.cfg.Stage+"-%")
	require.NoError(e.t, err)
	defer func() { _ = rows.Close() }()
	prefix := "load-" + e.cfg.Stage + "-"
	var n int64
	for rows.Next() {
		var id string
		require.NoError(e.t, rows.Scan(&id))
		num, err := strconv.Atoi(strings.TrimPrefix(id, prefix))
		if err != nil {
			continue
		}
		if num >= offset && num < offset+total && !(e.cfg.FuzzPercent > 0 && num%100 < e.cfg.FuzzPercent) {
			n++
		}
	}
	require.NoError(e.t, rows.Err())
	return n
}

func (e *loadEnv) runMessagesLoad() {
	before := e.countRows("SELECT count(*) FROM cached_messages")
	existingInRange := e.countExistingLoadMessages(e.cfg.Offset, e.cfg.Messages)
	cpu0 := cpuSeconds()
	rss0 := rssMB()
	db0 := e.dbBytes()
	run := e.runMessageBatch(e.cfg.Messages, e.cfg.Offset, "load-"+e.cfg.Stage, false)
	after := e.countRows("SELECT count(*) FROM cached_messages")
	storedDelta := after - before
	expectedValid := int64(e.cfg.Messages)
	if e.cfg.FuzzPercent > 0 {
		// Exact fuzz count over the global index range.
		var fuzzN int64
		for i := e.cfg.Offset; i < e.cfg.Offset+e.cfg.Messages; i++ {
			if i%100 < e.cfg.FuzzPercent {
				fuzzN++
			}
		}
		expectedValid -= fuzzN
	}
	expectedStoredDelta := expectedValid - existingInRange
	e.result.MessagesLoad = map[string]any{
		"attempted": e.cfg.Messages, "valid_unique_accepted": run.ValidUnique,
		"expected_valid": expectedValid, "duplicate_redeliveries_ok": run.Duplicates,
		"fuzz_by_kind": run.Fuzz, "status_counts": run.Statuses,
		"duration_ms":         run.Duration.Milliseconds(),
		"messages_per_second": float64(e.cfg.Messages) / run.Duration.Seconds(),
		"valid_per_second":    float64(run.ValidUnique) / run.Duration.Seconds(),
		"latency":             latencyStats(run.Durs),
		"cached_before":       before, "cached_after": after, "stored_delta": storedDelta,
		"loss_or_extra": storedDelta - expectedStoredDelta, "offset": e.cfg.Offset, "existing_in_range_before": existingInRange, "expected_stored_delta": expectedStoredDelta,
		"db_bytes_before": db0, "db_bytes_after": e.dbBytes(),
		"db_growth_bytes":   e.dbBytes() - db0,
		"cpu_seconds_delta": cpuSeconds() - cpu0, "rss_mb_start": rss0, "rss_mb_end": rssMB(),
		"stopped_by_resource_cap": run.Stopped,
		"hub_broadcasts":          e.hub.broadcasts.Load(),
	}
	if run.ValidUnique != expectedValid {
		e.fail("messages: valid accepted %d != expected %d statuses=%v", run.ValidUnique, expectedValid, run.Statuses)
	}
	if storedDelta != expectedStoredDelta {
		e.fail("messages: stored delta %d != expected %d (valid %d, existing-in-range %d, loss/extra %d)", storedDelta, expectedStoredDelta, run.ValidUnique, existingInRange, storedDelta-expectedStoredDelta)
	}
	if run.Stopped {
		e.fail("messages: stopped by resource cap")
	}
	e.checkResourceCaps("messages load")
	e.t.Logf("messages load: attempted=%d valid=%d stored_delta=%d dur=%s rate=%.1f/s db=%dMB rss=%.0fMB",
		e.cfg.Messages, run.ValidUnique, storedDelta, run.Duration,
		float64(e.cfg.Messages)/run.Duration.Seconds(), e.dbBytes()>>20, rssMB())
}

func (e *loadEnv) runMixedLoad() {
	extra := e.cfg.Messages / 10
	if extra < 10000 {
		extra = 10000
	}
	if extra > 50000 {
		extra = 50000
	}
	before := e.countRows("SELECT count(*) FROM cached_messages")
	var stop atomic.Bool
	var readOK, readUnexpected, sendOK, sendUnexpected, leaks atomic.Int64
	var wg sync.WaitGroup

	// Readers: sample users with chats:read.
	readers := []loadUser{}
	for _, u := range e.users {
		if u.Role != "load-no-perm" {
			readers = append(readers, u)
		}
		if len(readers) >= 50 {
			break
		}
	}
	for _, u := range readers {
		wg.Add(1)
		go func(u loadUser) {
			defer wg.Done()
			lt := e.tenants[u.Tenant]
			path := "/api/unified/chats/" + esc(lt.DeviceID) + "/" + esc(e.chatJID(u.Tenant, 0)) +
				"/messages?limit=20&connection_id=" + lt.ConnectionID
			for !stop.Load() {
				st, raw, _, err := e.do(http.MethodGet, path, nil, u.Token, nil)
				if err != nil || st != http.StatusOK {
					readUnexpected.Add(1)
				} else {
					readOK.Add(1)
				}
				if lk := canaryLeaks(raw, u.Tenant); lk > 0 {
					leaks.Add(int64(lk))
				}
				time.Sleep(20 * time.Millisecond)
			}
		}(u)
	}
	// Senders: tenant admins replying in existing chats via fake gateway.
	for ti := 0; ti < len(e.tenants) && ti < 20; ti++ {
		wg.Add(1)
		go func(ti int) {
			defer wg.Done()
			lt := e.tenants[ti]
			seq := 0
			for !stop.Load() {
				seq++
				st, _, _, err := e.do(http.MethodPost,
					"/api/unified/chats/"+esc(lt.DeviceID)+"/"+esc(e.chatJID(ti, 0))+"/send?connection_id="+lt.ConnectionID,
					jsonBytes(map[string]any{"message": "mixed reply", "idempotency_key": fmt.Sprintf("mixed-%s%s-%d-%d", e.cfg.Stage, e.cfg.MixedSuffix, ti, seq)}),
					lt.AdminToken, nil)
				if err != nil || st != http.StatusOK {
					sendUnexpected.Add(1)
				} else {
					sendOK.Add(1)
				}
				time.Sleep(50 * time.Millisecond)
			}
		}(ti)
	}
	// Permission toggler: rename a sacrificial role repeatedly
	// (name-only edits must not revoke sessions) while load runs.
	lt0 := e.tenants[0]
	role, err := e.st.CreateRole(context.Background(), lt0.ID, "mixed-toggle"+e.cfg.MixedSuffix, "", "mixed-toggle"+e.cfg.MixedSuffix, []string{"chats:read"}, false)
	require.NoError(e.t, err)
	var toggleOK, toggleUnexpected atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		seq := 0
		for !stop.Load() {
			seq++
			st, _, _, err := e.do(http.MethodPatch, fmt.Sprintf("/api/roles/%d", role.ID),
				jsonBytes(map[string]any{"name": fmt.Sprintf("mixed-toggle-%d", seq)}), lt0.AdminToken, nil)
			if err != nil || st != http.StatusOK {
				toggleUnexpected.Add(1)
			} else {
				toggleOK.Add(1)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()

	cpu0 := cpuSeconds()
	run := e.runMessageBatch(extra, 0, "mixed-"+e.cfg.Stage+e.cfg.MixedSuffix, true)
	stop.Store(true)
	wg.Wait()
	after := e.countRows("SELECT count(*) FROM cached_messages")
	// Stored delta = mixed valid + successful mixed sends (cached).
	expectedDelta := run.ValidUnique + sendOK.Load()
	e.result.MixedLoad = map[string]any{
		"extra_messages_attempted": extra, "valid_unique_accepted": run.ValidUnique,
		"fuzz_by_kind": run.Fuzz, "status_counts": run.Statuses,
		"duration_ms":         run.Duration.Milliseconds(),
		"messages_per_second": float64(extra) / run.Duration.Seconds(),
		"latency":             latencyStats(run.Durs),
		"read_ok":             readOK.Load(), "read_unexpected": readUnexpected.Load(),
		"send_ok": sendOK.Load(), "send_unexpected": sendUnexpected.Load(),
		"role_toggle_ok": toggleOK.Load(), "role_toggle_unexpected": toggleUnexpected.Load(),
		"canary_leaks":  leaks.Load(),
		"cached_before": before, "cached_after": after, "stored_delta": after - before,
		"expected_delta": expectedDelta, "loss_or_extra": (after - before) - expectedDelta,
		"cpu_seconds_delta": cpuSeconds() - cpu0, "rss_mb_end": rssMB(), "db_bytes": e.dbBytes(),
	}
	if leaks.Load() > 0 {
		e.fail("mixed load: %d canary leaks", leaks.Load())
	}
	if (after - before) != expectedDelta {
		e.fail("mixed load: stored delta %d != expected %d", after-before, expectedDelta)
	}
	e.t.Logf("mixed load: extra=%d valid=%d reads=%d sends=%d toggles=%d leaks=%d dur=%s",
		extra, run.ValidUnique, readOK.Load(), sendOK.Load(), toggleOK.Load(), leaks.Load(), run.Duration)
}

func (e *loadEnv) runQuotaProbes() map[string]any {
	ctx := context.Background()
	out := map[string]any{}
	// User quota under concurrency: plan max_users=3, admin exists,
	// 16 concurrent creates -> exactly 2 admitted.
	// Unique per run: verify may repeat on a resumed DB.
	suffix := fmt.Sprintf("%s-%d-%d", e.cfg.Stage, e.cfg.Offset, time.Now().UnixNano())
	plan, err := e.st.CreatePlan(ctx, &store.Plan{Name: "load-quota-" + suffix, MaxUsers: 3, MaxDevices: 1})
	require.NoError(e.t, err)
	tenant, admin, err := e.st.CreateTenantWithAdmin(ctx,
		&store.Tenant{Name: "Quota Tenant", PlanID: plan.ID},
		&store.User{Username: "quota-admin-" + suffix, DisplayName: "Quota Admin", Role: "admin", PasswordHash: e.passwordHash, IsActive: true})
	require.NoError(e.t, err)
	roles, err := e.st.ListRoles(ctx, tenant.ID)
	require.NoError(e.t, err)
	var agentRoleID int64
	for _, r := range roles {
		if r.Slug == "agent" {
			agentRoleID = r.ID
		}
	}
	var admitted, refused atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.st.CreateUserWithDeviceAccess(ctx, &store.User{
				TenantID: &tenant.ID, Username: fmt.Sprintf("quota-u-%s-%d", suffix, i), DisplayName: "Quota",
				Role: "agent", RoleID: &agentRoleID, PasswordHash: e.passwordHash, IsActive: true,
			}, nil)
			if err == nil {
				admitted.Add(1)
			} else {
				refused.Add(1)
			}
		}(i)
	}
	wg.Wait()
	out["user_quota_admitted"] = admitted.Load()
	out["user_quota_refused"] = refused.Load()
	if admitted.Load() != 2 {
		e.fail("quota: admitted %d, want exactly 2 (max_users=3 incl admin)", admitted.Load())
	}
	// Device quota: max_devices=1, concurrent maps -> exactly 1.
	var devAdmitted atomic.Int64
	devBase := time.Now().UnixNano() % 9000000
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := e.st.MapDeviceWithinQuota(ctx, tenant.ID, fmt.Sprintf("9665%07d@s.whatsapp.net", devBase+int64(i)), "quota dev"); err == nil {
				devAdmitted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	out["device_quota_admitted"] = devAdmitted.Load()
	if devAdmitted.Load() != 1 {
		e.fail("quota: devices admitted %d, want exactly 1", devAdmitted.Load())
	}
	// Last-admin: two admins concurrently deactivating each other;
	// at least one active admin must remain.
	adminToken, err := e.st.CreateSession(ctx, admin.ID)
	require.NoError(e.t, err)
	admin2, err := e.st.CreateUser(ctx, &store.User{
		TenantID: &tenant.ID, Username: "quota-admin2-" + suffix, DisplayName: "Quota Admin2",
		Role: "admin", PasswordHash: e.passwordHash, IsActive: true,
	})
	require.NoError(e.t, err)
	admin2Token, err := e.st.CreateSession(ctx, admin2.ID)
	require.NoError(e.t, err)
	var wg2 sync.WaitGroup
	statuses := make([]int, 2)
	wg2.Add(2)
	go func() {
		defer wg2.Done()
		st, _, _, _ := e.do(http.MethodPatch, fmt.Sprintf("/api/users/%d", admin2.ID),
			jsonBytes(map[string]any{"is_active": false}), adminToken, nil)
		statuses[0] = st
	}()
	go func() {
		defer wg2.Done()
		st, _, _, _ := e.do(http.MethodPatch, fmt.Sprintf("/api/users/%d", admin.ID),
			jsonBytes(map[string]any{"is_active": false}), admin2Token, nil)
		statuses[1] = st
	}()
	wg2.Wait()
	activeAdmins := e.countRows("SELECT count(*) FROM users WHERE tenant_id=? AND role='admin' AND is_active=1", tenant.ID)
	out["last_admin_statuses"] = statuses
	out["last_admin_active_remaining"] = activeAdmins
	if activeAdmins < 1 {
		e.fail("last-admin: zero active admins remain")
	}
	return out
}

func (e *loadEnv) verifyFinal() {
	start := time.Now()
	quota := e.runQuotaProbes()
	db := e.sqlDB()
	var integrity, fk string
	require.NoError(e.t, db.QueryRow("PRAGMA integrity_check").Scan(&integrity))
	rows, err := db.Query("PRAGMA foreign_key_check")
	require.NoError(e.t, err)
	fkViolations := 0
	for rows.Next() {
		fkViolations++
	}
	_ = rows.Close()
	fk = fmt.Sprintf("%d violations", fkViolations)

	var tenants, users, cached, distinctCached, sessions int64
	require.NoError(e.t, db.QueryRow("SELECT count(*) FROM tenants").Scan(&tenants))
	require.NoError(e.t, db.QueryRow("SELECT count(*) FROM users").Scan(&users))
	require.NoError(e.t, db.QueryRow("SELECT count(*) FROM cached_messages").Scan(&cached))
	require.NoError(e.t, db.QueryRow("SELECT count(DISTINCT tenant_id || '|' || connection_id || '|' || device_id || '|' || chat_jid || '|' || id) FROM cached_messages").Scan(&distinctCached))
	require.NoError(e.t, db.QueryRow("SELECT count(*) FROM sessions").Scan(&sessions))

	// Canary cross-tenant check in SQL: content prefix encodes the
	// owning tenant index; the row's tenant must match it.
	tenantIndex := map[string]int{}
	for _, lt := range e.tenants {
		tenantIndex[lt.ID] = lt.Index
	}
	canaryRows, err := db.Query(`SELECT tenant_id,
		CAST(substr(content, 15, instr(substr(content, 15), '-') - 1) AS INTEGER) AS idx,
		count(*) FROM cached_messages WHERE content LIKE 'CANARY-TENANT-%'
		GROUP BY tenant_id, idx`)
	require.NoError(e.t, err)
	canaryMismatch := int64(0)
	canaryTotal := int64(0)
	for canaryRows.Next() {
		var tid string
		var idx int
		var n int64
		require.NoError(e.t, canaryRows.Scan(&tid, &idx, &n))
		canaryTotal += n
		if tenantIndex[tid] != idx {
			canaryMismatch += n
		}
	}
	_ = canaryRows.Close()
	_ = db.Close()

	// Reopen check: close and reopen the Lite DB (boot integrity +
	// migrations), then count again.
	require.NoError(e.t, e.st.Close())
	reopened, err := store.OpenLiteDB(e.cfg.DBPath)
	require.NoError(e.t, err)
	e.st = reopened
	cachedAfterReopen := e.countRows("SELECT count(*) FROM cached_messages")
	require.NoError(e.t, reopened.Close())

	e.result.Verification = map[string]any{
		"duration_ms":     time.Since(start).Milliseconds(),
		"integrity_check": integrity, "foreign_key_check": fk,
		"tenants": tenants, "users": users, "sessions": sessions,
		"cached_messages": cached, "distinct_cached_messages": distinctCached,
		"duplicate_cached_rows": cached - distinctCached,
		"canary_rows":           canaryTotal, "canary_cross_tenant_rows": canaryMismatch,
		"cached_after_reopen": cachedAfterReopen,
		"quota_probes":        quota,
		"db_bytes":            e.dbBytes(),
	}
	if integrity != "ok" {
		e.fail("verify: integrity_check=%s", integrity)
	}
	if fkViolations > 0 {
		e.fail("verify: %d foreign key violations", fkViolations)
	}
	if cached != distinctCached {
		e.fail("verify: %d duplicate cached rows", cached-distinctCached)
	}
	if canaryMismatch > 0 {
		e.fail("verify: %d canary rows under wrong tenant", canaryMismatch)
	}
	if cachedAfterReopen != cached {
		e.fail("verify: cached count changed after reopen %d -> %d", cached, cachedAfterReopen)
	}
	e.t.Logf("verify: integrity=%s fk=%s tenants=%d users=%d cached=%d canary_mismatch=%d",
		integrity, fk, tenants, users, cached, canaryMismatch)
}

var _ = strings.Contains
