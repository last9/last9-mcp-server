package utils

import (
	"strings"
	"testing"

	"last9-mcp/internal/models"
)

func TestPopulateAPICfgRejectsAPIHostWithSchemeOrPath(t *testing.T) {
	for _, host := range []string{
		"https://app.last9.io",
		"http://localhost:8443",
		"localhost:8443/mcp-qa",
		"app.last9.io?x=1",
		"user@app.last9.io",
		"app .last9.io",
	} {
		t.Run(host, func(t *testing.T) {
			cfg := models.Config{APIHost: host}
			err := PopulateAPICfg(&cfg)
			if err == nil || !strings.Contains(err.Error(), "api_host") || !strings.Contains(err.Error(), "host[:port]") {
				t.Fatalf("PopulateAPICfg(APIHost=%q) error = %v, want an api_host host[:port] error", host, err)
			}
		})
	}
}

func TestPopulateAPICfgAcceptsBareAPIHost(t *testing.T) {
	for host, want := range map[string]string{
		"":                  "",
		"app.last9.io":      "app.last9.io",
		"localhost:8443":    "localhost:8443",
		" localhost:8443/ ": "localhost:8443",
		"[::1]:8443":        "[::1]:8443",
	} {
		t.Run(host, func(t *testing.T) {
			cfg := models.Config{APIHost: host}
			err := PopulateAPICfg(&cfg)
			if err == nil || !strings.Contains(err.Error(), "TokenManager") {
				t.Fatalf("PopulateAPICfg(APIHost=%q) error = %v, want it to pass host validation and stop at TokenManager", host, err)
			}
			if cfg.APIHost != want {
				t.Fatalf("PopulateAPICfg(APIHost=%q) set APIHost = %q, want %q", host, cfg.APIHost, want)
			}
		})
	}
}
