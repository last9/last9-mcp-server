package signingkeys

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

const (
	sourceConfigured = "configured"
	sourceRandom     = "random"

	keySize = 32
)

type Key struct {
	Bytes  []byte
	Source string
}

type Keys struct{ Cursor, Webhook, Confirmation Key }

func FromEnv() (Keys, error) {
	var keys Keys
	var err error
	if keys.Cursor, err = keyFromEnv("LAST9_EVENTS_CURSOR_KEY"); err != nil {
		return Keys{}, err
	}
	if keys.Webhook, err = keyFromEnv("LAST9_EVENTS_WEBHOOK_KEY"); err != nil {
		return Keys{}, err
	}
	if keys.Confirmation, err = keyFromEnv("LAST9_CONFIRMATION_KEY"); err != nil {
		return Keys{}, err
	}
	return keys, nil
}

func (k Keys) Sources() slog.Attr {
	return slog.Group("signing_keys",
		"cursor", k.Cursor.Source,
		"webhook", k.Webhook.Source,
		"confirmation", k.Confirmation.Source,
	)
}

func keyFromEnv(name string) (Key, error) {
	encoded := strings.TrimSpace(os.Getenv(name))
	if encoded == "" {
		random := make([]byte, keySize)
		if _, err := rand.Read(random); err != nil {
			return Key{}, fmt.Errorf("generate random key for %s: %w", name, err)
		}
		return Key{Bytes: random, Source: sourceRandom}, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) != keySize {
		return Key{}, fmt.Errorf("%s must be standard base64 that decodes to exactly %d bytes", name, keySize)
	}
	return Key{Bytes: decoded, Source: sourceConfigured}, nil
}
