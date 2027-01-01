package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
)

var (
	ticketKey      = []byte("ticket-test-key")
	ticketIssuedAt = time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
)

func callerWithToken(t *testing.T, email, tokenID string) context.Context {
	t.Helper()
	return auth.WithRequestToken(context.Background(), testUserJWT(t, taskUserClaims(email, tokenID)))
}

func ticketSignerAt(key []byte, now time.Time) ticketSigner {
	signer := newTicketSigner(key)
	signer.now = func() time.Time { return now }
	return signer
}

func deleteWidgetAction() ticketAction {
	return ticketAction{Tool: "delete_widget", Arguments: json.RawMessage(`{"id":"widget-7"}`)}
}

func issueTicket(t *testing.T, ctx context.Context, action ticketAction, choices []string) string {
	t.Helper()
	raw, err := ticketSignerAt(ticketKey, ticketIssuedAt).issue(ctx, action, ticketDetails{Choices: choices})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestTicketWorksOnAnotherSignerWithSameKey(t *testing.T) {
	asha := callerWithToken(t, "asha@example.test", "token-a")
	choices := []string{"checkout", "checkout-worker"}
	raw := issueTicket(t, asha, deleteWidgetAction(), choices)

	other := ticketSignerAt([]byte(string(ticketKey)), ticketIssuedAt)
	ticket, err := other.verify(asha, raw, deleteWidgetAction())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ticket.Choices, choices) {
		t.Fatalf("choices = %q, want %q", ticket.Choices, choices)
	}
}

func TestTicketAccepted(t *testing.T) {
	asha := callerWithToken(t, "asha@example.test", "token-a")
	escaped, err := json.Marshal(map[string]string{"q": "a<b && c>d"})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name              string
		issuer, verifier  context.Context
		action            ticketAction
		age               time.Duration
		verifications     int
		wantServerAsOwner bool
	}{
		{name: "refreshed token", issuer: asha, verifier: callerWithToken(t, "asha@example.test", "token-b"), action: deleteWidgetAction(), verifications: 1},
		{name: "no verified token", issuer: context.Background(), verifier: context.Background(), action: deleteWidgetAction(), verifications: 1, wantServerAsOwner: true},
		{name: "used twice", issuer: asha, verifier: asha, action: deleteWidgetAction(), verifications: 2},
		{name: "escaped arguments", issuer: asha, verifier: asha, action: ticketAction{Tool: "delete_widget", Arguments: escaped}, verifications: 1},
		{name: "just before expiry", issuer: asha, verifier: asha, action: deleteWidgetAction(), age: 15*time.Minute - time.Second, verifications: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := issueTicket(t, tc.issuer, tc.action, nil)
			signer := ticketSignerAt(ticketKey, ticketIssuedAt.Add(tc.age))
			for range tc.verifications {
				ticket, err := signer.verify(tc.verifier, raw, tc.action)
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantServerAsOwner && ticket.Owner != auth.ServerOwner {
					t.Fatalf("owner = %q, want %q", ticket.Owner, auth.ServerOwner)
				}
			}
		})
	}
}

func TestTicketRefused(t *testing.T) {
	asha := callerWithToken(t, "asha@example.test", "token-a")
	raw := issueTicket(t, asha, deleteWidgetAction(), nil)
	payload, signature, _ := strings.Cut(raw, ".")
	changeFirst := func(part string) string {
		if part[0] == 'A' {
			return "B" + part[1:]
		}
		return "A" + part[1:]
	}
	type attempt struct {
		ctx    context.Context
		raw    string
		action ticketAction
		key    []byte
		age    time.Duration
	}
	tests := []struct {
		name   string
		change func(*attempt)
		reason string
	}{
		{"empty", func(a *attempt) { a.raw = "" }, "invalid signature"},
		{"no dot", func(a *attempt) { a.raw = "no-dot" }, "invalid signature"},
		{"not base64", func(a *attempt) { a.raw = "%%%.%%%" }, "invalid signature"},
		{"changed payload", func(a *attempt) { a.raw = changeFirst(payload) + "." + signature }, "invalid signature"},
		{"changed signature", func(a *attempt) { a.raw = payload + "." + changeFirst(signature) }, "invalid signature"},
		{"another key", func(a *attempt) { a.key = []byte("another-key") }, "invalid signature"},
		{"signed but not JSON", func(a *attempt) { a.raw = ticketSignerAt(ticketKey, ticketIssuedAt).signPayload([]byte("not json")) }, "unreadable payload"},
		{"expired", func(a *attempt) { a.age = 15 * time.Minute }, "expired"},
		{"another user", func(a *attempt) { a.ctx = callerWithToken(t, "ravi@example.test", "token-a") }, "different owner"},
		{"another tool", func(a *attempt) { a.action.Tool = "delete_gadget" }, "different tool"},
		{"other arguments", func(a *attempt) { a.action.Arguments = json.RawMessage(`{"id":"widget-8"}`) }, "different arguments"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := attempt{ctx: asha, raw: raw, action: deleteWidgetAction(), key: ticketKey}
			tc.change(&a)

			_, err := ticketSignerAt(a.key, ticketIssuedAt.Add(a.age)).verify(a.ctx, a.raw, a.action)

			want := "confirmation ticket refused: " + tc.reason
			if !errors.Is(err, errTicketRefused) || err.Error() != want {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
}

func TestTicketNeedsOwner(t *testing.T) {
	claims := taskUserClaims("asha@example.test", "token-a")
	delete(claims, "email")
	token := testUserJWT(t, claims)
	noEmail := auth.WithRequestToken(context.Background(), token)
	signer := ticketSignerAt(ticketKey, ticketIssuedAt)
	raw := issueTicket(t, callerWithToken(t, "asha@example.test", "token-a"), deleteWidgetAction(), nil)

	_, issueErr := signer.issue(noEmail, deleteWidgetAction(), ticketDetails{})
	_, verifyErr := signer.verify(noEmail, raw, deleteWidgetAction())

	want := "cannot ask the user: token has no email claim"
	for name, err := range map[string]error{"issue": issueErr, "verify": verifyErr} {
		if err == nil || err.Error() != want || strings.Contains(err.Error(), token) || errors.Is(err, errTicketRefused) {
			t.Errorf("%s: err = %v, want %q", name, err, want)
		}
	}
}
