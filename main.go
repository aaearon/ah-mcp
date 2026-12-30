package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/aaearon/ah-mcp/events"
	"github.com/aaearon/ah-mcp/icon"
	"github.com/aaearon/ah-mcp/oauth"
	"github.com/aaearon/ah-mcp/tools"
	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/server"
)

// version is set at build time via -ldflags="-X main.version=v1.2.3"
var version = "dev"

// appieVersion returns the version of github.com/gwillem/appie-go from build info.
func appieVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, dep := range info.Deps {
		if dep.Path == "github.com/gwillem/appie-go" {
			return dep.Version
		}
	}
	return "unknown"
}

const (
	defaultCallbackHost = "http://localhost:9876"
	defaultCallbackPort = 9876
	defaultMCPPort      = 3000
)

func main() {
	transport := flag.String("transport", "sse", "Transport mode: 'sse', 'streamable-http', or 'stdio'")
	remote := flag.Bool("remote", false, "Remote mode: disable auto browser-open on login (overridden by AH_REMOTE=true)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("ah-mcp %s (appie-go %s)\n", version, appieVersion())
		os.Exit(0)
	}

	// Init structured logger (always stderr + optional file via AH_LOG_FILE).
	tools.InitLogger(os.Getenv("AH_LOG_FILE"))

	// AH_REMOTE env var also enables remote mode.
	if os.Getenv("AH_REMOTE") == "true" {
		*remote = true
	}

	// Resolve config from environment.
	callbackHost := envOr("AH_CALLBACK_HOST", defaultCallbackHost)
	callbackPort := envIntOr("AH_CALLBACK_PORT", defaultCallbackPort)
	mcpPort := envIntOr("AH_MCP_PORT", defaultMCPPort)
	tokensPath := TokensPath()

	owner := strings.TrimSpace(os.Getenv("AH_ACCOUNT_EMAIL"))

	// Build MCP server.
	opts := []server.ServerOption{server.WithLogging(), server.WithRecovery(), server.WithInstructions(tools.Instructions), server.WithIcons(icon.Icon())}
	if *transport != "sse" && *transport != "" { // the legacy SSE transport predates MCP Events
		opts = append(opts, server.WithExtensions(map[string]any{events.ExtensionID: map[string]any{}}))
	}
	s := server.NewMCPServer("Albert Heijn", version, opts...)

	baseURL := strings.TrimSuffix(envOr("AH_MCP_BASE_URL", fmt.Sprintf("http://localhost:%d", mcpPort)), "/")
	// A public server has OAuth, and shows AH's login page on its own address.
	useOAuth := *transport == "streamable-http" && strings.HasPrefix(baseURL, "https://")
	if useOAuth {
		callbackHost, callbackPort = baseURL, 0
	}
	relay := newLoginRelay(callbackHost, callbackPort, acceptLogin(tokensPath, owner))

	// Build dependency bundle.
	deps := tools.Deps{
		RemoteMode:    *remote,
		ServerVersion: version,
		AppieVersion:  appieVersion(),
		GetClient:     func() (*appie.Client, error) { return GetClient(tokensPath) },
		Logout:        func() error { return logout(tokensPath) },
		IsAuthenticated: func() bool {
			return IsAuthenticated(tokensPath)
		},
		StartOAuthFlow: func() (string, <-chan error, error) {
			return relay.begin(nil)
		},
		RefreshIfNeeded: func(ctx context.Context) error {
			return RefreshIfNeeded(ctx, tokensPath)
		},
	}

	// Register all tools.
	tools.Register(s, deps)

	eventsConfig := events.Config{
		Types:   tools.EventTypes(deps),
		Account: func(ctx context.Context) string { return subscriberAccount(ctx, tokensPath) },
		Dialect: eventsDialect,
		Logf:    func(format string, args ...any) { tools.LogWarn("events", format, args...) },
	}

	ctx := context.Background()
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	if err := enforceOwner(checkCtx, tokensPath, owner); err != nil {
		tools.LogWarn("login", "stored login: %v", err)
	}
	cancel()
	appieVer := appieVersion()

	switch *transport {
	case "stdio":
		fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] Starting in stdio mode (version: %s, appie-go: %s)\n", version, appieVer)
		stdioSrv := server.NewStdioServer(s)
		ev := events.NewServer(eventsConfig)
		if err := ev.Stdio(ctx, os.Stdin, os.Stdout, stdioSrv.Listen); err != nil {
			fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] stdio server error: %v\n", err)
			os.Exit(1)
		}
	case "sse", "":
		addr := fmt.Sprintf(":%d", mcpPort)
		mcpToken := os.Getenv("AH_MCP_TOKEN")
		fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] Starting SSE server on %s (version: %s, appie-go: %s, base URL: %s, auth: %v)\n",
			addr, version, appieVer, baseURL, mcpToken != "")
		sseSrv := server.NewSSEServer(s, server.WithBaseURL(baseURL), server.WithKeepAlive(true), server.WithKeepAliveInterval(5*time.Second))
		var handler http.Handler = sseSrv
		if mcpToken != "" {
			handler = requireTokenSSE(mcpToken, sseSrv)
		}
		httpServer := &http.Server{Addr: addr, Handler: handler}
		if err := httpServer.ListenAndServe(); err != nil {
			fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] SSE server error: %v\n", err)
			os.Exit(1)
		}
	case "streamable-http":
		addr := fmt.Sprintf(":%d", mcpPort)
		mcpToken := os.Getenv("AH_MCP_TOKEN")
		fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] Starting Streamable HTTP server on %s (version: %s, appie-go: %s, base URL: %s, token auth: %v, OAuth: %v, one account: %v)\n",
			addr, version, appieVer, baseURL, mcpToken != "", useOAuth, owner != "")
		httpSrv := server.NewStreamableHTTPServer(s,
			server.WithEndpointPath("/mcp"),
			server.WithHeartbeatInterval(5*time.Second),
			server.WithDisableLocalhostProtection(true), // rebindingGuard covers events/* too
		)
		eventsConfig.Webhooks = mcpToken != "" || useOAuth
		eventsConfig.WebhookFile = filepath.Join(filepath.Dir(tokensPath), "webhooks.json")
		handler := events.NewServer(eventsConfig).HTTP("/mcp", httpSrv)
		if useOAuth {
			auth, err := oauth.New(oauth.Config{
				BaseURL:     baseURL,
				MCPPath:     "/mcp",
				StatePath:   filepath.Join(filepath.Dir(tokensPath), "oauth.json"),
				StaticToken: mcpToken,
				SignIn: func(complete func(account string) string) (string, error) {
					loginURL, _, err := relay.begin(complete)
					return loginURL, err
				},
				Account: func(ctx context.Context) string { return currentAccount(ctx, tokensPath) },
				Logf:    func(format string, args ...any) { tools.LogWarn("oauth", format, args...) },
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] cannot set up OAuth: %v\n", err)
				os.Exit(1)
			}
			handler = auth.Handler(handler, relay)
		} else if mcpToken != "" {
			handler = requireToken(mcpToken, handler)
		} else {
			handler = rebindingGuard(baseURL, handler)
		}
		httpServer := &http.Server{Addr: addr, Handler: icon.Handler(handler)}
		if err := httpServer.ListenAndServe(); err != nil {
			fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] Streamable HTTP server error: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "[Albert Heijn MCP] Unknown transport %q. Use 'sse', 'streamable-http', or 'stdio'.\n", *transport)
		os.Exit(1)
	}
}

// eventsDialect returns the version of MCP Events that the client of a request speaks.
func eventsDialect(ctx context.Context) events.Dialect {
	if oauth.ClientHost(ctx) == "chatgpt.com" {
		return events.OpenAI
	}
	return events.Current
}

// envOr returns the value of the named environment variable or the default.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envIntOr returns the integer value of the named environment variable or the default.
func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
