package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	apidashboards "last9-mcp/internal/last9api/dashboards"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The API calls a locked dashboard "readonly"; tools serve it as "locked".
type dashboardLockFields struct {
	Readonly  *bool   `json:"readonly"`
	CreatedBy *string `json:"created_by"`
}

// withDashboardLockState adds top-level locked and created_by to a get-dashboard
// body, plus a lock_notice on a locked one. A body that is not a {dashboard}
// object is served unchanged.
func withDashboardLockState(body []byte, filter toolsets.Filter) []byte {
	var resp map[string]json.RawMessage
	if err := json.Unmarshal(body, &resp); err != nil || resp == nil {
		return body
	}
	var fields dashboardLockFields
	if err := json.Unmarshal(resp["dashboard"], &fields); err != nil {
		return body
	}
	locked := fields.Readonly != nil && *fields.Readonly
	resp["locked"] = encodeJSON(locked)
	resp["created_by"] = encodeJSON(fields.CreatedBy)
	if locked {
		var author string
		if fields.CreatedBy != nil {
			author = *fields.CreatedBy
		}
		resp["lock_notice"] = encodeJSON(lockNotice(author, filter))
	}
	return encodeJSON(resp)
}

// lockNotice names only the dashboard write tools the session serves, so a
// read-only session is never sent to a tool it cannot call.
func lockNotice(author string, filter toolsets.Filter) string {
	var edits []string
	for _, name := range []string{"patch_dashboard", "update_dashboard", "delete_dashboard"} {
		if filter.ServesWrite(name) {
			edits = append(edits, name)
		}
	}
	lock := filter.ServesWrite("set_dashboard_lock")

	notice := "dashboard is locked " + lockAuthor(dashboardLock{CreatedBy: author}) + ": do NOT edit it"
	if len(edits) > 0 {
		notice += " with " + joinOr(edits)
	}
	if lock {
		notice += " (or call set_dashboard_lock unless asked to unlock)"
	}
	notice += ". Ask its author or an org admin to unlock it"
	if lock {
		notice += " with set_dashboard_lock"
	}
	if filter.ServesWrite("create_dashboard") {
		notice += ", or copy it with create_dashboard and edit the copy"
	}
	return notice + "."
}

// normalizeEscapedHTML re-encodes a JSON body whose <, > and & arrive as
// <, > and & so tool output shows the literal characters.
// Any other body is served byte for byte.
func normalizeEscapedHTML(body []byte) []byte {
	if !containsEscapedHTML(body) {
		return body
	}
	var value any
	if err := decodeJSON(body, &value); err != nil {
		return body
	}
	return encodeJSON(value)
}

func containsEscapedHTML(body []byte) bool {
	for i := 0; i+6 <= len(body); {
		j := bytes.IndexByte(body[i:], '\\')
		if j < 0 {
			return false
		}
		k := i + j
		if k+6 <= len(body) &&
			(body[k+1] == 'u' || body[k+1] == 'U') &&
			body[k+2] == '0' && body[k+3] == '0' {
			b4, b5 := body[k+4], body[k+5]
			if (b4 == '3' && (b5 == 'c' || b5 == 'C' || b5 == 'e' || b5 == 'E')) ||
				(b4 == '2' && b5 == '6') {
				return true
			}
		}
		i = k + 1
	}
	return false
}

func encodeJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func decodeJSON(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(v)
}

// isDashboardLockedRefusal tells the API's lock refusal from the 403 a built-in dashboard gets.
func isDashboardLockedRefusal(status int, body string) bool {
	return status == http.StatusForbidden && strings.Contains(strings.ToLower(body), "dashboard is locked")
}

func upstreamLockedRefusal(err error) bool {
	var upstream *utils.UpstreamHTTPError
	return errors.As(err, &upstream) && isDashboardLockedRefusal(upstream.StatusCode, upstream.Body)
}

func isBuiltInReadonlyRefusal(status int, body string) bool {
	return status == http.StatusForbidden && strings.Contains(strings.ToLower(body), "built-in dashboards are read-only")
}

func upstreamBuiltInReadonlyRefusal(err error) bool {
	var upstream *utils.UpstreamHTTPError
	return errors.As(err, &upstream) && isBuiltInReadonlyRefusal(upstream.StatusCode, upstream.Body)
}

func isForbidden(err error) bool {
	var upstream *utils.UpstreamHTTPError
	return errors.As(err, &upstream) && upstream.StatusCode == http.StatusForbidden
}

// dashboardLock is the lock state a dashboard read reports. Readonly stays nil
// when the field is absent or not a bool, so an unknown state never reads as
// unlocked.
type dashboardLock struct {
	Readonly  *bool
	CreatedBy string
}

func dashboardLockOf(dashboard map[string]any) dashboardLock {
	var lock dashboardLock
	if readonly, ok := dashboard["readonly"].(bool); ok {
		lock.Readonly = &readonly
	}
	lock.CreatedBy, _ = dashboard["created_by"].(string)
	return lock
}

func (l dashboardLock) locked() bool {
	return l.Readonly != nil && *l.Readonly
}

// readDashboardLock reads the dashboard a write targets so a locked one is
// refused before any write is sent.
func readDashboardLock(ctx context.Context, client *http.Client, cfg models.Config, id string) (dashboardLock, error) {
	current, err := apidashboards.GetDashboard(ctx, last9api.NewClient(client, cfg), id)
	if err != nil {
		return dashboardLock{}, fmt.Errorf("%w; nothing was written", mapDashboardFetchError(id, err))
	}
	return dashboardLockOf(current.Dashboard), nil
}

// lockedResult is a user error: the caller recovers by asking for an unlock or
// copying the dashboard, not by retrying. Clients match the "dashboard is
// locked" prefix, so keep it stable.
func lockedResult(lock dashboardLock) *mcp.CallToolResult {
	return utils.ToolErrorResult("dashboard is locked " + lockAuthor(lock) + ", so nothing was written. " + lockRecovery)
}

func lockAuthor(lock dashboardLock) string {
	createdBy := lock.CreatedBy
	if createdBy == "" {
		createdBy = "unknown"
	}
	return "(created_by: " + createdBy + ")"
}

const lockRecovery = "Ask its author or an org admin to unlock it with set_dashboard_lock, " +
	"or copy it with create_dashboard and edit the copy."

func forbiddenWriteResult(err error, builtIn bool) *mcp.CallToolResult {
	prefix := "not permitted to modify dashboard, so nothing was written"
	if builtIn {
		prefix = "dashboard is readonly and cannot be modified, so nothing was written; copy it with create_dashboard and edit the copy"
	}
	return utils.ToolErrorResult(fmt.Sprintf("%s: %v", prefix, err))
}
