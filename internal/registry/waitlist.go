package registry

import (
	"context"
	"errors"
	"sort"
	"time"
)

// ErrWaitlistFull caps how many signups an unauthenticated form can store.
var ErrWaitlistFull = errors.New("waitlist is full")

const maxWaitlistEntries = 100_000

// WaitlistEntry is one beta API key request from the public landing page.
type WaitlistEntry struct {
	Email     string    `json:"email"`
	Source    string    `json:"source,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func (r *Registry) migrateWaitlist() error {
	_, err := r.db.Exec(`
	CREATE TABLE IF NOT EXISTS waitlist (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		email      TEXT NOT NULL UNIQUE COLLATE NOCASE,
		source     TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`)
	return err
}

// AddWaitlist records a signup. A repeat email is a no-op, so the response
// never reveals whether an address was already on the list.
func (r *Registry) AddWaitlist(ctx context.Context, email, source string) error {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM waitlist`).Scan(&n); err != nil {
		return err
	}
	if n >= maxWaitlistEntries {
		return ErrWaitlistFull
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO waitlist (email, source, created_at) VALUES (?, ?, ?) ON CONFLICT(email) DO NOTHING`,
		email, source, time.Now().UnixMilli())
	return err
}

// ListWaitlist returns signups, newest first.
func (r *Registry) ListWaitlist(ctx context.Context) ([]WaitlistEntry, error) {
	rows, err := r.rdb.QueryContext(ctx, `SELECT email, source, created_at FROM waitlist ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WaitlistEntry{}
	for rows.Next() {
		var e WaitlistEntry
		var created int64
		if err := rows.Scan(&e.Email, &e.Source, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ActionLatency summarizes recent successful metered calls of one action.
type ActionLatency struct {
	Samples int   `json:"samples"`
	P50MS   int64 `json:"p50_ms"`
	MinMS   int64 `json:"min_ms"`
}

// RecentActionLatency is the median server-side duration of the newest
// `window` successful events for action.
func (r *Registry) RecentActionLatency(ctx context.Context, action string, window int) (ActionLatency, error) {
	rows, err := r.rdb.QueryContext(ctx, `
		SELECT duration_ms FROM usage_events
		 WHERE action = ? AND status BETWEEN 200 AND 299
		 ORDER BY id DESC LIMIT ?`, action, window)
	if err != nil {
		return ActionLatency{}, err
	}
	defer rows.Close()
	var d []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return ActionLatency{}, err
		}
		d = append(d, v)
	}
	if err := rows.Err(); err != nil || len(d) == 0 {
		return ActionLatency{}, err
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return ActionLatency{Samples: len(d), P50MS: d[len(d)/2], MinMS: d[0]}, nil
}
