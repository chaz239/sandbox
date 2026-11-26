package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ayush6624/sandbox/internal/management"
	"github.com/ayush6624/sandbox/internal/registry"
	"github.com/ayush6624/sandbox/internal/wsutil"
)

var tenantNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var errTenantSandboxNotFound = errors.New("sandbox not found")

// tenantAuth fronts bearerAuth on the TCP listener. A Bearer sk_live_ key is
// resolved to its tenant and confined to that tenant's sandboxes on a fixed
// route allowlist; every other credential falls through to bearerAuth
// unchanged, except that /admin/ accepts only the client (master) token.
// The dashboard's static page and script are the only unauthenticated routes.
func (s *Server) tenantAuth(clientCreds, workerCreds *management.Credentials, next http.Handler) http.Handler {
	privileged := bearerAuth(clientCreds, workerCreds, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isDashboardAsset(r) {
			next.ServeHTTP(w, r)
			return
		}
		auth := wsutil.UpgradeAuthorization(r)
		if token, ok := strings.CutPrefix(auth, "Bearer "); ok && strings.HasPrefix(token, registry.CustomerKeyPrefix) {
			tenant, err := s.reg.TenantForKey(r.Context(), token)
			if err != nil {
				if !errors.Is(err, registry.ErrKeyNotFound) {
					log.Printf("tenant key lookup: %v", err)
				}
				tenantReject(w, r, http.StatusUnauthorized, "missing or invalid bearer token")
				return
			}
			s.serveTenant(w, r, tenant, next)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/admin/") && (clientCreds == nil || !clientCreds.MatchAuthorization(auth)) {
			tenantReject(w, r, http.StatusUnauthorized, "admin endpoints require the master API token")
			return
		}
		privileged.ServeHTTP(w, r)
	})
}

func tenantReject(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if wsutil.IsUpgrade(r) && wsutil.Reject(w, r, 4000+status, msg) == nil {
		return
	}
	httpError(w, status, errors.New(msg))
}

// serveTenant dispatches a tenant request. Anything not listed is 403; any
// sandbox the tenant does not own is indistinguishable from a missing one.
func (s *Server) serveTenant(w http.ResponseWriter, r *http.Request, tenant string, next http.Handler) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if parts[0] != "sandboxes" || len(parts) > 4 {
		tenantReject(w, r, http.StatusForbidden, "endpoint not available to tenant API keys")
		return
	}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodPost:
			s.tenantCreate(w, r, tenant, registry.UsageCreate, "", next)
		case http.MethodGet:
			s.tenantList(w, r, tenant, next)
		default:
			tenantReject(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	id := parts[1]
	sub := strings.Join(parts[2:], "/")
	action := ""
	switch {
	case sub == "" && r.Method == http.MethodGet:
	case sub == "" && r.Method == http.MethodDelete:
		action = registry.UsageDelete
	case (sub == "exec" || sub == "exec/stream") && r.Method == http.MethodPost:
		action = registry.UsageExec
	case sub == "fork" && r.Method == http.MethodPost:
		action = registry.UsageFork
	case sub == "files" && (r.Method == http.MethodGet || r.Method == http.MethodPut),
		sub == "dir" && r.Method == http.MethodGet,
		sub == "shell" && r.Method == http.MethodGet:
	default:
		tenantReject(w, r, http.StatusForbidden, "endpoint not available to tenant API keys")
		return
	}

	owner, err := s.reg.SandboxTenant(r.Context(), id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		tenantReject(w, r, http.StatusInternalServerError, "ownership lookup failed")
		return
	}
	if err != nil || owner != tenant {
		tenantReject(w, r, http.StatusNotFound, errTenantSandboxNotFound.Error())
		return
	}

	switch action {
	case registry.UsageFork:
		s.tenantCreate(w, r, tenant, action, id, next)
	case "":
		next.ServeHTTP(w, r)
	default:
		start := time.Now()
		rec := &statusCapture{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		s.recordUsage(tenant, id, action, rec.status(), time.Since(start))
	}
}

// tenantCreate runs a create or fork and stamps the tenant onto the new
// sandbox before the client can learn its id. A sandbox that cannot be
// stamped is destroyed rather than handed out unowned.
func (s *Server) tenantCreate(w http.ResponseWriter, r *http.Request, tenant, action, parentID string, next http.Handler) {
	start := time.Now()
	buf := newBufferedResponse()
	next.ServeHTTP(buf, r)

	childID := ""
	if buf.code >= 200 && buf.code < 300 {
		var sb struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(buf.body.Bytes(), &sb); err != nil || sb.ID == "" {
			err = fmt.Errorf("decode %s response: %v", action, err)
			s.recordUsage(tenant, parentID, action, http.StatusInternalServerError, time.Since(start))
			httpError(w, http.StatusInternalServerError, err)
			return
		}
		childID = sb.ID
		if err := s.reg.SetSandboxTenant(context.Background(), childID, tenant); err != nil {
			log.Printf("[%s] assign tenant %q: %v; destroying", childID, tenant, err)
			_ = s.destroy(context.Background(), childID)
			s.recordUsage(tenant, childID, action, http.StatusInternalServerError, time.Since(start))
			httpError(w, http.StatusInternalServerError, fmt.Errorf("assign sandbox owner: %w", err))
			return
		}
	}
	usageID := childID
	if usageID == "" {
		usageID = parentID
	}
	s.recordUsage(tenant, usageID, action, buf.code, time.Since(start))
	buf.copyTo(w)
}

// tenantList filters GET /sandboxes down to the caller's sandboxes.
func (s *Server) tenantList(w http.ResponseWriter, r *http.Request, tenant string, next http.Handler) {
	buf := newBufferedResponse()
	next.ServeHTTP(buf, r)
	if buf.code != http.StatusOK {
		buf.copyTo(w)
		return
	}
	var all []json.RawMessage
	if err := json.Unmarshal(buf.body.Bytes(), &all); err != nil {
		httpError(w, http.StatusInternalServerError, fmt.Errorf("decode sandbox list: %w", err))
		return
	}
	owned, err := s.reg.TenantSandboxIDs(r.Context(), tenant)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	mine := make([]json.RawMessage, 0, len(owned))
	for _, raw := range all {
		var sb struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &sb) == nil && owned[sb.ID] {
			mine = append(mine, raw)
		}
	}
	writeJSON(w, http.StatusOK, mine)
}

func (s *Server) recordUsage(tenant, sandboxID, action string, status int, d time.Duration) {
	ev := registry.UsageEvent{
		TenantID: tenant, SandboxID: sandboxID, Action: action,
		Status: status, DurationMS: d.Milliseconds(),
	}
	if err := s.reg.RecordUsageEvent(context.Background(), ev); err != nil {
		log.Printf("record usage %s/%s for %q: %v", action, sandboxID, tenant, err)
	}
}

type createKeyRequest struct {
	TenantName string `json:"tenant_name"`
}

// createKeyResponse is the only place a plaintext key is ever returned.
type createKeyResponse struct {
	registry.APIKey
	Key string `json:"api_key"`
}

func (s *Server) handleAdminCreateKey(w http.ResponseWriter, r *http.Request) {
	var body createKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		httpError(w, http.StatusBadRequest, fmt.Errorf("decode body: %w", err))
		return
	}
	if !tenantNameRE.MatchString(body.TenantName) {
		httpError(w, http.StatusBadRequest, errors.New("tenant_name must be 1-64 chars of [A-Za-z0-9._-], starting alphanumeric"))
		return
	}
	k, key, err := s.reg.CreateAPIKey(r.Context(), body.TenantName)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, createKeyResponse{APIKey: k, Key: key})
}

func (s *Server) handleAdminListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.reg.ListAPIKeys(r.Context())
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

func (s *Server) handleAdminRevokeKey(w http.ResponseWriter, r *http.Request) {
	err := s.reg.RevokeAPIKey(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, registry.ErrKeyNotFound):
		httpError(w, http.StatusNotFound, err)
	case err != nil:
		httpError(w, http.StatusInternalServerError, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

type adminUsageResponse struct {
	Usage  []registry.TenantUsage `json:"usage"`
	Recent []registry.UsageEvent  `json:"recent"`
}

func (s *Server) handleAdminUsage(w http.ResponseWriter, r *http.Request) {
	tenant := r.URL.Query().Get("tenant")
	usage, err := s.reg.TenantUsage(r.Context(), tenant)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	recent, err := s.reg.RecentUsageEvents(r.Context(), tenant, 50)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, adminUsageResponse{Usage: usage, Recent: recent})
}

// statusCapture records the status of a streamed response. Unwrap keeps
// hijacking and flushing reachable through http.NewResponseController.
type statusCapture struct {
	http.ResponseWriter
	code int
}

func (c *statusCapture) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *statusCapture) Write(p []byte) (int, error) {
	if c.code == 0 {
		c.code = http.StatusOK
	}
	return c.ResponseWriter.Write(p)
}

func (c *statusCapture) Flush() { _ = http.NewResponseController(c.ResponseWriter).Flush() }

func (c *statusCapture) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *statusCapture) status() int {
	if c.code == 0 {
		return http.StatusOK
	}
	return c.code
}

// bufferedResponse holds a whole response so it can be inspected before it
// is released to the client.
type bufferedResponse struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func newBufferedResponse() *bufferedResponse {
	return &bufferedResponse{header: http.Header{}}
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(code int) {
	if b.code == 0 {
		b.code = code
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.code == 0 {
		b.code = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *bufferedResponse) copyTo(w http.ResponseWriter) {
	for k, vs := range b.header {
		w.Header()[k] = vs
	}
	if b.code == 0 {
		b.code = http.StatusOK
	}
	w.WriteHeader(b.code)
	_, _ = w.Write(b.body.Bytes())
}
