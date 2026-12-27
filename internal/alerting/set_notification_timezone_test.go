package alerting

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestNotificationTimezone(t *testing.T) {
	s := newChannelServer(t, func(r *http.Request) (int, string) {
		if r.URL.Path == "/settings/" {
			return 200, `{"alert_notification_timezone_supported":true,"properties":{"alert_notification_timezone":"Asia/Kolkata","secret":"` + channelSecret + `"}}`
		}
		return 200, `[{"id":7,"display_format":"msteams","timezone_source":"channel","timezone":"Asia/Kolkata","effective_timezone":"Asia/Kolkata","property":{"secret":"` + channelSecret + `"}}]`
	})
	cfg := testAlertMutationConfig(s.URL)
	get := NewGetNotificationChannelsHandler(s.Client(), cfg)
	res, _, err := get(context.Background(), nil, GetNotificationChannelsArgs{Scope: "channels", PreviewAt: "2026-01-15T04:00:00Z", PreviewTimezone: "Asia/Kolkata"})
	if err != nil || !strings.Contains(resultText(res), "09:30 IST") || s.count("PATCH") != 0 {
		t.Fatalf("%v %v", res, err)
	}
	assertNoSecret(t, resultText(res), err)
	set := NewSetNotificationTimezoneHandler(s.Client(), cfg)
	for _, args := range []SetNotificationTimezoneArgs{{Scope: "organization", ChannelID: 7, Timezone: "UTC"}, {Scope: "channel", Timezone: "UTC"}, {Scope: "organization", Timezone: "IST"}} {
		res, _, err = set(context.Background(), nil, args)
		if err != nil || !res.IsError || s.count("PATCH") != 0 {
			t.Fatal(args)
		}
	}
	for _, scope := range []string{"channel", "organization"} {
		args := SetNotificationTimezoneArgs{Scope: scope, Timezone: "Asia/Kolkata"}
		if scope == "channel" {
			args.ChannelID = 7
		}
		res, _, err = set(context.Background(), nil, args)
		if err != nil || res.IsError || !strings.Contains(resultText(res), "Asia/Kolkata") {
			t.Fatalf("%v %v", res, err)
		}
		assertNoSecret(t, resultText(res), err)
	}
	if s.count("PATCH") != 2 {
		t.Fatal(s.calls)
	}
	for _, c := range s.calls {
		if c.method == "PATCH" && c.body != `{"timezone":"Asia/Kolkata"}` && c.body != `{"properties":{"alert_notification_timezone":"Asia/Kolkata"}}` {
			t.Fatal(c)
		}
	}
}

func TestGetNotificationChannelsTimezoneColumns(t *testing.T) {
	s := newChannelServer(t, func(r *http.Request) (int, string) {
		if r.URL.Query().Get("exact") == "true" {
			return 200, `[{"id":12,"name":"ops","type":"slack","service_fqid":"group-1","timezone":"Asia/Kolkata","effective_timezone":"Asia/Kolkata","timezone_source":"channel","display_format":"slack","master_channel_id":7}]`
		}
		return 200, `[{"id":7,"name":"ops","type":"email","timezone_source":"organization","effective_timezone":"UTC"}]`
	})
	for _, tt := range []struct {
		scope, header, row string
	}{
		{"channels", "id\tname\ttype\tsend_resolved\tcreated_via" + timezoneHeader, "7\tops\temail\tnull\t-\t-\tUTC\torganization\t-\t-"},
		{"", "id\tname\ttype\tglobal\tin_use\tsend_resolved\tsnoozed_until\tseverity\tpriority\tservices\tservice_fqid\tcreated_via" + timezoneHeader, "\tgroup-1\t-\tAsia/Kolkata\tAsia/Kolkata\tchannel\tslack\t7"},
	} {
		t.Run("scope="+tt.scope, func(t *testing.T) {
			res, _, err := NewGetNotificationChannelsHandler(s.Client(), testAlertMutationConfig(s.URL))(context.Background(), nil, GetNotificationChannelsArgs{Scope: tt.scope})
			lines := strings.Split(resultText(res), "\n")
			if err != nil || res.IsError || len(lines) != 3 || lines[1] != tt.header || !strings.HasSuffix(lines[2], tt.row) {
				t.Fatalf("%v %q", err, lines)
			}
		})
	}
}

func TestNotificationTimezoneResetAndPermission(t *testing.T) {
	for _, status := range []int{200, 403} {
		s := newChannelServer(t, func(r *http.Request) (int, string) {
			if r.Method == "PATCH" {
				return status, `{"property":"` + channelSecret + `"}`
			}
			return 200, `[{"id":42,"timezone":null,"effective_timezone":"UTC","timezone_source":"organization"}]`
		})
		res, _, err := NewSetNotificationTimezoneHandler(s.Client(), testAlertMutationConfig(s.URL))(context.Background(), nil, SetNotificationTimezoneArgs{Scope: "channel", ChannelID: 42, Timezone: "inherit"})
		var patch recordedCall
		for _, c := range s.calls {
			if c.method == "PATCH" {
				patch = c
			}
		}
		if err != nil || res.IsError != (status == 403) || s.count("PATCH") != 1 || patch.uri != "/notification_settings/42" || patch.body != `{"timezone":"inherit"}` {
			t.Fatalf("%v %v %v", res, err, s.calls)
		}
		assertNoSecret(t, resultText(res), err)
	}
}

func TestSetNotificationTimezoneRefusesNonChannelTargets(t *testing.T) {
	for _, tt := range []struct {
		name string
		args SetNotificationTimezoneArgs
	}{
		{"attachment id", SetNotificationTimezoneArgs{Scope: "channel", ChannelID: 12, Timezone: "UTC"}},
		{"recipient on email", SetNotificationTimezoneArgs{Scope: "channel", ChannelID: 7, Timezone: "recipient"}},
		{"unknown id", SetNotificationTimezoneArgs{Scope: "channel", ChannelID: 99, Timezone: "UTC"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newChannelServer(t, func(r *http.Request) (int, string) {
				return 200, `[{"id":12,"type":"slack","service_fqid":"group-1"},{"id":7,"type":"email"}]`
			})
			res, _, err := NewSetNotificationTimezoneHandler(s.Client(), testAlertMutationConfig(s.URL))(context.Background(), nil, tt.args)
			if err != nil || !res.IsError || s.count("PATCH") != 0 {
				t.Fatalf("%v %v %v", resultText(res), err, s.calls)
			}
		})
	}
}

func TestGetNotificationChannelsOrganizationTimezoneBestEffort(t *testing.T) {
	for status, want := range map[int]string{403: "unavailable (not authorized)", 500: "unavailable (lookup failed)"} {
		s := newChannelServer(t, func(r *http.Request) (int, string) {
			if r.URL.Path == "/settings/" {
				return status, `{"error":"` + channelSecret + `"}`
			}
			return 200, `[{"id":7,"name":"ops","type":"email","timezone_source":"organization","effective_timezone":"UTC"}]`
		})
		res, _, err := NewGetNotificationChannelsHandler(s.Client(), testAlertMutationConfig(s.URL))(context.Background(), nil, GetNotificationChannelsArgs{Scope: "channels", IncludeOrganization: true})
		text := resultText(res)
		if err != nil || res.IsError || !strings.Contains(text, "ops") || !strings.Contains(text, "Organization alert timezone: "+want) {
			t.Fatalf("status %d: %v %s", status, err, text)
		}
		assertNoSecret(t, text, err)
	}
}

func TestNotificationTimezoneOlderAPI(t *testing.T) {
	s := newChannelServer(t, func(r *http.Request) (int, string) { return 200, `{"id":42}` })
	res, _, err := NewSetNotificationTimezoneHandler(s.Client(), testAlertMutationConfig(s.URL))(context.Background(), nil, SetNotificationTimezoneArgs{Scope: "organization", Timezone: "UTC"})
	if err != nil || !res.IsError || s.count("PATCH") != 0 {
		t.Fatal(s.calls)
	}
	text, failed, err := runCreateChannel(s, CreateNotificationChannelArgs{Name: "ops", Type: "email", Destination: "ops@example.com", Timezone: "UTC"})
	if err != nil || !failed || !strings.Contains(text, "42") || !strings.Contains(s.calls[1].body, `"timezone":"UTC"`) {
		t.Fatal(text, err, s.calls)
	}
}
