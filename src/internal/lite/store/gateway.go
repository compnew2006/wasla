package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Gateway connections + device aliases (PR4, migration 003).
//
// gowa_connections is tenant-owned (tenant_id NOT NULL, spec D15/R-T3);
// every getter filters by tenant_id and cross-tenant access returns
// ErrNotFound (→ 404, never a leak, spec D16/R-T4). The embedded device
// manager is the default connection and has NO row here (its API id is
// "", Lite's TRANSITIONAL_CONNECTION_ID).

// ErrConnectionNameTaken is returned when a tenant already has a gateway
// connection with the requested name (names are unique per tenant).
var ErrConnectionNameTaken = errors.New("lite store: gateway connection name already taken")

// GatewayConnection is one row of gowa_connections. PasswordEnc and
// WebhookSecretEnc hold AES-256-GCM ciphertext (enc:v1:…); the service
// layer encrypts/decrypts — the store never sees plaintext.
type GatewayConnection struct {
	ID               string
	TenantID         string
	Name             string
	URL              string
	Username         string
	PasswordEnc      string
	WebhookSecretEnc string
	Enabled          bool
	Status           string
	LastError        string
	LastCheckedAt    int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

func scanGatewayConnection(row interface{ Scan(...any) error }) (*GatewayConnection, error) {
	var c GatewayConnection
	var enabled int
	var created, updated int64
	if err := row.Scan(
		&c.ID, &c.TenantID, &c.Name, &c.URL, &c.Username,
		&c.PasswordEnc, &c.WebhookSecretEnc, &enabled, &c.Status,
		&c.LastError, &c.LastCheckedAt, &created, &updated,
	); err != nil {
		return nil, err
	}
	c.Enabled = enabled != 0
	c.CreatedAt = fromUnix(created)
	c.UpdatedAt = fromUnix(updated)
	return &c, nil
}

const gatewayConnectionColumns = `id, tenant_id, name, url, username,
	password_enc, webhook_secret_enc, enabled, status, last_error,
	last_checked_at, created_at, updated_at`

// CreateGatewayConnection inserts a connection for a tenant. A duplicate
// (tenant_id, name) is ErrConnectionNameTaken. An empty ID is minted
// (conn_…, like CreatePlan's plan_…).
func (s *Store) CreateGatewayConnection(ctx context.Context, c *GatewayConnection) (*GatewayConnection, error) {
	if c.ID == "" {
		c.ID = newID("conn")
	}
	now := time.Now()
	c.CreatedAt = now
	c.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gowa_connections (`+gatewayConnectionColumns+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.TenantID, c.Name, c.URL, c.Username,
		c.PasswordEnc, c.WebhookSecretEnc, boolToInt(c.Enabled), c.Status,
		c.LastError, c.LastCheckedAt, unix(c.CreatedAt), unix(c.UpdatedAt))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return nil, ErrConnectionNameTaken
		}
		return nil, fmt.Errorf("lite store: create gateway connection: %w", err)
	}
	return c, nil
}

// GetGatewayConnection returns one connection of one tenant, or
// ErrNotFound when it does not exist or belongs to another tenant.
func (s *Store) GetGatewayConnection(ctx context.Context, tenantID, id string) (*GatewayConnection, error) {
	c, err := scanGatewayConnection(s.db.QueryRowContext(ctx, `
SELECT `+gatewayConnectionColumns+`
FROM gowa_connections WHERE id = ? AND tenant_id = ?`, id, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// GetGatewayConnectionByID returns one connection by its globally
// unique id, regardless of tenant (platform scope). Callers are the
// webhook receiver (the HMAC secret is the authentication, and the
// ingest path re-checks that the connection owns the named device)
// and super-admin surfaces gated above the store. Tenant callers
// must use GetGatewayConnection. The row carries its tenant_id.
// ErrNotFound for an unknown id.
//
// This exists because the webhook hot path resolves the verifying
// secret on every delivery: scanning ListAllGatewayConnections made
// each message cost O(all tenants' connections) on the single Lite
// SQLite connection (measured ~12% of CPU samples at 50 tenants in
// the 2026-12-25 load test).
func (s *Store) GetGatewayConnectionByID(ctx context.Context, id string) (*GatewayConnection, error) {
	c, err := scanGatewayConnection(s.db.QueryRowContext(ctx, `
SELECT `+gatewayConnectionColumns+`
FROM gowa_connections WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// FirstEnabledGatewayConnection returns the first enabled connection
// in the legacy ListAllGatewayConnections order (tenant_id,
// created_at, id), or ErrNotFound when none is enabled. Platform
// scope, same callers as GetGatewayConnectionByID.
func (s *Store) FirstEnabledGatewayConnection(ctx context.Context) (*GatewayConnection, error) {
	c, err := scanGatewayConnection(s.db.QueryRowContext(ctx, `
SELECT `+gatewayConnectionColumns+`
FROM gowa_connections WHERE enabled = 1
ORDER BY tenant_id, created_at, id LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// GetConnectionTenant returns the tenant owning a gateway connection,
// regardless of the caller (the webhook receiver verifies signatures
// without a session — fix round 1, I2). ErrNotFound for an unknown id.
func (s *Store) GetConnectionTenant(ctx context.Context, id string) (string, error) {
	var tenantID string
	err := s.db.QueryRowContext(ctx,
		"SELECT tenant_id FROM gowa_connections WHERE id = ?", id).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return tenantID, err
}

// ConnectionOwnsDevice reports whether the gateway connection and
// the device belong to the same tenant, in ONE query (webhook I2
// check on every delivery; previously two serialized lookups).
// Unknown connection or device reads as false, not an error.
func (s *Store) ConnectionOwnsDevice(ctx context.Context, connectionID, deviceID string) (bool, error) {
	var owns int
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(
  SELECT 1 FROM gowa_connections c
  JOIN tenant_devices td ON td.tenant_id = c.tenant_id
  WHERE c.id = ? AND td.device_id = ?)`, connectionID, deviceID).Scan(&owns)
	if err != nil {
		return false, err
	}
	return owns == 1, nil
}

// GetGatewayConnectionByName resolves a connection by (tenant, name), or
// ErrNotFound.
func (s *Store) GetGatewayConnectionByName(ctx context.Context, tenantID, name string) (*GatewayConnection, error) {
	c, err := scanGatewayConnection(s.db.QueryRowContext(ctx, `
SELECT `+gatewayConnectionColumns+`
FROM gowa_connections WHERE tenant_id = ? AND name = ? COLLATE NOCASE`, tenantID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// ListGatewayConnections returns one tenant's connections in creation order.
func (s *Store) ListGatewayConnections(ctx context.Context, tenantID string) ([]*GatewayConnection, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+gatewayConnectionColumns+`
FROM gowa_connections WHERE tenant_id = ? ORDER BY created_at, id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*GatewayConnection
	for rows.Next() {
		c, err := scanGatewayConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListAllGatewayConnections returns every connection (platform scope —
// the super-admin list view, spec D20). Tenant callers must use
// ListGatewayConnections.
func (s *Store) ListAllGatewayConnections(ctx context.Context) ([]*GatewayConnection, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+gatewayConnectionColumns+`
FROM gowa_connections ORDER BY tenant_id, created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*GatewayConnection
	for rows.Next() {
		c, err := scanGatewayConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateGatewayConnection writes a connection's mutable fields. The row
// must belong to the given tenant; otherwise ErrNotFound. A name clash
// with another of the tenant's connections is ErrConnectionNameTaken.
func (s *Store) UpdateGatewayConnection(ctx context.Context, c *GatewayConnection) error {
	c.UpdatedAt = time.Now()
	res, err := s.db.ExecContext(ctx, `
UPDATE gowa_connections
SET name = ?, url = ?, username = ?, password_enc = ?,
    webhook_secret_enc = ?, enabled = ?, status = ?,
    last_error = ?, last_checked_at = ?, updated_at = ?
WHERE id = ? AND tenant_id = ?`,
		c.Name, c.URL, c.Username, c.PasswordEnc,
		c.WebhookSecretEnc, boolToInt(c.Enabled), c.Status,
		c.LastError, c.LastCheckedAt, unix(c.UpdatedAt),
		c.ID, c.TenantID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return ErrConnectionNameTaken
		}
		return fmt.Errorf("lite store: update gateway connection: %w", err)
	}
	return expectOneRow(res, "gateway connection")
}

// DeleteGatewayConnection removes a tenant's connection, or ErrNotFound.
func (s *Store) DeleteGatewayConnection(ctx context.Context, tenantID, id string) error {
	res, err := s.db.ExecContext(ctx,
		"DELETE FROM gowa_connections WHERE id = ? AND tenant_id = ?", id, tenantID)
	if err != nil {
		return fmt.Errorf("lite store: delete gateway connection: %w", err)
	}
	return expectOneRow(res, "gateway connection")
}

// SetGatewayConnectionStatus writes status/last_error/last_checked_at
// (the only writer of those columns, mirroring Lite's
// setGowaConnectionStatus). Returns the updated row, or ErrNotFound.
func (s *Store) SetGatewayConnectionStatus(ctx context.Context, tenantID, id, status, lastError string) (*GatewayConnection, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE gowa_connections
SET status = ?, last_error = ?, last_checked_at = ?, updated_at = ?
WHERE id = ? AND tenant_id = ?`,
		status, lastError, time.Now().Unix(), time.Now().Unix(), id, tenantID)
	if err != nil {
		return nil, fmt.Errorf("lite store: set gateway connection status: %w", err)
	}
	if err := expectOneRow(res, "gateway connection"); err != nil {
		return nil, err
	}
	return s.GetGatewayConnection(ctx, tenantID, id)
}

// SetGatewayConnectionEnabled flips enabled and writes the lifecycle
// status with it (Lite setGowaConnectionEnabled: 'disabled' on disable,
// 'unknown' on re-enable). Returns the updated row, or ErrNotFound.
func (s *Store) SetGatewayConnectionEnabled(ctx context.Context, tenantID, id string, enabled bool) (*GatewayConnection, error) {
	status := "unknown"
	if !enabled {
		status = "disabled"
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE gowa_connections
SET enabled = ?, status = ?, last_checked_at = ?, updated_at = ?
WHERE id = ? AND tenant_id = ?`,
		boolToInt(enabled), status, time.Now().Unix(), time.Now().Unix(), id, tenantID)
	if err != nil {
		return nil, fmt.Errorf("lite store: set gateway connection enabled: %w", err)
	}
	if err := expectOneRow(res, "gateway connection"); err != nil {
		return nil, err
	}
	return s.GetGatewayConnection(ctx, tenantID, id)
}

// SetDeviceAlias updates the alias of a device mapping owned by the
// tenant, or ErrNotFound when the row does not exist (or belongs to
// another tenant).
func (s *Store) SetDeviceAlias(ctx context.Context, deviceID, tenantID, alias string) error {
	res, err := s.db.ExecContext(ctx,
		"UPDATE tenant_devices SET alias = ? WHERE device_id = ? AND tenant_id = ?",
		alias, deviceID, tenantID)
	if err != nil {
		return fmt.Errorf("lite store: set device alias: %w", err)
	}
	return expectOneRow(res, "device mapping")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
