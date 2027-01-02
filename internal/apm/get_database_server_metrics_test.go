package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetDatabaseServerMetricsHandler(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)

		if strings.Contains(r.URL.Path, "prom_label_values") {
			// Probe request — return some pg_ metric names
			json.NewEncoder(w).Encode([]string{
				"pg_stat_activity_count",
				"pg_stat_database_blks_hit",
				"pg_settings_max_connections",
			})
		} else {
			// Instant query for metrics — return a single value
			json.NewEncoder(w).Encode([]map[string]any{
				{
					"metric": map[string]string{},
					"value":  []any{1700000000, "42.5"},
				},
			})
		}
	}))
	defer server.Close()

	handler := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))
	now := time.Now().UTC()
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		DBSystem:     "postgresql",
		StartTimeISO: now.Add(-60 * time.Minute).Format(time.RFC3339),
		EndTimeISO:   now.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var response map[string]any
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	databases, ok := response["databases"].([]any)
	if !ok || len(databases) == 0 {
		t.Fatal("expected at least one database in response")
	}

	db := databases[0].(map[string]any)
	if db["db_system"] != "postgresql" {
		t.Errorf("expected db_system=postgresql, got %v", db["db_system"])
	}
	if db["available"] != true {
		t.Error("expected postgresql to be available")
	}
	if db["metrics"] == nil {
		t.Error("expected metrics map")
	}

	metrics := db["metrics"].(map[string]any)
	if metrics["active_connections"] == nil {
		t.Error("expected active_connections metric")
	}
}

func TestGetDatabaseServerMetricsHandler_NotAvailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Return empty label values — no metrics found
		json.NewEncoder(w).Encode([]string{})
	}))
	defer server.Close()

	handler := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		DBSystem:        "oracle",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var response map[string]any
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	databases := response["databases"].([]any)
	db := databases[0].(map[string]any)
	if db["available"] != false {
		t.Error("expected oracle to be unavailable")
	}
}

func TestGetDatabaseServerMetricsHandler_MongoDBOTelVariant(t *testing.T) {
	var queries []string
	var queriesMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
			Query   string   `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if strings.Contains(r.URL.Path, "prom_label_values") {
			if strings.Contains(strings.Join(body.Matches, ""), "mongodb_connection_count") {
				json.NewEncoder(w).Encode([]string{"mongodb_connection_count"})
				return
			}
			json.NewEncoder(w).Encode([]string{})
			return
		}
		queriesMu.Lock()
		queries = append(queries, body.Query)
		queriesMu.Unlock()
		json.NewEncoder(w).Encode([]map[string]any{{
			"metric": map[string]string{"mongodb_instance": "mongo-01:27017"},
			"value":  []any{1700000000, "24"},
		}})
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "mongodb")
	if !db.Available {
		t.Fatal("expected OTel MongoDB metrics to be available")
	}
	if db.Variant != "otel_receiver" {
		t.Errorf("variant = %q, want otel_receiver", db.Variant)
	}
	if got := db.Metrics["current_connections"].(map[string]any)["mongo-01:27017"]; got != float64(24) {
		t.Errorf("current_connections[mongo-01:27017] = %v, want 24", got)
	}
	if len(queries) == 0 {
		t.Fatal("expected OTel MongoDB key metric queries")
	}
}

// mongodbreceiver labels an instance by server_address and server_port, not host_name.
// The fake keeps only the labels a query groups by (then applies its label_join), so
// grouping by a label the receiver does not emit collapses every instance into one key.
func TestGetDatabaseServerMetricsHandler_MongoDBOTelKeysEachInstance(t *testing.T) {
	stored := []map[string]string{
		{"server_address": "mongo-a", "server_port": "27017", "database": "orders"},
		{"server_address": "mongo-a", "server_port": "27018", "database": "orders"},
	}
	labelJoin := regexp.MustCompile(`^label_join\((.*), '(\w+)', '([^']*)', '(\w+)', '(\w+)'\)$`)
	outerBy := regexp.MustCompile(`^\w+ by \(([^)]*)\)`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
			Query   string   `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if strings.Contains(r.URL.Path, "prom_label_values") {
			if strings.Contains(strings.Join(body.Matches, ""), "mongodb_connection_count") {
				json.NewEncoder(w).Encode([]string{"mongodb_connection_count"})
				return
			}
			json.NewEncoder(w).Encode([]string{})
			return
		}

		query, joinTo, joinSep, joinFrom := body.Query, "", "", []string(nil)
		if m := labelJoin.FindStringSubmatch(query); m != nil {
			query, joinTo, joinSep, joinFrom = m[1], m[2], m[3], m[4:]
		}
		m := outerBy.FindStringSubmatch(query)
		if m == nil {
			t.Errorf("OTel MongoDB query is not grouped: %s", body.Query)
			json.NewEncoder(w).Encode([]any{})
			return
		}
		seen := map[string]bool{}
		out := []map[string]any{}
		for i, series := range stored {
			labels := map[string]string{}
			for _, name := range strings.Split(m[1], ", ") {
				if v, ok := series[name]; ok {
					labels[name] = v
				}
			}
			if joinTo != "" {
				var parts []string
				for _, name := range joinFrom {
					parts = append(parts, labels[name])
				}
				labels[joinTo] = strings.Join(parts, joinSep)
			}
			if key := fmt.Sprint(labels); !seen[key] {
				seen[key] = true
				out = append(out, map[string]any{"metric": labels, "value": []any{1700000000, strconv.Itoa(i + 1)}})
			}
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "mongodb")
	if db.Variant != "otel_receiver" {
		t.Fatalf("variant = %q, want otel_receiver", db.Variant)
	}
	want := map[string]any{"mongo-a:27017": float64(1), "mongo-a:27018": float64(2)}
	for _, km := range dbExporterConfigs["mongodb"].Variants[0].KeyMetrics {
		if got := db.Metrics[km.Name]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", km.Name, got, want)
		}
	}
}

func TestGetDatabaseServerMetricsHandler_RedisEnterpriseVariant(t *testing.T) {
	var queries []string
	var queriesMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
			Query   string   `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if strings.Contains(r.URL.Path, "prom_label_values") {
			if strings.Contains(strings.Join(body.Matches, ""), "bdb_") {
				json.NewEncoder(w).Encode([]string{"bdb_conns"})
				return
			}
			json.NewEncoder(w).Encode([]string{})
			return
		}
		queriesMu.Lock()
		queries = append(queries, body.Query)
		queriesMu.Unlock()
		json.NewEncoder(w).Encode([]map[string]any{{
			"metric": map[string]string{"bdb_name": "payments-cache"},
			"value":  []any{1700000000, "140"},
		}})
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "redis")
	if !db.Available {
		t.Fatal("expected Redis Enterprise metrics to be available")
	}
	if db.Variant != "redis_enterprise" {
		t.Errorf("variant = %q, want redis_enterprise", db.Variant)
	}
	if got := db.Metrics["connections"].(map[string]any)["payments-cache"]; got != float64(140) {
		t.Errorf("connections[payments-cache] = %v, want 140", got)
	}
	if len(queries) == 0 {
		t.Fatal("expected Redis Enterprise key metric queries")
	}
	for _, query := range queries {
		if !strings.Contains(query, " by (bdb_name)") {
			t.Errorf("Redis Enterprise query is not grouped by bdb_name: %s", query)
		}
	}
}

func TestGetDatabaseServerMetricsHandler_MongoDBOTelTrimsTrailingColonWhenPortEmpty(t *testing.T) {
	km := mongoOTelKeyMetric("current_connections", "max by (server_address, server_port) (mongodb_connection_count{type='current'})")
	series := apiPromInstantResp{
		{Metric: map[string]string{"mongodb_instance": "db-1:"}, Value: []any{1700000000, "42"}},
		{Metric: map[string]string{"mongodb_instance": "db-2:27018"}, Value: []any{1700000000, "84"}},
	}
	got, ok := keyMetricValue(km, series).(map[string]float64)
	if !ok {
		t.Fatalf("expected map[string]float64, got %T", got)
	}
	if got["db-1"] != 42 {
		t.Errorf("db-1 = %v, want 42 (keys: %v)", got["db-1"], got)
	}
	if _, hasColon := got["db-1:"]; hasColon {
		t.Errorf("unexpected trailing-colon key db-1: in %v", got)
	}
	if got["db-2:27018"] != 84 {
		t.Errorf("db-2:27018 = %v, want 84", got["db-2:27018"])
	}
}

func TestGetDatabaseServerMetricsHandler_RedisReturnsBothExporterAndEnterprise(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
			Query   string   `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if strings.Contains(r.URL.Path, "prom_label_values") {
			if strings.Contains(strings.Join(body.Matches, ""), "bdb_") {
				json.NewEncoder(w).Encode([]string{"bdb_conns"})
				return
			}
			json.NewEncoder(w).Encode([]string{"redis_connected_clients"})
			return
		}
		if strings.Contains(body.Query, "bdb_name") {
			json.NewEncoder(w).Encode([]map[string]any{{
				"metric": map[string]string{"bdb_name": "payments-cache"},
				"value":  []any{1700000000, "140"},
			}})
			return
		}
		if strings.Contains(body.Query, "redis_connected_clients") {
			json.NewEncoder(w).Encode([]map[string]any{{
				"metric": map[string]string{},
				"value":  []any{1700000000, "12"},
			}})
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{})
	}))
	defer server.Close()

	handler := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		DBSystem:        "redis",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var parsed struct {
		Count     int `json:"count"`
		Databases []struct {
			DBSystem  string         `json:"db_system"`
			Available bool           `json:"available"`
			Variant   string         `json:"variant"`
			Metrics   map[string]any `json:"metrics"`
		} `json:"databases"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &parsed); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if parsed.Count != 2 || len(parsed.Databases) != 2 {
		t.Fatalf("count = %d (len=%d), want 2", parsed.Count, len(parsed.Databases))
	}
	if parsed.Databases[0].Variant != "exporter" || parsed.Databases[0].Metrics["connected_clients"] != float64(12) {
		t.Errorf("first variant = %+v, want exporter with connected_clients=12", parsed.Databases[0])
	}
	conns, _ := parsed.Databases[1].Metrics["connections"].(map[string]any)
	if parsed.Databases[1].Variant != "redis_enterprise" || conns["payments-cache"] != float64(140) {
		t.Errorf("second variant = %+v, want redis_enterprise with connections[payments-cache]=140", parsed.Databases[1])
	}
}

// mongodbreceiver records connections, memory and document operations once per
// database, from the server-wide serverStatus, and splits them by a type label.
func TestMongoDBOTelKeyMetricsCountEachServerOnce(t *testing.T) {
	want := map[string]string{
		"current_connections":         "max by (server_address, server_port) (mongodb_connection_count{type='current'})",
		"resident_memory_bytes":       "max by (server_address, server_port) (mongodb_memory_usage_bytes{type='resident'})",
		"document_ops_per_sec":        "sum by (server_address, server_port) (max by (server_address, server_port, operation) (rate(mongodb_document_operation_count[5m])))",
		"cache_ops_per_sec":           "sum by (server_address, server_port) (rate(mongodb_cache_operations_total[5m]))",
		"global_lock_time_ms_per_sec": "sum by (server_address, server_port) (rate(mongodb_global_lock_time_milliseconds_total[5m]))",
		"open_cursors":                "sum by (server_address, server_port) (mongodb_cursor_count)",
		"data_size_bytes":             "sum by (server_address, server_port) (mongodb_data_size_bytes)",
	}
	for name, query := range want {
		want[name] = "label_join(" + query + ", 'mongodb_instance', ':', 'server_address', 'server_port')"
	}
	got := map[string]string{}
	for _, km := range dbExporterConfigs["mongodb"].Variants[0].KeyMetrics {
		got[km.Name] = km.Query
		if km.ByLabel != "mongodb_instance" {
			t.Errorf("%s: ByLabel = %q, want mongodb_instance", km.Name, km.ByLabel)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("otel_receiver queries:\n got %v\nwant %v", got, want)
	}
}

// The probe fake evaluates each prefix regex against a metric catalog, so a
// prefix broad enough to catch another collector's names picks the wrong variant.
func TestGetDatabaseServerMetricsHandler_VariantFromMetricCatalog(t *testing.T) {
	tests := []struct {
		name     string
		dbSystem string
		catalog  []string
		want     string
	}{
		{"percona mongodb exporter", "mongodb", []string{"mongodb_up", "mongodb_ss_connections"}, "exporter"},
		{"otel mongodbreceiver", "mongodb", []string{"mongodb_connection_count", "mongodb_memory_usage_bytes", "mongodb_cursor_count"}, "otel_receiver"},
		{"redis_exporter", "redis", []string{"redis_up", "redis_connected_clients"}, "exporter"},
		{"redis enterprise with acl metrics", "redis", []string{"redis_acl_access_denied_auth", "bdb_conns", "bdb_used_memory"}, "redis_enterprise"},
		{"otel sqlserverreceiver", "mssql", []string{"sqlserver_user_connection_count", "sqlserver_batch_request_rate_per_second"}, "exporter"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := catalogPromServer(t, tt.catalog)
			defer server.Close()

			db := runDatabaseMetrics(t, server, tt.dbSystem)
			if !db.Available || db.Variant != tt.want {
				t.Errorf("available = %v, variant = %q; want true, %s", db.Available, db.Variant, tt.want)
			}
		})
	}
}

func catalogPromServer(t *testing.T, catalog []string) *httptest.Server {
	matchFilter := regexp.MustCompile(`^\{__name__=~"(.*)"\}$`)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !strings.Contains(r.URL.Path, "prom_label_values") {
			json.NewEncoder(w).Encode([]map[string]any{{"metric": map[string]string{}, "value": []any{1700000000, "1"}}})
			return
		}
		found := []string{}
		for _, match := range body.Matches {
			m := matchFilter.FindStringSubmatch(match)
			if m == nil {
				t.Errorf("unexpected probe matcher %q", match)
				continue
			}
			name := regexp.MustCompile("^(?:" + m[1] + ")$")
			found = append(found, slices.DeleteFunc(slices.Clone(catalog), func(n string) bool { return !name.MatchString(n) })...)
		}
		json.NewEncoder(w).Encode(found)
	}))
}

// No SQL Server key reads the legacy exporter's mssql_* names, so they must not make SQL Server available.
func TestGetDatabaseServerMetricsHandler_SQLServerIgnoresLegacyExporterNames(t *testing.T) {
	server := catalogPromServer(t, []string{"mssql_up", "mssql_user_connections", "mssql_batch_requests_total"})
	defer server.Close()

	db := runDatabaseMetrics(t, server, "mssql")
	if db.Available {
		t.Error("available = true for mssql_* series only; want false")
	}
	if want := []string{"sqlserver_"}; !slices.Equal(db.ProbedPrefixes, want) {
		t.Errorf("probed_prefixes = %v, want %v", db.ProbedPrefixes, want)
	}
}

func TestGetDatabaseServerMetricsHandler_ElasticsearchCloudWatchVariant(t *testing.T) {
	var queries []string
	var queriesMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
			Query   string   `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if strings.Contains(r.URL.Path, "prom_label_values") {
			if strings.Contains(strings.Join(body.Matches, ""), "amazonaws_com_AWS_ES_") {
				json.NewEncoder(w).Encode([]string{"amazonaws_com_AWS_ES_CPUUtilization"})
				return
			}
			json.NewEncoder(w).Encode([]string{})
			return
		}
		queriesMu.Lock()
		queries = append(queries, body.Query)
		queriesMu.Unlock()
		json.NewEncoder(w).Encode([]map[string]any{{
			"metric": map[string]string{"DomainName": "orders"},
			"value":  []any{1700000000, "42"},
		}})
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "elasticsearch")
	if !db.Available {
		t.Fatal("expected CloudWatch Elasticsearch metrics to be available")
	}
	if db.Variant != "aws_cloudwatch" {
		t.Errorf("variant = %q, want aws_cloudwatch", db.Variant)
	}
	if got := db.Metrics["cpu_utilization_pct"].(map[string]any)["orders"]; got != float64(42) {
		t.Errorf("cpu_utilization_pct[orders] = %v, want 42", got)
	}
	if len(queries) == 0 {
		t.Fatal("expected CloudWatch key metric queries")
	}
	for _, query := range queries {
		if !strings.Contains(query, " by (DomainName)") {
			t.Errorf("CloudWatch query is not grouped by DomainName: %s", query)
		}
	}
}

func TestGetDatabaseServerMetricsHandler_ElasticsearchExporterVariant(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "prom_label_values") {
			json.NewEncoder(w).Encode([]string{"elasticsearch_cluster_health_status"})
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{"metric": map[string]string{}, "value": []any{1700000000, "1"}}})
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "elasticsearch")
	if !db.Available || db.Variant != "exporter" {
		t.Errorf("available = %v, variant = %q; want true, exporter", db.Available, db.Variant)
	}
	if _, ok := db.Metrics["active_shards"]; !ok {
		t.Error("exporter metrics changed: active_shards is missing")
	}
}

func TestGetDatabaseServerMetricsHandler_ElasticsearchUnavailableListsProbedPrefixes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]string{})
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "elasticsearch")
	want := []string{"elasticsearch_", "es_", "amazonaws_com_AWS_ES_"}
	if db.Available || !slices.Equal(db.ProbedPrefixes, want) {
		t.Errorf("available = %v, probed_prefixes = %v; want false, %v", db.Available, db.ProbedPrefixes, want)
	}
}

func TestGetDatabaseServerMetricsHandler_ProbeFailureIsNotAbsence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusInternalServerError)
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "elasticsearch")
	if db.ProbeError == "" {
		t.Fatal("expected probe_error for failed probes")
	}
	if !strings.Contains(db.ProbeError, "probe failed") {
		t.Errorf("probe_error = %q, want probe failed diagnostic", db.ProbeError)
	}
	if db.Hint != "" {
		t.Errorf("hint = %q, want no missing-exporter advice after a failed probe", db.Hint)
	}
}

func TestGetDatabaseServerMetricsHandler_EmptyProbeBodyIsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "elasticsearch")
	if db.ProbeError == "" {
		t.Fatal("expected probe_error for empty probe response")
	}
	if db.Hint != "" {
		t.Errorf("hint = %q, want no missing-exporter advice after an empty probe response", db.Hint)
	}
}

func TestGetDatabaseServerMetricsHandler_ReportsPreferredProbeFailureAfterFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if strings.Contains(r.URL.Path, "prom_label_values") {
			if strings.Contains(strings.Join(body.Matches, ""), "amazonaws_com_AWS_ES_") {
				json.NewEncoder(w).Encode([]string{"amazonaws_com_AWS_ES_CPUUtilization"})
				return
			}
			http.Error(w, "exporter probe unavailable", http.StatusBadGateway)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{
			"metric": map[string]string{"DomainName": "orders"},
			"value":  []any{1700000000, "42"},
		}})
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "elasticsearch")
	if !db.Available || db.Variant != "aws_cloudwatch" {
		t.Errorf("available = %v, variant = %q; want true, aws_cloudwatch", db.Available, db.Variant)
	}
	if !strings.Contains(db.ProbeError, "exporter") {
		t.Errorf("probe_error = %q, want exporter failure diagnostic", db.ProbeError)
	}
}

func TestGetDatabaseServerMetricsHandler_AllSystemsSortedByDBSystem(t *testing.T) {
	// Probes for postgres and mysql succeed; every other probe fails, so the
	// response mixes available and failed-probe entries.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Matches []string `json:"matches"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !strings.Contains(r.URL.Path, "prom_label_values") {
			json.NewEncoder(w).Encode([]map[string]any{{"metric": map[string]string{}, "value": []any{1700000000, "1"}}})
			return
		}
		matches := strings.Join(body.Matches, "")
		if strings.Contains(matches, "pg_") || strings.Contains(matches, "mysql_") {
			json.NewEncoder(w).Encode([]string{"pg_up", "mysql_up"})
			return
		}
		http.Error(w, "upstream unavailable", http.StatusInternalServerError)
	}))
	defer server.Close()

	want := slices.Sorted(maps.Keys(dbExporterConfigs))
	handler := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))
	for run := range 5 {
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{LookbackMinutes: 60})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		var response struct {
			Databases []struct {
				DBSystem string `json:"db_system"`
			} `json:"databases"`
		}
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got := make([]string, 0, len(response.Databases))
		for _, db := range response.Databases {
			got = append(got, db.DBSystem)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("run %d: db_system order = %v, want %v", run, got, want)
		}
	}
}

type databaseMetricsTestResult struct {
	Available      bool           `json:"available"`
	Variant        string         `json:"variant"`
	Metrics        map[string]any `json:"metrics"`
	MissingMetrics []string       `json:"missing_metrics"`
	ProbedPrefixes []string       `json:"probed_prefixes"`
	ProbeError     string         `json:"probe_error"`
	Hint           string         `json:"-"`
}

func runDatabaseMetrics(t *testing.T, server *httptest.Server, dbSystem string) databaseMetricsTestResult {
	t.Helper()
	result, _, err := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))(
		context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{DBSystem: dbSystem, LookbackMinutes: 60},
	)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	var response struct {
		Databases []databaseMetricsTestResult `json:"databases"`
		Hint      string                      `json:"hint"`
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("unmarshal %s: %v", text, err)
	}
	if len(response.Databases) != 1 {
		t.Fatalf("got %d databases, want 1: %s", len(response.Databases), text)
	}
	db := response.Databases[0]
	db.Hint = response.Hint
	return db
}

func TestGetDatabaseServerMetricsHandler_KeepsKeysWithNoSeries(t *testing.T) {
	keyMetrics := dbExporterConfigs["oracle"].KeyMetrics
	answered := keyMetrics[0]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "prom_label_values") {
			json.NewEncoder(w).Encode([]string{"oracledb_up"})
			return
		}
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode instant query body: %v", err)
		}
		if body.Query != answered.Query {
			json.NewEncoder(w).Encode([]any{})
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{
			"metric": map[string]string{"oracledb_instance_name": "ORCL"},
			"value":  []any{1700000000, "7"},
		}})
	}))
	defer server.Close()

	handler := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		DBSystem:        "oracle",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	var response struct {
		Databases []struct {
			Available      bool           `json:"available"`
			Metrics        map[string]any `json:"metrics"`
			MissingMetrics []string       `json:"missing_metrics"`
		} `json:"databases"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if len(response.Databases) != 1 {
		t.Fatalf("expected one database, got %d", len(response.Databases))
	}
	db := response.Databases[0]
	if !db.Available {
		t.Error("expected oracle to stay available when some key metrics have no series")
	}

	var wantMissing []string
	for _, km := range keyMetrics {
		value, present := db.Metrics[km.Name]
		if !present {
			t.Errorf("key %q missing from metrics", km.Name)
			continue
		}
		if km.Name == answered.Name {
			if value == nil {
				t.Errorf("key %q: expected a value, got null", km.Name)
			}
			continue
		}
		if value != nil {
			t.Errorf("key %q: expected null for a query with no series, got %v", km.Name, value)
		}
		wantMissing = append(wantMissing, km.Name)
	}
	sort.Strings(wantMissing)
	if strings.Join(db.MissingMetrics, ",") != strings.Join(wantMissing, ",") {
		t.Errorf("missing_metrics = %v, want %v", db.MissingMetrics, wantMissing)
	}
}

func TestOracleKeyMetricsUseOracledbExporterNames(t *testing.T) {
	want := map[string][]string{
		"active_sessions":          {"oracledb_sessions_usage"},
		"executions_per_sec":       {"oracledb_executions_total"},
		"user_commits_per_sec":     {"oracledb_user_commits_total"},
		"user_rollbacks_per_sec":   {"oracledb_user_rollbacks_total"},
		"parse_calls_per_sec":      {"oracledb_parse_calls_total"},
		"hard_parses_per_sec":      {"oracledb_hard_parses_total"},
		"logical_reads_per_sec":    {"oracledb_logical_reads_total"},
		"consistent_gets_per_sec":  {"oracledb_consistent_gets_total"},
		"db_block_gets_per_sec":    {"oracledb_db_block_gets_total"},
		"physical_reads_per_sec":   {"oracledb_physical_reads_total"},
		"cpu_time_seconds_per_sec": {"oracledb_cpu_time_seconds_total"},
		"tablespace_used_pct":      {"oracledb_tablespace_size_usage_bytes", "oracledb_tablespace_size_limit_bytes"},
	}
	metricName := regexp.MustCompile(`\boracle(?:db)?_[a-z_]+`)

	keyMetrics := dbExporterConfigs["oracle"].KeyMetrics
	if len(keyMetrics) != len(want) {
		t.Errorf("got %d oracle key metrics, want %d", len(keyMetrics), len(want))
	}
	for _, km := range keyMetrics {
		t.Run(km.Name, func(t *testing.T) {
			wantNames, ok := want[km.Name]
			if !ok {
				t.Fatalf("unexpected key %q (query %s)", km.Name, km.Query)
			}
			got := slices.DeleteFunc(metricName.FindAllString(km.Query, -1), func(name string) bool {
				return name == "oracledb_instance_name"
			})
			sort.Strings(got)
			got = slices.Compact(got)
			wantSorted := slices.Sorted(slices.Values(wantNames))
			if !slices.Equal(got, wantSorted) {
				t.Errorf("query %s references %v, want %v", km.Query, got, wantSorted)
			}
			if !strings.Contains(km.Query, "by (oracledb_instance_name)") {
				t.Errorf("query %s is not grouped by oracledb_instance_name", km.Query)
			}
		})
	}
}

func TestGetDatabaseServerMetricsHandler_OracleValuesPerInstance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "prom_label_values") {
			json.NewEncoder(w).Encode([]string{"oracledb_up"})
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"metric": map[string]string{"oracledb_instance_name": "ORCL1"}, "value": []any{1700000000, "3"}},
			{"metric": map[string]string{"oracledb_instance_name": "ORCL2"}, "value": []any{1700000000, "5"}},
			{"metric": map[string]string{"oracledb_instance_name": "ORCL3"}, "value": []any{1700000000, "NaN"}},
		})
	}))
	defer server.Close()

	handler := NewGetDatabaseServerMetricsHandler(server.Client(), testDBConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		DBSystem:        "oracle",
		LookbackMinutes: 60,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	var response struct {
		Databases []struct {
			Metrics map[string]map[string]float64 `json:"metrics"`
		} `json:"databases"`
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("failed to unmarshal %s: %v", text, err)
	}
	got := response.Databases[0].Metrics["active_sessions"]
	want := map[string]float64{"ORCL1": 3, "ORCL2": 5}
	if !maps.Equal(got, want) {
		t.Errorf("active_sessions = %v, want %v (non-finite samples dropped)", got, want)
	}
}

func TestMSSQLKeyMetricsUseSQLServerReceiverNames(t *testing.T) {
	want := map[string]struct{ aggregation, metric string }{
		"user_connections":           {"sum", "sqlserver_user_connection_count"},
		"batch_requests_per_sec":     {"sum", "sqlserver_batch_request_rate_per_second"},
		"buffer_cache_hit_ratio_pct": {"avg", "sqlserver_page_buffer_cache_hit_ratio_percent"},
		"page_life_expectancy_sec":   {"min", "sqlserver_page_life_expectancy_seconds"},
		"deadlocks_per_sec":          {"sum", "sqlserver_deadlock_rate_per_s"},
		"lock_waits_per_sec":         {"sum", "sqlserver_lock_wait_rate_per_second"},
	}
	metricName := regexp.MustCompile(`\b(?:mssql|sqlserver)_[a-z_]+`)
	rateFunction := regexp.MustCompile(`\b(?:i?rate|increase)\(`)

	keyMetrics := dbExporterConfigs["mssql"].KeyMetrics
	if len(keyMetrics) != len(want) {
		t.Errorf("got %d mssql key metrics, want %d", len(keyMetrics), len(want))
	}
	for _, km := range keyMetrics {
		t.Run(km.Name, func(t *testing.T) {
			w, ok := want[km.Name]
			if !ok {
				t.Fatalf("unexpected key %q (query %s)", km.Name, km.Query)
			}
			if got := metricName.FindAllString(km.Query, -1); !slices.Equal(got, []string{w.metric}) {
				t.Errorf("query %s references %v, want [%s]", km.Query, got, w.metric)
			}
			if rateFunction.MatchString(km.Query) {
				t.Errorf("query %s wraps a series the receiver already reports per second", km.Query)
			}
			if !strings.HasPrefix(km.Query, w.aggregation+" by (host_name) (") || km.ByLabel != "host_name" {
				t.Errorf("query %s (by label %q) does not take %s per host_name", km.Query, km.ByLabel, w.aggregation)
			}
		})
	}
}

// The fake evaluates "<op> by (host_name) (<metric>)" over raw receiver series. sql-a runs two
// instances and each host reports page life expectancy per buffer node, so a key with the wrong
// name, aggregation, grouping or a rate() wrapper reads the wrong value.
func TestGetDatabaseServerMetricsHandler_SQLServerValuesPerHost(t *testing.T) {
	type sample struct {
		host  string
		value float64
	}
	stored := map[string][]sample{
		"sqlserver_user_connection_count":               {{"sql-a", 12}, {"sql-a", 3}, {"sql-b", 7}},
		"sqlserver_batch_request_rate_per_second":       {{"sql-a", 40}, {"sql-a", 0.5}, {"sql-b", 10}},
		"sqlserver_page_buffer_cache_hit_ratio_percent": {{"sql-a", 99}, {"sql-a", 97}, {"sql-b", 100}},
		"sqlserver_page_life_expectancy_seconds":        {{"sql-a", 900}, {"sql-a", 300}, {"sql-b", 1200}, {"sql-b", 1500}},
		"sqlserver_deadlock_rate_per_s":                 {{"sql-a", 0.5}, {"sql-b", 0}},
		"sqlserver_lock_wait_rate_per_second":           {{"sql-a", 2}, {"sql-b", 0.25}},
	}
	want := map[string]map[string]float64{
		"user_connections":           {"sql-a": 15, "sql-b": 7},
		"batch_requests_per_sec":     {"sql-a": 40.5, "sql-b": 10},
		"buffer_cache_hit_ratio_pct": {"sql-a": 98, "sql-b": 100},
		"page_life_expectancy_sec":   {"sql-a": 300, "sql-b": 1200},
		"deadlocks_per_sec":          {"sql-a": 0.5, "sql-b": 0},
		"lock_waits_per_sec":         {"sql-a": 2, "sql-b": 0.25},
	}
	aggregate := func(op string, values []float64) float64 {
		if op == "min" {
			return slices.Min(values)
		}
		var sum float64
		for _, v := range values {
			sum += v
		}
		if op == "avg" {
			return sum / float64(len(values))
		}
		return sum
	}
	byHost := regexp.MustCompile(`^(sum|avg|min) by \(host_name\) \((sqlserver_[a-z_]+)\)$`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "prom_label_values") {
			json.NewEncoder(w).Encode([]string{"sqlserver_user_connection_count"})
			return
		}
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode instant query body: %v", err)
		}
		m := byHost.FindStringSubmatch(body.Query)
		if m == nil {
			t.Errorf("query %s is not <sum|avg|min> by (host_name) over one sqlserver_* series", body.Query)
			json.NewEncoder(w).Encode([]any{})
			return
		}
		values := map[string][]float64{}
		for _, s := range stored[m[2]] {
			values[s.host] = append(values[s.host], s.value)
		}
		out := []map[string]any{}
		for host, v := range values {
			out = append(out, map[string]any{
				"metric": map[string]string{"host_name": host},
				"value":  []any{1700000000, strconv.FormatFloat(aggregate(m[1], v), 'f', -1, 64)},
			})
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer server.Close()

	db := runDatabaseMetrics(t, server, "mssql")
	if !db.Available {
		t.Fatal("expected SQL Server to be available")
	}
	for key, wantByHost := range want {
		got := map[string]float64{}
		if raw, ok := db.Metrics[key].(map[string]any); ok {
			for host, v := range raw {
				got[host], _ = v.(float64)
			}
		}
		if !maps.Equal(got, wantByHost) {
			t.Errorf("%s = %v, want %v", key, db.Metrics[key], wantByHost)
		}
	}
	if len(db.MissingMetrics) != 0 {
		t.Errorf("missing_metrics = %v, want none", db.MissingMetrics)
	}
}

func TestKeyMetricValue_NonFiniteSamples(t *testing.T) {
	series := func(instanceValues ...string) apiPromInstantResp {
		var resp apiPromInstantResp
		for i := 0; i < len(instanceValues); i += 2 {
			resp = append(resp, apiPromInstantResp{{
				Metric: map[string]string{"oracledb_instance_name": instanceValues[i]},
				Value:  []any{1700000000.0, instanceValues[i+1]},
			}}...)
		}
		return resp
	}
	scalar := dbKeyMetric{Name: "scalar"}
	grouped := dbKeyMetric{Name: "grouped", ByLabel: "oracledb_instance_name"}

	tests := []struct {
		name   string
		km     dbKeyMetric
		series apiPromInstantResp
		want   any
	}{
		{"scalar finite", scalar, series("", "2"), 2.0},
		{"scalar NaN", scalar, series("", "NaN"), nil},
		{"scalar no series", scalar, nil, nil},
		{"grouped mixed omits non-finite instance", grouped, series("ORCL1", "3", "ORCL3", "NaN", "ORCL4", "+Inf"), map[string]float64{"ORCL1": 3}},
		{"grouped all non-finite", grouped, series("ORCL1", "NaN", "ORCL2", "-Inf"), nil},
		{"grouped no series", grouped, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := keyMetricValue(tt.km, tt.series); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestGetDatabaseServerMetricsHandler_UnknownDBSystem(t *testing.T) {
	handler := NewGetDatabaseServerMetricsHandler(nil, testDBConfig("http://unused"))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		DBSystem:        "cassandra",
		LookbackMinutes: 60,
	})
	if err == nil {
		t.Fatal("expected error for unsupported db_system, got nil")
	}
	if !strings.Contains(err.Error(), "unknown db_system") {
		t.Errorf("expected 'unknown db_system' in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "cassandra") {
		t.Errorf("expected db_system name in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), supportedDBSystems) {
		t.Errorf("expected full supported list %q in error, got: %v", supportedDBSystems, err)
	}
}

func TestGetDatabaseServerMetricsHandler_Integration(t *testing.T) {
	cfg := utils.SetupTestConfigOrSkip(t)

	handler := NewGetDatabaseServerMetricsHandler(http.DefaultClient, *cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseServerMetricsArgs{
		LookbackMinutes: 60,
	})
	if utils.CheckAPIError(t, err) {
		return
	}

	text := utils.GetTextContent(t, result)
	t.Logf("get_database_server_metrics response (%d bytes): %.500s", len(text), text)
}
