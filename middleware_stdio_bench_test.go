package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"last9-mcp/internal/telemetry/logs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func BenchmarkMiddlewareDispatch(b *testing.B) {
	cfg := testToolRegistrationConfig()
	server, err := newMCPServer("last9-mcp-bench", "dev")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	served, err := registerTools(server, cfg, http.DefaultClient)
	if err != nil {
		b.Fatal(err)
	}
	if len(served) == 0 {
		b.Fatal("expected registered tools")
	}

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(ctx, st, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "bench", Version: "1"}, nil).Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: "2025-03-26"})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = cs.Close() })

	b.Run(fmt.Sprintf("ping/%d_tools", len(served)), func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := cs.Ping(ctx, nil); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run(fmt.Sprintf("tools_list/%d_tools", len(served)), func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := cs.ListTools(ctx, nil); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run(fmt.Sprintf("tools_call_get_current_time/%d_tools", len(served)), func(b *testing.B) {
		params := &mcp.CallToolParams{Name: "get_current_time", Arguments: map[string]any{}}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			res, err := cs.CallTool(ctx, params)
			if err != nil || res.IsError {
				b.Fatalf("call failed: res=%+v err=%v", res, err)
			}
		}
	})
}

func BenchmarkCheckGetLogsArguments(b *testing.B) {
	served := func(string) bool { return true }
	cases := []struct {
		name string
		args string
	}{
		{"valid_logjson", `{"logjson_query":[{"type":"filter","query":{"$eq":["ServiceName","api"]}}],"lookback_minutes":5}`},
		{"service_logs_shaped", `{"service_name":"api","body_filters":["err"],"limit":20,"lookback_minutes":60}`},
	}
	for _, tc := range cases {
		raw := json.RawMessage(tc.args)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, _ = checkGetLogsArguments(raw, served)
			}
		})
	}
}

func BenchmarkCheckLabelValueArguments(b *testing.B) {
	cases := []struct {
		name string
		args string
	}{
		{"valid", `{"label":"service","match_query":"up","lookback_minutes":60}`},
		{"wrong_label_name", `{"label_name":"service","matches":"up"}`},
	}
	for _, tc := range cases {
		raw := json.RawMessage(tc.args)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, _ = checkLabelValueArguments(raw)
			}
		})
	}
}

func makeServiceLogsResult(size int, count int) *mcp.CallToolResult {
	var entries strings.Builder
	entries.WriteByte('[')
	const item = `{"timestamp":"2026-01-01T00:00:00Z","severity":"INFO","body":"request completed successfully in 12ms for route /api/v1/orders"}`
	if count > 0 {
		for entries.Len() < size-128 {
			if entries.Len() > 1 {
				entries.WriteByte(',')
			}
			entries.WriteString(item)
		}
	}
	entries.WriteByte(']')
	var pad string
	if count == 0 && size > 64 {
		pad = `,"hint":"` + strings.Repeat("x", size-40) + `"`
	}
	text := fmt.Sprintf(`{"count":%d,"logs":%s%s}`, count, entries.String(), pad)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func BenchmarkEmptyServiceResult(b *testing.B) {
	for _, size := range []int{32 << 10, 512 << 10} {
		for _, count := range []int{100, 0} {
			res := makeServiceLogsResult(size, count)
			name := fmt.Sprintf("%dKiB/count_%d", size>>10, count)
			b.Run(name, func(b *testing.B) {
				b.SetBytes(int64(len(res.Content[0].(*mcp.TextContent).Text)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					got := emptyServiceResult(res)
					if got != (count == 0) {
						b.Fatalf("emptyServiceResult = %v, want %v", got, count == 0)
					}
				}
			})
		}
	}
}

func BenchmarkReplaceServiceName(b *testing.B) {
	in := logs.GetServiceLogsArgs{
		ServiceName:     "checkout",
		LookbackMinutes: 60,
		Limit:           100,
		SeverityFilters: []string{"ERROR", "WARN"},
		BodyFilters:     []string{"timeout", "reset"},
		Env:             "prod",
		ResponseMode:    "summary",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, err := replaceServiceName(in, "checkout-api")
		if err != nil || out.ServiceName != "checkout-api" {
			b.Fatalf("replaceServiceName failed: out=%+v err=%v", out, err)
		}
	}
}

func BenchmarkIntegerArgsCoercion(b *testing.B) {
	schema, err := inputSchemaFor[struct{}](&mcp.Tool{InputSchema: logs.GetLogsInputSchema()})
	if err != nil {
		b.Fatal(err)
	}
	cases := []struct {
		name string
		args string
	}{
		{"numeric_limit", `{"limit":50,"lookback_minutes":15,"logjson_query":[]}`},
		{"quoted_limit", `{"limit":"50","lookback_minutes":"15","logjson_query":[]}`},
	}
	for _, tc := range cases {
		raw := json.RawMessage(tc.args)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_ = coerceIntegerArguments(schema, raw)
			}
		})
	}
}

func makeValidJSONRPCMessage(targetSize int) []byte {
	const head = `{"jsonrpc":"2.0","id":7,"method":"ping","params":{"_meta":{"pad":"`
	const tail = "\"}}}\n"
	padLen := max(targetSize-len(head)-len(tail), 0)
	msg := make([]byte, 0, len(head)+padLen+len(tail))
	msg = append(msg, head...)
	msg = append(msg, bytes.Repeat([]byte{'x'}, padLen)...)
	msg = append(msg, tail...)
	return msg
}

func BenchmarkMessageFilter_Read(b *testing.B) {
	for _, size := range []int{1 << 10, 64 << 10, 4 << 20} {
		msg := makeValidJSONRPCMessage(size)
		buf := make([]byte, 64<<10)
		name := fmt.Sprintf("%dB", size)
		switch {
		case size >= 1<<20:
			name = fmt.Sprintf("%dMiB", size>>20)
		case size >= 1<<10:
			name = fmt.Sprintf("%dKiB", size>>10)
		}
		b.Run(name, func(b *testing.B) {
			var src bytes.Reader
			f := &messageFilter{
				Closer: io.NopCloser(nil),
				in:     bufio.NewReader(&src),
				out:    io.Discard,
			}
			b.SetBytes(int64(len(msg)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				src.Reset(msg)
				f.in.Reset(&src)
				f.pending = nil
				f.err = nil
				for {
					_, err := f.Read(buf)
					if err == io.EOF {
						break
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
