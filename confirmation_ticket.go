package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"last9-mcp/internal/auth"
)

const confirmationTicketTTL = 15 * time.Minute

var errTicketRefused = errors.New("confirmation ticket refused")

type ticketAction struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

type ticketDetails struct {
	Choices []string `json:"choices,omitempty"`
	Version *int64   `json:"version,omitempty"`
}

type confirmationTicket struct {
	ticketAction
	ticketDetails
	Owner     string    `json:"owner"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ticketSigner struct {
	key []byte
	now func() time.Time
}

func newTicketSigner(key []byte) ticketSigner {
	return ticketSigner{key: key, now: time.Now}
}

func (s ticketSigner) issue(ctx context.Context, action ticketAction, details ticketDetails) (string, error) {
	owner, err := ticketOwner(ctx, action.Tool)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(confirmationTicket{
		ticketAction:  action,
		ticketDetails: details,
		Owner:         owner,
		ExpiresAt:     s.now().Add(confirmationTicketTTL),
	})
	if err != nil {
		return "", fmt.Errorf("encode confirmation ticket: %w", err)
	}
	return s.signPayload(payload), nil
}

func (s ticketSigner) verify(ctx context.Context, raw string, action ticketAction) (confirmationTicket, error) {
	owner, err := ticketOwner(ctx, action.Tool)
	if err != nil {
		return confirmationTicket{}, err
	}
	payload, ok := s.verifiedPayload(raw)
	if !ok {
		return refuseTicket("invalid signature")
	}
	var ticket confirmationTicket
	if err := json.Unmarshal(payload, &ticket); err != nil {
		return refuseTicket("unreadable payload")
	}
	switch {
	case !s.now().Before(ticket.ExpiresAt):
		return refuseTicket("expired")
	case ticket.Owner != owner:
		return refuseTicket("different owner")
	case ticket.Tool != action.Tool:
		return refuseTicket("different tool")
	case !bytes.Equal(ticket.Arguments, action.Arguments):
		return refuseTicket("different arguments")
	}
	return ticket, nil
}

func ticketErrorForCaller(ctx context.Context, tool string, err, refused error) error {
	if !errors.Is(err, errTicketRefused) {
		return err
	}
	slog.WarnContext(ctx, "confirmation ticket refused", "tool", tool, "error", err)
	return refused
}

func ticketOwner(ctx context.Context, tool string) (string, error) {
	owner, err := auth.OwnerFromContext(ctx)
	if err != nil {
		slog.WarnContext(ctx, "confirmation refused: caller has no owner", "tool", tool, "error", err)
		return "", fmt.Errorf("cannot ask the user: %w", err)
	}
	return owner, nil
}

func refuseTicket(reason string) (confirmationTicket, error) {
	return confirmationTicket{}, fmt.Errorf("%w: %s", errTicketRefused, reason)
}

func (s ticketSigner) signPayload(payload []byte) string {
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + s.signature(encoded)
}

func (s ticketSigner) verifiedPayload(raw string) ([]byte, bool) {
	encoded, signature, ok := strings.Cut(raw, ".")
	if !ok || !hmac.Equal([]byte(signature), []byte(s.signature(encoded))) {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	return payload, err == nil
}

func (s ticketSigner) signature(encoded string) string {
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte(encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
