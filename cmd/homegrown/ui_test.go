package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// The port is open to every program and website on this computer.
func TestUIHandler(t *testing.T) {
	c := &cli{login: filepath.Join(t.TempDir(), "login.json"), socket: "/nowhere"}
	h := c.uiHandler("right")
	for _, tc := range []struct {
		path, key string
		code      int
	}{
		{"/api/v1/me", "", 401},
		{"/api/v1/me", "wrong", 401},
		{"/api/v1/me", "right", 502}, // no garden here
		{"/ui.go", "", 404},
		{"/assets/", "", 404},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		if tc.key != "" {
			r.Header.Set("X-Homegrown-Web", tc.key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s with %q: %d, want %d", tc.path, tc.key, w.Code, tc.code)
		}
		if !strings.HasPrefix(tc.path, "/api") && !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self';") {
			t.Errorf("%s has no policy", tc.path)
		}
	}
}
