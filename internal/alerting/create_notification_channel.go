package alerting

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/notifications"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxWebhookCACertificateBytes = 64 * 1024

var (
	slackUserIDPattern          = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
	slackUsergroupIDPattern     = regexp.MustCompile(`^S[A-Z0-9]+$`)
	msTeamsThreadChannelPattern = regexp.MustCompile(`^19:[A-Za-z0-9._-]+@thread\.(tacv2|skype)$`)
	msTeamsUserIDPattern        = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
)

// msTeamsWebhookHostSuffixes are the hosts the API accepts for msteams webhook destinations.
var msTeamsWebhookHostSuffixes = []string{".logic.azure.com", ".api.powerplatform.com", ".webhook.office.com"}

func isMSTeamsWebhookURL(destination string) bool {
	u, err := url.Parse(destination)
	if err != nil || u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range msTeamsWebhookHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

type CreateNotificationChannelArgs struct {
	Timezone             string            `json:"timezone,omitempty" jsonschema:"IANA location, UTC or Slack recipient"`
	Name                 string            `json:"name" jsonschema:"(Required) Unique per type, no colon"`
	Type                 string            `json:"type" jsonschema:"(Required) slack, msteams, pagerduty, opsgenie, email, or generic_webhook"`
	Destination          string            `json:"destination" jsonschema:"(Required) Webhook URL, app channel ID, PagerDuty/Opsgenie key or emails"`
	SlackAppMode         bool              `json:"slack_app_mode,omitempty" jsonschema:"Slack app channel ID mode"`
	MSTeamsAppMode       bool              `json:"msteams_app_mode,omitempty" jsonschema:"msteams app channel ID mode"`
	MSTeamsTeamID        string            `json:"msteams_team_id,omitempty" jsonschema:"Optional, msteams_app_mode only"`
	MentionHandles       string            `json:"mention_handles,omitempty" jsonschema:"Comma-separated: user|id|name, usergroup|S..|name, special|here|channel; msteams: user|guid|name, tag|id|name"`
	WebhookHeaders       map[string]string `json:"webhook_headers,omitempty" jsonschema:"generic_webhook HTTP headers"`
	WebhookCACertificate string            `json:"webhook_ca_certificate,omitempty" jsonschema:"generic_webhook PEM CA cert (<=64 KiB)"`
	SendResolved         *bool             `json:"send_resolved,omitempty" jsonschema:"Notify on resolve (default true)"`
}

// CreateNotificationChannelInputSchema marks the arguments that carry credentials writeOnly,
// JSON Schema's flag for secrets, so a client can hide them when it shows a call.
func CreateNotificationChannelInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[CreateNotificationChannelArgs](nil)
	if err != nil {
		panic(fmt.Sprintf("create_notification_channel input schema: %v", err))
	}
	schema.Properties["destination"].WriteOnly = true
	schema.Properties["webhook_headers"].WriteOnly = true
	return schema
}

type createdNotificationChannel struct {
	notifications.TimezoneFields
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	SendResolved *bool  `json:"send_resolved"`
}

func NewCreateNotificationChannelHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateNotificationChannelArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args CreateNotificationChannelArgs) (*mcp.CallToolResult, any, error) {
		args.Name, args.Type, args.Destination = strings.TrimSpace(args.Name), strings.ToLower(strings.TrimSpace(args.Type)), strings.TrimSpace(args.Destination)
		if msg := validateCreateNotificationChannel(args); msg != "" {
			return utils.ToolErrorResult(msg), nil, nil
		}
		in := notifications.CreateNotificationSettingInput{
			Timezone: args.Timezone, Name: args.Name, Type: args.Type, Destination: args.Destination, SendResolved: args.SendResolved,
			CreatedVia: newCreatedViaFields(req),
		}
		if prop := (notifications.Property{
			ServiceOwnerHandle:   strings.TrimSpace(args.MentionHandles),
			WebhookHeaders:       args.WebhookHeaders,
			WebhookCACertificate: strings.TrimSpace(args.WebhookCACertificate),
			SlackAppMode:         args.SlackAppMode,
			MSTeamsAppMode:       args.MSTeamsAppMode,
			MSTeamsTeamID:        strings.TrimSpace(args.MSTeamsTeamID),
		}); prop.ServiceOwnerHandle != "" || len(prop.WebhookHeaders) > 0 || prop.WebhookCACertificate != "" || prop.SlackAppMode || prop.MSTeamsAppMode || prop.MSTeamsTeamID != "" {
			in.Property = &prop
		}
		created, err := notifications.CreateNotificationSetting(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			if msg := emailDestinationRejection(err); msg != "" {
				return utils.ToolErrorResult(msg), nil, nil
			}
			return notificationChannelErrorResult(err, map[int]string{
				http.StatusBadRequest:          "the API rejected the channel (HTTP 400); re-check name, type, destination and the optional fields against the tool description",
				http.StatusUnprocessableEntity: "the API rejected the channel (HTTP 422); re-check name, type, destination and the optional fields against the tool description",
				http.StatusConflict:            "a channel with the same name and type, or the same destination, already exists; list channels with get_notification_channels scope=channels and reuse its id",
				http.StatusForbidden:           "creating a channel requires a write-scope token whose owner has the editor or admin role",
			})
		}
		if args.Timezone != "" && (created.TimezoneSource == "" || (args.Timezone != "inherit" && created.Timezone != args.Timezone)) {
			return utils.ToolErrorResult(fmt.Sprintf("Channel %d was created, but its timezone was not confirmed. Inspect the channel before retrying.", created.ID)), nil, nil
		}
		return notificationChannelJSONResult(cfg, createdNotificationChannel{
			TimezoneFields: created.TimezoneFields, ID: created.ID, Name: created.Name, Type: created.Type, SendResolved: created.SendResolved,
		})
	}
}

func validateCreateNotificationChannel(args CreateNotificationChannelArgs) string {
	if args.Name == "" || strings.Contains(args.Name, ":") {
		return "name is required and must not contain ':'"
	}
	switch args.Type {
	case "slack", "msteams", "pagerduty", "opsgenie", "email", "generic_webhook":
	default:
		return "type must be one of slack, msteams, pagerduty, opsgenie, email, generic_webhook"
	}
	if args.Destination == "" {
		return "destination is required"
	}
	if args.Type != "slack" && args.SlackAppMode {
		return "slack_app_mode applies only to type slack"
	}
	if args.Type != "msteams" && (args.MSTeamsAppMode || strings.TrimSpace(args.MSTeamsTeamID) != "") {
		return "msteams_app_mode and msteams_team_id apply only to type msteams"
	}
	if !args.MSTeamsAppMode && strings.TrimSpace(args.MSTeamsTeamID) != "" {
		return "msteams_team_id applies only when msteams_app_mode is true"
	}
	if args.Type != "generic_webhook" && (len(args.WebhookHeaders) > 0 || strings.TrimSpace(args.WebhookCACertificate) != "") {
		return "webhook_headers and webhook_ca_certificate apply only to type generic_webhook"
	}
	if msg := validateDestinationForType(args); msg != "" {
		return msg
	}
	if msg := validateWebhookCACertificate(strings.TrimSpace(args.WebhookCACertificate)); msg != "" {
		return msg
	}
	if !validMentionHandles(args.Type, args.MentionHandles) {
		if args.Type == "msteams" {
			return "mention_handles contains a malformed typed mention; use user|<Entra user object GUID>|<name> or tag|<id>|<name>"
		}
		return "mention_handles contains a malformed typed mention; use user|<U or W id>|name, usergroup|<S id>|name, special|here or special|channel"
	}
	if args.Timezone != "" && !validTimezonePreference(args.Timezone, args.Type == "slack") {
		return "timezone must be an IANA location such as Asia/Kolkata, UTC, inherit, or recipient for slack"
	}
	return ""
}

// emailDestinationRejections maps the API's email-destination 400s, fixed strings that echo
// no input, to the cause. Only exact matches are used, so no other body text is relayed.
var emailDestinationRejections = map[string]string{
	"cannot use personal email for channel destination":  "the API rejects personal-provider email addresses (for example Gmail) as a channel destination; use work addresses. Nothing was created",
	"cannot use non-admin email for channel destination": "this org is on a personal login, so the API accepts only the org admin's address as an email destination. Nothing was created",
	"invalid email": "an address in destination is not a valid email address according to the API; nothing was created",
}

func emailDestinationRejection(err error) string {
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusBadRequest {
		return ""
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(upstream.Body), &body) != nil {
		return ""
	}
	return emailDestinationRejections[body.Error]
}

func validateDestinationForType(args CreateNotificationChannelArgs) string {
	switch args.Type {
	case "slack":
		if args.SlackAppMode && strings.HasPrefix(args.Destination, "http") {
			return "with slack_app_mode, destination must be a Slack channel ID, not a webhook URL"
		}
		if !args.SlackAppMode && !strings.HasPrefix(args.Destination, "https://hooks.slack.com/") {
			return "a slack destination must be an https://hooks.slack.com/ Incoming Webhook URL (or set slack_app_mode with a channel ID)"
		}
	case "msteams":
		if args.MSTeamsAppMode && !msTeamsThreadChannelPattern.MatchString(args.Destination) {
			return "with msteams_app_mode, destination must be a Teams thread channel ID (e.g. 19:...@thread.tacv2)"
		}
		if !args.MSTeamsAppMode && !isMSTeamsWebhookURL(args.Destination) {
			return "an msteams webhook destination must be an HTTPS URL on a Teams workflow host (*.logic.azure.com, *.api.powerplatform.com or *.webhook.office.com), or set msteams_app_mode with a thread channel ID"
		}
	case "email":
		for _, addr := range strings.Split(args.Destination, ",") {
			if a := strings.TrimSpace(addr); !strings.Contains(a, "@") || strings.ContainsAny(a, " \t") {
				return "an email destination must be comma-separated email addresses"
			}
		}
	case "generic_webhook":
		if !strings.HasPrefix(args.Destination, "https://") {
			return "a generic_webhook destination must be an HTTPS URL"
		}
	}
	return ""
}

func validateWebhookCACertificate(cert string) string {
	if cert == "" {
		return ""
	}
	if len(cert) > maxWebhookCACertificateBytes {
		return "webhook_ca_certificate exceeds the 64 KiB limit"
	}
	block, rest := pem.Decode([]byte(cert))
	if block == nil || !strings.HasPrefix(cert, "-----BEGIN ") || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
		return "webhook_ca_certificate must be a single PEM CERTIFICATE block starting with -----BEGIN CERTIFICATE-----"
	}
	if strings.TrimSpace(string(rest)) != "" {
		return "webhook_ca_certificate must contain exactly one certificate with no extra text"
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return "webhook_ca_certificate is not a valid X.509 certificate"
	}
	return ""
}

func validMentionHandles(channelType, handles string) bool {
	for _, h := range strings.Split(handles, ",") {
		parts := strings.Split(strings.TrimSpace(h), "|")
		if len(parts) == 1 {
			continue
		}
		if !validTypedMentionHandle(channelType, parts) {
			return false
		}
	}
	return true
}

func validTypedMentionHandle(channelType string, parts []string) bool {
	if channelType == "msteams" {
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
			return false
		}
		switch parts[0] {
		case "user":
			return msTeamsUserIDPattern.MatchString(parts[1])
		case "tag":
			return strings.TrimSpace(parts[1]) != ""
		default:
			return false
		}
	}
	switch parts[0] {
	case "user":
		return len(parts) == 3 && slackUserIDPattern.MatchString(parts[1])
	case "usergroup":
		return len(parts) == 3 && slackUsergroupIDPattern.MatchString(parts[1])
	case "special":
		return len(parts) == 2 && (parts[1] == "here" || parts[1] == "channel")
	default:
		return false
	}
}
