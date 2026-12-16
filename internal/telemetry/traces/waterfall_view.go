package traces

import "encoding/json"

// Spans stay raw so attributes, events and links pass through to the app.
type TraceWaterfallView struct {
	TraceID                     string            `json:"trace_id"`
	Summary                     json.RawMessage   `json:"summary"`
	Spans                       []json.RawMessage `json:"spans"`
	SlowestSpans                []json.RawMessage `json:"slowest_spans"`
	LargestSelfTimeContributors []json.RawMessage `json:"largest_self_time_contributors"`
	Partial                     bool              `json:"partial"`
	Truncated                   bool              `json:"truncated"`
	Warnings                    []json.RawMessage `json:"warnings"`
	ReferenceURL                string            `json:"reference_url,omitempty"`
	Timezone                    string            `json:"timezone,omitempty"`
}

func NewTraceWaterfallView(body []byte, referenceURL, timezone string) (TraceWaterfallView, error) {
	var evidence struct {
		Request struct {
			TraceID string `json:"trace_id"`
		} `json:"request"`
		Evidence struct {
			Partial   bool              `json:"partial"`
			Truncated bool              `json:"truncated"`
			Warnings  []json.RawMessage `json:"warnings"`
		} `json:"evidence"`
		Data struct {
			Summary                     json.RawMessage   `json:"summary"`
			Spans                       []json.RawMessage `json:"spans"`
			SlowestSpans                []json.RawMessage `json:"slowest_spans"`
			LargestSelfTimeContributors []json.RawMessage `json:"largest_self_time_contributors"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &evidence); err != nil {
		return TraceWaterfallView{}, err
	}
	return TraceWaterfallView{
		TraceID:                     evidence.Request.TraceID,
		Summary:                     evidence.Data.Summary,
		Spans:                       orEmpty(evidence.Data.Spans),
		SlowestSpans:                orEmpty(evidence.Data.SlowestSpans),
		LargestSelfTimeContributors: orEmpty(evidence.Data.LargestSelfTimeContributors),
		Partial:                     evidence.Evidence.Partial,
		Truncated:                   evidence.Evidence.Truncated,
		Warnings:                    orEmpty(evidence.Evidence.Warnings),
		ReferenceURL:                referenceURL,
		Timezone:                    timezone,
	}, nil
}

// orEmpty keeps absent lists as [] so the app never sees null.
func orEmpty(items []json.RawMessage) []json.RawMessage {
	if items == nil {
		return []json.RawMessage{}
	}
	return items
}
