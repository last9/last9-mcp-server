package rum

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"time"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"
)

// Application is one RUM app in one environment, as the span metrics see it.
type Application struct {
	Name     string `json:"name"`
	Env      string `json:"env"`
	Platform string `json:"platform"`
}

var platforms = map[string]string{
	"webjs":      "web",
	"javascript": "web",
	"swift":      "ios",
	"objc":       "ios",
	"kotlin":     "android",
	"java":       "android",
	"android":    "android",
	"dart":       "flutter",
}

func platformFor(sdkLanguage string) string {
	if p, ok := platforms[sdkLanguage]; ok {
		return p
	}
	return sdkLanguage
}

// ListApplications reads RUM apps from the span metrics the SDKs' spans produce
// over the window w.
func ListApplications(ctx context.Context, client *http.Client, cfg models.Config, w window) ([]Application, error) {
	series, err := prom.QueryInstant(ctx, last9api.NewClient(client, cfg), prom.QueryInstantInput{
		Datasource: prom.Datasource{ReadURL: cfg.PrometheusReadURL, Username: cfg.PrometheusUsername, Password: cfg.PrometheusPassword},
		Query:      ApplicationsQuery(w.end.Sub(w.start)),
		Timestamp:  w.end.Unix(),
	})
	if err != nil {
		return nil, err
	}
	return ApplicationsFromSeries(series), nil
}

// ApplicationsQuery sums the RUM span metrics per app, env and SDK language
// over the lookback, at least a minute, ending at the query timestamp.
func ApplicationsQuery(lookback time.Duration) string {
	seconds := max(int64(lookback/time.Second), 60)
	return fmt.Sprintf(`sum by (service_name, env, telemetry_sdk_language)(sum_over_time(domain_attributes_count{domain="rum"}[%ds]))`, seconds)
}

// ApplicationsFromSeries returns the distinct apps in an ApplicationsQuery
// result, sorted by name, env and platform.
func ApplicationsFromSeries(series []prom.InstantSeries) []Application {
	seen := map[Application]bool{}
	apps := []Application{}
	for _, s := range series {
		app := Application{Name: s.Metric["service_name"], Env: s.Metric["env"], Platform: platformFor(s.Metric["telemetry_sdk_language"])}
		if app.Name == "" || seen[app] {
			continue
		}
		seen[app] = true
		apps = append(apps, app)
	}
	sort.Slice(apps, func(i, j int) bool {
		if apps[i].Name != apps[j].Name {
			return apps[i].Name < apps[j].Name
		}
		if apps[i].Env != apps[j].Env {
			return apps[i].Env < apps[j].Env
		}
		return apps[i].Platform < apps[j].Platform
	})
	return apps
}
