package dashboards

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"strconv"
	"strings"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultListDashboardsLimit = 100
	maxListDashboardsLimit     = 200
	// listDashboardsResponseBound is the response size agents work within.
	listDashboardsResponseBound = 32 * 1024
	// listEnvelopeReserve covers the wrapper object, total and next_cursor around the items.
	listEnvelopeReserve = 256
)

type ListDashboardsArgs struct {
	Name   string `json:"name,omitempty" jsonschema:"Name substring, case-insensitive"`
	Limit  *int   `json:"limit,omitempty" jsonschema:"Page size (1–200, default 100). 32 KB cap."`
	Cursor string `json:"cursor,omitempty" jsonschema:"Previous next_cursor with same name. Omit initially."`
}

type dashboardSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at"`
	CreatedBy string `json:"created_by,omitempty"`
	Locked    *bool  `json:"locked,omitempty"`
	URL       string `json:"url,omitempty"`
}

type dashboardSummaryWire struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at"`
	CreatedBy string `json:"created_by"`
	Readonly  *bool  `json:"readonly"`
}

func NewListDashboardsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListDashboardsArgs) (*mcp.CallToolResult, any, error) {
	dlBuilder := deeplink.NewBuilderForConfig(cfg)
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ListDashboardsArgs) (*mcp.CallToolResult, any, error) {
		limit, err := listDashboardsLimit(args.Limit)
		if err != nil {
			return nil, nil, err
		}
		name := strings.TrimSpace(args.Name)
		offset, err := decodeListCursor(args.Cursor, name)
		if err != nil {
			return nil, nil, err
		}

		u := cfg.APIBaseURL + constants.EndpointDashboards
		body, _, err := doJSONRequest(ctx, client, cfg, http.MethodGet, u, nil)
		if err != nil {
			return nil, nil, err
		}
		var all []dashboardSummaryWire
		if err := json.Unmarshal(body, &all); err != nil {
			return nil, nil, fmt.Errorf("decode dashboard list: %w", err)
		}
		page := encodePaginatedDashboards(filterDashboards(all, name), offset, limit, name, dlBuilder)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(page)}},
			Meta:    deeplink.ToMeta(dlBuilder.BuildDashboardsIndexLink()),
		}, nil, nil
	}
}

func listDashboardsLimit(limit *int) (int, error) {
	if limit == nil {
		return defaultListDashboardsLimit, nil
	}
	if *limit < 1 || *limit > maxListDashboardsLimit {
		return 0, fmt.Errorf("limit must be between 1 and %d, got %d", maxListDashboardsLimit, *limit)
	}
	return *limit, nil
}

func filterDashboards(all []dashboardSummaryWire, name string) []dashboardSummaryWire {
	if name == "" {
		return all
	}
	needle := strings.ToLower(name)
	var matched []dashboardSummaryWire
	for i := range all {
		if strings.Contains(strings.ToLower(all[i].Name), needle) {
			matched = append(matched, all[i])
		}
	}
	return matched
}

// effectiveListDashboardsBound clamps the page byte bound to LAST9_MCP_MAX_RESPONSE_BYTES when set.
func effectiveListDashboardsBound() int {
	raw := strings.TrimSpace(os.Getenv("LAST9_MCP_MAX_RESPONSE_BYTES"))
	if raw == "" {
		return listDashboardsResponseBound
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 || parsed >= listDashboardsResponseBound {
		return listDashboardsResponseBound
	}
	return parsed
}

// encodePaginatedDashboards always takes at least one dashboard so paging advances.
func encodePaginatedDashboards(matched []dashboardSummaryWire, offset, limit int, name string, dlBuilder *deeplink.Builder) []byte {
	bound := effectiveListDashboardsBound()
	var pageBuf bytes.Buffer
	pageBuf.Grow(min(bound, max(0, min(len(matched)-offset, limit))*256+64))
	pageBuf.WriteString(`{"dashboards":[`)
	var itemBuf bytes.Buffer
	enc := json.NewEncoder(&itemBuf)
	enc.SetEscapeHTML(false)

	size := listEnvelopeReserve
	end := min(offset, len(matched))
	count := 0
	for end < len(matched) && count < limit {
		w := matched[end]
		item := dashboardSummary{
			ID:        w.ID,
			Name:      w.Name,
			UpdatedAt: w.UpdatedAt,
			CreatedBy: w.CreatedBy,
			Locked:    w.Readonly,
		}
		if w.ID != "" {
			item.URL = dlBuilder.BuildDashboardLink(w.ID)
		}
		itemBuf.Reset()
		_ = enc.Encode(item)
		encoded := bytes.TrimSuffix(itemBuf.Bytes(), []byte("\n"))
		size += len(encoded) + 1
		if size >= bound && count > 0 {
			break
		}
		if count > 0 {
			pageBuf.WriteByte(',')
		}
		pageBuf.Write(encoded)
		count++
		end++
	}
	pageBuf.WriteString(`],"total":`)
	pageBuf.WriteString(strconv.Itoa(len(matched)))
	if end < len(matched) {
		pageBuf.WriteString(`,"next_cursor":"`)
		pageBuf.WriteString(encodeListCursor(end, name))
		pageBuf.WriteByte('"')
	}
	pageBuf.WriteByte('}')
	return pageBuf.Bytes()
}

var (
	errMalformedListCursor = errors.New("cursor is malformed: pass next_cursor from list_dashboards unchanged, or omit cursor to start from the first page")
	errForeignListCursor   = errors.New("cursor was issued for a different name filter: pass the name used on the page that returned it, or omit cursor to start from the first page")
)

// A cursor is bound to its name filter, since an offset into one filtered list is meaningless in another.
func encodeListCursor(offset int, name string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset) + ":" + nameFilterKey(name)))
}

func decodeListCursor(cursor, name string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, errMalformedListCursor
	}
	offsetText, key, ok := strings.Cut(string(raw), ":")
	offset, err := strconv.Atoi(offsetText)
	if !ok || err != nil || offset < 0 {
		return 0, errMalformedListCursor
	}
	if key != nameFilterKey(name) {
		return 0, errForeignListCursor
	}
	return offset, nil
}

func nameFilterKey(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(name)))
	return strconv.FormatUint(uint64(h.Sum32()), 36)
}
