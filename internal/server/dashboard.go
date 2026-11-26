package server

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
)

//go:embed dashboard/index.html dashboard/app.js
var dashboardFS embed.FS

// The dashboard page is public; it holds no data and authenticates its own
// API calls with the admin token the operator types in. Scripts load only
// from this origin, so a stored tenant or sandbox name cannot run as code.
const dashboardCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func isDashboardAsset(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		(r.URL.Path == "/dashboard" || r.URL.Path == "/dashboard/app.js")
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	serveDashboardFile(w, "dashboard/index.html", "text/html; charset=utf-8")
}

func (s *Server) handleDashboardJS(w http.ResponseWriter, r *http.Request) {
	serveDashboardFile(w, "dashboard/app.js", "text/javascript; charset=utf-8")
}

func serveDashboardFile(w http.ResponseWriter, name, contentType string) {
	b, err := dashboardFS.ReadFile(name)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Security-Policy", dashboardCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// handleAdminSandboxes is GET /sandboxes with each row's owning tenant added
// ("" = created with the admin token or the local socket).
func (s *Server) handleAdminSandboxes(w http.ResponseWriter, r *http.Request) {
	buf := newBufferedResponse()
	s.handleList(buf, r)
	if buf.code != http.StatusOK {
		buf.copyTo(w)
		return
	}
	var rows []map[string]any
	if err := json.Unmarshal(buf.body.Bytes(), &rows); err != nil {
		httpError(w, http.StatusInternalServerError, fmt.Errorf("decode sandbox list: %w", err))
		return
	}
	owners, err := s.reg.SandboxTenants(r.Context())
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	for _, row := range rows {
		id, _ := row["id"].(string)
		row["tenant_id"] = owners[id]
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, rows)
}
