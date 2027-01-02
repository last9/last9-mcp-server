package apm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Cap outbound PromQL fan-out when db_system is omitted (71 queries across the 8 exporters, 91 when every variant also matches).
const maxDBMetricConcurrency = 12

type GetDatabaseServerMetricsArgs struct {
	DBSystem        string  `json:"db_system,omitempty" jsonschema:"Database type from get_databases"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back (default: 60, maximum: 527040)"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339 format"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339 format"`
}

// dbExporterConfig defines known metric prefixes and key queries for each database exporter type.
type dbExporterConfig struct {
	DisplayName    string
	MetricPrefixes []string // prefixes to probe for existence
	KeyMetrics     []dbKeyMetric
	Variants       []dbMetricVariant
}

type dbMetricVariant struct {
	Name           string
	MetricPrefixes []string
	KeyMetrics     []dbKeyMetric
}

type dbKeyMetric struct {
	Name    string // human-readable metric name
	Query   string // PromQL query
	ByLabel string // when set, the value maps each series' ByLabel value to its sample
}

// Oracle keys are per instance so a host running several instances is not merged.
// Names follow the oracledb exporter, as the Last9 infrastructure database queries do.
func oracleKeyMetric(name, query string) dbKeyMetric {
	return dbKeyMetric{Name: name, Query: query, ByLabel: "oracledb_instance_name"}
}

func oracleRateKeyMetric(name, counter string) dbKeyMetric {
	return oracleKeyMetric(name, fmt.Sprintf("sum by (oracledb_instance_name) (rate(%s[5m]))", counter))
}

// SQL Server keys read the sqlserverreceiver series per host_name, as the Last9 SQL Server database view does.
// The receiver already reports its *_per_second and *_per_s series as rates, so none is wrapped in rate().
func mssqlKeyMetric(name, aggregation, metric string) dbKeyMetric {
	return dbKeyMetric{Name: name, Query: fmt.Sprintf("%s by (host_name) (%s)", aggregation, metric), ByLabel: "host_name"}
}

// mongodbreceiver identifies an instance by its server.address and server.port
// resource attributes; join them so the key reads address:port.
func mongoOTelKeyMetric(name, query string) dbKeyMetric {
	return dbKeyMetric{
		Name:    name,
		Query:   fmt.Sprintf("label_join(%s, 'mongodb_instance', ':', 'server_address', 'server_port')", query),
		ByLabel: "mongodb_instance",
	}
}

var dbExporterConfigs = map[string]dbExporterConfig{
	"postgresql": {
		DisplayName:    "PostgreSQL",
		MetricPrefixes: []string{"pg_", "postgres_", "postgresql_"},
		KeyMetrics: []dbKeyMetric{
			{Name: "active_connections", Query: "sum(pg_stat_activity_count)"},
			{Name: "max_connections", Query: "pg_settings_max_connections"},
			{Name: "connection_utilization_pct", Query: "100 * sum(pg_stat_activity_count) / pg_settings_max_connections"},
			{Name: "cache_hit_ratio_pct", Query: "100 * sum(pg_stat_database_blks_hit) / (sum(pg_stat_database_blks_hit) + sum(pg_stat_database_blks_read) + 1)"},
			{Name: "transactions_per_sec", Query: "sum(rate(pg_stat_database_xact_commit[5m])) + sum(rate(pg_stat_database_xact_rollback[5m]))"},
			{Name: "rollback_ratio_pct", Query: "100 * sum(rate(pg_stat_database_xact_rollback[5m])) / (sum(rate(pg_stat_database_xact_commit[5m])) + sum(rate(pg_stat_database_xact_rollback[5m])) + 0.001)"},
			{Name: "deadlocks_total", Query: "sum(pg_stat_database_deadlocks)"},
			{Name: "replication_lag_seconds", Query: "max(pg_replication_lag)"},
			{Name: "database_size_bytes", Query: "sum(pg_database_size_bytes)"},
			{Name: "idle_in_transaction", Query: "sum(pg_stat_activity_count{state='idle in transaction'})"},
		},
	},
	"mysql": {
		DisplayName:    "MySQL",
		MetricPrefixes: []string{"mysql_", "mysqld_"},
		KeyMetrics: []dbKeyMetric{
			{Name: "active_connections", Query: "mysql_global_status_threads_connected"},
			{Name: "max_connections", Query: "mysql_global_variables_max_connections"},
			{Name: "connection_utilization_pct", Query: "100 * mysql_global_status_threads_connected / mysql_global_variables_max_connections"},
			{Name: "buffer_pool_hit_ratio_pct", Query: "100 * (1 - mysql_global_status_innodb_buffer_pool_reads / (mysql_global_status_innodb_buffer_pool_read_requests + 1))"},
			{Name: "queries_per_sec", Query: "rate(mysql_global_status_queries[5m])"},
			{Name: "slow_queries_per_sec", Query: "rate(mysql_global_status_slow_queries[5m])"},
			{Name: "replication_lag_seconds", Query: "mysql_slave_status_seconds_behind_master"},
			{Name: "threads_running", Query: "mysql_global_status_threads_running"},
			{Name: "table_locks_waited_per_sec", Query: "rate(mysql_global_status_table_locks_waited[5m])"},
			{Name: "aborted_connections_per_sec", Query: "rate(mysql_global_status_aborted_connects[5m])"},
		},
	},
	"oracle": {
		DisplayName:    "Oracle",
		MetricPrefixes: []string{"oracle_", "oracledb_"},
		KeyMetrics: []dbKeyMetric{
			oracleKeyMetric("active_sessions", `sum by (oracledb_instance_name) (oracledb_sessions_usage{session_status="ACTIVE"})`),
			oracleRateKeyMetric("executions_per_sec", "oracledb_executions_total"),
			oracleRateKeyMetric("user_commits_per_sec", "oracledb_user_commits_total"),
			oracleRateKeyMetric("user_rollbacks_per_sec", "oracledb_user_rollbacks_total"),
			oracleRateKeyMetric("parse_calls_per_sec", "oracledb_parse_calls_total"),
			oracleRateKeyMetric("hard_parses_per_sec", "oracledb_hard_parses_total"),
			oracleRateKeyMetric("logical_reads_per_sec", "oracledb_logical_reads_total"),
			oracleRateKeyMetric("consistent_gets_per_sec", "oracledb_consistent_gets_total"),
			oracleRateKeyMetric("db_block_gets_per_sec", "oracledb_db_block_gets_total"),
			oracleRateKeyMetric("physical_reads_per_sec", "oracledb_physical_reads_total"),
			oracleRateKeyMetric("cpu_time_seconds_per_sec", "oracledb_cpu_time_seconds_total"),
			oracleKeyMetric("tablespace_used_pct", "max by (oracledb_instance_name) (100 * oracledb_tablespace_size_usage_bytes / (oracledb_tablespace_size_limit_bytes > 0))"),
		},
	},
	"redis": {
		DisplayName:    "Redis",
		MetricPrefixes: []string{"redis_connected_clients", "redis_memory_used_bytes", "redis_commands_processed_total", "redis_up"},
		KeyMetrics: []dbKeyMetric{
			{Name: "connected_clients", Query: "sum(redis_connected_clients)"},
			{Name: "used_memory_bytes", Query: "sum(redis_memory_used_bytes)"},
			{Name: "max_memory_bytes", Query: "sum(redis_memory_max_bytes)"},
			{Name: "memory_utilization_pct", Query: "100 * sum(redis_memory_used_bytes) / (sum(redis_memory_max_bytes) + 1)"},
			{Name: "hit_rate_pct", Query: "100 * sum(redis_keyspace_hits_total) / (sum(redis_keyspace_hits_total) + sum(redis_keyspace_misses_total) + 1)"},
			{Name: "ops_per_sec", Query: "sum(rate(redis_commands_processed_total[5m]))"},
			{Name: "evicted_keys_per_sec", Query: "sum(rate(redis_evicted_keys_total[5m]))"},
			{Name: "replication_lag_seconds", Query: "max(redis_replication_delay)"},
			{Name: "blocked_clients", Query: "sum(redis_blocked_clients)"},
		},
		Variants: []dbMetricVariant{{
			Name:           "redis_enterprise",
			MetricPrefixes: []string{"bdb_"},
			KeyMetrics: []dbKeyMetric{
				{Name: "connections", Query: "sum by (bdb_name) (bdb_conns)", ByLabel: "bdb_name"},
				{Name: "used_memory_bytes", Query: "sum by (bdb_name) (bdb_used_memory)", ByLabel: "bdb_name"},
				{Name: "ops_per_sec", Query: "sum by (bdb_name) (bdb_total_req)", ByLabel: "bdb_name"},
				{Name: "avg_latency_sec", Query: "avg by (bdb_name) (bdb_avg_latency)", ByLabel: "bdb_name"},
				{Name: "total_keys", Query: "sum by (bdb_name) (bdb_no_of_keys)", ByLabel: "bdb_name"},
				{Name: "evicted_objects_per_sec", Query: "sum by (bdb_name) (bdb_evicted_objects)", ByLabel: "bdb_name"},
			},
		}},
	},
	"mongodb": {
		DisplayName:    "MongoDB",
		MetricPrefixes: []string{"mongodb_ss_", "mongodb_mongod_", "mongo_"},
		KeyMetrics: []dbKeyMetric{
			{Name: "current_connections", Query: "sum(mongodb_ss_connections{conn_type='current'})"},
			{Name: "available_connections", Query: "sum(mongodb_ss_connections{conn_type='available'})"},
			{Name: "ops_per_sec", Query: "sum(rate(mongodb_ss_opcounters[5m]))"},
			{Name: "cache_hit_ratio_pct", Query: "100 * mongodb_ss_wt_cache_pages_requested_from_the_cache / (mongodb_ss_wt_cache_pages_requested_from_the_cache + mongodb_ss_wt_cache_pages_read_into_cache + 1)"},
			{Name: "replication_lag_seconds", Query: "max(mongodb_mongod_replset_member_replication_lag)"},
			{Name: "page_faults_per_sec", Query: "rate(mongodb_ss_extra_info_page_faults[5m])"},
			{Name: "document_ops_per_sec", Query: "sum(rate(mongodb_ss_metrics_document[5m]))"},
			{Name: "tickets_available_read", Query: "mongodb_ss_wt_concurrentTransactions_available{type='read'}"},
			{Name: "tickets_available_write", Query: "mongodb_ss_wt_concurrentTransactions_available{type='write'}"},
		},
		Variants: []dbMetricVariant{{
			Name:           "otel_receiver",
			MetricPrefixes: []string{"mongodb_connection_count", "mongodb_document_operation_count", "mongodb_memory_usage_bytes"},
			// The receiver repeats server-wide connection, memory and document-operation
			// series once per database, so take max across databases before summing.
			KeyMetrics: []dbKeyMetric{
				mongoOTelKeyMetric("current_connections", "max by (server_address, server_port) (mongodb_connection_count{type='current'})"),
				mongoOTelKeyMetric("resident_memory_bytes", "max by (server_address, server_port) (mongodb_memory_usage_bytes{type='resident'})"),
				mongoOTelKeyMetric("document_ops_per_sec", "sum by (server_address, server_port) (max by (server_address, server_port, operation) (rate(mongodb_document_operation_count[5m])))"),
				mongoOTelKeyMetric("cache_ops_per_sec", "sum by (server_address, server_port) (rate(mongodb_cache_operations_total[5m]))"),
				mongoOTelKeyMetric("global_lock_time_ms_per_sec", "sum by (server_address, server_port) (rate(mongodb_global_lock_time_milliseconds_total[5m]))"),
				mongoOTelKeyMetric("open_cursors", "sum by (server_address, server_port) (mongodb_cursor_count)"),
				mongoOTelKeyMetric("data_size_bytes", "sum by (server_address, server_port) (mongodb_data_size_bytes)"),
			},
		}},
	},
	"mssql": {
		DisplayName:    "SQL Server",
		MetricPrefixes: []string{"sqlserver_"},
		KeyMetrics: []dbKeyMetric{
			mssqlKeyMetric("user_connections", "sum", "sqlserver_user_connection_count"),
			mssqlKeyMetric("batch_requests_per_sec", "sum", "sqlserver_batch_request_rate_per_second"),
			mssqlKeyMetric("buffer_cache_hit_ratio_pct", "avg", "sqlserver_page_buffer_cache_hit_ratio_percent"),
			mssqlKeyMetric("page_life_expectancy_sec", "min", "sqlserver_page_life_expectancy_seconds"),
			mssqlKeyMetric("deadlocks_per_sec", "sum", "sqlserver_deadlock_rate_per_s"),
			mssqlKeyMetric("lock_waits_per_sec", "sum", "sqlserver_lock_wait_rate_per_second"),
		},
	},
	"aerospike": {
		DisplayName:    "Aerospike",
		MetricPrefixes: []string{"aerospike_"},
		KeyMetrics: []dbKeyMetric{
			{Name: "open_connections", Query: "sum(aerospike_node_connection_open)"},
			{Name: "memory_free_pct", Query: "min(aerospike_node_memory_free)"},
			{Name: "namespace_memory_free_pct", Query: "min(aerospike_namespace_memory_free)"},
			{Name: "namespace_memory_used_bytes", Query: "sum(aerospike_namespace_memory_usage)"},
			{Name: "reads_per_sec", Query: "sum(rate(aerospike_namespace_transaction_count{type='read',result='success'}[5m]))"},
			{Name: "writes_per_sec", Query: "sum(rate(aerospike_namespace_transaction_count{type='write',result='success'}[5m]))"},
			{Name: "errors_per_sec", Query: "sum(rate(aerospike_namespace_transaction_count{result=~'error|timeout'}[5m]))"},
			{Name: "disk_available_pct", Query: "min(aerospike_namespace_disk_available)"},
		},
	},
	"elasticsearch": {
		DisplayName:    "Elasticsearch",
		MetricPrefixes: []string{"elasticsearch_", "es_"},
		KeyMetrics: []dbKeyMetric{
			{Name: "cluster_health_status", Query: "elasticsearch_cluster_health_status"},
			{Name: "active_shards", Query: "elasticsearch_cluster_health_active_shards"},
			{Name: "unassigned_shards", Query: "elasticsearch_cluster_health_unassigned_shards"},
			{Name: "jvm_heap_used_pct", Query: "max(elasticsearch_jvm_memory_used_bytes{area='heap'} / elasticsearch_jvm_memory_max_bytes{area='heap'}) * 100"},
			{Name: "indexing_rate_per_sec", Query: "sum(rate(elasticsearch_indices_indexing_index_total[5m]))"},
			{Name: "search_rate_per_sec", Query: "sum(rate(elasticsearch_indices_search_query_total[5m]))"},
			{Name: "store_size_bytes", Query: "sum(elasticsearch_indices_store_size_bytes_total)"},
		},
		Variants: []dbMetricVariant{{
			Name:           "aws_cloudwatch",
			MetricPrefixes: []string{"amazonaws_com_AWS_ES_"},
			KeyMetrics: []dbKeyMetric{
				{Name: "cpu_utilization_pct", Query: "max by (DomainName) (amazonaws_com_AWS_ES_CPUUtilization)", ByLabel: "DomainName"},
				{Name: "jvm_memory_pressure_pct", Query: "max by (DomainName) (amazonaws_com_AWS_ES_JVMMemoryPressure)", ByLabel: "DomainName"},
				{Name: "search_threadpool_queue", Query: "max by (DomainName) (amazonaws_com_AWS_ES_ThreadpoolSearchQueue)", ByLabel: "DomainName"},
				{Name: "search_latency_ms", Query: "max by (DomainName) (amazonaws_com_AWS_ES_SearchLatency)", ByLabel: "DomainName"},
				{Name: "cluster_status_green", Query: "max by (DomainName) (amazonaws_com_AWS_ES_ClusterStatus_green)", ByLabel: "DomainName"},
				{Name: "cluster_status_yellow", Query: "max by (DomainName) (amazonaws_com_AWS_ES_ClusterStatus_yellow)", ByLabel: "DomainName"},
				{Name: "cluster_status_red", Query: "max by (DomainName) (amazonaws_com_AWS_ES_ClusterStatus_red)", ByLabel: "DomainName"},
			},
		}},
	},
}

var supportedDBSystems = func() string {
	keys := make([]string, 0, len(dbExporterConfigs))
	for k := range dbExporterConfigs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}()

func NewGetDatabaseServerMetricsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetDatabaseServerMetricsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetDatabaseServerMetricsArgs) (*mcp.CallToolResult, any, error) {
		startTime, endTime, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
		if err != nil {
			return nil, nil, err
		}

		// Determine which database types to check
		configsToCheck := dbExporterConfigs
		if args.DBSystem != "" {
			if expCfg, ok := dbExporterConfigs[args.DBSystem]; ok {
				configsToCheck = map[string]dbExporterConfig{args.DBSystem: expCfg}
			} else {
				return nil, nil, fmt.Errorf("unknown db_system %q. Supported: %s", args.DBSystem, supportedDBSystems)
			}
		}

		type dbResult struct {
			DBSystem       string         `json:"db_system"`
			DisplayName    string         `json:"display_name"`
			Available      bool           `json:"available"`
			Metrics        map[string]any `json:"metrics,omitempty"`
			MissingMetrics []string       `json:"missing_metrics,omitempty"`
			Variant        string         `json:"variant,omitempty"`
			ProbedPrefixes []string       `json:"probed_prefixes,omitempty"`
			ProbeError     string         `json:"probe_error,omitempty"`
		}

		// Probe all database types in parallel
		type probeResult struct {
			dbSys       string
			exporterCfg dbExporterConfig
			variants    []dbMetricVariant
			probeError  error
			prefixes    []string
		}
		probeResults := make([]probeResult, 0, len(configsToCheck))
		var probeMu sync.Mutex
		var probeGroup errgroup.Group
		probeGroup.SetLimit(maxDBMetricConcurrency)

		for dbSys, exporterCfg := range configsToCheck {
			probeGroup.Go(func() error {
				variants := metricVariants(exporterCfg)
				var matched []dbMetricVariant
				var probeErrors []error
				var prefixes []string
				for _, variant := range variants {
					prefixes = append(prefixes, variant.MetricPrefixes...)
					available, err := probeMetricPrefix(ctx, client, cfg, variant.MetricPrefixes, startTime, endTime)
					if err != nil {
						probeErrors = append(probeErrors, fmt.Errorf("%s: %w", variant.Name, err))
						continue
					}
					if available {
						matched = append(matched, variant)
					}
				}
				probeMu.Lock()
				probeResults = append(probeResults, probeResult{
					dbSys: dbSys, exporterCfg: exporterCfg, variants: matched,
					probeError: errors.Join(probeErrors...), prefixes: prefixes,
				})
				probeMu.Unlock()
				return nil
			})
		}
		_ = probeGroup.Wait()

		// For available exporters, query key metrics with bounded concurrency.
		type pendingDB struct {
			pr      probeResult
			variant dbMetricVariant
			metrics map[string]any
			missing []string
			mu      sync.Mutex
		}
		var results []dbResult
		var pending []*pendingDB
		var metricGroup errgroup.Group
		metricGroup.SetLimit(maxDBMetricConcurrency)

		for _, pr := range probeResults {
			if len(pr.variants) == 0 {
				if args.DBSystem != "" || pr.probeError != nil {
					result := dbResult{
						DBSystem:       pr.dbSys,
						DisplayName:    pr.exporterCfg.DisplayName,
						Available:      false,
						ProbedPrefixes: pr.prefixes,
					}
					if pr.probeError != nil {
						result.ProbeError = "metric prefix probe failed: " + pr.probeError.Error()
					}
					results = append(results, result)
				}
				continue
			}

			for _, variant := range pr.variants {
				pdb := &pendingDB{
					pr:      pr,
					variant: variant,
					metrics: make(map[string]any, len(variant.KeyMetrics)),
				}
				pending = append(pending, pdb)
				for _, km := range variant.KeyMetrics {
					metricGroup.Go(func() error {
						var val any
						if ctx.Err() == nil {
							val = keyMetricValue(km, queryPromInstantSeries(ctx, client, cfg, km.Query, endTime))
						}
						pdb.mu.Lock()
						pdb.metrics[km.Name] = val
						if val == nil {
							pdb.missing = append(pdb.missing, km.Name)
						}
						pdb.mu.Unlock()
						return nil
					})
				}
			}
		}
		_ = metricGroup.Wait()

		for _, pdb := range pending {
			sort.Strings(pdb.missing)
			result := dbResult{
				DBSystem:       pdb.pr.dbSys,
				DisplayName:    pdb.pr.exporterCfg.DisplayName,
				Available:      true,
				Metrics:        pdb.metrics,
				MissingMetrics: pdb.missing,
				Variant:        pdb.variant.Name,
			}
			if pdb.pr.probeError != nil {
				result.ProbeError = "metric prefix probe failed: " + pdb.pr.probeError.Error()
			}
			results = append(results, result)
		}
		// Probes and key-metric queries finish in goroutine order; sort so repeated calls list databases identically.
		sort.Slice(results, func(i, j int) bool {
			if results[i].DBSystem != results[j].DBSystem {
				return results[i].DBSystem < results[j].DBSystem
			}
			return results[i].Variant < results[j].Variant
		})

		dbLinkMeta := deeplink.ToMeta(deeplink.NewBuilderForConfig(cfg).BuildDatabasesLink())
		if len(results) == 0 {
			return &mcp.CallToolResult{
				Meta: dbLinkMeta,
				Content: []mcp.Content{
					&mcp.TextContent{Text: apmEmptyAdvice(
						"database server-side metrics",
						apmGuidanceArgs{dbSystem: args.DBSystem, startUnix: startTime, endUnix: endTime},
						"ensure database exporters (postgres_exporter, mysqld_exporter, etc.) are running",
						"verify metrics are scraping to the configured Prometheus datasource",
					)},
				},
			}, nil, nil
		}

		response := map[string]any{
			"count":     len(results),
			"databases": results,
		}
		allUnavailable := len(results) > 0
		probeFailed := false
		for _, result := range results {
			if result.Available {
				allUnavailable = false
			}
			probeFailed = probeFailed || result.ProbeError != ""
		}
		if allUnavailable && !probeFailed {
			response["hint"] = apmEmptyAdvice(
				"database server-side metrics",
				apmGuidanceArgs{dbSystem: args.DBSystem, startUnix: startTime, endUnix: endTime},
				"ensure database exporters (postgres_exporter, mysqld_exporter, etc.) are running",
				"verify metrics are scraping to the configured Prometheus datasource",
			)
		}
		jsonBytes, err := json.Marshal(response)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		return &mcp.CallToolResult{
			Meta: dbLinkMeta,
			Content: []mcp.Content{
				&mcp.TextContent{Text: string(jsonBytes)},
			},
		}, nil, nil
	}
}

func metricVariants(cfg dbExporterConfig) []dbMetricVariant {
	variants := []dbMetricVariant{{Name: "exporter", MetricPrefixes: cfg.MetricPrefixes, KeyMetrics: cfg.KeyMetrics}}
	return append(variants, cfg.Variants...)
}

// probeMetricPrefix checks if any metrics with the given prefixes exist in Prometheus.
func probeMetricPrefix(ctx context.Context, client *http.Client, cfg models.Config, prefixes []string, startTime, endTime int64) (bool, error) {
	prefixRegex := strings.Join(prefixes, "|")
	matchFilter := fmt.Sprintf(`{__name__=~"(%s).*"}`, prefixRegex)
	values, err := prom.GetLabelValues(ctx, last9api.NewClient(client, cfg), prom.GetLabelValuesInput{
		Datasource: prom.Datasource{
			ReadURL:  cfg.PrometheusReadURL,
			Username: cfg.PrometheusUsername,
			Password: cfg.PrometheusPassword,
		},
		Label: "__name__", Matches: []string{matchFilter}, Timestamp: endTime, Window: endTime - startTime, Limit: 1,
	})
	if err != nil {
		return false, err
	}
	for _, value := range values {
		for _, prefix := range prefixes {
			if strings.HasPrefix(value, prefix) {
				return true, nil
			}
		}
	}
	return false, nil
}

// queryPromInstantSeries runs a PromQL instant query and returns its series, or nil on any failure.
func queryPromInstantSeries(ctx context.Context, client *http.Client, cfg models.Config, query string, endTime int64) apiPromInstantResp {
	series, err := prom.QueryInstant(ctx, last9api.NewClient(client, cfg), prom.QueryInstantInput{
		Datasource: prom.Datasource{
			ReadURL:  cfg.PrometheusReadURL,
			Username: cfg.PrometheusUsername,
			Password: cfg.PrometheusPassword,
		},
		Query: query, Timestamp: endTime,
	})
	if err != nil {
		return nil
	}
	result := make(apiPromInstantResp, 0, len(series))
	for _, item := range series {
		result = append(result, struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
		}{Metric: item.Metric, Value: item.Value})
	}
	return result
}

// keyMetricValue returns nil when no series has a finite sample: JSON cannot
// encode NaN or Inf, and one would fail the whole response.
func keyMetricValue(km dbKeyMetric, series apiPromInstantResp) any {
	if km.ByLabel == "" {
		if len(series) == 0 {
			return nil
		}
		if v := parsePromValue(series[0].Value); isFinite(v) {
			return v
		}
		return nil
	}

	byLabel := make(map[string]float64, len(series))
	for _, s := range series {
		if v := parsePromValue(s.Value); isFinite(v) {
			key := s.Metric[km.ByLabel]
			if km.ByLabel == "mongodb_instance" {
				key = strings.TrimSuffix(key, ":")
			}
			byLabel[key] = v
		}
	}
	if len(byLabel) == 0 {
		return nil
	}
	return byLabel
}
