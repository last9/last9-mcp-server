package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestServer(t *testing.T) *last9mcp.Last9MCPServer {
	t.Helper()
	server, err := last9mcp.NewServerWithOptions("last9-mcp-test", "dev", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func serveInMemory(t *testing.T, ctx context.Context, server *last9mcp.Last9MCPServer) (*mcp.ClientSession, chan error) {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- serveStdio(ctx, server, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs, done
}

func waitServe(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveStdio returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveStdio did not return")
	}
}

func TestServeStdioClientCloseIsClean(t *testing.T) {
	cs, done := serveInMemory(t, context.Background(), newTestServer(t))
	cs.Close()
	waitServe(t, done)
}

func TestServeStdioCancelIsClean(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cs, done := serveInMemory(t, ctx, newTestServer(t))
	defer cs.Close()
	cancel()
	waitServe(t, done)
}

func TestServeStdioCancelAbortsInFlightToolCall(t *testing.T) {
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
			close(cancelled)
		case <-release:
		}
	}))
	defer api.Close()

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	server := newTestServer(t)
	if _, err := registerTools(server, cfg, api.Client()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs, done := serveInMemory(t, ctx, server)
	defer cs.Close()
	defer close(release)

	go func() {
		_, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_databases", Arguments: map[string]any{}})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("tool call never reached the API")
	}
	cancel()

	waitServe(t, done)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight API request was never cancelled")
	}
}

func TestServeStdioSurvivesInvalidLines(t *testing.T) {
	const (
		parseError     = `{"jsonrpc":"2.0","error":{"code":-32700,"message":"parse error: expected one JSON message per line"}}`
		invalidRequest = `{"jsonrpc":"2.0","error":{"code":-32600,"message":"invalid request: not a JSON-RPC 2.0 message"}}`
		tooLong        = `{"jsonrpc":"2.0","error":{"code":-32600,"message":"invalid request: message longer than 16777215 bytes"}}`
	)
	// paddedPing is a ping request of exactly n bytes.
	paddedPing := func(n int) string {
		const head, tail = `{"jsonrpc":"2.0","id":7,"method":"ping","params":{"_meta":{"pad":"`, `"}}}`
		return head + strings.Repeat("x", n-len(head)-len(tail)) + tail
	}
	tests := []struct{ name, line, want string }{
		{"not JSON", `{not valid json`, parseError},
		{"truncated", `{"jsonrpc":"2.0","id":7,"method":`, parseError},
		{"two messages", `{"jsonrpc":"2.0","id":7,"method":"ping"}{"jsonrpc":"2.0","id":8,"method":"ping"}`, parseError},
		{"longer than the read buffer", `{"` + strings.Repeat("x", 10_000), parseError},
		{"one byte under the SDK's limit", paddedPing(mcp.DefaultMaxLineLength - 1), `{"jsonrpc":"2.0","id":7,"result":{}}`},
		{"at the SDK's limit", paddedPing(mcp.DefaultMaxLineLength), tooLong},
		{"far over the SDK's limit", `{"` + strings.Repeat("x", 2*mcp.DefaultMaxLineLength), tooLong},
		{"empty object", `{}`, invalidRequest},
		{"null", `null`, invalidRequest},
		{"empty batch", `[]`, invalidRequest},
		{"batch with a bad message", `[{"jsonrpc":"2.0","id":7,"method":"ping"},1]`, invalidRequest},
		{"batch repeating a request ID", `[{"jsonrpc":"2.0","id":7,"method":"ping"},{"jsonrpc":"2.0","id":7,"method":"ping"}]`, invalidRequest},
		{"unusable request ID", `{"jsonrpc":"2.0","id":{},"method":"ping"}`, invalidRequest},
		{"fractional request ID", `{"jsonrpc":"2.0","id":0.1,"method":"ping"}`, invalidRequest},
		{"exponent request ID", `{"jsonrpc":"2.0","id":1e2,"method":"ping"}`, invalidRequest},
		{"request ID beyond int64", `{"jsonrpc":"2.0","id":12345678901234567890,"method":"ping"}`, invalidRequest},
		{"largest int64 request ID", `{"jsonrpc":"2.0","id":9223372036854775807,"method":"ping"}`, `{"jsonrpc":"2.0","id":9223372036854775807,"result":{}}`},
		{"smallest int64 request ID", `{"jsonrpc":"2.0","id":-9223372036854775808,"method":"ping"}`, `{"jsonrpc":"2.0","id":-9223372036854775808,"result":{}}`},
		{"request ID one past int64", `{"jsonrpc":"2.0","id":9223372036854775808,"method":"ping"}`, invalidRequest},
		{"fractional string request ID", `{"jsonrpc":"2.0","id":"0.1","method":"ping"}`, `{"jsonrpc":"2.0","id":"0.1","result":{}}`},
		{"fractional ID of an invalid request is not echoed", `{"id":1.5,"method":"ping"}`, invalidRequest},
		{"response ID is not echoed", `{"id":7,"result":{}}`, invalidRequest},
		{"request ID is echoed", `{"id":9007199254740993,"method":"ping"}`, strings.Replace(invalidRequest, `"error"`, `"id":9007199254740993,"error"`, 1)},
		{"blank", ``, ""},
		{"CRLF", `{"jsonrpc":"2.0","id":7,"method":"ping"}` + "\r", `{"jsonrpc":"2.0","id":7,"result":{}}`},
		{"surrounding whitespace", " \t" + `{"jsonrpc":"2.0","id":7,"method":"ping"}` + " \t", `{"jsonrpc":"2.0","id":7,"result":{}}`},
		{"valid batch", `[{"jsonrpc":"2.0","id":7,"method":"ping"}]`, `[{"jsonrpc":"2.0","id":7,"result":{}}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdin, in := io.Pipe()
			out, stdout := io.Pipe()
			t.Cleanup(func() { in.Close(); out.Close() })
			server := newTestServer(t)
			done := make(chan error, 1)
			go func() {
				done <- serveStdio(context.Background(), server, newStdioTransport(stdin, stdout))
				stdout.Close()
			}()

			replies := bufio.NewScanner(out)
			exchange := func(line string) string {
				t.Helper()
				defer time.AfterFunc(time.Minute, func() { out.Close() }).Stop()
				go io.WriteString(in, line+"\n")
				if !replies.Scan() {
					t.Fatalf("no reply after %.80q", line)
				}
				return replies.Text()
			}
			exchange(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`)
			if tt.want == "" {
				io.WriteString(in, tt.line+"\n")
			} else if got := exchange(tt.line); got != tt.want {
				t.Errorf("reply = %s, want %s", got, tt.want)
			}
			for id := 98; id < 100; id++ {
				want := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, id)
				if got := exchange(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, id)); got != want {
					t.Errorf("next reply = %s, want %s", got, want)
				}
			}
			in.Close()
			waitServe(t, done)
		})
	}
}

func TestServeStdioRejectsBatchReusingRunningCallID(t *testing.T) {
	server := newTestServer(t)
	started, release := make(chan struct{}), make(chan struct{})
	mcp.AddTool(server.Server, &mcp.Tool{Name: "slow"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &mcp.CallToolResult{}, nil, nil
	})
	stdin, in := io.Pipe()
	out, stdout := io.Pipe()
	t.Cleanup(func() { in.Close(); out.Close() })
	done := make(chan error, 1)
	go func() {
		done <- serveStdio(t.Context(), server, wrapNotifyTransport(newStdioTransport(stdin, stdout), newSessionRegistry()))
		stdout.Close()
	}()
	defer time.AfterFunc(10*time.Second, func() { in.Close(); out.Close() }).Stop()

	replies := bufio.NewScanner(out)
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(in, line+"\n"); err != nil {
			t.Fatalf("send %s: %v", line, err)
		}
	}
	next := func() string {
		t.Helper()
		if !replies.Scan() {
			t.Fatal("no reply")
		}
		return replies.Text()
	}
	expect := func(want string) {
		t.Helper()
		if got := next(); got != want {
			t.Fatalf("reply = %s, want %s", got, want)
		}
	}

	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`)
	next()
	send(`[{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"slow","arguments":{}}}]`)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("slow tool never started")
	}
	send(`[{"jsonrpc":"2.0","id":5,"method":"ping"}]`)
	expect(`{"jsonrpc":"2.0","error":{"code":-32600,"message":"invalid request: batch rejected: request ID 5 already in use"}}`)
	send(`{"jsonrpc":"2.0","id":6,"method":"ping"}`)
	expect(`{"jsonrpc":"2.0","id":6,"result":{}}`)
	close(release)
	expect(`[{"jsonrpc":"2.0","id":5,"result":{"content":[]}}]`)
	in.Close()
	waitServe(t, done)
}
