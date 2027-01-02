package infra

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GetHostsArgs struct {
	Host            string  `json:"host,omitempty" jsonschema:"Hostname or instance substring filter (optional)"`
	Cluster         string  `json:"cluster,omitempty" jsonschema:"Cluster name filter (optional)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes for CPU rate window (default 15, max 1440)"`
	Limit           int     `json:"limit,omitempty" jsonschema:"Maximum hosts to return (default 25, max 100)"`
}

type HostSummary struct {
	Host          string   `json:"host"`
	Instance      string   `json:"instance,omitempty"`
	Cluster       string   `json:"cluster,omitempty"`
	OS            string   `json:"os,omitempty"`
	CPUPercent    *float64 `json:"cpu_percent,omitempty"`
	MemoryPercent *float64 `json:"memory_percent,omitempty"`
	URL           string   `json:"url"`
}

func NewGetHostsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetHostsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetHostsArgs) (*mcp.CallToolResult, any, error) {
		lookbackMin := defaultInfraLookbackMin
		if args.LookbackMinutes > 0 {
			if args.LookbackMinutes < 1 || args.LookbackMinutes > maxInfraLookbackMin {
				return utils.ToolErrorResult(fmt.Sprintf("lookback_minutes must be between 1 and %d", maxInfraLookbackMin)), nil, nil
			}
			lookbackMin = int(args.LookbackMinutes)
		}
		limit := clampInfraLimit(args.Limit)

		now := utils.Now().UTC()
		endSec := now.Unix()
		startSec := now.Add(-time.Duration(lookbackMin) * time.Minute).Unix()

		api := last9api.NewClient(client, cfg)
		ds := prom.Datasource{
			ReadURL:  cfg.PrometheusReadURL,
			Username: cfg.PrometheusUsername,
			Password: cfg.PrometheusPassword,
		}
		matcher := ""
		if c := strings.TrimSpace(args.Cluster); c != "" {
			matcher = fmt.Sprintf(`cluster="%s"`, escapePromQL(c))
		}

		var (
			wg       sync.WaitGroup
			unameRes []prom.InstantSeries
			cpuRes   []prom.InstantSeries
			memRes   []prom.InstantSeries
			unameErr error
			cpuErr   error
			memErr   error
		)
		wg.Add(3)
		go func() {
			defer wg.Done()
			q := "node_uname_info"
			if matcher != "" {
				q += "{" + matcher + "}"
			}
			unameRes, unameErr = prom.QueryInstant(ctx, api, prom.QueryInstantInput{
				Datasource: ds, Query: q, Timestamp: endSec,
			})
		}()
		go func() {
			defer wg.Done()
			idleMatcher := `mode="idle"`
			if matcher != "" {
				idleMatcher += "," + matcher
			}
			q := fmt.Sprintf(`100 * (1 - avg by (instance, cluster) (rate(node_cpu_seconds_total{%s}[%dm])))`, idleMatcher, lookbackMin)
			cpuRes, cpuErr = prom.QueryInstant(ctx, api, prom.QueryInstantInput{
				Datasource: ds, Query: q, Timestamp: endSec,
			})
		}()
		go func() {
			defer wg.Done()
			selAvail := "node_memory_MemAvailable_bytes"
			selTotal := "node_memory_MemTotal_bytes"
			if matcher != "" {
				selAvail += "{" + matcher + "}"
				selTotal += "{" + matcher + "}"
			}
			q := fmt.Sprintf(`100 * (1 - %s / %s)`, selAvail, selTotal)
			memRes, memErr = prom.QueryInstant(ctx, api, prom.QueryInstantInput{
				Datasource: ds, Query: q, Timestamp: endSec,
			})
		}()
		wg.Wait()

		if unameErr != nil && cpuErr != nil && memErr != nil {
			return nil, nil, fmt.Errorf("failed to query hosts: %w", unameErr)
		}

		dl := deeplink.NewBuilderForConfig(cfg)
		hosts := mergeHostSummaries(unameRes, cpuRes, memRes, args.Host, dl, startSec*1000, endSec*1000)
		total := len(hosts)
		if len(hosts) > limit {
			hosts = hosts[:limit]
		}

		var warnings []string
		if unameErr != nil {
			warnings = append(warnings, "node_uname_info query failed: "+unameErr.Error())
		}
		if cpuErr != nil {
			warnings = append(warnings, "cpu query failed: "+cpuErr.Error())
		}
		if memErr != nil {
			warnings = append(warnings, "memory query failed: "+memErr.Error())
		}

		out := map[string]any{
			"count":    total,
			"returned": len(hosts),
			"window": map[string]string{
				"start_time_iso": time.Unix(startSec, 0).UTC().Format(time.RFC3339),
				"end_time_iso":   time.Unix(endSec, 0).UTC().Format(time.RFC3339),
			},
			"hosts": hosts,
		}
		if len(warnings) > 0 {
			out["warnings"] = warnings
		}

		payload, err := json.Marshal(out)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(dl.BuildHostLink(deeplink.HostLinkParams{}, startSec*1000, endSec*1000)),
			Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
		}, nil, nil
	}
}

func mergeHostSummaries(unameRes, cpuRes, memRes []prom.InstantSeries, hostFilter string, dl *deeplink.Builder, fromMs, toMs int64) []HostSummary {
	// Clusters can reuse instance addresses, so the cluster is part of a host's identity.
	type key struct{ cluster, instance string }
	byHost := map[key]*HostSummary{}
	jobs := map[key]string{}
	ensure := func(m map[string]string) *HostSummary {
		inst := m["instance"]
		if inst == "" {
			inst = m["nodename"]
		}
		k := key{cluster: m["cluster"], instance: inst}
		if job := m["job"]; job != "" {
			jobs[k] = job
		}
		if h, ok := byHost[k]; ok {
			return h
		}
		name := m["nodename"]
		if name == "" {
			name = inst
		}
		h := &HostSummary{
			Host:     name,
			Instance: inst,
			Cluster:  m["cluster"],
			OS:       m["sysname"],
		}
		byHost[k] = h
		return h
	}

	for _, s := range unameRes {
		if s.Metric["instance"] == "" && s.Metric["nodename"] == "" {
			continue
		}
		h := ensure(s.Metric)
		if n := s.Metric["nodename"]; n != "" {
			h.Host = n
		}
		if osName := s.Metric["sysname"]; osName != "" {
			h.OS = osName
		}
	}
	for _, s := range cpuRes {
		if s.Metric["instance"] == "" {
			continue
		}
		h := ensure(s.Metric)
		if v, ok := parseInstantValue(s.Value); ok {
			h.CPUPercent = &v
		}
	}
	for _, s := range memRes {
		if s.Metric["instance"] == "" {
			continue
		}
		h := ensure(s.Metric)
		if v, ok := parseInstantValue(s.Value); ok {
			h.MemoryPercent = &v
		}
	}

	needle := strings.ToLower(strings.TrimSpace(hostFilter))
	out := make([]HostSummary, 0, len(byHost))
	for k, h := range byHost {
		if needle != "" && !strings.Contains(strings.ToLower(h.Host), needle) && !strings.Contains(strings.ToLower(h.Instance), needle) {
			continue
		}
		h.URL = dl.BuildHostLink(deeplink.HostLinkParams{Name: h.Host, Instance: h.Instance, Job: jobs[k]}, fromMs, toMs)
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		var cpuI, cpuJ float64
		if out[i].CPUPercent != nil {
			cpuI = *out[i].CPUPercent
		}
		if out[j].CPUPercent != nil {
			cpuJ = *out[j].CPUPercent
		}
		if cpuI != cpuJ {
			return cpuI > cpuJ
		}
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].Cluster != out[j].Cluster {
			return out[i].Cluster < out[j].Cluster
		}
		return out[i].Instance < out[j].Instance
	})
	return out
}
