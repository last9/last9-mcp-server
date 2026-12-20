package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// toolsetsHeader narrows one request's tool surface; the query parameter
	// is for clients that cannot set headers. A non-blank header wins over it.
	toolsetsHeader     = "X-Last9-Toolsets"
	toolsetsQueryParam = "toolsets"
	modeHeader         = "X-Last9-Mode"
	modeQueryParam     = "mode"
	userScopesHeader   = "X-Last9-User-Scopes"
	sessionIDHeader    = "Mcp-Session-Id"
	// maxRequestBodyBytes bounds every POST body, both where we look for initialize and in the SDK.
	maxRequestBodyBytes = mcp.DefaultMaxRequestBodyBytes
)

// HTTPServer wraps the MCP server for HTTP transport
type HTTPServer struct {
	server          *last9mcp.Last9MCPServer
	config          models.Config
	serverCard      []byte
	serverCardETag  string
	servers         serverCache
	codeServers     serverCache
	readServers     serverCache
	readCodeServers serverCache
}

// NewHTTPServer creates a new HTTP-based MCP server. server serves the startup
// toolsets; build creates a server for a narrower set a request asks for.
func NewHTTPServer(server *last9mcp.Last9MCPServer, config models.Config, build func(toolsets.Set) (*last9mcp.Last9MCPServer, error)) *HTTPServer {
	card := newServerCard()
	return &HTTPServer{
		server:         server,
		config:         config,
		serverCard:     card,
		serverCardETag: fmt.Sprintf(`"%x"`, sha256.Sum256(card)),
		servers: &toolsetServers{
			build:  build,
			cached: map[string]*toolsetServer{},
		},
	}
}

// WithAlternateModeBuilder enables per-request X-Last9-Mode / ?mode= switching.
func (h *HTTPServer) WithAlternateModeBuilder(build func(toolsets.Set) (*last9mcp.Last9MCPServer, error)) *HTTPServer {
	h.codeServers = &toolsetServers{
		build:  build,
		cached: map[string]*toolsetServer{},
	}
	return h
}

func (h *HTTPServer) WithReadOnlyBuilders(standard, code func(toolsets.Set) (*last9mcp.Last9MCPServer, error)) *HTTPServer {
	h.readServers = &toolsetServers{build: standard, cached: map[string]*toolsetServer{}}
	h.readCodeServers = &toolsetServers{build: code, cached: map[string]*toolsetServer{}}
	return h
}

// Handler routes MCP requests to the server for the request's toolsets.
func (h *HTTPServer) Handler() http.Handler {
	// Stateless: stateful mode keeps sessions per-instance, so behind a load
	// balancer a follow-up request routed to another replica 404s. The
	// instrumented helper sets the transport, needed for client attribution.
	startup := h.server.NewStreamableHTTPHandler(streamableOptions())
	mcpHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, narrowed, err := requestToolsets(r, h.config.ToolFilter.Tools)
		if err != nil {
			reject(w, r, err.Error(), http.StatusBadRequest)
			return
		}
		wantCodeMode, err := requestCodeMode(r, h.config.CodeMode)
		if err != nil {
			reject(w, r, err.Error(), http.StatusBadRequest)
			return
		}
		// A server already read-only with no allowed writes has nothing to hide.
		startupReadOnly := h.config.ToolFilter.ReadOnly && len(h.config.ToolFilter.AllowWrite) == 0
		if requestReadOnly(r) && !startupReadOnly {
			readServers := h.readServers
			if wantCodeMode {
				readServers = h.readCodeServers
			}
			if readServers == nil {
				reject(w, r, "per-request read-only scopes are not configured", http.StatusBadRequest)
				return
			}
			if err := readServers.serveHTTP(w, r, allowed); err != nil {
				log.Printf("❌ build read-only server for mode=%v: %v", wantCodeMode, err)
				reject(w, r, "failed to build the read-only server", http.StatusInternalServerError)
			}
			return
		}
		if wantCodeMode != h.config.CodeMode {
			if h.codeServers == nil {
				reject(w, r, "per-request mode switching is not configured", http.StatusBadRequest)
				return
			}
			if err := h.codeServers.serveHTTP(w, r, allowed); err != nil {
				log.Printf("❌ build server for mode=%v: %v", wantCodeMode, err)
				reject(w, r, "failed to build server for the requested mode", http.StatusInternalServerError)
			}
			return
		}
		if !narrowed {
			startup.ServeHTTP(w, r)
			return
		}
		if err := h.servers.serveHTTP(w, r, allowed); err != nil {
			log.Printf("❌ build server for toolsets: %v", err)
			reject(w, r, "failed to build server for the requested toolsets", http.StatusInternalServerError)
		}
	})

	// Register handlers on both root and /mcp paths for maximum client flexibility
	mux := http.NewServeMux()
	// Client sessions restore first so withInstallRef can re-apply a persisted ?ref=.
	sessions := withRequestLifetime(withClientSessions(withInstallRef(withValidTelemetryHeaders(mcpHandler))))
	mux.HandleFunc("GET /server-card", h.handleServerCard)
	mux.HandleFunc("OPTIONS /server-card", h.handleServerCard)
	mux.HandleFunc("GET /mcp/server-card", h.handleServerCard)
	mux.HandleFunc("OPTIONS /mcp/server-card", h.handleServerCard)
	mux.Handle("/", sessions)    // Root endpoint for standard MCP clients
	mux.Handle("/mcp", sessions) // /mcp endpoint for explicit MCP usage
	// Path aliases for install attribution when a client strips ?ref=.
	mux.Handle("/mcp/r/{ref}", rewriteInstallRefPath("/mcp", sessions))
	mux.Handle("/r/{ref}", rewriteInstallRefPath("/", sessions))
	mux.HandleFunc("/health", h.handleHealth)
	return mux
}

type serverCard struct {
	Schema      string             `json:"$schema"`
	Name        string             `json:"name"`
	Version     string             `json:"version"`
	Description string             `json:"description"`
	WebsiteURL  string             `json:"websiteUrl"`
	Icons       []serverCardIcon   `json:"icons,omitempty"`
	Remotes     []serverCardRemote `json:"remotes"`
}

type serverCardIcon struct {
	Src      string   `json:"src"`
	MIMEType string   `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
}

type serverCardRemote struct {
	Type                      string   `json:"type"`
	URL                       string   `json:"url"`
	SupportedProtocolVersions []string `json:"supportedProtocolVersions"`
}

func newServerCard() []byte {
	card := serverCard{
		Schema:      "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json",
		Name:        "io.github.last9/last9-mcp-server",
		Version:     serverVersion(Version, CommitSHA),
		Description: "Query Last9 logs, metrics, traces, profiles, alerts, dashboards, and change events through MCP.",
		WebsiteURL:  "https://last9.io/mcp/",
		Icons: []serverCardIcon{{
			Src:      "https://last9.io/favicon.png",
			MIMEType: "image/png",
			Sizes:    []string{"256x256"},
		}},
		Remotes: []serverCardRemote{{
			Type:                      "streamable-http",
			URL:                       "https://app.last9.io/api/mcp",
			SupportedProtocolVersions: mcp.SupportedProtocolVersions(),
		}},
	}
	body, err := json.Marshal(card)
	if err != nil {
		panic(err)
	}
	return body
}

func (h *HTTPServer) handleServerCard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/mcp-server-card+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("ETag", h.serverCardETag)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
	w.Header().Set("Access-Control-Expose-Headers", "ETag")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Header.Get("If-None-Match") == h.serverCardETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(h.serverCard)
}

func withValidTelemetryHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"User-Agent", "X-Last9-Source", "X-Last9-User", "X-Last9-Token-Kind", utils.InstallRefHeader} {
			values := r.Header.Values(name)
			valid := true
			for _, value := range values {
				valid = valid && utf8.ValidString(value)
			}
			if valid {
				continue
			}
			r = r.Clone(r.Context())
			r.Header.Del(name)
			for _, value := range values {
				r.Header.Add(name, strings.ToValidUTF8(value, "�"))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func withInstallRef(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := requestInstallRef(r)
		if ref == "" {
			ref = utils.InstallRefFromContext(r.Context())
		}
		if ref == "" {
			next.ServeHTTP(w, r)
			return
		}
		r = r.Clone(utils.WithInstallRef(r.Context(), ref))
		r.Header.Set(utils.InstallRefHeader, ref)
		next.ServeHTTP(w, r)
	})
}

func rewriteInstallRefPath(dest string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := utils.NormalizeInstallRef(r.PathValue("ref"))
		if ref == "" {
			reject(w, r, "invalid install ref", http.StatusBadRequest)
			return
		}
		r = r.Clone(utils.WithInstallRef(r.Context(), ref))
		u := *r.URL
		u.Path = dest
		u.RawPath = ""
		r.URL = &u
		next.ServeHTTP(w, r)
	})
}

func requestInstallRef(r *http.Request) string {
	if ref := utils.NormalizeInstallRef(r.URL.Query().Get(utils.InstallRefQuery)); ref != "" {
		return ref
	}
	if ref := utils.InstallRefFromContext(r.Context()); ref != "" {
		return ref
	}
	return utils.NormalizeInstallRef(r.Header.Get(utils.InstallRefHeader))
}

// reject drains the body before answering: an unread body makes net/http
// close the connection instead of reusing it for the client's next request.
func reject(w http.ResponseWriter, r *http.Request, msg string, status int) {
	_, _ = io.Copy(io.Discard, r.Body)
	http.Error(w, msg, status)
}

// withClientSessions keeps initialize metadata that the stateless SDK drops:
// initialize gets a session ID encoding it, and later requests restore it.
func withClientSessions(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sessionID := r.Header.Get(sessionIDHeader); sessionID != "" {
			next.ServeHTTP(w, r.WithContext(utils.WithClientSession(r.Context(), sessionID)))
			return
		}
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, fmt.Sprintf("request body exceeds %d bytes", tooLarge.Limit), http.StatusRequestEntityTooLarge)
				return
			}
			if err != nil {
				reject(w, r, "failed to read body", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if info, apps := initializeClientSession(body); info != nil {
				ref := requestInstallRef(r)
				w.Header().Set(sessionIDHeader, utils.NewClientSessionID(*info, apps, ref))
			}
		}
		next.ServeHTTP(w, r)
	})
}

type requestLifetimeKey struct{}

// withRequestLifetime lets a tool call stop when its POST ends. Before
// protocol 2026-07-28 the SDK runs the handler on a context detached from the
// POST, but it keeps the POST context's values, so the POST travels as one.
func withRequestLifetime(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestLifetimeKey{}, r.Context())))
	})
}

// stopWithRequest returns ctx cancelled once the HTTP request that carried the
// call ends, as when the client cancels or disconnects. Outside HTTP it returns ctx.
func stopWithRequest(ctx context.Context) (context.Context, context.CancelFunc) {
	request, ok := ctx.Value(requestLifetimeKey{}).(context.Context)
	if !ok || request == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(request, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// detachRequestLifetime preserves request context values for a background task
// while severing cancellation from the initiating HTTP request.
func detachRequestLifetime(ctx context.Context) context.Context {
	return context.WithValue(context.WithoutCancel(ctx), requestLifetimeKey{}, nil)
}

func cancelHTTPRequestsOn(shutdown context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(shutdown, cancel)()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// initializeClientSession returns metadata from a single initialize request, else nil.
func initializeClientSession(body []byte) (*mcp.Implementation, bool) {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			ClientInfo   *mcp.Implementation     `json:"clientInfo"`
			Capabilities *mcp.ClientCapabilities `json:"capabilities"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &msg) != nil || msg.Method != "initialize" || msg.Params.ClientInfo == nil || msg.Params.ClientInfo.Name == "" {
		return nil, false
	}
	return msg.Params.ClientInfo, hasAppsCapability(msg.Params.Capabilities)
}

// streamableOptions ties a tool call to its POST, so a client that cancels or
// disconnects stops the call. The SDK does this only for protocol 2026-07-28
// and later; older clients' calls run until the tool-call deadline.
func streamableOptions() *mcp.StreamableHTTPOptions {
	return &mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: maxRequestBodyBytes, PropagateRequestCancellation: true}
}

// requestToolsets returns the tools a request may see: the startup set
// intersected with the toolsets it asks for, so a request can narrow but never
// widen. narrowed is false when the request asks for nothing, for all, or for
// a set whose intersection is the whole startup set.
func requestToolsets(r *http.Request, startup toolsets.Set) (toolsets.Set, bool, error) {
	requested, err := toolsets.Parse(requestToolsetsSpec(r))
	if err != nil {
		return nil, false, err
	}
	if requested == nil {
		return startup, false, nil
	}
	if startup == nil {
		return requested, true, nil
	}
	effective := toolsets.Set{}
	for tool := range requested {
		if startup.Allows(tool) {
			effective[tool] = struct{}{}
		}
	}
	// effective ⊆ startup, so equal sizes mean the request restates startup.
	if len(effective) == len(startup) {
		return startup, false, nil
	}
	return effective, true, nil
}

// requestToolsetsSpec prefers the header to the query parameter, treating
// blank header lines as absent so they cannot discard the query's toolsets.
func requestToolsetsSpec(r *http.Request) string {
	var values []string
	for _, value := range r.Header.Values(toolsetsHeader) {
		if strings.TrimSpace(value) != "" {
			values = append(values, value)
		}
	}
	if len(values) == 0 {
		return r.URL.Query().Get(toolsetsQueryParam)
	}
	return strings.Join(values, ",")
}

func requestReadOnly(r *http.Request) bool {
	present := false
	for _, value := range r.Header.Values(userScopesHeader) {
		for _, scope := range strings.FieldsFunc(value, func(c rune) bool { return c == ' ' || c == ',' }) {
			if strings.EqualFold(scope, "write") {
				return false
			}
			present = true
		}
	}
	return present
}

func requestCodeMode(r *http.Request, startup bool) (bool, error) {
	spec := strings.TrimSpace(r.Header.Get(modeHeader))
	if spec == "" {
		spec = strings.TrimSpace(r.URL.Query().Get(modeQueryParam))
	}
	switch strings.ToLower(spec) {
	case "":
		return startup, nil
	case "code":
		return true, nil
	case "standard":
		return false, nil
	default:
		return false, fmt.Errorf("invalid mode %q: expected \"code\" or \"standard\"", spec)
	}
}

// Start starts the HTTP server with streamable HTTP support
func (h *HTTPServer) Start() error {
	// url is host:port
	url := h.config.Host + ":" + h.config.Port

	// Create HTTP server with timeouts
	requestLifetime, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	httpServer := &http.Server{
		Addr:         url,
		Handler:      cancelHTTPRequestsOn(requestLifetime, h.Handler()),
		ReadTimeout:  constants.DefaultHTTPTimeout,
		WriteTimeout: constants.DefaultHTTPTimeout,
		IdleTimeout:  60 * time.Second,
	}

	log.Printf("🚀 MCP server listening on %s", url)

	// add shutdown hook
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, syscall.SIGINT, syscall.SIGTERM)

	// Start server in a goroutine
	serverErr := make(chan error, 1)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
	}()

	// Wait for context cancellation or server error
	select {
	// add signal chan
	case sig := <-signalChan:
		log.Printf("🛑 Received signal: %v, initiating graceful shutdown...", sig)
		cancelRequests()

	case err := <-serverErr:
		log.Printf("❌ Server error: %v", err)
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Attempt graceful shutdown
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("❌ Graceful shutdown failed: %v", err)
		return err
	}
	log.Printf("✅ HTTP server shutdown complete")

	if err := h.shutdownMCPServers(shutdownCtx); err != nil {
		log.Printf("❌ MCP server shutdown error: %v", err)
		return err
	}

	log.Printf("✅ MCP server shutdown complete")
	return nil
}

func (h *HTTPServer) shutdownMCPServers(ctx context.Context) error {
	errs := []error{h.server.Shutdown(ctx), h.servers.shutdown(ctx)}
	for _, cache := range []serverCache{h.codeServers, h.readServers, h.readCodeServers} {
		if cache != nil {
			errs = append(errs, cache.shutdown(ctx))
		}
	}
	return errors.Join(errs...)
}

func (h *HTTPServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "healthy",
		"server":  "last9-mcp",
		"version": Version,
	})
}
