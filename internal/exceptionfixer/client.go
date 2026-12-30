package exceptionfixer

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/utils"
)

// Tool names exposed by the Exception Fixer MCP surface (ENG-3518).
const (
	ToolListCandidates  = "list_exception_fix_candidates"
	ToolInvestigateCase = "investigate_exception_case"
	ToolPreviewFix      = "preview_exception_fix"
	ToolRequestPR       = "request_exception_fix_pr"
	ToolGetStatus       = "get_exception_fix_status"
	ToolCancelFix       = "cancel_exception_fix"
)

// Client talks to the authenticated last9-api exception-fixer routes.
type Client struct {
	BaseURL    string
	OrgSlug    string
	AuthHeader string
	HTTPClient *http.Client
}

// ListCandidatesRequest maps to POST /v4/organizations/{org}/exceptions/fix-candidates.
type ListCandidatesRequest struct {
	ClusterID       string `json:"cluster_id"`
	From            int64  `json:"from"`
	To              int64  `json:"to"`
	PageSize        int    `json:"page_size,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
	IncludeExcluded bool   `json:"include_excluded"`
}

// ToolDescriptor describes one versioned MCP tool with explicit read-only semantics.
type ToolDescriptor struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	ReadOnly    bool   `json:"read_only"`
}

// Catalog returns all 6 versioned Exception Fixer MCP tools.
// Read-only callers must filter out tools with ReadOnly == false.
func Catalog() []ToolDescriptor {
	return []ToolDescriptor{
		{
			Name:        ToolListCandidates,
			Description: prompts.ListExceptionFixCandidatesDescription,
			ReadOnly:    true,
		},
		{
			Name:        ToolInvestigateCase,
			Description: prompts.InvestigateExceptionCaseDescription,
			ReadOnly:    true,
		},
		{
			Name:        ToolPreviewFix,
			Description: prompts.PreviewExceptionFixDescription,
			ReadOnly:    true,
		},
		{
			Name:        ToolRequestPR,
			Description: prompts.RequestExceptionFixPRDescription,
			ReadOnly:    false,
		},
		{
			Name:        ToolGetStatus,
			Description: prompts.GetExceptionFixStatusDescription,
			ReadOnly:    true,
		},
		{
			Name:        ToolCancelFix,
			Description: prompts.CancelExceptionFixDescription,
			ReadOnly:    false,
		},
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) bearerToken() string {
	token := strings.TrimSpace(c.AuthHeader)
	if len(token) >= len("bearer ") && strings.EqualFold(token[:len("bearer ")], "bearer ") {
		return strings.TrimSpace(token[len("bearer "):])
	}
	return token
}

func (c *Client) doJSON(ctx context.Context, req last9api.Request, op string) (map[string]any, error) {
	if strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.OrgSlug) == "" {
		return nil, fmt.Errorf("exceptionfixer client requires BaseURL and OrgSlug")
	}
	cfg := models.Config{
		APIBaseURL: strings.TrimRight(strings.TrimSpace(c.BaseURL), "/") + "/v4/organizations/" + url.PathEscape(strings.TrimSpace(c.OrgSlug)),
		TokenManager: &auth.TokenManager{
			AccessToken: c.bearerToken(),
			ExpiresAt:   utils.Now().Add(24 * time.Hour),
		},
	}
	out := map[string]any{}
	err := last9api.NewClient(c.httpClient(), cfg).Do(ctx, op, req, &out, last9api.WithMaxResponseBytes(4<<20))
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListCandidates calls the read-only discovery endpoint.
func (c *Client) ListCandidates(ctx context.Context, req ListCandidatesRequest) (map[string]any, error) {
	payload := map[string]any{
		"cluster_id":       req.ClusterID,
		"time_range":       map[string]int64{"from": req.From, "to": req.To},
		"page_size":        req.PageSize,
		"include_excluded": req.IncludeExcluded,
	}
	if req.Cursor != "" {
		payload["cursor"] = req.Cursor
	}
	return c.doJSON(ctx, last9api.Request{
		Method: http.MethodPost,
		Path:   "/exceptions/fix-candidates",
		Body:   payload,
	}, "list exception fix candidates")
}

// GetCaseStatus reads one case scoped to the authenticated organization.
func (c *Client) GetCaseStatus(ctx context.Context, caseID string) (map[string]any, error) {
	if strings.TrimSpace(caseID) == "" {
		return nil, fmt.Errorf("case_id is required")
	}
	return c.doJSON(ctx, last9api.Request{
		Method: http.MethodGet,
		Path:   "/exceptions/cases/" + url.PathEscape(caseID),
	}, "get exception fix status")
}

// CancelProposal cancels an unpublished proposal.
func (c *Client) CancelProposal(ctx context.Context, proposalID string) (map[string]any, error) {
	if strings.TrimSpace(proposalID) == "" {
		return nil, fmt.Errorf("proposal_id is required")
	}
	return c.doJSON(ctx, last9api.Request{
		Method: http.MethodPost,
		Path:   "/exceptions/proposals/" + url.PathEscape(proposalID) + "/cancel",
	}, "cancel exception fix proposal")
}
