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
			return notificationChannelErrorResult(err, map[int]string{
				400: "Check the channel ID, supported display format and timezone.",
				403: "Write access is required. Only admins can set the organization default.",
				405: "This Last9 API does not support notification timezones yet; nothing was changed.",
			})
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
		return "unavailable (not supported)"
	}
	return orDash(org.Properties.Timezone)
}

const timezoneHeader = "\ttimezone\teffective_timezone\ttimezone_source\tdisplay_format\tmaster_channel_id"

// Preview only a synthetic episode. Calculate elapsed time before localizing across DST.
func timezonePreview(a GetNotificationChannelsArgs) (*notificationPreview, error) {
	if a.PreviewAt == "" && a.PreviewTimezone == "" {
		return nil, nil
	}
	if a.PreviewTimezone == "" {
		return nil, fmt.Errorf("preview_at needs preview_timezone (UTC or an IANA location such as Asia/Kolkata)")
	}
	loc, err := fixedZone(a.PreviewTimezone)
	if err != nil {
		return nil, fmt.Errorf("preview_timezone requires UTC or an IANA location")
	}
	at := utils.Now()
	if a.PreviewAt != "" {
		at, err = time.Parse(time.RFC3339, a.PreviewAt)
		if err != nil {
			return nil, fmt.Errorf("preview_at must be RFC3339")
		}
	}
	const repeat = 10 * time.Minute
	const duration = 15 * time.Minute
	return &notificationPreview{
		Zone: a.PreviewTimezone, Triggered: at.In(loc), Repeated: at.Add(repeat).In(loc),
		Resolved: at.Add(duration).In(loc), DurationSeconds: int(duration.Seconds()),
	}, nil
}

type notificationPreview struct {
	Zone            string           `json:"preview_timezone"`
	Triggered       time.Time        `json:"triggered_at"`
	Repeated        time.Time        `json:"repeated_at"`
	Resolved        time.Time        `json:"resolved_at"`
	DurationSeconds int              `json:"duration_seconds"`
	Channels        []channelPreview `json:"channels,omitempty"`
}

type channelPreview struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Source      string `json:"timezone_source"`
	Effective   string `json:"effective_timezone"`
	WouldChange *bool  `json:"would_change,omitempty"`
}

func (p *notificationPreview) impact(rows []notifications.NotificationSetting) string {
	var changed []string
	for _, r := range rows {
		if strings.TrimSpace(r.ServiceFQID) != "" {
			continue
		}
		c := channelPreview{ID: r.ID, Name: r.Name, Source: r.TimezoneSource, Effective: r.EffectiveTimezone}
		switch r.TimezoneSource {
		case "organization", "default", "channel", "unsupported":
			change := (r.TimezoneSource == "organization" || r.TimezoneSource == "default") && r.EffectiveTimezone != p.Zone
			c.WouldChange = &change
			if change {
				changed = append(changed, strconv.Itoa(r.ID))
			}
		}
		p.Channels = append(p.Channels, c)
	}
	return "\nChannel IDs changing with this organization default (where known): " + orDash(strings.Join(changed, ", "))
}

func (p *notificationPreview) example() string {
	const layout = "02 Jan 2006, 15:04 MST (UTC-07:00)"
	return fmt.Sprintf("\nExample only (%s)\nFiring: Triggered %s\nStill firing: Triggered %s · Active for %.0fm\nRecovery: Resolved %s · Lasted %.0fm",
		p.Zone, p.Triggered.Format(layout), p.Triggered.Format(layout), p.Repeated.Sub(p.Triggered).Minutes(),
		p.Resolved.Format(layout), p.Resolved.Sub(p.Triggered).Minutes())
}
