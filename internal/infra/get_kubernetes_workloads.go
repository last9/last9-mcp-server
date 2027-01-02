package infra

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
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

const (
	defaultInfraLookbackMin = 15
	maxInfraLookbackMin     = 1440
	defaultInfraLimit       = 25
	maxInfraLimit           = 100
)

type GetKubernetesWorkloadsArgs struct {
	Cluster         string  `json:"cluster,omitempty" jsonschema:"Kubernetes cluster name filter (optional)"`
	Namespace       string  `json:"namespace,omitempty" jsonschema:"Kubernetes namespace filter (optional)"`
	Workload        string  `json:"workload,omitempty" jsonschema:"Pod or workload name substring filter (optional)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back for restarts (default 15, max 1440)"`
	Limit           int     `json:"limit,omitempty" jsonschema:"Maximum pods to return (default 25, max 100)"`
}

type KubernetesWorkload struct {
	Cluster   string `json:"cluster,omitempty"`
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	Phase     string `json:"phase"`
	// Restarts is nil when no valid sample exists (too few samples for
	// increase, or the restart query failed), so it never reads as a measured 0.
	Restarts *float64 `json:"restarts,omitempty"`
	URL      string   `json:"url"`
}

func NewGetKubernetesWorkloadsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetKubernetesWorkloadsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetKubernetesWorkloadsArgs) (*mcp.CallToolResult, any, error) {
		lookbackMin, err := resolveInfraLookback(args.LookbackMinutes)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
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
		matchers := buildK8sMatchers(args.Cluster, args.Namespace)

		var (
			wg          sync.WaitGroup
			phaseSeries []prom.InstantSeries
			rstSeries   []prom.InstantSeries
			phaseErr    error
			rstErr      error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			q := fmt.Sprintf(`kube_pod_status_phase{%s}`, strings.Join(append(matchers, `phase!=""`), ","))
			phaseSeries, phaseErr = prom.QueryInstant(ctx, api, prom.QueryInstantInput{
				Datasource: ds, Query: q, Timestamp: endSec,
			})
		}()
		go func() {
			defer wg.Done()
			sel := "kube_pod_container_status_restarts_total"
			if len(matchers) > 0 {
				sel += "{" + strings.Join(matchers, ",") + "}"
			}
			q := fmt.Sprintf(`sum by (cluster, namespace, pod) (increase(%s[%dm]))`, sel, lookbackMin)
			rstSeries, rstErr = prom.QueryInstant(ctx, api, prom.QueryInstantInput{
				Datasource: ds, Query: q, Timestamp: endSec,
			})
		}()
		wg.Wait()

		if phaseErr != nil && rstErr != nil {
			return nil, nil, fmt.Errorf("failed to query kubernetes workloads: %w", phaseErr)
		}

		workloads := mergeK8sWorkloads(phaseSeries, rstSeries, args.Workload, deeplink.NewBuilderForConfig(cfg))
		total := len(workloads)
		if len(workloads) > limit {
			workloads = workloads[:limit]
		}

		var warnings []string
		if phaseErr != nil {
			warnings = append(warnings, "pod phase query failed: "+phaseErr.Error())
		}
		if rstErr != nil {
			warnings = append(warnings, "pod restarts query failed: "+rstErr.Error())
		}

		dl := deeplink.NewBuilderForConfig(cfg).BuildKubernetesLink(args.Cluster, args.Namespace)
		out := map[string]any{
			"count": total,
			"window": map[string]string{
				"start_time_iso": time.Unix(startSec, 0).UTC().Format(time.RFC3339),
				"end_time_iso":   time.Unix(endSec, 0).UTC().Format(time.RFC3339),
			},
		}
		if len(warnings) > 0 {
			out["warnings"] = warnings
		}

		payload, err := marshalInfraResult(out, infraRows[KubernetesWorkload]{
			key: "workloads", rows: workloads,
			narrow: "Filter by cluster, namespace or workload, or lower limit.",
		})
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(dl),
			Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
		}, nil, nil
	}
}

func buildK8sMatchers(cluster, namespace string) []string {
	var m []string
	if c := strings.TrimSpace(cluster); c != "" {
		m = append(m, fmt.Sprintf(`cluster="%s"`, escapePromQL(c)))
	}
	if ns := strings.TrimSpace(namespace); ns != "" {
		m = append(m, fmt.Sprintf(`namespace="%s"`, escapePromQL(ns)))
	}
	return m
}

func mergeK8sWorkloads(phaseSeries, rstSeries []prom.InstantSeries, workloadFilter string, dl *deeplink.Builder) []KubernetesWorkload {
	type key struct{ cluster, namespace, pod string }
	byPod := map[key]*KubernetesWorkload{}
	ensure := func(m map[string]string) *KubernetesWorkload {
		k := key{cluster: m["cluster"], namespace: m["namespace"], pod: m["pod"]}
		if w, ok := byPod[k]; ok {
			return w
		}
		w := &KubernetesWorkload{
			Cluster:   k.cluster,
			Namespace: k.namespace,
			Pod:       k.pod,
			Phase:     "Unknown",
			URL:       dl.BuildKubernetesLink(k.cluster, k.namespace),
		}
		byPod[k] = w
		return w
	}

	for _, s := range phaseSeries {
		if s.Metric["pod"] == "" {
			continue
		}
		if v, ok := parseInstantValue(s.Value); ok && v > 0 {
			w := ensure(s.Metric)
			if p := s.Metric["phase"]; p != "" {
				w.Phase = p
			}
		}
	}
	for _, s := range rstSeries {
		if s.Metric["pod"] == "" {
			continue
		}
		w := ensure(s.Metric)
		if v, ok := parseInstantValue(s.Value); ok {
			if w.Restarts == nil {
				w.Restarts = new(float64)
			}
			*w.Restarts += v
		}
	}

	needle := strings.ToLower(strings.TrimSpace(workloadFilter))
	out := make([]KubernetesWorkload, 0, len(byPod))
	for _, w := range byPod {
		if needle != "" && !strings.Contains(strings.ToLower(w.Pod), needle) {
			continue
		}
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		unhealthyI := out[i].Phase != "Running" && out[i].Phase != "Succeeded"
		unhealthyJ := out[j].Phase != "Running" && out[j].Phase != "Succeeded"
		if unhealthyI != unhealthyJ {
			return unhealthyI
		}
		if ri, rj := restartsSortKey(out[i].Restarts), restartsSortKey(out[j].Restarts); ri != rj {
			return ri > rj
		}
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		if out[i].Pod != out[j].Pod {
			return out[i].Pod < out[j].Pod
		}
		return out[i].Cluster < out[j].Cluster
	})
	return out
}

// restartsSortKey ranks unknown restart counts below a measured zero.
func restartsSortKey(restarts *float64) float64 {
	if restarts == nil {
		return -1
	}
	return *restarts
}

// resolveInfraLookback returns the window in whole minutes. Zero means unset
// and takes the default; anything else outside [1, max], negatives included,
// is an error rather than a silent fallback.
func resolveInfraLookback(minutes float64) (int, error) {
	if minutes == 0 {
		return defaultInfraLookbackMin, nil
	}
	if minutes < 1 || minutes > maxInfraLookbackMin {
		return 0, fmt.Errorf("lookback_minutes must be between 1 and %d", maxInfraLookbackMin)
	}
	return int(minutes), nil
}

func clampInfraLimit(limit int) int {
	if limit <= 0 {
		return defaultInfraLimit
	}
	if limit > maxInfraLimit {
		return maxInfraLimit
	}
	return limit
}

func escapePromQL(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

// parseInstantValue reports false for missing, malformed and non-finite
// samples: Prometheus sends "NaN"/"+Inf" strings, which json.Marshal rejects.
func parseInstantValue(val []any) (float64, bool) {
	if len(val) < 2 {
		return 0, false
	}
	var f float64
	switch v := val[1].(type) {
	case string:
		parsed, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	case float64:
		f = v
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
