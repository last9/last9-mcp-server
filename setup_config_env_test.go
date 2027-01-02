package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"last9-mcp/internal/models"
)

const setupConfigHelpToken = "refresh-token-must-not-appear-in-help"

func TestSetupConfigDoesNotExposeRefreshTokenInHelp(t *testing.T) {
	if os.Getenv("TEST_SETUP_CONFIG_HELP") == "1" {
		os.Args = []string{"last9-mcp", "-help"}
		_, _ = SetupConfig(models.Config{})
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSetupConfigDoesNotExposeRefreshTokenInHelp$")
	cmd.Env = append(os.Environ(),
		"TEST_SETUP_CONFIG_HELP=1",
		"LAST9_REFRESH_TOKEN="+setupConfigHelpToken,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("help subprocess failed: %v\n%s", err, output)
	}
	if strings.Contains(string(output), setupConfigHelpToken) {
		t.Fatalf("help output exposed LAST9_REFRESH_TOKEN:\n%s", output)
	}
}

func TestSetupConfigReadsRefreshTokenFromEnv(t *testing.T) {
	t.Setenv("LAST9_REFRESH_TOKEN", "from-env")
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"last9-mcp"}

	cfg, err := SetupConfig(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RefreshToken != "from-env" {
		t.Fatalf("RefreshToken = %q, want value from LAST9_REFRESH_TOKEN", cfg.RefreshToken)
	}
}

func TestSetupConfigEnablesHostedToolSignalsFromEnv(t *testing.T) {
	t.Setenv("LAST9_REFRESH_TOKEN", "from-env")
	t.Setenv("LAST9_HTTP", "true")
	t.Setenv("LAST9_REPORT_TOOL_SIGNALS", "true")
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"last9-mcp"}

	cfg, err := SetupConfig(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ReportToolSignals {
		t.Fatal("ReportToolSignals = false, want true")
	}
	if !cfg.HTTPMode {
		t.Fatal("HTTPMode = false, want hosted HTTP mode")
	}
}

func TestSetupConfigLeavesToolSignalsOffByDefault(t *testing.T) {
	t.Setenv("LAST9_REFRESH_TOKEN", "from-env")
	t.Setenv("LAST9_REPORT_TOOL_SIGNALS", "")
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"last9-mcp"}

	cfg, err := SetupConfig(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReportToolSignals {
		t.Fatal("ReportToolSignals = true, want opt-in default")
	}
}

func setupConfigWithEnvToken(t *testing.T, refreshToken string) (models.Config, error) {
	t.Helper()
	t.Setenv("LAST9_REFRESH_TOKEN", refreshToken)
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"last9-mcp"}
	return SetupConfig(models.Config{})
}

func encodedSigningKey(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func TestSetupConfigLoadsSigningKeys(t *testing.T) {
	t.Setenv("LAST9_EVENTS_CURSOR_KEY", encodedSigningKey(1))

	cfg, err := setupConfigWithEnvToken(t, "from-env")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cfg.SigningKeys.Cursor.Bytes, bytes.Repeat([]byte{1}, 32)) {
		t.Fatal("cursor key does not match LAST9_EVENTS_CURSOR_KEY")
	}
}

func TestSetupConfigRejectsBadSigningKey(t *testing.T) {
	t.Setenv("LAST9_CONFIRMATION_KEY", "not base64!")

	_, err := setupConfigWithEnvToken(t, "from-env")
	want := "LAST9_CONFIRMATION_KEY must be standard base64 that decodes to exactly 32 bytes"
	if err == nil || err.Error() != want {
		t.Fatalf("SetupConfig() error = %v, want %q", err, want)
	}
}

func TestSetupConfigSigningKeysIgnoreRefreshToken(t *testing.T) {
	t.Setenv("LAST9_EVENTS_CURSOR_KEY", encodedSigningKey(1))
	t.Setenv("LAST9_EVENTS_WEBHOOK_KEY", encodedSigningKey(2))
	t.Setenv("LAST9_CONFIRMATION_KEY", encodedSigningKey(3))

	first, err := setupConfigWithEnvToken(t, "first-token")
	if err != nil {
		t.Fatal(err)
	}
	second, err := setupConfigWithEnvToken(t, "second-token")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first.SigningKeys, second.SigningKeys) {
		t.Fatal("signing keys changed with the refresh token")
	}
}
