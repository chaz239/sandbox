package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/ayush6624/sandbox/internal/registry"
)

// handleFork live-forks a running sandbox into a new, independent child.
//
// It is snapshot + restore with the intermediate snapshot kept private:
// snapshotSandbox pauses the parent only for the mem/state write and the
// rootfs reflink, then resumes it; the child is then brought up through the
// same identity-neutral clone path as restore (fresh tap/IP from the pools,
// its own CoW rootfs, MMDS reidentify on an unbridged tap before bridging).
// The snapshot is deleted once the child is live — Firecracker has already
// mapped its memory, and the child owns a private rootfs copy.
func (s *Server) handleFork(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	parentID := r.PathValue("id")

	var body struct {
		Name              string `json:"name"`
		TimeoutSec        int    `json:"timeout_sec"`
		HibernateAfterSec int    `json:"hibernate_after_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		httpError(w, 400, fmt.Errorf("decode body: %w", err))
		return
	}
	if body.TimeoutSec < 0 {
		httpError(w, 400, errors.New("timeout_sec must be >= 0"))
		return
	}
	if body.HibernateAfterSec < -1 {
		httpError(w, 400, errors.New("hibernate_after_sec must be >= -1"))
		return
	}
	if err := validateName(body.Name); err != nil {
		httpError(w, 400, err)
		return
	}

	// A hibernated parent has no live VM to pause; wake it first, like any
	// other agent-bound request.
	if _, err := s.ensureRunning(ctx, parentID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpError(w, 404, fmt.Errorf("sandbox %s not found", parentID))
			return
		}
		capacityOrHTTPError(w, 409, err)
		return
	}

	// Same order as handleRestore: create permit first, snapshot locks after.
	if err := s.acquireCreate(ctx); err != nil {
		httpError(w, 499, fmt.Errorf("cancelled while queued for create slot: %w", err))
		return
	}
	defer s.releaseCreate()

	t0 := time.Now()
	snap, status, err := s.snapshotSandbox(ctx, parentID, false, "", nil)
	if err != nil {
		httpError(w, status, fmt.Errorf("snapshot parent: %w", err))
		return
	}
	pauseTime := time.Since(t0)

	t1 := time.Now()
	child, status, err := s.forkFromSnapshot(ctx, snap, body.Name, body.TimeoutSec, body.HibernateAfterSec)
	cloneTime := time.Since(t1)
	t1 = time.Now()
	s.discardForkSnapshot(parentID, child.ID, snap.ID)
	discardTime := time.Since(t1)
	if err != nil {
		capacityOrHTTPError(w, status, err)
		return
	}
	fmt.Fprintf(os.Stderr, "[%s] forked from %s in %s (snapshot=%s clone=%s discard=%s)\n",
		child.ID, parentID, roundMS(time.Since(t0)), roundMS(pauseTime), roundMS(cloneTime), roundMS(discardTime))
	writeJSON(w, 201, s.effectiveResources(child))
}

// forkFromSnapshot restores the child under a shared snapshot lock, which must
// be released before discardForkSnapshot takes it exclusively.
func (s *Server) forkFromSnapshot(ctx context.Context, snap registry.Snapshot, name string, timeoutSec, hibernateAfterSec int) (registry.Sandbox, int, error) {
	snapshotOp := s.snapshotLock(snap.ID)
	snapshotOp.RLock()
	defer snapshotOp.RUnlock()

	var err error
	t0 := time.Now()
	if snap.MemPath, err = s.materializeMem(ctx, snap); err != nil {
		return registry.Sandbox{}, 500, fmt.Errorf("materialize fork memory: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[%s] fork snapshot %s (%s) memory ready in %s\n",
		snap.SourceID, snap.ID, snap.Format, roundMS(time.Since(t0)))
	if err := s.ensureStagedRootfs(snap); err != nil {
		return registry.Sandbox{}, 500, fmt.Errorf("stage fork rootfs: %w", err)
	}
	var expiresAt *time.Time
	if timeoutSec > 0 {
		t := time.Now().Add(time.Duration(timeoutSec) * time.Second)
		expiresAt = &t
	}
	c := s.bringUpClone(ctx, snap, name, expiresAt, hibernateAfterSec, false)
	if c.err != nil {
		return registry.Sandbox{}, 500, fmt.Errorf("fork clone: %w", c.err)
	}
	if err := s.finishClone(ctx, c); err != nil {
		_ = s.destroy(context.Background(), c.sb.ID)
		return registry.Sandbox{}, 500, fmt.Errorf("finish fork clone: %w", err)
	}
	return c.sb, 201, nil
}

// discardForkSnapshot deletes the fork's intermediate snapshot. Both machines
// may name it as their dirty-bitmap base; once it is gone their next snapshot
// or hibernation must be a full one, so drop those diffBase entries too.
func (s *Server) discardForkSnapshot(parentID, childID, snapID string) {
	s.diffBase.CompareAndDelete(parentID, snapID)
	if childID != "" {
		s.diffBase.CompareAndDelete(childID, snapID)
	}
	if err := s.deleteSnapshot(context.Background(), snapID); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] delete fork snapshot %s: %v\n", parentID, snapID, err)
	}
}
