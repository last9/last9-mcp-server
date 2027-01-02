//go:build !linux || !(amd64 || arm64)

package main

import (
	"os"
	"strings"
	"testing"

	"last9-mcp/internal/models"
)

func TestSetupConfigRejectsUnsupportedCodeModePlatform(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{originalArgs[0], "--code-mode"}
	defer func() { os.Args = originalArgs }()
	_, err := SetupConfig(models.Config{RefreshToken: "unused"})
	if err == nil || !strings.Contains(err.Error(), "code mode") {
		t.Fatalf("SetupConfig error = %v, want unsupported code mode error", err)
	}
}

func TestBuildServerRejectsUnsupportedCodeModePlatform(t *testing.T) {
	_, err := buildServer(models.Config{CodeMode: true})
	if err == nil || !strings.Contains(err.Error(), "code mode") {
		t.Fatalf("buildServer error = %v, want unsupported code mode error", err)
	}
}
