package signingkeys

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"strings"
	"testing"
)

const (
	cursorName       = "LAST9_EVENTS_CURSOR_KEY"
	webhookName      = "LAST9_EVENTS_WEBHOOK_KEY"
	confirmationName = "LAST9_CONFIRMATION_KEY"
)

var settings = []struct {
	name string
	key  func(Keys) Key
}{
	{cursorName, func(k Keys) Key { return k.Cursor }},
	{webhookName, func(k Keys) Key { return k.Webhook }},
	{confirmationName, func(k Keys) Key { return k.Confirmation }},
}

func unsetAll(t *testing.T) {
	t.Helper()
	for _, setting := range settings {
		t.Setenv(setting.name, "")
	}
}

func mustLoad(t *testing.T) Keys {
	t.Helper()
	keys, err := FromEnv()
	if err != nil {
		t.Fatalf("FromEnv() error = %v", err)
	}
	return keys
}

func filled(value byte, length int) []byte {
	return bytes.Repeat([]byte{value}, length)
}

func TestFromEnvUsesConfiguredKey(t *testing.T) {
	want := filled(7, 32)
	encoded := base64.StdEncoding.EncodeToString(want)
	for _, setting := range settings {
		for name, value := range map[string]string{"plain": encoded, "trailing newline": encoded + "\n"} {
			t.Run(setting.name+"/"+name, func(t *testing.T) {
				unsetAll(t)
				t.Setenv(setting.name, value)

				got := setting.key(mustLoad(t))
				if !bytes.Equal(got.Bytes, want) || got.Source != "configured" {
					t.Fatalf("key = %d bytes from %q, want the configured key", len(got.Bytes), got.Source)
				}
			})
		}
	}
}

func TestFromEnvGeneratesRandomKeys(t *testing.T) {
	for name, value := range map[string]string{"empty": "", "blank": "  "} {
		t.Run(name, func(t *testing.T) {
			for _, setting := range settings {
				t.Setenv(setting.name, value)
			}
			assertRandomKeys(t)
		})
	}
	t.Run("not set", func(t *testing.T) {
		for _, setting := range settings {
			t.Setenv(setting.name, "")
			if err := os.Unsetenv(setting.name); err != nil {
				t.Fatal(err)
			}
		}
		assertRandomKeys(t)
	})
}

func assertRandomKeys(t *testing.T) {
	t.Helper()
	first, second := mustLoad(t), mustLoad(t)
	seen := map[string]bool{}
	for _, keys := range []Keys{first, second} {
		for _, setting := range settings {
			got := setting.key(keys)
			if len(got.Bytes) != 32 || got.Source != "random" {
				t.Fatalf("%s = %d bytes from %q, want 32 random bytes", setting.name, len(got.Bytes), got.Source)
			}
			seen[string(got.Bytes)] = true
		}
	}
	if len(seen) != 6 {
		t.Fatalf("got %d distinct keys across two loads, want 6", len(seen))
	}
}

func TestFromEnvMixesConfiguredAndRandom(t *testing.T) {
	want := filled(9, 32)
	for _, configured := range settings {
		t.Run(configured.name, func(t *testing.T) {
			unsetAll(t)
			t.Setenv(configured.name, base64.StdEncoding.EncodeToString(want))

			keys := mustLoad(t)
			for _, setting := range settings {
				got := setting.key(keys)
				wantSource := "random"
				if setting.name == configured.name {
					wantSource = "configured"
				}
				if got.Source != wantSource || bytes.Equal(got.Bytes, want) != (wantSource == "configured") {
					t.Fatalf("%s source = %q, want %q", setting.name, got.Source, wantSource)
				}
			}
		})
	}
}

func TestFromEnvRejectsBadKey(t *testing.T) {
	bad := map[string]string{
		"not base64": "not base64!",
		"31 bytes":   base64.StdEncoding.EncodeToString(filled(1, 31)),
		"33 bytes":   base64.StdEncoding.EncodeToString(filled(1, 33)),
		"url safe":   base64.URLEncoding.EncodeToString(filled(0xff, 32)),
	}
	for _, setting := range settings {
		for name, value := range bad {
			t.Run(setting.name+"/"+name, func(t *testing.T) {
				unsetAll(t)
				t.Setenv(setting.name, value)

				_, err := FromEnv()
				want := setting.name + " must be standard base64 that decodes to exactly 32 bytes"
				if err == nil || err.Error() != want {
					t.Fatalf("FromEnv() error = %v, want %q", err, want)
				}
			})
		}
	}
}

func TestSourcesNeverContainKeys(t *testing.T) {
	var secrets []string
	for i, setting := range settings {
		raw := filled(byte('a'+i), 32)
		encoded := base64.StdEncoding.EncodeToString(raw)
		t.Setenv(setting.name, encoded)
		secrets = append(secrets, encoded, string(raw))
	}

	var out bytes.Buffer
	slog.New(slog.NewJSONHandler(&out, nil)).Info("config loaded", mustLoad(t).Sources())

	var line struct {
		SigningKeys map[string]string `json:"signing_keys"`
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"cursor": "configured", "webhook": "configured", "confirmation": "configured"}
	if !maps.Equal(line.SigningKeys, want) {
		t.Fatalf("signing_keys = %v, want %v", line.SigningKeys, want)
	}
	for _, secret := range secrets {
		if strings.Contains(out.String(), secret) {
			t.Fatal("log line contains a key value")
		}
	}
}
