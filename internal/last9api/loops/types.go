// Package loops calls org-scoped Loops routes on the Last9 API.
package loops

import "encoding/json"

// Status is the agent-facing enablement probe for Loops.
type Status struct {
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// Template summarizes a create-from-template option.
type Template struct {
	Slug           string   `json:"slug"`
	Name           string   `json:"name,omitempty"`
	Description    string   `json:"description,omitempty"`
	RequiredParams []string `json:"required_params,omitempty"`
	OptionalParams []string `json:"optional_params,omitempty"`
	Connectors     []string `json:"connectors,omitempty"`
	Capability     string   `json:"capability,omitempty"`
	Available      *bool    `json:"available,omitempty"`
	Reason         string   `json:"reason,omitempty"`
}

// LastRun is a compact run pointer on a loop summary.
type LastRun struct {
	ID        string `json:"id,omitempty"`
	Status    string `json:"status,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
}

// Summary is the list/get projection agents need before create or lifecycle tools.
type Summary struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Status     string   `json:"status,omitempty"`
	Enabled    bool     `json:"enabled"`
	ActionMode string   `json:"action_mode,omitempty"`
	LastRun    *LastRun `json:"last_run,omitempty"`
	Version    *int64   `json:"version,omitempty"`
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
