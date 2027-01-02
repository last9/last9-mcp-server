package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/events"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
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
	verifier        *userTokenVerifier
	eventsMu        sync.Mutex
	eventsManagers  map[string]*events.Manager
	eventsOverride  *events.Manager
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
		verifier:       newUserTokenVerifier(apiUserTokenCheck(config)),
		eventsManagers: map[string]*events.Manager{},
	}
}

// WithEventsManagerForTests overrides the events manager used by HTTP events/stream.
func (h *HTTPServer) WithEventsManagerForTests(manager *events.Manager) *HTTPServer {
	h.eventsOverride = manager
	return h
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
		if h.tryServeEventsStream(w, r, allowed) {
			return
		}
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
		if ref != "" {
			r = r.Clone(utils.WithInstallRef(r.Context(), ref))
			r.Header.Set(utils.InstallRefHeader, ref)
		}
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
		u.Path, u.RawPath = dest, ""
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

type cachedPostBodyKey struct{}

type cachedPostBody struct {
	body          []byte
	methodChecked bool
	method        string
}

var (
	initializeNeedle   = []byte("initialize")
	eventsStreamNeedle = []byte("events/")
	jsonUnicodeEscape  = []byte(`\u`)
	jsonSlashEscape    = []byte(`\/`)
)

// In valid JSON, neither target can appear without its raw ASCII bytes unless
// escaped with \uXXXX (or \/ for the slash in events/stream).
func mayContainMethod(body, needle []byte, allowSlashEscape bool) bool {
	if bytes.Contains(body, needle) {
		return true
	}
	if allowSlashEscape && bytes.Contains(body, jsonSlashEscape) {
		return true
	}
	return bytes.Contains(body, jsonUnicodeEscape)
}

func wantsEventsStreamCheck(r *http.Request) bool {
	mcpMethod := strings.TrimSpace(r.Header.Get("Mcp-Method"))
	return mcpMethod == "" || mcpMethod == "events/stream" || namesEventInHeader(mcpMethod)
}

// maxBodyPrealloc caps the buffer reserved from Content-Length: this runs before
// auth, so a client must not pin the full body limit without sending the bytes.
const maxBodyPrealloc = 64 << 10

// readBoundedBody is io.ReadAll under the SDK body limit, pre-sized from
// Content-Length (+1 so a body of exactly that length needs no regrowth to see EOF).
// The cap applies before the +1: net/http accepts Content-Length up to MaxInt64.
func readBoundedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	limited := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	size := int64(512)
	if r.ContentLength > 0 {
		size = min(r.ContentLength, maxBodyPrealloc-1) + 1
	}
	buf := make([]byte, 0, size)
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := limited.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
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
			body, err := readBoundedBody(w, r)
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
			cached := &cachedPostBody{body: body}
			needInit := mayContainMethod(body, initializeNeedle, false)
			needEvents := wantsEventsStreamCheck(r) && mayContainMethod(body, eventsStreamNeedle, true)
			if needInit || needEvents {
				method, info, apps := parsePostSessionEnvelope(body)
				cached.methodChecked = true
				cached.method = method
				if info != nil {
					w.Header().Set(sessionIDHeader, utils.NewClientSessionID(*info, apps, requestInstallRef(r)))
				}
			}
			r = r.WithContext(context.WithValue(r.Context(), cachedPostBodyKey{}, cached))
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
	if !ok {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(request, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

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

func parsePostSessionEnvelope(body []byte) (string, *mcp.Implementation, bool) {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			ClientInfo   *mcp.Implementation     `json:"clientInfo"`
			Capabilities *mcp.ClientCapabilities `json:"capabilities"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &msg) != nil {
		return "", nil, false
	}
	if msg.Method != "initialize" || msg.Params.ClientInfo == nil || msg.Params.ClientInfo.Name == "" {
		return msg.Method, nil, false
	}
	return msg.Method, msg.Params.ClientInfo, hasAppsCapability(msg.Params.Capabilities)
}

// initializeClientSession returns metadata from a single initialize request, else nil.
func initializeClientSession(body []byte) (*mcp.Implementation, bool) {
	_, info, apps := parsePostSessionEnvelope(body)
	return info, apps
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

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:         addr,
		Handler:      handler,
		ReadTimeout:  constants.DefaultHTTPTimeout,
		WriteTimeout: constants.HTTPWriteTimeout,
		IdleTimeout:  60 * time.Second,
	}
}

// Start starts the HTTP server with streamable HTTP support
func (h *HTTPServer) Start() error {
	// url is host:port
	url := h.config.Host + ":" + h.config.Port

	// Create HTTP server with timeouts
	requestLifetime, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	httpServer := newHTTPServer(url, cancelHTTPRequestsOn(requestLifetime, h.Handler()))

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

func (h *HTTPServer) eventsManager(allowed toolsets.Set) *events.Manager {
	if h.eventsOverride != nil {
		return h.eventsOverride
	}
	key := toolSetKey(allowed)
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	if h.eventsManagers == nil {
		h.eventsManagers = map[string]*events.Manager{}
	}
	if mgr, ok := h.eventsManagers[key]; ok {
		return mgr
	}
	mgr := events.NewManager(auth.GetHTTPClient(), h.config, allowed)
	h.eventsManagers[key] = mgr
	return mgr
}

type rawStreamEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (h *HTTPServer) tryServeEventsStream(w http.ResponseWriter, r *http.Request, allowed toolsets.Set) bool {
	if r.Method != http.MethodPost || !wantsEventsStreamCheck(r) {
		return false
	}
	cached, hasCached := r.Context().Value(cachedPostBodyKey{}).(*cachedPostBody)
	var body []byte
	if hasCached {
		body = cached.body
	} else {
		var err error
		body, err = readBoundedBody(w, r)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, fmt.Sprintf("request body exceeds %d bytes", tooLarge.Limit), http.StatusRequestEntityTooLarge)
				return true
			}
			reject(w, r, "failed to read body", http.StatusBadRequest)
			return true
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	if hasCached && cached.methodChecked {
		if cached.method != "events/stream" && !namesEventInHeader(cached.method) {
			return false
		}
	} else {
		if !mayContainMethod(body, eventsStreamNeedle, true) {
			return false
		}
		var probe struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &probe) != nil || (probe.Method != "events/stream" && !namesEventInHeader(probe.Method)) {
			return false
		}
	}

	var envelope rawStreamEnvelope
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	if supportsEventsProtocol(strings.TrimSpace(r.Header.Get("Mcp-Protocol-Version"))) && namesEventInHeader(envelope.Method) {
		var named struct {
			Name string `json:"name"`
		}
		if len(envelope.Params) > 0 && json.Unmarshal(envelope.Params, &named) == nil {
			if errMsg := validateMcpNameHeader(r.Header.Get(events.EventNameHeader), named.Name); errMsg != "" {
				writeJSONRPCErrorStatus(w, http.StatusBadRequest, envelope.ID, events.NewEventsError(events.CodeHeaderMismatch, errMsg))
				return true
			}
		}
		return false
	}
	if envelope.Method != "events/stream" {
		return false
	}
	if !supportsEventsProtocol(strings.TrimSpace(r.Header.Get("Mcp-Protocol-Version"))) {
		writeJSONRPCError(w, envelope.ID, eventsProtocolRequiredError(envelope.Method))
		return true
	}

	ctx := r.Context()
	var params events.StreamEventsParams
	if len(envelope.Params) > 0 {
		if err := json.Unmarshal(envelope.Params, &params); err != nil {
			writeJSONRPCError(w, envelope.ID, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid events/stream params"})
			return true
		}
	}

	// Validate routing headers before auth, as the pre-filter above does for the other events methods.
	if errMsg := validateMcpNameHeader(r.Header.Get(events.EventNameHeader), params.Name); errMsg != "" {
		writeJSONRPCErrorStatus(w, http.StatusBadRequest, envelope.ID, events.NewEventsError(events.CodeHeaderMismatch, errMsg))
		return true
	}

	if h.config.HTTPMode {
		token, result := evaluateUserToken(ctx, userTokenInput{
			meta: params.Meta, header: r.Header, expectedHost: expectedTokenHost(h.config),
			fallback: false, verifier: h.verifier,
		})
		if result != "ok" {
			log.Printf("user_token_rejected result=%s method=events/stream", result)
			writeJSONRPCError(w, envelope.ID, &jsonrpc.Error{Code: jsonrpcCodeUnauthorized, Message: userTokenErrorMessage(result)})
			return true
		}
		ctx = callerContext(ctx, token, true)
	}

	accept := r.Header.Get("Accept")
	if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
		reject(w, r, "Accept header must include text/event-stream", http.StatusNotAcceptable)
		return true
	}

	// Clear the server-wide WriteTimeout so long-lived SSE streams stay open until client disconnect.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	params.SubscriptionID = normalizedJSONRPCID(envelope.ID)
	sender := &sseEventSender{w: w}
	sender.flush()

	result, streamErr := events.RunStream(ctx, h.eventsManager(allowed), &params, sender)
	if streamErr != nil {
		var rpcErr *jsonrpc.Error
		if !errors.As(streamErr, &rpcErr) {
			rpcErr = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: streamErr.Error()}
		}
		_ = sender.writeResponse(envelope.ID, nil, rpcErr)
		return true
	}
	_ = sender.writeResponse(envelope.ID, result, nil)
	return true
}

// namesEventInHeader reports whether SEP-3415 requires Mcp-Name on method,
// other than events/stream, which tryServeEventsStream validates itself.
func namesEventInHeader(method string) bool {
	switch method {
	case "events/poll", "events/subscribe", "events/unsubscribe":
		return true
	}
	return false
}

// validateMcpNameHeader returns why the Mcp-Name header fails SEP-2243 checks, or "":
// it is required whenever the request names an event, and must equal params.name
// after decoding the =?base64?...?= form clients use for header-unsafe names.
func validateMcpNameHeader(headerValue, paramName string) string {
	if strings.TrimSpace(paramName) == "" {
		return ""
	}
	header := strings.TrimSpace(headerValue)
	if header == "" {
		return "missing Mcp-Name header"
	}
	name, ok := decodeHeaderValue(header)
	if !ok {
		return "Mcp-Name header has invalid Base64 encoding"
	}
	if name != paramName {
		return "Mcp-Name header does not match params.name"
	}
	return ""
}

// decodeHeaderValue decodes a SEP-2243 =?base64?...?= header value; any other
// value is returned as is. Only the standard alphabet (RFC 4648 §4) decodes, so
// URL-safe payloads are invalid; an empty payload decodes to "".
func decodeHeaderValue(v string) (string, bool) {
	encoded, ok := strings.CutPrefix(v, "=?base64?")
	if !ok {
		return v, true
	}
	encoded, ok = strings.CutSuffix(encoded, "?=")
	if !ok {
		return v, true
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	return string(decoded), true
}

func writeJSONRPCError(w http.ResponseWriter, id json.RawMessage, rpcErr *jsonrpc.Error) {
	writeJSONRPCErrorStatus(w, http.StatusOK, id, rpcErr)
}

func writeJSONRPCErrorStatus(w http.ResponseWriter, status int, id json.RawMessage, rpcErr *jsonrpc.Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      normalizedJSONRPCID(id),
		"error":   rpcErr,
	}
	_ = json.NewEncoder(w).Encode(payload)
}

type sseEventSender struct {
	mu sync.Mutex
	w  http.ResponseWriter
}

func (s *sseEventSender) SendNotification(_ context.Context, method string, params any) error {
	return s.writeFrame(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (s *sseEventSender) writeResponse(id json.RawMessage, result any, rpcErr *jsonrpc.Error) error {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      normalizedJSONRPCID(id),
	}
	if rpcErr != nil {
		msg["error"] = rpcErr
	} else {
		msg["result"] = result
	}
	return s.writeFrame(msg)
}

func (s *sseEventSender) writeFrame(payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := fmt.Fprintf(s.w, "event: message\ndata: %s\n\n", encoded); err != nil {
		return err
	}
	if flusher, ok := s.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

func (s *sseEventSender) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if flusher, ok := s.w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func normalizedJSONRPCID(id json.RawMessage) any {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return json.RawMessage(trimmed)
}
