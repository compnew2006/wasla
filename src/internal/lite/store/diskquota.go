package store

import (
	"context"
	"fmt"
	"time"
)

// Per-tenant media inventory (PR23, spec D22/R-S2): one row per inbound
// media file downloaded for a tenant's devices, recorded at download
// time. Disk usage is computed as SUM(size_bytes) over the tenant's
// rows — never a manual counter — and the reconciliation job
// (jobs.DiskQuotaJob) prunes rows whose file is no longer on disk, so
// every delete path lowers usage automatically at the next pass.

// TenantMediaFile is one tenant_media_inventory row.
type TenantMediaFile struct {
	TenantID  string
	Path      string
	SizeBytes int64
}

// RecordTenantMedia records (or refreshes) one downloaded media file in
// the tenant's inventory. The same path re-downloaded replaces its size.
func (s *Store) RecordTenantMedia(ctx context.Context, tenantID, path string, sizeBytes int64) error {
	if sizeBytes < 0 {
		// A negative recorded size would lower the tenant's computed
		// usage and mint quota headroom out of corrupt accounting.
		return fmt.Errorf("lite store: record tenant media: negative size %d", sizeBytes)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO tenant_media_inventory (tenant_id, path, size_bytes, created_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(tenant_id, path) DO UPDATE SET size_bytes = excluded.size_bytes`,
		tenantID, path, sizeBytes, unix(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("lite store: record tenant media: %w", err)
	}
	return nil
}

// TenantDiskUsage is the tenant's computed disk usage: SUM(size_bytes)
// over its media inventory. Only that tenant's rows are ever read.
func (s *Store) TenantDiskUsage(ctx context.Context, tenantID string) (int64, error) {
	var used int64
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(size_bytes), 0) FROM tenant_media_inventory WHERE tenant_id = ?`,
		tenantID).Scan(&used)
	return used, err
}

// ListAllTenantMedia returns every inventory row (reconciliation input).
func (s *Store) ListAllTenantMedia(ctx context.Context) ([]TenantMediaFile, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, path, size_bytes FROM tenant_media_inventory ORDER BY tenant_id, path`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TenantMediaFile
	for rows.Next() {
		var f TenantMediaFile
		if err := rows.Scan(&f.TenantID, &f.Path, &f.SizeBytes); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteTenantMedia prunes one inventory row (its file is gone).
func (s *Store) DeleteTenantMedia(ctx context.Context, tenantID, path string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM tenant_media_inventory WHERE tenant_id = ? AND path = ?", tenantID, path)
	return err
}

// TenantDiskQuotaRow is one tenant's computed usage against its plan's
// disk quota (0 = unlimited, or no plan assigned).
type TenantDiskQuotaRow struct {
	TenantID string
	Used     int64
	Quota    int64
}

// ListTenantDiskQuotas reports every tenant's usage and disk quota for
// the periodic over-quota log (spec D22/R-S3 secondary enforcement).
func (s *Store) ListTenantDiskQuotas(ctx context.Context) ([]TenantDiskQuotaRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT t.id, COALESCE(SUM(i.size_bytes), 0), COALESCE(p.disk_quota_bytes, 0)
FROM tenants t
LEFT JOIN plans p ON p.id = t.plan_id
LEFT JOIN tenant_media_inventory i ON i.tenant_id = t.id
GROUP BY t.id
ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TenantDiskQuotaRow
	for rows.Next() {
		var r TenantDiskQuotaRow
		if err := rows.Scan(&r.TenantID, &r.Used, &r.Quota); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
