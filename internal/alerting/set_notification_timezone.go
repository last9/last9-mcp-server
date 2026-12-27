package alerting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/notifications"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

type SetNotificationTimezoneArgs struct {
	Scope     string `json:"scope" jsonschema:"(Required) channel or organization"`
	ChannelID int    `json:"channel_id,omitempty" jsonschema:"Required only for channel. Use a channel ID from scope=channels."`
	Timezone  string `json:"timezone" jsonschema:"(Required) IANA zone or UTC. inherit resets. recipient selects native Slack dates."`
}

func fixedZone(zone string) (*time.Location, error) {
	if zone != "UTC" && !strings.Contains(zone, "/") {
		return nil, fmt.Errorf("use UTC or a location such as Asia/Kolkata")
	}
	return time.LoadLocation(zone)
}

// validTimezonePreference is the single check for timezone values written by any tool.
// recipient (Slack's native per-reader dates) only applies where the target can be Slack.
func validTimezonePreference(zone string, allowRecipient bool) bool {
	if zone == "inherit" || (allowRecipient && zone == "recipient") {
		return true
	}
	_, err := fixedZone(zone)
	return err == nil
}

func NewSetNotificationTimezoneHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, SetNotificationTimezoneArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, a SetNotificationTimezoneArgs) (*mcp.CallToolResult, any, error) {
		if !(a.Scope == "channel" && a.ChannelID > 0 || a.Scope == "organization" && a.ChannelID == 0) {
			return utils.ToolErrorResult("Choose channel with a positive channel_id or organization without a channel_id."), nil, nil
		}
		if !validTimezonePreference(a.Timezone, a.Scope == "channel") {
			return utils.ToolErrorResult("Choose an IANA location such as Asia/Kolkata, UTC, inherit, or recipient for Slack."), nil, nil
		}
		c := last9api.NewClient(client, cfg)
		if a.Scope == "channel" {
			if res, _, err := checkTimezoneChannel(ctx, c, a); res != nil || err != nil {
				return res, nil, err
			}
		}
		if a.Scope == "organization" {
			current, err := notifications.GetOrgTimezone(ctx, c)
			if err != nil {
				return notificationChannelErrorResult(err, nil)
			}
			if !current.Supported {
				return utils.ToolErrorResult("Organization alert timezone support could not be confirmed."), nil, nil
			}
		}
		if err := notifications.SetTimezone(ctx, c, a.ChannelID, a.Timezone); err != nil {
			return notificationChannelErrorResult(err, map[int]string{400: "Check the channel ID, supported display format and timezone.", 403: "Write access is required. Only admins can set the organization default."})
		}
		return verifyTimezone(ctx, c, cfg, a)
	}
}

// checkTimezoneChannel resolves the target before the write, so an attachment ID or a
// Slack-only preference on another channel type is refused without mutating anything.
func checkTimezoneChannel(ctx context.Context, c *last9api.Client, a SetNotificationTimezoneArgs) (*mcp.CallToolResult, any, error) {
	rows, err := notifications.ListNotificationSettings(ctx, c, false)
	if err != nil {
		return notificationChannelErrorResult(err, map[int]string{http.StatusForbidden: "listing channels requires a read-capable token"})
	}
	row := findNotificationSetting(rows, a.ChannelID)
	switch {
	case row == nil || strings.TrimSpace(row.ServiceFQID) != "":
		return utils.ToolErrorResult(fmt.Sprintf("channel_id %d is not a channel; nothing was changed. Copy channel_id from get_notification_channels with scope=channels.", a.ChannelID)), nil, nil
	case a.Timezone == "recipient" && row.Type != "slack":
		return utils.ToolErrorResult(fmt.Sprintf("recipient applies only to Slack channels; channel %d is %s. Choose an IANA location, UTC or inherit.", a.ChannelID, orDash(row.Type))), nil, nil
	}
	return nil, nil, nil
}

func verifyTimezone(ctx context.Context, c *last9api.Client, cfg models.Config, a SetNotificationTimezoneArgs) (*mcp.CallToolResult, any, error) {
	want := a.Timezone
	if want == "inherit" {
		want = ""
	}
	unverified := utils.ToolErrorResult("Write accepted but readback did not confirm the preference. Check get_notification_channels before retrying.")
	rows, err := notifications.ListNotificationSettings(ctx, c, false)
	if err != nil {
		return unverified, nil, nil
	}
	var overrides []int
	for _, r := range rows {
		if r.ID == a.ChannelID && a.ChannelID > 0 && r.TimezoneSource != "" && r.Timezone == want {
			return notificationChannelJSONResult(cfg, r)
		}
		if r.TimezoneSource == "channel" {
			overrides = append(overrides, r.ID)
		}
	}
	if a.Scope == "organization" {
		org, err := notifications.GetOrgTimezone(ctx, c)
		if err == nil && org.Supported && org.Properties.Timezone == want {
			return notificationChannelJSONResult(cfg, map[string]any{"organization_timezone": want, "overridden_channel_ids": overrides})
		}
	}
	return unverified, nil, nil
}

func timezoneColumns(z notifications.TimezoneFields) string {
	master := "-"
	if z.MasterChannelID > 0 {
		master = strconv.Itoa(z.MasterChannelID)
	}
	return "\t" + strings.Join([]string{escapeTSV(orDash(z.Timezone)), escapeTSV(orDash(z.EffectiveTimezone)), escapeTSV(orDash(z.TimezoneSource)), escapeTSV(orDash(z.DisplayFormat)), master}, "\t")
}

// organizationTimezone is a best-effort annotation: a refused or failed lookup is named
// in the value so the channel listing the caller asked for is still returned.
func organizationTimezone(ctx context.Context, c *last9api.Client) string {
	org, err := notifications.GetOrgTimezone(ctx, c)
	var upstream *utils.UpstreamHTTPError
	switch {
	case errors.As(err, &upstream) && upstream.StatusCode == http.StatusForbidden:
		return "unavailable (not authorized)"
	case err != nil:
		return "unavailable (lookup failed)"
	case !org.Supported:
		return "unavailable"
	}
	return orDash(org.Properties.Timezone)
}

const timezoneHeader = "\ttimezone\teffective_timezone\ttimezone_source\tdisplay_format\tmaster_channel_id"

func timezonePreview(a GetNotificationChannelsArgs) (string, error) {
	if a.PreviewAt == "" && a.PreviewTimezone == "" {
		return "", nil
	}
	loc, err := fixedZone(a.PreviewTimezone)
	if err != nil {
		return "", fmt.Errorf("preview_timezone requires UTC or an IANA location")
	}
	at := utils.Now()
	if a.PreviewAt != "" {
		at, err = time.Parse(time.RFC3339, a.PreviewAt)
		if err != nil {
			return "", fmt.Errorf("preview_at must be RFC3339")
		}
	}
	return "\nTime example only: " + at.In(loc).Format("02 Jan 2006, 15:04 MST (UTC-07:00)"), nil
}
