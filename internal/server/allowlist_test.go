package server_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fmflurry/whatsapp-mcp/internal/notify"
	"github.com/fmflurry/whatsapp-mcp/internal/server"
)

func TestAllowlistAPI(t *testing.T) {
	a, err := notify.NewAllowlist(filepath.Join(t.TempDir(), "dm.json"), []string{"573132691976"})
	if err != nil {
		t.Fatal(err)
	}
	h := server.NewHTTPHandlerWithRoutes(newMCP(t), "tok-tok-tok", "", map[string]http.Handler{server.AllowlistPath: server.AllowlistHandler(a)})
	do := func(method, token, body string) (int, string) {
		r := httptest.NewRequest(method, server.AllowlistPath, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if c, _ := do("GET", "", ""); c != 401 {
		t.Fatalf("unauth %d", c)
	}
	if c, b := do("GET", "tok-tok-tok", ""); c != 200 || !strings.Contains(b, "573132691976") {
		t.Fatalf("get %d %s", c, b)
	}
	if c, b := do("PATCH", "tok-tok-tok", `{"add":["573136312992"],"remove":["573132691976"]}`); c != 200 || strings.Contains(b, "573132691976") || !strings.Contains(b, "573136312992") {
		t.Fatalf("patch %d %s", c, b)
	}
	if c, b := do("PUT", "tok-tok-tok", `{"phones":["573126909135","573132691976"]}`); c != 200 || !strings.Contains(b, "573126909135") {
		t.Fatalf("put %d %s", c, b)
	}
	if c, _ := do("PUT", "tok-tok-tok", `{"phones":["x"]}`); c != 400 {
		t.Fatalf("bad phone %d", c)
	}
	if c, _ := do("DELETE", "tok-tok-tok", ""); c != 405 {
		t.Fatalf("method %d", c)
	}
	if !a.Contains("573126909135") {
		t.Fatal("not applied")
	}
}
