package suggest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/namematch"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxDidYouMeanSuggestions = 3
)

// DidYouMeanArgs are the input parameters for the did_you_mean tool.
type DidYouMeanArgs struct {
	Query           string `json:"query" jsonschema:"(Required) The misspelled or uncertain entity name to find suggestions for"`
	Type            string `json:"type,omitempty" jsonschema:"Optional entity type filter: service, environment, host, database, k8s_deployment, k8s_namespace, job, or log_attribute for log attribute names"`
	Service         string `json:"service,omitempty" jsonschema:"type log_attribute only: service whose log attributes to search, indexed and body-derived (default: the workspace's indexed attributes)"`
	LookbackMinutes int    `json:"lookback_minutes,omitempty" jsonschema:"type log_attribute only: minutes to look back from now (default: 15, minimum: 1)"`
	StartTimeISO    string `json:"start_time_iso,omitempty" jsonschema:"type log_attribute only: start time in RFC3339 (e.g. 2026-02-09T15:04:05Z); overrides lookback_minutes"`
	EndTimeISO      string `json:"end_time_iso,omitempty" jsonschema:"type log_attribute only: end time in RFC3339 (default: now)"`
}

type suggestionItem struct {
	Name  string  `json:"name"`
	Type  string  `json:"type"`
	Score float32 `json:"score"`
}

type suggestAPIResponse struct {
	Suggestions []suggestionItem `json:"suggestions"`
	Query       string           `json:"query"`
}

type suggestionSource struct {
	client *http.Client
	cfg    models.Config
}

// suggestRequest is the POST body sent to the API's /suggest endpoint.
type suggestRequest struct {
	Query    string `json:"q"`
	Type     string `json:"type,omitempty"`
	ReadURL  string `json:"read_url,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// NewDidYouMeanHandler returns the handler for the did_you_mean MCP tool.
func NewDidYouMeanHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, DidYouMeanArgs) (*mcp.CallToolResult, any, error) {
	source := suggestionSource{client: client, cfg: cfg}
	return func(ctx context.Context, req *mcp.CallToolRequest, args DidYouMeanArgs) (*mcp.CallToolResult, any, error) {
		query := strings.TrimSpace(args.Query)
		if query == "" {
			return nil, nil, fmt.Errorf("query parameter is required")
		}
		if err := checkLogAttributeScope(args); err != nil {
			return nil, nil, err
		}
		if cfg.TokenManager == nil {
			return nil, nil, fmt.Errorf("token manager is not configured")
		}
		if strings.TrimSpace(args.Type) == logAttributeType {
			args.Query = query
			result, err := suggestLogAttributes(ctx, client, cfg, args)
			return result, nil, err
		}

		suggestions, err := source.fetch(ctx, query, strings.TrimSpace(args.Type))
		if err != nil {
			return nil, nil, err
		}

		if len(suggestions) == 0 {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{
						Text: fmt.Sprintf("No suggestions found for %q. The entity may not exist in the catalog, or try a different spelling.", query),
					},
				},
			}, nil, nil
		}

		var sb strings.Builder
		fmt.Fprintf(&sb, "Did you mean one of these for %q?\n\n", query)
		for _, s := range suggestions[:min(len(suggestions), maxDidYouMeanSuggestions)] {
			fmt.Fprintf(&sb, "  - %s (%d%% match, type: %s)\n", s.Name, int(s.Score*100), s.Type)
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: sb.String(),
				},
			},
		}, nil, nil
	}
}

func NewServiceNameResolver(client *http.Client, cfg models.Config) func(context.Context, string) ([]string, error) {
	source := suggestionSource{client: client, cfg: cfg}
	return source.serviceNameCandidates
}

func (s suggestionSource) serviceNameCandidates(ctx context.Context, query string) ([]string, error) {
	if s.cfg.TokenManager == nil {
		return nil, fmt.Errorf("token manager is not configured")
	}
	items, err := s.fetch(ctx, strings.TrimSpace(query), "service")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		if !slices.Contains(names, item.Name) {
			names = append(names, item.Name)
		}
	}
	match := namematch.Resolve(query, names)
	if match.Kind != namematch.Ambiguous || len(match.Candidates) > maxDidYouMeanSuggestions {
		return nil, nil
	}
	return match.Candidates, nil
}

func (s suggestionSource) fetch(ctx context.Context, query, entityType string) ([]suggestionItem, error) {
	payload := suggestRequest{
		Query:    query,
		ReadURL:  s.cfg.PrometheusReadURL,
		Username: s.cfg.PrometheusUsername,
		Password: s.cfg.PrometheusPassword,
	}
	if entityType != "" {
		payload.Type = entityType
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	apiURL := fmt.Sprintf("%s%s", s.cfg.APIBaseURL, constants.EndpointSuggest)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	httpReq.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+s.cfg.TokenManager.GetAccessToken(ctx))

	resp, err := s.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch suggestions: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "suggest API")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var apiResp suggestAPIResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return rankSuggestions(query, apiResp.Suggestions), nil
}

// rankSuggestions scores a name made of the query's words in another order
// as a full match, since character similarity rates it no higher than
// unrelated names, then orders by score, shared words and name.
func rankSuggestions(query string, items []suggestionItem) []suggestionItem {
	queryWords := words(query)
	ranked := make([]suggestionItem, len(items))
	overlap := make(map[string]int, len(items))
	for i, s := range items {
		nameWords := words(s.Name)
		if len(queryWords) > 0 && slices.Equal(queryWords, nameWords) {
			s.Score = 1
		}
		overlap[s.Name] = sharedWords(queryWords, nameWords)
		ranked[i] = s
	}
	slices.SortStableFunc(ranked, func(a, b suggestionItem) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(overlap[b.Name], overlap[a.Name]),
			strings.Compare(a.Name, b.Name),
		)
	})
	return ranked
}

func words(name string) []string {
	w := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	slices.Sort(w)
	return w
}

func sharedWords(a, b []string) int {
	n := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch strings.Compare(a[i], b[j]) {
		case 0:
			n++
			i++
			j++
		case -1:
			i++
		default:
			j++
		}
	}
	return n
}
