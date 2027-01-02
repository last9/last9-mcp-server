// An MCP server implementation for Last9 that enables AI agents
// to query exception and service graph data
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	// The release image is alpine without tzdata; embed the zone database so
	// get_current_time's LoadLocation works wherever the binary runs.
	_ "time/tzdata"

	"github.com/joho/godotenv"
	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/peterbourgon/ff/v3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/codemode"
	"last9-mcp/internal/events"
	"last9-mcp/internal/last9api"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/models"
	"last9-mcp/internal/sessionsignals"
	"last9-mcp/internal/signingkeys"
	l9telemetry "last9-mcp/internal/telemetry"
	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"
	"last9-mcp/internal/workflows"
)

// Version information
var (
	Version   = "dev"     // Set by goreleaser
	CommitSHA = "unknown" // Set by goreleaser
	BuildTime = "unknown" // Set by goreleaser
)

func serverVersion(version, commit string) string {
	commit = strings.TrimSpace(commit)
	if version != "dev" || commit == "" || strings.EqualFold(commit, "unknown") {
		return version
	}
	if len(commit) > 7 {
		commit = commit[:7]
	}
	return version + "+" + commit
}

// setupConfig initializes and parses the configuration
func SetupConfig(defaults models.Config) (models.Config, error) {
	fs := flag.NewFlagSet("last9-mcp", flag.ExitOnError)

	var cfg models.Config
	fs.StringVar(&cfg.RefreshToken, "refresh_token", "", "Last9 refresh token for authentication")
	fs.StringVar(&cfg.DatasourceName, "datasource", os.Getenv("LAST9_DATASOURCE"), "Datasource name to use (overrides default datasource)")
	fs.StringVar(&cfg.APIHost, "api_host", os.Getenv("LAST9_API_HOST"), "API host (defaults to app.last9.io)")
	fs.BoolVar(&cfg.DisableTelemetry, "disable_telemetry", true, "Disable OpenTelemetry tracing/metrics")
	fs.BoolVar(&cfg.ReportToolSignals, "report-tool-signals", false, "Report content-free per-session tool struggle signals (env LAST9_REPORT_TOOL_SIGNALS)")
	fs.BoolVar(&cfg.UseLogSearchAPI, "use_log_search_api", false, "Route get_logs through the server-side log search API instead of client-side chunking")
	fs.Float64Var(&cfg.RequestRateLimit, "rate", 1, "Requests per second limit")
	fs.IntVar(&cfg.RequestRateBurst, "burst", 1, "Request burst capacity")
	fs.IntVar(&cfg.MaxGetLogsEntries, "max_get_logs_entries", models.DefaultMaxGetLogsEntries, "Maximum number of entries returned by chunked raw get_logs requests")
	fs.BoolVar(&cfg.HTTPMode, "http", false, "Run as HTTP server instead of STDIO")
	fs.BoolVar(&cfg.DisableElicitation, "disable_elicitation", false, "Disable server-initiated user questions")
	cfg.UserTokenFallback = userTokenFallbackFromEnv()
	fs.StringVar(&cfg.Port, "port", "8080", "HTTP server port")
	fs.StringVar(&cfg.Host, "host", "localhost", "HTTP server host")
	filterFlags, err := bindToolFilterFlags(fs)
	if err != nil {
		return cfg, err
	}

	fs.StringVar(&cfg.QueryGuardrail.Mode, "query_guardrail", guardrail.DefaultMode, "Query cost guardrail for log and trace tools: off, shadow (log and hint, never block) or enforce (reject over-limit queries)")
	fs.DurationVar(&cfg.QueryGuardrail.RangeCap, "query_guardrail_range_cap", guardrail.DefaultRangeCap, "Longest window a log or trace query without a service or stream filter may span")
	fs.Int64Var(&cfg.QueryGuardrail.ScopeThresholdBytes, "query_guardrail_scope_threshold_bytes", guardrail.DefaultScopeThresholdBytes, "Estimated scan in bytes above which a log or trace query needs a service or stream filter")
	fs.Int64Var(&cfg.QueryGuardrail.QueryBudgetBytes, "query_guardrail_query_budget_bytes", guardrail.DefaultQueryBudgetBytes, "Estimated scan in bytes above which a log or trace query is rejected")
	fs.Int64Var(&cfg.QueryGuardrail.SessionBudgetBytes, "query_guardrail_session_budget_bytes", guardrail.DefaultSessionBudgetBytes, "Estimated scan in bytes per MCP session that triggers a warning at 80%; 0 disables")
	versionFlag := fs.Bool("version", false, "Print version information")

	var configFile string
	fs.StringVar(&configFile, "config", "", "config file path")

	err = ff.Parse(fs, os.Args[1:],
		ff.WithEnvVarPrefix("LAST9"),
		ff.WithConfigFileFlag("config"),
		ff.WithConfigFileParser(ff.JSONParser),
	)
	if err != nil {
		return cfg, fmt.Errorf("failed to parse configuration: %w", err)
	}

	if *versionFlag {
		fmt.Printf("Version: %s\nCommit: %s\nBuild Time: %s\n", Version, CommitSHA, BuildTime)
		os.Exit(0)
	}
	if filterFlags.codeMode {
		if err := codemode.ValidatePlatform(); err != nil {
			return cfg, err
		}
	}

	if cfg.RefreshToken == "" {
		if defaults.RefreshToken != "" {
			cfg.RefreshToken = defaults.RefreshToken
		} else {
			return cfg, errors.New("Last9 refresh token must be provided via LAST9_REFRESH_TOKEN env var")
		}
	}
	if cfg.SigningKeys, err = signingkeys.FromEnv(); err != nil {
		return cfg, err
	}
	if cfg.MaxGetLogsEntries <= 0 {
		cfg.MaxGetLogsEntries = models.DefaultMaxGetLogsEntries
	}
	if err := guardrail.Validate(&cfg.QueryGuardrail); err != nil {
		return cfg, err
	}

	cfg.Toolsets = filterFlags.toolsets
	cfg.CodeMode = filterFlags.codeMode
	cfg.CodeModeDirectTools = toolsets.ParseToolNames(filterFlags.codeModeDirect)
	if len(cfg.CodeModeDirectTools) > 0 && !cfg.CodeMode && !cfg.HTTPMode {
		return cfg, errors.New("--code-mode-direct-tools requires --code-mode unless --http enables per-request mode switching")
	}
	if cfg.ToolFilter, err = filterFlags.filter(); err != nil {
		return cfg, err
	}

	return cfg, nil
}

// toolFilterFlags holds the flags that decide the served tool surface. Serving
// and dump-tools both bind them, so a dump matches what a deployment serves.
type toolFilterFlags struct {
	toolsets       string
	readOnly       bool
	allowWrite     string
	codeMode       bool
	codeModeDirect string
}

func bindToolFilterFlags(fs *flag.FlagSet) (*toolFilterFlags, error) {
	readOnly, err := toolsets.ReadOnlyFromEnv()
	if err != nil {
		return nil, err
	}
	codeMode, err := toolsets.CodeModeFromEnv()
	if err != nil {
		return nil, err
	}
	f := &toolFilterFlags{}
	fs.StringVar(&f.toolsets, "toolsets", toolsets.SpecFromEnv(), "Comma-separated MCP toolsets to expose ("+strings.Join(toolsets.ValidNames(), ",")+"). Empty or all = full surface")
	fs.BoolVar(&f.readOnly, "read-only", readOnly, "Serve only read-only tools (env LAST9_MCP_READ_ONLY)")
	fs.StringVar(&f.allowWrite, "allow-write-tools", toolsets.AllowWriteSpecFromEnv(), "Comma-separated write tools still served with --read-only (env LAST9_MCP_ALLOW_WRITE_TOOLS)")
	fs.BoolVar(&f.codeMode, "code-mode", codeMode, "Serve search_tools and execute_code for read-only tools instead of individual read tools; Linux only (env LAST9_MCP_CODE_MODE)")
	fs.StringVar(&f.codeModeDirect, "code-mode-direct-tools", toolsets.CodeModeDirectSpecFromEnv(), "Comma-separated read tools also served directly in Code Mode (env LAST9_MCP_CODE_MODE_DIRECT_TOOLS)")
	return f, nil
}

func (f *toolFilterFlags) filter() (toolsets.Filter, error) {
	return toolsets.NewFilter(f.toolsets, f.readOnly, f.allowWrite)
}

// parseDumpToolFilter loads .env then parses the tool filter flags and env for
// dump-tools (which short-circuits before SetupConfig and needs no credentials).
func parseDumpToolFilter(args []string) (toolsets.Filter, error) {
	filter, _, _, err := parseDumpArgs(args)
	return filter, err
}

func parseDumpArgs(args []string) (toolsets.Filter, bool, toolsets.Set, error) {
	_ = godotenv.Load()
	fs := flag.NewFlagSet("dump-tools", flag.ContinueOnError)
	flags, err := bindToolFilterFlags(fs)
	if err != nil {
		return toolsets.Filter{}, false, nil, err
	}
	if err := fs.Parse(args); err != nil {
		return toolsets.Filter{}, false, nil, err
	}
	filter, err := flags.filter()
	return filter, flags.codeMode, toolsets.ParseToolNames(flags.codeModeDirect), err
}

// toolsetServerBuilder builds servers on a plain session registry: it starts
// no webhook dispatcher, so callers own nothing that needs closing. Only
// run() starts the process-level dispatcher, via toolsetServerBuilderWithRegistry.
func toolsetServerBuilder(cfg models.Config) func(toolsets.Set) (*last9mcp.Last9MCPServer, error) {
	return toolsetServerBuilderWithSharedRegistry(cfg, newSessionRegistry())
}

// toolsetServerBuilderWithRegistry starts the webhook recovery dispatcher unless
// the server is read-only; the caller must close the returned registry's event managers.
func toolsetServerBuilderWithRegistry(cfg models.Config) (func(toolsets.Set) (*last9mcp.Last9MCPServer, error), *sessionRegistry) {
	var recovery *events.Manager
	if !cfg.ToolFilter.ReadOnly {
		recovery = events.NewManager(auth.GetHTTPClient(), cfg, cfg.ToolFilter.Tools)
		recovery.StartWebhookDispatcher()
	}
	eventRegistry := newSessionRegistryForEvents(recovery)
	return toolsetServerBuilderWithSharedRegistry(cfg, eventRegistry), eventRegistry
}

func newStdioSessionRegistry(cfg models.Config) *sessionRegistry {
	if cfg.ToolFilter.ReadOnly {
		return newSessionRegistry()
	}
	return newSessionRegistryForEvents(events.NewManager(auth.GetHTTPClient(), cfg, cfg.ToolFilter.Tools))
}

// Startup and narrowed HTTP servers share one user token middleware so
// narrowing toolsets cannot bypass token enforcement. The builder changes
// only the configured toolsets.
func toolsetServerBuilderWithSharedRegistry(cfg models.Config, eventRegistry *sessionRegistry) func(toolsets.Set) (*last9mcp.Last9MCPServer, error) {
	var middleware []mcp.Middleware
	var signalTracker *sessionsignals.Tracker
	if cfg.HTTPMode {
		middleware = append(middleware, userTokenMiddleware(cfg, newUserTokenVerifier(apiUserTokenCheck(cfg))))
		if cfg.ReportToolSignals {
			client := last9api.NewClient(auth.GetHTTPClient(), cfg)
			signalTracker = sessionsignals.NewTracker(cfg.ServerVersion, func(ctx context.Context, in apisignals.Input) error {
				_, err := apisignals.Send(ctx, client, in)
				return err
			})
		}
	}
	build := func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServerWithState(c, signalTracker, eventRegistry, middleware...)
	}
	return build
}

// servingHTTPServer wires the startup server and its alternate-mode and
// read-only builders onto one event registry, so every served surface shares
// the same event managers.
func servingHTTPServer(cfg models.Config, startup *last9mcp.Last9MCPServer, build func(toolsets.Set) (*last9mcp.Last9MCPServer, error), eventRegistry *sessionRegistry) *HTTPServer {
	altCfg := cfg
	altCfg.CodeMode = !cfg.CodeMode
	readCfg := cfg
	readCfg.ToolFilter.ReadOnly = true
	readCfg.ToolFilter.AllowWrite = nil
	readCfg.CodeMode = false
	readCodeCfg := readCfg
	readCodeCfg.CodeMode = true
	return NewHTTPServer(startup, cfg, build).
		WithAlternateModeBuilder(toolsetServerBuilderWithSharedRegistry(altCfg, eventRegistry)).
		WithReadOnlyBuilders(
			toolsetServerBuilderWithSharedRegistry(readCfg, eventRegistry),
			toolsetServerBuilderWithSharedRegistry(readCodeCfg, eventRegistry),
		)
}

// buildServer creates the served MCP server for cfg.ToolFilter: resources,
// prompts, tools and the instructions that name them, behind middleware.
// middleware is added last so it runs before the per-tool argument middleware.
func buildServer(cfg models.Config, middleware ...mcp.Middleware) (*last9mcp.Last9MCPServer, error) {
	return buildServerWithRegistry(cfg, newSessionRegistry(), middleware...)
}

func buildServerWithRegistry(cfg models.Config, reg *sessionRegistry, middleware ...mcp.Middleware) (*last9mcp.Last9MCPServer, error) {
	return buildServerWithState(cfg, nil, reg, middleware...)
}

func buildServerWithSignalTracker(cfg models.Config, tracker *sessionsignals.Tracker, middleware ...mcp.Middleware) (*last9mcp.Last9MCPServer, error) {
	return buildServerWithState(cfg, tracker, newSessionRegistry(), middleware...)
}

func buildServerWithState(cfg models.Config, tracker *sessionsignals.Tracker, reg *sessionRegistry, middleware ...mcp.Middleware) (*last9mcp.Last9MCPServer, error) {
	if cfg.CodeMode {
		if err := codemode.ValidatePlatform(); err != nil {
			return nil, err
		}
	}
	info := &mcp.Implementation{Name: "io.github.last9/last9-mcp-server", Version: serverVersion(Version, CommitSHA)}
	cfg.MCPServerInfo = info
	server, err := newMCPServer(info.Name, info.Version)
	if err != nil {
		return nil, fmt.Errorf("failed to create MCP server: %w", err)
	}
	server.Server.AddReceivingMiddleware(ensureInitializedParams)
	registerReferenceResources(server)
	workflows.Register(server)
	surface, err := registerToolsSurfaceAndInstructions(server, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build the served surface: %w", err)
	}
	registry := skillCatalogContext{served: surface.available, known: surface.known}
	if err := registerSkills(server, cfg.ToolFilter, registry); err != nil {
		return nil, fmt.Errorf("failed to register skills: %w", err)
	}
	if _, err := registerEvents(eventRegistration{server: server, cfg: cfg, served: surface.available, registry: reg}); err != nil {
		return nil, fmt.Errorf("failed to register events: %w", err)
	}
	if err := registerTasks(server, tasksOptions{ReadOnlyTools: surface.readOnly}); err != nil {
		return nil, fmt.Errorf("failed to register tasks: %w", err)
	}
	if tracker != nil {
		middleware = append(middleware, tracker.MiddlewareFor(surface.available.Allows))
	}
	server.Server.AddReceivingMiddleware(middleware...)
	return server, nil
}

func ensureInitializedParams(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "notifications/initialized" {
			if initialized, ok := req.(*mcp.InitializedRequest); ok && initialized != nil && !mcp.HasParams(initialized) {
				initialized.Params = &mcp.InitializedParams{}
			}
		}
		return next(ctx, method, req)
	}
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == codemode.WorkerArgument {
		if err := codemode.RunWorker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(run())
}

// serveStdio serves one stdio session. A closed stdin or a cancelled ctx is a
// normal exit, not an error.
func serveStdio(ctx context.Context, server *last9mcp.Last9MCPServer, t mcp.Transport) error {
	server.Server.AddReceivingMiddleware(cancelRequestsOn(ctx))
	err := server.Serve(ctx, t)
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// cancelRequestsOn cancels in-flight requests when shutdown is cancelled. The
// SDK hides session cancellation from handlers and waits for them on close,
// while refusing to write their replies, so draining would only delay the exit.
func cancelRequestsOn(shutdown context.Context) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(shutdown, cancel)()
			return next(ctx, method, req)
		}
	}
}

func run() int {
	// dump-tools runs before full config parsing: it needs no credentials
	// and must work in CI and eval harnesses without a refresh token.
	// It still honors --toolsets, --read-only and --allow-write-tools and
	// their env vars (and loads .env) so snapshots match the served surface.
	if len(os.Args) > 1 && os.Args[1] == "dump-tools" {
		filter, codeMode, directTools, err := parseDumpArgs(os.Args[2:])
		if err != nil {
			log.Fatalf("dump-tools failed: %v", err)
		}
		mode := codeModeOptions{enabled: codeMode, directTools: directTools}
		if err := dumpToolsWithCodeMode(os.Stdout, filter, mode); err != nil {
			log.Fatalf("dump-tools failed: %v", err)
		}
		return 0
	}

	if len(os.Args) > 1 && os.Args[1] == "dump-prompts" {
		if err := dumpPrompts(os.Stdout); err != nil {
			log.Fatalf("dump-prompts failed: %v", err)
		}
		return 0
	}

	if len(os.Args) > 1 && os.Args[1] == "setup" {
		if err := runSetup(os.Args[2:], os.Stdout, os.Stderr); err != nil {
			fmt.Fprintf(os.Stderr, "setup failed: %v\n", err)
			return 1
		}
		return 0
	}

	log.Printf("Starting Last9 MCP Server v%s", serverVersion(Version, CommitSHA))

	// Load .env file if it exists (ignore errors if file doesn't exist)
	if err := godotenv.Load(); err != nil {
		log.Printf("No .env file found or error loading it (this is ok): %v", err)
	}

	cfg, err := SetupConfig(models.Config{})
	if err != nil {
		log.Fatalf("config error: %v", err)
	}
	cfg.ServerVersion = Version

	// Evals/replays only: pins relative query windows to a fixed instant.
	fake, err := utils.InitClock()
	if err != nil {
		log.Fatalf("clock error: %v", err)
	}
	if fake != nil {
		log.Printf("FAKE CLOCK ACTIVE (%s=%s): relative time windows are anchored to this instant; for evals/replays only", utils.FakeNowEnv, fake.Format(time.RFC3339))
	}
	// OTEL_SDK_DISABLED is the standard OTel env var. Honour it explicitly so
	// that users can override the default (disable_telemetry=true) without
	// needing the LAST9_DISABLE_TELEMETRY env var.
	if v := os.Getenv("OTEL_SDK_DISABLED"); v != "" {
		if parsed, err := strconv.ParseBool(v); err == nil {
			cfg.DisableTelemetry = parsed
		}
	}

	// Auth and API config must come before OTel init so tenant/cluster IDs
	// are available as resource attributes on all spans and metrics.
	tokenManager, err := auth.NewTokenManager(cfg.RefreshToken)
	if err != nil {
		log.Fatalf("failed to create token manager: %v", err)
	}

	cfg.TokenManager = tokenManager
	if err := utils.PopulateAPICfg(&cfg); err != nil {
		log.Fatalf("failed to populate API config: %v", err)
	}

	if cfg.DisableTelemetry {
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
	} else {
		shutdown, err := l9telemetry.InitProviders(context.Background(), Version, cfg.OrgSlug, cfg.ClusterID)
		if err != nil {
			log.Fatalf("failed to init telemetry: %v", err)
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := shutdown(ctx); err != nil {
				slog.Error("telemetry shutdown error", "error", err)
			}
		}()
	}

	slog.Info("config loaded",
		"http_mode", cfg.HTTPMode,
		"max_get_logs_entries", cfg.MaxGetLogsEntries,
		"telemetry_disabled", cfg.DisableTelemetry,
		"query_guardrail", cfg.QueryGuardrail.Mode,
		"version", Version,
		cfg.SigningKeys.Sources(),
	)

	// From here on, return instead of log.Fatal: os.Exit would skip the deferred telemetry flush.
	if !cfg.HTTPMode {
		reg := newStdioSessionRegistry(cfg)
		defer reg.closeEventManagers()
		server, err := buildServerWithRegistry(cfg, reg)
		if err != nil {
			slog.Error("failed to build server", "error", err)
			return 1
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// Restore default signal handling once shutdown starts, so a second signal
		// still kills a process stuck in shutdown.
		context.AfterFunc(ctx, stop)
		if err := serveStdio(ctx, server, wrapNotifyTransport(newStdioTransport(os.Stdin, os.Stdout), reg)); err != nil {
			slog.Error("stdio server error", "error", err)
			return 1
		}
		return 0
	}

	build, eventRegistry := toolsetServerBuilderWithRegistry(cfg)
	defer eventRegistry.closeEventManagers()
	server, err := build(cfg.ToolFilter.Tools)
	if err != nil {
		slog.Error("failed to build server", "error", err)
		return 1
	}

	if !cfg.DisableTelemetry {
		meter := otel.GetMeterProvider().Meter("last9-mcp")
		serverInfo, err := meter.Int64ObservableGauge(
			"last9_mcp_server_info",
			metric.WithDescription("MCP server version info; value is always 1, use labels for version tracking"),
		)
		if err != nil {
			slog.Warn("failed to create server info gauge", "error", err)
		} else if reg, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
			o.ObserveInt64(serverInfo, 1,
				metric.WithAttributes(
					attribute.String("version", Version),
					attribute.String("commit", CommitSHA),
				),
			)
			return nil
		}, serverInfo); err != nil {
			slog.Warn("failed to register server info callback", "error", err)
		} else {
			defer reg.Unregister()
		}
	}

	if cfg.HTTPMode {
		httpServer := servingHTTPServer(cfg, server, build, eventRegistry)
		if err := httpServer.Start(); err != nil {
			slog.Error("HTTP server error", "error", err)
			return 1
		}
		return 0
	}
	return 0
}
