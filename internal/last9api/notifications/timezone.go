package notifications

import (
	"context"
	"net/http"
	"strconv"

	"last9-mcp/internal/last9api"
)

type TimezoneFields struct {
	Timezone          string `json:"timezone,omitempty"`
	EffectiveTimezone string `json:"effective_timezone,omitempty"`
	TimezoneSource    string `json:"timezone_source,omitempty"`
	DisplayFormat     string `json:"display_format,omitempty"`
	MasterChannelID   int    `json:"master_channel_id,omitempty"`
}

type OrgTimezone struct {
	Supported  bool `json:"alert_notification_timezone_supported"`
	Properties struct {
		Timezone string `json:"alert_notification_timezone"`
	} `json:"properties"`
}

// GetOrgTimezone calls GET /settings/ and decodes only the organization alert timezone
// and whether the API supports it.
func GetOrgTimezone(ctx context.Context, c *last9api.Client) (OrgTimezone, error) {
	var out OrgTimezone
	err := c.Do(ctx, "get organization notification timezone", last9api.Request{Method: http.MethodGet, Path: "/settings/"}, &out)
	return out, err
}

// SetTimezone calls PATCH /notification_settings/{id} for a channel, or PATCH /settings/
// for the organization default when id is 0. inherit clears the selected preference.
func SetTimezone(ctx context.Context, c *last9api.Client, id int, zone string) error {
	path := pathNotificationSettings + strconv.Itoa(id)
	body := map[string]any{"timezone": zone}
	if id == 0 {
		path = "/settings/"
		body = map[string]any{"properties": map[string]string{"alert_notification_timezone": zone}}
		if zone == "inherit" {
			body = map[string]any{"alert_notification_timezone_clear_override": true}
		}
	}
	return c.Do(ctx, "set notification timezone", last9api.Request{Method: http.MethodPatch, Path: path, Body: body}, nil)
}
