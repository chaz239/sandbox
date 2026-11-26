package server

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestWaitlistRateLimiter(t *testing.T) {
	var l rateLimiter
	now := time.Now()
	for i := 0; i < waitlistLimit; i++ {
		if !l.allow("1.2.3.4", now) {
			t.Fatalf("request %d rejected", i)
		}
	}
	if l.allow("1.2.3.4", now) {
		t.Fatal("over-limit request allowed")
	}
	if !l.allow("5.6.7.8", now) {
		t.Fatal("other client rejected")
	}
	if !l.allow("1.2.3.4", now.Add(waitlistWindow+time.Second)) {
		t.Fatal("not reset after window")
	}
}

func TestClientIPTrustsOnlyLocalProxy(t *testing.T) {
	r := httptest.NewRequest("POST", "/waitlist", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9")
	if got := clientIP(r); got != "203.0.113.9" {
		t.Fatalf("behind proxy: %q", got)
	}
	r.RemoteAddr = "198.51.100.1:5000"
	if got := clientIP(r); got != "198.51.100.1" {
		t.Fatalf("direct: %q", got)
	}
}

func TestPublicRoutes(t *testing.T) {
	for _, c := range []struct {
		method, path string
		public       bool
	}{
		{"GET", "/", true}, {"GET", "/favicon.svg", true}, {"GET", "/og-image.png", true}, {"GET", "/public/stats", true}, {"POST", "/waitlist", true},
		{"GET", "/dashboard", true}, {"GET", "/waitlist", false}, {"POST", "/", false},
		{"GET", "/sandboxes", false}, {"GET", "/admin/waitlist", false}, {"GET", "/assets/x.js", false},
	} {
		if got := isPublicRoute(httptest.NewRequest(c.method, c.path, nil)); got != c.public {
			t.Errorf("%s %s public = %v", c.method, c.path, got)
		}
	}
}
