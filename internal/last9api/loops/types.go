// Package loops calls org-scoped Loops routes on the Last9 API.
package loops

import "encoding/json"

// Status is the agent-facing enablement and connector-readiness probe for Loops.
type Status struct {
	Enabled             bool              `json:"enabled"`
	Reason              string            `json:"reason,omitempty"`
	Message             string            `json:"message,omitempty"`
	ConnectedConnectors []string          `json:"connected_connectors,omitzero"`
	SlackChannelsCount  *int              `json:"slack_channels_count,omitempty"`
	GitHubReposCount    *int              `json:"github_repos_count,omitempty"`
	SampleSlackChannels []string          `json:"sample_slack_channels,omitempty"`
	SampleGitHubRepos   []string          `json:"sample_github_repos,omitempty"`
	ConnectURLs         map[string]string `json:"connect_urls,omitempty"`
	// ReadinessUnavailable names readiness fields whose lookup failed, so an
	// omitted field is never mistaken for "nothing connected".
	ReadinessUnavailable []string `json:"readiness_unavailable,omitempty"`
}

// Readiness captures best-effort connector onboarding state for get_loops_status.
// A failed lookup leaves its field nil and appends the field's JSON name to
// Unavailable; a successful empty lookup is a non-nil empty slice or zero.
type Readiness struct {
	ConnectedConnectors []string
	SlackChannelsCount  *int
	GitHubReposCount    *int
	SampleSlackChannels []string
	SampleGitHubRepos   []string
	Unavailable         []string
}

// TemplateParam describes a single template input parameter.
type TemplateParam struct {
	Name    string   `json:"name"`
	Type    string   `json:"type,omitempty"`
	Default string   `json:"default,omitempty"`
	Options []string `json:"options,omitempty"`
	Example string   `json:"example,omitempty"`
}

// Template summarizes a create-from-template option.
type Template struct {
	Slug           string          `json:"slug"`
	Name           string          `json:"name,omitempty"`
	Description    string          `json:"description,omitempty"`
	RequiredParams []TemplateParam `json:"required_params,omitempty"`
	OptionalParams []TemplateParam `json:"optional_params,omitempty"`
	Connectors     []string        `json:"connectors,omitempty"`
	Capability     string          `json:"capability,omitempty"`
	Available      *bool           `json:"available,omitempty"`
	Reason         string          `json:"reason,omitempty"`
}

// LastRun is a compact run pointer on a loop summary.
type LastRun struct {
	ID         string `json:"id,omitempty"`
	Status     string `json:"status,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	Throttled  bool   `json:"throttled,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
	SkipReason string `json:"skip_reason,omitempty"`
}

// RunbookInput declares one caller-supplied parameter for an opted-in runbook Loop.
type RunbookInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Type        string `json:"type,omitempty"`
}

// RunbookConfig describes opt-in MCP runbook exposure on a published Loop.
type RunbookConfig struct {
	Enabled      bool           `json:"enabled"`
	Slug         string         `json:"slug,omitempty"`
	Summary      string         `json:"summary,omitempty"`
	Inputs       []RunbookInput `json:"inputs,omitempty"`
	AllowLiveRun bool           `json:"allowLiveRun,omitempty"`
}

// Summary is the list/get projection agents need before create or lifecycle tools.
type Summary struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Status     string         `json:"status,omitempty"`
	Enabled    bool           `json:"enabled"`
	ActionMode string         `json:"action_mode,omitempty"`
	LastRun    *LastRun       `json:"last_run,omitempty"`
	Runbook    *RunbookConfig `json:"runbook,omitempty"`
	Version    *int64         `json:"version,omitempty"`
}

// IsRunbook reports whether the loop may be listed and invoked as a runbook:
// published, enabled, and opted in with runbook.enabled. Every runbook tool
// checks this one rule so a backend that skips its own filter cannot widen it.
func (s Summary) IsRunbook() bool {
	return s.Status == "published" && s.Enabled && s.Runbook != nil && s.Runbook.Enabled
}

// Throttle limits how often a loop runs for the same key within a window.
type Throttle struct {
	Key           string `json:"key"`
	WindowMinutes int    `json:"window_minutes"`
}

// Detail is get_loop output: summary plus graph gaps, never secret material.
type Detail struct {
	Summary
	Description string          `json:"description,omitempty"`
	Throttle    *Throttle       `json:"throttle,omitempty"`
	SetupGaps   []string        `json:"setup_gaps,omitempty"`
	Graph       json.RawMessage `json:"graph_summary,omitempty"`
}

// LoopSnapshot keeps the untouched wire graph alongside Detail for safe patching.
type LoopSnapshot struct {
	Detail   *Detail
	RawGraph json.RawMessage
}
