package exceptionfixer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Tool names exposed by the Exception Fixer MCP surface (ENG-3518).
const (
	ToolListCandidates     = "list_exception_fix_candidates"
	ToolInvestigateCase    = "investigate_exception_case"
	ToolPreviewFix         = "preview_exception_fix"
	ToolRequestPR          = "request_exception_fix_pr"
	ToolGetStatus          = "get_exception_fix_status"
	ToolCancelFix          = "cancel_exception_fix"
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
			Description: "List existing and recurring production exception fix candidates with frozen-window cursor pagination, impact ranking, readiness, and exclusion reasons. Read-only; zero GitHub writes.",
			ReadOnly:    true,
		},
		{
			Name:        ToolInvestigateCase,
			Description: "Fetch bounded redacted evidence, source mapping provenance, and allowed next actions for one exception case ID.",
			ReadOnly:    true,
		},
		{
			Name:        ToolPreviewFix,
			Description: "Return the immutable proposed patch, before/after regression test results, and approval hashes for a ready exception case.",
			ReadOnly:    true,
		},
		{
			Name:        ToolRequestPR,
			Description: "Request publication of an explicitly approved exception-fix proposal as a draft PR. Never self-approves; returns receipt or pending_reconciliation.",
			ReadOnly:    false,
		},
		{
			Name:        ToolGetStatus,
			Description: "Read lifecycle state (draft_open, ci_status, merged_awaiting_rollout, observing, recovered, recurring, inconclusive) for an exception case.",
			ReadOnly:    true,
		},
		{
			Name:        ToolCancelFix,
			Description: "Cancel an unpublished exception-fix proposal.",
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

func (c *Client) doJSON(ctx context.Context, method, path string, body any) (map[string]any, error) {
	if strings.TrimSpace(c.BaseURL) == "" || strings.TrimSpace(c.OrgSlug) == "" {
		return nil, fmt.Errorf("exceptionfixer client requires BaseURL and OrgSlug")
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/v4/organizations/" + url.PathEscape(c.OrgSlug) + path
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.AuthHeader != "" {
		req.Header.Set("Authorization", c.AuthHeader)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("last9 API %s %s returned %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	out := map[string]any{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("decode response: %w", err)
		}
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
	return c.doJSON(ctx, http.MethodPost, "/exceptions/fix-candidates", payload)
}

// GetCaseStatus reads one case scoped to the authenticated organization.
func (c *Client) GetCaseStatus(ctx context.Context, caseID string) (map[string]any, error) {
	if strings.TrimSpace(caseID) == "" {
		return nil, fmt.Errorf("case_id is required")
	}
	return c.doJSON(ctx, http.MethodGet, "/exceptions/cases/"+url.PathEscape(caseID), nil)
}

// CancelProposal cancels an unpublished proposal.
func (c *Client) CancelProposal(ctx context.Context, proposalID string) (map[string]any, error) {
	if strings.TrimSpace(proposalID) == "" {
		return nil, fmt.Errorf("proposal_id is required")
	}
	return c.doJSON(ctx, http.MethodPost, "/exceptions/proposals/"+url.PathEscape(proposalID)+"/cancel", nil)
}
