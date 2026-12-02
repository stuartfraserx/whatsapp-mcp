package server_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fmflurry/whatsapp-mcp/internal/server"
)

func TestDownloads(t *testing.T) {
	dir := t.TempDir()
	content := "download contents"
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	h := server.NewHTTPHandlerWithDir(newMCP(t), "s3cret-token-value", dir)
	cases := []struct {
		method, path, token string
		status              int
		body                string
	}{
		{"GET", "/downloads/file.txt", "", 401, ""},
		{"GET", "/downloads/file.txt", "wrong", 401, ""},
		{"GET", "/downloads/../etc/passwd", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/foo/bar", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/foo%5Cbar", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/..", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/a..b", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/", "s3cret-token-value", 400, ""},
		{"GET", "/downloads", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/escape", "s3cret-token-value", 400, ""},
		{"GET", "/downloads/missing", "s3cret-token-value", 404, ""},
		{"GET", "/downloads/folder", "s3cret-token-value", 404, ""},
		{"GET", "/downloads/file.txt", "s3cret-token-value", 200, content},
		{"HEAD", "/downloads/file.txt", "s3cret-token-value", 200, ""},
		{"POST", "/downloads/file.txt", "s3cret-token-value", 405, ""},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path+" "+tc.token, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %q", w.Code, tc.status, w.Body.String())
			}
			if tc.status == 200 && w.Body.String() != tc.body {
				t.Errorf("body = %q, want %q", w.Body.String(), tc.body)
			}
			if tc.method == "HEAD" && w.Header().Get("Content-Length") != "17" {
				t.Errorf("Content-Length = %q", w.Header().Get("Content-Length"))
			}
		})
	}
	t.Run("unconfigured", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/downloads/file.txt", nil)
		req.Header.Set("Authorization", "Bearer s3cret-token-value")
		w := httptest.NewRecorder()
		server.NewHTTPHandler(newMCP(t), "s3cret-token-value").ServeHTTP(w, req)
		if w.Code != 404 {
			t.Fatalf("status = %d", w.Code)
		}
	})
}
