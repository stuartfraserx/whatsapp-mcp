// Package server exposes the MCP server over stdio and authenticated HTTP.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fmflurry/whatsapp-mcp/internal/config"
	"github.com/fmflurry/whatsapp-mcp/internal/datadir"
	"github.com/fmflurry/whatsapp-mcp/internal/tools"
)

const (
	mcpPath           = "/mcp"
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second

	// The authenticated endpoint supports 64 MiB uploads encoded as base64.
	maxMCPRequestBodyBytes = 96 << 20
)

const instructions = "Reads and sends messages on the user's personal WhatsApp account. " +
	"Read tools use a local copy of the user's messages. " +
	"Never send a message unless the user explicitly asked for that exact message to that exact recipient."

// NewMCPServer builds the MCP server with all tools registered.
func NewMCPServer(version string, d tools.Deps) *mcp.Server {
	s := mcp.NewServer(
		&mcp.Implementation{Name: "whatsapp-mcp", Version: version},
		&mcp.ServerOptions{Instructions: instructions, Logger: withoutShutdownErrors(d.Log)},
	)
	tools.Register(s, d)
	return s
}

// withoutShutdownErrors wraps l so that the SDK's error records for a
// cancelled run or an input that simply closed are not logged: both are
// regular shutdowns of a stdio server. A nil l stays nil.
func withoutShutdownErrors(l *slog.Logger) *slog.Logger {
	if l == nil {
		return nil
	}
	return slog.New(shutdownFilter{l.Handler()})
}

type shutdownFilter struct{ slog.Handler }

func (f shutdownFilter) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelError && isShutdownRecord(r) {
		return nil
	}
	return f.Handler.Handle(ctx, r)
}

func (f shutdownFilter) WithAttrs(attrs []slog.Attr) slog.Handler {
	return shutdownFilter{f.Handler.WithAttrs(attrs)}
}

func (f shutdownFilter) WithGroup(name string) slog.Handler {
	return shutdownFilter{f.Handler.WithGroup(name)}
}

func isShutdownRecord(r slog.Record) bool {
	if r.Message != "server run cancelled" && r.Message != "server session ended with error" {
		return false
	}
	clean := false
	r.Attrs(func(a slog.Attr) bool {
		if err, ok := a.Value.Any().(error); ok && a.Key == "error" {
			clean = errors.Is(err, context.Canceled) || errors.Is(err, io.EOF)
		}
		return true
	})
	return clean
}

// RunStdio serves s over the given streams until they close or ctx ends. A
// cancelled ctx or a closed input is a clean shutdown.
func RunStdio(ctx context.Context, s *mcp.Server, in io.ReadCloser, out io.WriteCloser) error {
	err := s.Run(ctx, &mcp.IOTransport{Reader: in, Writer: out})
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// NewHTTPHandler returns the streamable HTTP handler for s, mounted at /mcp
// with an unauthenticated GET /healthz. All other paths require a nonempty
// bearer token. DNS-rebinding protection stays enabled.
func NewHTTPHandler(s *mcp.Server, token string, connected ...func() bool) http.Handler {
	return NewHTTPHandlerWithDir(s, token, "", connected...)
}

// NewHTTPHandlerWithDir also serves authenticated downloads from downloadDir.
func NewHTTPHandlerWithDir(s *mcp.Server, token, downloadDir string, connected ...func() bool) http.Handler {
	return NewHTTPHandlerWithRoutes(s, token, downloadDir, nil, connected...)
}

// NewHTTPHandlerWithRoutes also mounts extra bearer-authenticated routes
// (exact path -> handler), e.g. the direct-chat allowlist API.
func NewHTTPHandlerWithRoutes(s *mcp.Server, token, downloadDir string, routes map[string]http.Handler, connected ...func() bool) http.Handler {
	var h http.Handler = mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{MaxRequestBodyBytes: maxMCPRequestBodyBytes},
	)
	mux := http.NewServeMux()
	mux.Handle(mcpPath, h)
	downloads := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveDownload(w, r, downloadDir)
	})
	for path, h := range routes {
		mux.Handle(path, h)
	}
	mux.Handle("/downloads", downloads)
	mux.Handle("/downloads/", downloads)
	// ServeMux cleans paths before routing, which would redirect unsafe names.
	// Dispatch downloads first so they can be rejected without normalization.
	authenticated := bearerAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/downloads" || strings.HasPrefix(r.URL.Path, "/downloads/") {
			downloads.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}), token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			online := len(connected) > 0 && connected[0]()
			_ = json.NewEncoder(w).Encode(struct {
				OK        bool `json:"ok"`
				Connected bool `json:"connected"`
			}{true, online})
			return
		}
		authenticated.ServeHTTP(w, r)
	})
}

func serveDownload(w http.ResponseWriter, r *http.Request, dir string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/downloads")
	name = strings.TrimPrefix(name, "/")
	path, err := datadir.SafeJoin(dir, name)
	if err != nil || strings.Contains(name, "..") {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	if dir == "" {
		http.NotFound(w, r)
		return
	}
	// Distinguish an escaping symlink from missing or non-regular files.
	if resolved, err := filepath.EvalSymlinks(path); err == nil && !datadir.Within(dir, resolved) {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	rootPath, rel, err := datadir.LocateInside(path, dir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	file, err := root.Open(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func bearerAuth(next http.Handler, token string) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := sha256.Sum256([]byte(bearerToken(r)))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 || token == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}

// Listen opens a TCP listener on a validated literal IP address. Port 0 is
// accepted so callers can pick a free port.
func Listen(addr string) (net.Listener, error) {
	check := addr
	if host, port, err := net.SplitHostPort(addr); err == nil && port == "0" {
		check = net.JoinHostPort(host, "1")
	}
	if err := config.ValidateListenHTTPAddr(check); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", addr, err)
	}
	return ln, nil
}

// ServeHTTP listens on addr and serves h until ctx ends, then shuts down
// gracefully.
func ServeHTTP(ctx context.Context, addr string, h http.Handler) error {
	ln, err := Listen(addr)
	if err != nil {
		return err
	}
	return Serve(ctx, ln, h)
}

// Serve serves h on ln until ctx ends, then shuts down gracefully. It always
// closes ln.
func Serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: readHeaderTimeout}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
	}
	<-errCh
	return nil
}

// ListenFallback tries consecutive loopback ports only after EADDRINUSE.
func ListenFallback(addr string, fallback int, log *slog.Logger) (net.Listener, error) {
	if fallback < 0 || fallback > 50 {
		return nil, errors.New("http port fallback must be 0..50")
	}
	if err := config.ValidateListenHTTPAddr(addr); err != nil {
		return nil, err
	}
	host, port, _ := net.SplitHostPort(addr)
	first, _ := strconv.Atoi(port)
	last := min(first+fallback, 65535)
	var busy []string
	for n := first; n <= last; n++ {
		candidate := net.JoinHostPort(host, strconv.Itoa(n))
		ln, err := Listen(candidate)
		if err == nil {
			if len(busy) > 0 && log != nil {
				log.Warn("HTTP ports busy; using fallback", "busy_ports", busy, "http_addr", ln.Addr().String())
			}
			return ln, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, err
		}
		busy = append(busy, strconv.Itoa(n))
	}
	return nil, fmt.Errorf("listen on HTTP ports %s:%d..%d: address already in use (all in use)", host, first, last)
}
