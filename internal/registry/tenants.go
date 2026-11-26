package registry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CustomerKeyPrefix marks a tenant-scoped API key. Only its SHA-256 is stored;
// the plaintext is returned once, at creation.
const CustomerKeyPrefix = "sk_live_"

// keyPrefixLen is how much of a key is kept in clear for identification in
// listings (the marker plus 8 random characters).
const keyPrefixLen = len(CustomerKeyPrefix) + 8

// Usage event actions.
const (
	UsageCreate = "create"
	UsageFork   = "fork"
	UsageExec   = "exec"
	UsageDelete = "delete"
)

// ErrKeyNotFound is returned for an unknown, malformed or revoked key.
var ErrKeyNotFound = errors.New("api key not found")

// APIKey is a tenant credential. The hash never leaves the registry.
type APIKey struct {
	ID         string     `json:"id"`
	KeyPrefix  string     `json:"key_prefix"`
	TenantName string     `json:"tenant_name"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// UsageEvent is one metered API action by a tenant.
type UsageEvent struct {
	TenantID   string    `json:"tenant_id"`
	SandboxID  string    `json:"sandbox_id"`
	Action     string    `json:"action"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"duration_ms"`
	CreatedAt  time.Time `json:"created_at"`
}

// TenantUsage aggregates one tenant's events per action.
type TenantUsage struct {
	TenantID   string `json:"tenant_id"`
	Action     string `json:"action"`
	Count      int64  `json:"count"`
	Failed     int64  `json:"failed"`
	DurationMS int64  `json:"duration_ms"`
}

func (r *Registry) migrateTenants() error {
	if _, err := r.db.Exec(`
	CREATE TABLE IF NOT EXISTS api_keys (
		id          TEXT PRIMARY KEY,
		key_prefix  TEXT NOT NULL,
		key_hash    TEXT NOT NULL UNIQUE,
		tenant_name TEXT NOT NULL,
		created_at  INTEGER NOT NULL,
		revoked_at  INTEGER
	);
	CREATE TABLE IF NOT EXISTS usage_events (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id   TEXT NOT NULL,
		sandbox_id  TEXT NOT NULL,
		action      TEXT NOT NULL,
		status      INTEGER NOT NULL,
		duration_ms INTEGER NOT NULL,
		created_at  INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_usage_events_tenant ON usage_events(tenant_id, created_at);
	`); err != nil {
		return err
	}
	// Owning tenant; '' = created by the admin token or the local socket.
	if _, err := r.db.Exec(`ALTER TABLE sandboxes ADD COLUMN tenant_id TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column name") {
		return err
	}
	return nil
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// CreateAPIKey mints a key for tenant and returns the record plus the
// plaintext key, which is not recoverable afterwards.
func (r *Registry) CreateAPIKey(ctx context.Context, tenant string) (APIKey, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return APIKey{}, "", err
	}
	key := CustomerKeyPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	k := APIKey{
		ID:         uuid.NewString(),
		KeyPrefix:  key[:keyPrefixLen],
		TenantName: tenant,
		CreatedAt:  time.Now().UTC().Truncate(time.Second),
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO api_keys (id, key_prefix, key_hash, tenant_name, created_at) VALUES (?, ?, ?, ?, ?)`,
		k.ID, k.KeyPrefix, hashKey(key), k.TenantName, k.CreatedAt.Unix()); err != nil {
		return APIKey{}, "", err
	}
	return k, key, nil
}

// TenantForKey resolves a live (unrevoked) key to its tenant.
func (r *Registry) TenantForKey(ctx context.Context, key string) (string, error) {
	if !strings.HasPrefix(key, CustomerKeyPrefix) {
		return "", ErrKeyNotFound
	}
	var tenant string
	err := r.rdb.QueryRowContext(ctx,
		`SELECT tenant_name FROM api_keys WHERE key_hash = ? AND revoked_at IS NULL`, hashKey(key)).Scan(&tenant)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrKeyNotFound
	}
	return tenant, err
}

// ListAPIKeys returns every key, revoked ones included, oldest first.
func (r *Registry) ListAPIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := r.rdb.QueryContext(ctx,
		`SELECT id, key_prefix, tenant_name, created_at, revoked_at FROM api_keys ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []APIKey{}
	for rows.Next() {
		var k APIKey
		var created int64
		var revoked sql.NullInt64
		if err := rows.Scan(&k.ID, &k.KeyPrefix, &k.TenantName, &created, &revoked); err != nil {
			return nil, err
		}
		k.CreatedAt = time.Unix(created, 0).UTC()
		if revoked.Valid {
			t := time.Unix(revoked.Int64, 0).UTC()
			k.RevokedAt = &t
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// RevokeAPIKey revokes a key by id. Revoking an already-revoked key is a
// no-op; an unknown id is ErrKeyNotFound.
func (r *Registry) RevokeAPIKey(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE api_keys SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrKeyNotFound
	}
	return nil
}

// SetSandboxTenant records which tenant owns a sandbox.
func (r *Registry) SetSandboxTenant(ctx context.Context, sandboxID, tenant string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE sandboxes SET tenant_id = ? WHERE id = ?`, tenant, sandboxID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sandbox %s: %w", sandboxID, sql.ErrNoRows)
	}
	return nil
}

// SandboxTenant returns a sandbox's owning tenant, or sql.ErrNoRows.
func (r *Registry) SandboxTenant(ctx context.Context, sandboxID string) (string, error) {
	var tenant string
	err := r.rdb.QueryRowContext(ctx, `SELECT tenant_id FROM sandboxes WHERE id = ?`, sandboxID).Scan(&tenant)
	return tenant, err
}

// TenantSandboxIDs returns the ids of every sandbox a tenant owns.
func (r *Registry) TenantSandboxIDs(ctx context.Context, tenant string) (map[string]bool, error) {
	rows, err := r.rdb.QueryContext(ctx, `SELECT id FROM sandboxes WHERE tenant_id = ?`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// RecordUsageEvent appends one metered action. usage_events is append-only
// and survives sandbox deletion.
func (r *Registry) RecordUsageEvent(ctx context.Context, e UsageEvent) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO usage_events (tenant_id, sandbox_id, action, status, duration_ms, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		e.TenantID, e.SandboxID, e.Action, e.Status, e.DurationMS, e.CreatedAt.UnixMilli())
	return err
}

// TenantUsage aggregates usage per tenant and action; tenant "" = all tenants.
// Failed counts events whose HTTP status was not 2xx.
func (r *Registry) TenantUsage(ctx context.Context, tenant string) ([]TenantUsage, error) {
	rows, err := r.rdb.QueryContext(ctx, `
		SELECT tenant_id, action, COUNT(*),
		       SUM(CASE WHEN status BETWEEN 200 AND 299 THEN 0 ELSE 1 END),
		       SUM(duration_ms)
		  FROM usage_events
		 WHERE ?1 = '' OR tenant_id = ?1
		 GROUP BY tenant_id, action
		 ORDER BY tenant_id, action`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TenantUsage{}
	for rows.Next() {
		var u TenantUsage
		if err := rows.Scan(&u.TenantID, &u.Action, &u.Count, &u.Failed, &u.DurationMS); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RecentUsageEvents returns the newest events, newest first; tenant "" = all.
func (r *Registry) RecentUsageEvents(ctx context.Context, tenant string, limit int) ([]UsageEvent, error) {
	rows, err := r.rdb.QueryContext(ctx, `
		SELECT tenant_id, sandbox_id, action, status, duration_ms, created_at
		  FROM usage_events
		 WHERE ?1 = '' OR tenant_id = ?1
		 ORDER BY id DESC LIMIT ?2`, tenant, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageEvent{}
	for rows.Next() {
		var e UsageEvent
		var created int64
		if err := rows.Scan(&e.TenantID, &e.SandboxID, &e.Action, &e.Status, &e.DurationMS, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// SandboxTenants maps every tenant-owned sandbox id to its tenant.
func (r *Registry) SandboxTenants(ctx context.Context) (map[string]string, error) {
	rows, err := r.rdb.QueryContext(ctx, `SELECT id, tenant_id FROM sandboxes WHERE tenant_id <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, tenant string
		if err := rows.Scan(&id, &tenant); err != nil {
			return nil, err
		}
		out[id] = tenant
	}
	return out, rows.Err()
}
