package registry

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestAPIKeyLifecycle(t *testing.T) {
	r, ctx := testRegistry(t), context.Background()

	k, key, err := r.CreateAPIKey(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, CustomerKeyPrefix) || !strings.HasPrefix(key, k.KeyPrefix) {
		t.Fatalf("key %q does not match prefix %q", key, k.KeyPrefix)
	}
	var stored string
	if err := r.db.QueryRow(`SELECT key_hash FROM api_keys WHERE id = ?`, k.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == key || strings.Contains(stored, key[len(CustomerKeyPrefix):]) {
		t.Fatal("plaintext key persisted")
	}
	if tenant, err := r.TenantForKey(ctx, key); err != nil || tenant != "acme" {
		t.Fatalf("TenantForKey = %q, %v", tenant, err)
	}
	if _, err := r.TenantForKey(ctx, key+"x"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("wrong key: %v", err)
	}
	if err := r.RevokeAPIKey(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TenantForKey(ctx, key); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("revoked key still resolves: %v", err)
	}
	if err := r.RevokeAPIKey(ctx, "nope"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("revoke unknown: %v", err)
	}
	keys, err := r.ListAPIKeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].RevokedAt == nil {
		t.Fatalf("ListAPIKeys = %+v, %v", keys, err)
	}
}

func TestSandboxTenantAndUsage(t *testing.T) {
	r, ctx := testRegistry(t), context.Background()
	for _, id := range []string{"a", "b"} {
		if _, err := r.Create(ctx, id, "", "/tmp/"+id+".ext4", nil, "", 0, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	if owner, err := r.SandboxTenant(ctx, "a"); err != nil || owner != "" {
		t.Fatalf("new sandbox owner = %q, %v", owner, err)
	}
	if err := r.SetSandboxTenant(ctx, "a", "acme"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSandboxTenant(ctx, "missing", "acme"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("tag missing sandbox: %v", err)
	}
	ids, err := r.TenantSandboxIDs(ctx, "acme")
	if err != nil || len(ids) != 1 || !ids["a"] {
		t.Fatalf("TenantSandboxIDs = %v, %v", ids, err)
	}

	for _, e := range []UsageEvent{
		{TenantID: "acme", SandboxID: "a", Action: UsageExec, Status: 200, DurationMS: 10},
		{TenantID: "acme", SandboxID: "a", Action: UsageExec, Status: 502, DurationMS: 5},
		{TenantID: "other", SandboxID: "b", Action: UsageCreate, Status: 201, DurationMS: 300},
	} {
		if err := r.RecordUsageEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	usage, err := r.TenantUsage(ctx, "acme")
	if err != nil || len(usage) != 1 {
		t.Fatalf("TenantUsage = %+v, %v", usage, err)
	}
	if u := usage[0]; u.Count != 2 || u.Failed != 1 || u.DurationMS != 15 {
		t.Fatalf("acme exec usage = %+v", u)
	}
	all, err := r.TenantUsage(ctx, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("all usage = %+v, %v", all, err)
	}
	recent, err := r.RecentUsageEvents(ctx, "other", 10)
	if err != nil || len(recent) != 1 || recent[0].Action != UsageCreate {
		t.Fatalf("recent = %+v, %v", recent, err)
	}
}
