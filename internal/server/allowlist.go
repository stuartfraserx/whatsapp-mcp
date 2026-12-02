package server

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fmflurry/whatsapp-mcp/internal/notify"
)

// AllowlistPath is the authenticated route for the direct-chat webhook allowlist.
const AllowlistPath = "/webhook/dm-allowlist"

// AllowlistHandler serves GET (read), PUT {"phones":[...]} (replace) and
// PATCH {"add":[...],"remove":[...]}. It must be mounted behind bearer auth.
// Responses only ever contain the allowlist itself.
func AllowlistHandler(a *notify.Allowlist) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		write := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		bad := func(msg string) { write(http.StatusBadRequest, map[string]string{"error": msg}) }
		body := func(v any) bool {
			dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
			dec.DisallowUnknownFields()
			if err := dec.Decode(v); err != nil {
				bad("invalid JSON body")
				return false
			}
			return true
		}
		switch r.Method {
		case http.MethodGet:
			write(http.StatusOK, a.State())
		case http.MethodPut:
			var in struct {
				Phones []string `json:"phones"`
			}
			if !body(&in) {
				return
			}
			st, err := a.Replace(in.Phones)
			if err != nil {
				bad(err.Error())
				return
			}
			write(http.StatusOK, st)
		case http.MethodPatch:
			var in struct {
				Add    []string `json:"add"`
				Remove []string `json:"remove"`
			}
			if !body(&in) {
				return
			}
			st, err := a.Patch(in.Add, in.Remove)
			if err != nil {
				bad(err.Error())
				return
			}
			write(http.StatusOK, st)
		default:
			w.Header().Set("Allow", "GET, PUT, PATCH")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

// NewHTTPHandlerWithAllowlist is NewHTTPHandlerWithDir plus the authenticated
// direct-chat allowlist API at AllowlistPath.
func NewHTTPHandlerWithAllowlist(s *mcp.Server, token, downloadDir string, a *notify.Allowlist, connected ...func() bool) http.Handler {
	return NewHTTPHandlerWithRoutes(s, token, downloadDir, map[string]http.Handler{AllowlistPath: AllowlistHandler(a)}, connected...)
}
