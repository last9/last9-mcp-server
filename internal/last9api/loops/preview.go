package loops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const (
	pathLoopsTest         = pathLoops + "/test"
	maxOutputPreviewRunes = 1000
	// maxOutputPreviewTotalBytes is shared by every step's output_preview, counted as
	// JSON-encoded bytes, so a long graph cannot grow the result past what a model can
	// read in one call.
	maxOutputPreviewTotalBytes = 16 << 10
	// maxPreviewResultBytes bounds the whole encoded result, since step metadata (node
	// ids, labels, errors, warnings) sits outside the output-preview budget.
	maxPreviewResultBytes = 32 << 10
	// maxRunFieldBytes bounds run_id and status, which cannot be truncated without
	// becoming wrong, so the result envelope always leaves room for steps.
	maxRunFieldBytes = 256
	truncationMarker = "…"
)

// PreviewLoopResponse is preview_loop output: a dry run, whether the shared
// output-preview budget cut any step's preview short, and how many trailing steps
// did not fit in the result.
type PreviewLoopResponse struct {
	RunLoopResponse
	OutputPreviewsTruncated bool `json:"output_previews_truncated,omitempty"`
	StepsOmitted            int  `json:"steps_omitted,omitempty"`
}

// PreviewLoopInput is the POST body for POST /loops/loops/test.
type PreviewLoopInput struct {
	TemplateSlug string         `json:"templateSlug,omitempty"`
	Inputs       map[string]any `json:"inputs,omitempty"`
	Graph        map[string]any `json:"graph,omitempty"`
	Event        map[string]any `json:"event,omitempty"`
	Name         string         `json:"name,omitempty"`
}

// PreviewLoop calls POST /loops/loops/test to dry-run a starter template or unsaved graph
// without persisting any draft loop or run rows.
func PreviewLoop(ctx context.Context, c *last9api.Client, in PreviewLoopInput) (*PreviewLoopResponse, error) {
	const op = "preview loop"
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPost, Path: pathLoopsTest, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	type wireStep struct {
		NodeID      string          `json:"nodeId"`
		NodeIDSnake string          `json:"node_id"`
		Label       string          `json:"label"`
		Status      string          `json:"status"`
		Error       *string         `json:"error"`
		Warning     string          `json:"warning"`
		Output      json.RawMessage `json:"output"`
	}
	var envelope struct {
		Run   json.RawMessage `json:"run"`
		Steps []wireStep      `json:"steps"`
	}
	_ = json.Unmarshal(raw, &envelope)
	inner := raw
	if len(envelope.Run) > 0 && string(envelope.Run) != "null" {
		inner = envelope.Run
	}
	var wire struct {
		ID          string     `json:"id"`
		RunID       string     `json:"run_id"`
		RunIDCamel  string     `json:"runId"`
		Status      string     `json:"status"`
		DryRun      *bool      `json:"dryRun"`
		DryRunSnake *bool      `json:"dry_run"`
		Steps       []wireStep `json:"steps"`
	}
	if json.Unmarshal(inner, &wire) != nil || (wire.RunID == "" && wire.RunIDCamel == "" && wire.ID == "") {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain a run id"))
	}
	steps := envelope.Steps
	if len(steps) == 0 {
		steps = wire.Steps
	}
	out := &PreviewLoopResponse{RunLoopResponse: RunLoopResponse{
		RunID:  wire.RunID,
		Status: wire.Status,
		DryRun: true,
		Steps:  make([]RunStep, 0, len(steps)),
	}}
	if out.RunID == "" {
		out.RunID = wire.RunIDCamel
	}
	if out.RunID == "" {
		out.RunID = wire.ID
	}
	if len(out.RunID) > maxRunFieldBytes || len(out.Status) > maxRunFieldBytes {
		return nil, utils.MarkUnusableWriteResponse(fmt.Errorf("%s: response run id or status is over %d bytes", op, maxRunFieldBytes))
	}
	// The preview contract is dry-run only: the API always affirms dryRun, so a false or
	// missing flag fails closed rather than relabelling an unconfirmed run as a preview.
	confirmed := (wire.DryRun != nil || wire.DryRunSnake != nil) &&
		(wire.DryRun == nil || *wire.DryRun) && (wire.DryRunSnake == nil || *wire.DryRunSnake)
	if !confirmed {
		return nil, fmt.Errorf("%s: the API did not confirm run %s was a dry run; its steps may have taken real actions, so check its runs before retrying", op, out.RunID)
	}
	budget := maxOutputPreviewTotalBytes
	for _, s := range steps {
		nodeID := s.NodeID
		if nodeID == "" {
			nodeID = s.NodeIDSnake
		}
		preview, size, cut := fitEncoded(compactOutputPreview(s.Output), budget)
		budget -= size
		out.OutputPreviewsTruncated = out.OutputPreviewsTruncated || cut
		step := RunStep{
			NodeID:        nodeID,
			Label:         s.Label,
			Status:        s.Status,
			Warning:       utils.SanitizeUpstreamBody(s.Warning),
			OutputPreview: preview,
		}
		if s.Error != nil {
			step.Error = utils.SanitizeUpstreamBody(*s.Error)
		}
		out.Steps = append(out.Steps, step)
	}
	if err := fitSteps(out, maxPreviewResultBytes); err != nil {
		return nil, utils.MarkUnusableWriteResponse(fmt.Errorf("%s: %w", op, err))
	}
	return out, nil
}

// fitSteps keeps the leading steps that fit in limit bytes of the whole encoded result
// and counts the rest in StepsOmitted, so no step is dropped silently. It errors when
// even the result without steps exceeds limit.
func fitSteps(out *PreviewLoopResponse, limit int) error {
	if full, _ := json.Marshal(out); len(full) <= limit {
		return nil
	}
	steps := out.Steps
	// Size the envelope with every step omitted, so the real count never needs more digits.
	out.Steps, out.StepsOmitted = []RunStep{}, len(steps)
	envelope, _ := json.Marshal(out)
	if len(envelope) > limit {
		return fmt.Errorf("result is %d bytes without any steps, over %d", len(envelope), limit)
	}
	used, kept := len(envelope), 0
	for _, s := range steps {
		b, _ := json.Marshal(s)
		size := len(b) + len(",")
		if used+size > limit {
			break
		}
		used += size
		kept++
	}
	out.Steps, out.StepsOmitted = steps[:kept], len(steps)-kept
	return nil
}

// compactOutputPreview redacts a step output and bounds it to maxOutputPreviewRunes,
// counting the truncation marker.
func compactOutputPreview(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	sanitized := redactOutput(raw)
	if utf8.RuneCountInString(sanitized) <= maxOutputPreviewRunes {
		return sanitized
	}
	runes := []rune(sanitized)
	return string(runes[:maxOutputPreviewRunes-1]) + truncationMarker
}

// maxRedactDepth bounds how many JSON layers held in strings redaction decodes. Deeper
// layers are replaced, since an undecoded layer can still hide an escaped secret.
const maxRedactDepth = 8

const redactedNestedJSON = "[redacted-nested-json]"

// redactOutput redacts a decoded step output, since JSON escapes (\/ or escaped letters)
// hide secrets from patterns run over raw text. A string output reads as text.
func redactOutput(raw json.RawMessage) string {
	return redactJSON(raw, 0)
}

// redactJSON redacts one JSON layer: the loops key policy, then redactText on every
// string and key, re-encoded without HTML escaping. A string reads as text at the top
// layer and stays a JSON string literal inside another string.
func redactJSON(raw json.RawMessage, depth int) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return utils.RedactUpstreamText(string(raw))
	}
	if s, ok := v.(string); ok && depth == 0 {
		return redactText(s, depth)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(redactStrings(redactValue(v), depth)) != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// redactText redacts a decoded string. One holding JSON (an object, array or string
// literal) is redacted as its own layer, since its escapes would survive one decode.
func redactText(s string, depth int) string {
	t := strings.TrimSpace(s)
	if t == "" || !strings.ContainsAny(t[:1], `{["`) || !json.Valid([]byte(t)) {
		return utils.RedactUpstreamText(s)
	}
	if depth >= maxRedactDepth {
		return redactedNestedJSON
	}
	return redactJSON(json.RawMessage(t), depth+1)
}

// redactStrings applies redactText to every string and object key in a decoded JSON value.
func redactStrings(v any, depth int) any {
	switch t := v.(type) {
	case string:
		return redactText(t, depth)
	case []any:
		for i, item := range t {
			t[i] = redactStrings(item, depth)
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[redactText(k, depth)] = redactStrings(item, depth)
		}
		return out
	}
	return v
}

// fitEncoded bounds s to budget JSON-encoded bytes (escaping can grow it several-fold),
// marker included, cutting on a rune boundary. It returns the kept text, its encoded
// size and whether s was cut; when even the marker does not fit, s is dropped.
func fitEncoded(s string, budget int) (string, int, bool) {
	keep, size := 0, 0
	for i, r := range s {
		n := encodedLen(string(r))
		if size+n > budget {
			break
		}
		keep, size = i+utf8.RuneLen(r), size+n
	}
	if keep == len(s) {
		return s, size, false
	}
	markerLen := encodedLen(truncationMarker)
	for keep > 0 && size+markerLen > budget {
		r, w := utf8.DecodeLastRuneInString(s[:keep])
		keep, size = keep-w, size-encodedLen(string(r))
	}
	if size+markerLen > budget {
		return "", 0, true
	}
	return s[:keep] + truncationMarker, size + markerLen, true
}

// encodedLen is the size of s inside a JSON string as encoding/json writes it.
func encodedLen(s string) int {
	b, _ := json.Marshal(s)
	return len(b) - len(`""`)
}
