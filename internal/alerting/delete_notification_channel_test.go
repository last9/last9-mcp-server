package alerting

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

const deleteRows = `[
 {"id":12,"name":"oncall","type":"slack","service_fqid":"g1","severity":"breach","destination":"` + channelSecret + `"},
 {"id":40,"name":"master","type":"slack","service_fqid":"","destination":"` + channelSecret + `"}]`

// newDeleteServer: a successful DELETE removes the channel from later listings unless stale.
func newDeleteServer(t *testing.T, deleteStatus int, stale bool) *channelServer {
	deleted := false
	return newChannelServer(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodDelete {
			if deleteStatus < 300 && !stale {
				deleted = true
			}
			return deleteStatus, channelSecret
		}
		if deleted {
			return 200, `[{"id":12,"name":"oncall","type":"slack","service_fqid":"g1"}]`
		}
		return 200, deleteRows
	})
}

func runDeleteChannel(s *channelServer, id int) (string, bool, error) {
	res, _, err := NewDeleteNotificationChannelHandler(s.Client(), testAlertMutationConfig(s.URL))(context.Background(), nil, DeleteNotificationChannelArgs{ChannelID: id})
	if res == nil {
		return "", false, err
	}
	return resultText(res), res.IsError, err
}

func TestDeleteNotificationChannelSuccessVerifiesAfter(t *testing.T) {
	s := newDeleteServer(t, 200, false)
	text, isErr, err := runDeleteChannel(s, 40)
	assertNoSecret(t, text, err)
	if err != nil || isErr || s.count("DELETE") != 1 || len(s.calls) != 3 ||
		s.calls[1] != (recordedCall{"DELETE", "/notification_settings/40/attach", ""}) ||
		s.calls[2].method != "GET" ||
		text != `{"deleted":true,"id":40,"name":"master","type":"slack"}` {
		t.Fatalf("text=%s isErr=%v err=%v calls=%+v", text, isErr, err, s.calls)
	}
}

func TestDeleteNotificationChannelRefusals(t *testing.T) {
	for name, tt := range map[string]struct {
		id   int
		want string
	}{
		"attachment row": {12, "detach_notification_channel"},
		"missing id":     {999, "no channel or attachment with that id"},
		"zero id":        {0, "channel_id is required"},
	} {
		s := newDeleteServer(t, 200, false)
		text, isErr, err := runDeleteChannel(s, tt.id)
		assertNoSecret(t, text, err)
		if err != nil || !isErr || !strings.Contains(text, tt.want) || s.count("DELETE") != 0 {
			t.Errorf("%s: text=%q isErr=%v err=%v calls=%+v", name, text, isErr, err, s.calls)
		}
	}
}

func TestDeleteNotificationChannelNamesAnAttachmentID(t *testing.T) {
	// Like the API: the channel list omits attachment rows; only exact=true returns them.
	s := newChannelServer(t, func(r *http.Request) (int, string) {
		if r.URL.Query().Get("exact") == "true" {
			return 200, `[{"id":12,"name":"oncall","type":"slack","service_fqid":"g1","severity":"breach","destination":"` + channelSecret + `"}]`
		}
		return 200, `[{"id":40,"name":"master","type":"slack","service_fqid":"","destination":"` + channelSecret + `"}]`
	})
	text, isErr, err := runDeleteChannel(s, 12)
	assertNoSecret(t, text, err)
	if err != nil || !isErr || s.count("DELETE") != 0 {
		t.Fatalf("text=%q isErr=%v err=%v calls=%+v", text, isErr, err, s.calls)
	}
	for _, want := range []string{"attachment id", "g1", "detach_notification_channel", "nothing was deleted"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q: %s", want, text)
		}
	}
	if missing, _, _ := runDeleteChannel(s, 999); !strings.Contains(missing, "no channel or attachment with that id") {
		t.Errorf("unknown id: %s", missing)
	}
}

func TestDeleteNotificationChannelStatusMapping(t *testing.T) {
	for status, want := range map[int]string{
		403: "delete-scope",
		422: "detach those attachments first",
		500: "HTTP 500",
	} {
		s := newDeleteServer(t, status, false)
		text, isErr, err := runDeleteChannel(s, 40)
		assertNoSecret(t, text, err)
		if err != nil || !isErr || !strings.Contains(text, want) || s.count("DELETE") != 1 {
			t.Errorf("status %d: text=%q isErr=%v err=%v", status, text, isErr, err)
		}
	}
}

func TestDeleteNotificationChannelStillPresentIsError(t *testing.T) {
	s := newDeleteServer(t, 200, true)
	text, isErr, err := runDeleteChannel(s, 40)
	assertNoSecret(t, text, err)
	if err != nil || !isErr || !strings.Contains(text, "delete was not applied") || strings.Contains(text, `"deleted":true`) {
		t.Fatalf("text=%q isErr=%v err=%v", text, isErr, err)
	}
}

func TestNotificationChannelDeleteAttachmentContract(t *testing.T) {
	type row struct {
		ID          int    `json:"id"`
		Name        string `json:"name"`
		Type        string `json:"type"`
		ServiceFQID string `json:"service_fqid"`
		Severity    string `json:"severity,omitempty"`
		Destination string `json:"destination"`
	}
	runListAttached := func(s *channelServer) (string, bool, error) {
		res, _, err := NewGetNotificationChannelsHandler(s.Client(), testAlertMutationConfig(s.URL))(
			context.Background(), nil, GetNotificationChannelsArgs{Scope: "attached"},
		)
		if res == nil {
			return "", false, err
		}
		return resultText(res), res.IsError, err
	}
	runDetach := func(s *channelServer, id int) (string, bool, error) {
		res, _, err := NewDetachNotificationChannelHandler(s.Client(), testAlertMutationConfig(s.URL))(
			context.Background(), nil, DetachNotificationChannelArgs{AttachmentID: id},
		)
		if res == nil {
			return "", false, err
		}
		return resultText(res), res.IsError, err
	}

	t.Run("global-only row via newDeleteServer", func(t *testing.T) {
		s := newDeleteServer(t, 200, false)
		listText, listErr, err := runListAttached(s)
		if err != nil || listErr || !strings.Contains(listText, "40\tmaster\tslack") {
			t.Fatalf("list: text=%q isErr=%v err=%v", listText, listErr, err)
		}
		detachText, detachErr, err := runDetach(s, 40)
		if err != nil || !detachErr || !strings.Contains(detachText, "not an attachment row") || s.count("DELETE") != 0 {
			t.Fatalf("detach global row: text=%q isErr=%v err=%v calls=%+v", detachText, detachErr, err, s.calls)
		}
		delText, delErr, err := runDeleteChannel(s, 40)
		if err != nil || delErr || !strings.Contains(delText, `"deleted":true`) || s.count("DELETE") != 1 {
			t.Fatalf("delete global channel: text=%q isErr=%v err=%v calls=%+v", delText, delErr, err, s.calls)
		}
	})

	for _, tc := range []struct {
		name      string
		rows      []row
		detachIDs []int
	}{
		{
			name: "mixed global and attachment for same channel",
			rows: []row{
				{ID: 40, Name: "master", Type: "slack", ServiceFQID: "", Destination: channelSecret},
				{ID: 12, Name: "master", Type: "slack", ServiceFQID: "g1", Severity: "breach", Destination: channelSecret},
			},
			detachIDs: []int{12},
		},
		{
			name: "multiple attachments for same channel",
			rows: []row{
				{ID: 40, Name: "master", Type: "slack", ServiceFQID: "", Destination: channelSecret},
				{ID: 12, Name: "master", Type: "slack", ServiceFQID: "g1", Severity: "breach", Destination: channelSecret},
				{ID: 13, Name: "master", Type: "slack", ServiceFQID: "g2", Severity: "warning", Destination: channelSecret},
			},
			detachIDs: []int{12, 13},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := append([]row(nil), tc.rows...)
			s := newChannelServer(t, func(r *http.Request) (int, string) {
				if r.Method == http.MethodDelete {
					parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
					id, _ := strconv.Atoi(parts[1])
					kept := rows[:0]
					for _, item := range rows {
						if item.ID != id {
							kept = append(kept, item)
						}
					}
					rows = kept
					return 200, channelSecret
				}
				raw, _ := json.Marshal(rows)
				return 200, string(raw)
			})
			if _, isErr, err := runListAttached(s); err != nil || isErr {
				t.Fatalf("list: isErr=%v err=%v", isErr, err)
			}
			if text, isErr, err := runDetach(s, 40); err != nil || !isErr || !strings.Contains(text, "not an attachment row") {
				t.Fatalf("detach global row: text=%q isErr=%v err=%v", text, isErr, err)
			}
			for _, id := range tc.detachIDs {
				if text, isErr, err := runDetach(s, id); err != nil || isErr || !strings.Contains(text, `"detached":true`) {
					t.Fatalf("detach %d: text=%q isErr=%v err=%v", id, text, isErr, err)
				}
			}
			if text, isErr, err := runDeleteChannel(s, 40); err != nil || isErr || !strings.Contains(text, `"deleted":true`) {
				t.Fatalf("delete channel: text=%q isErr=%v err=%v", text, isErr, err)
			}
			if s.count("DELETE") != len(tc.detachIDs)+1 {
				t.Fatalf("DELETE count = %d, want %d", s.count("DELETE"), len(tc.detachIDs)+1)
			}
		})
	}
}
