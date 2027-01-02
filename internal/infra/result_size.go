package infra

import (
	"encoding/json"
	"fmt"
)

// maxInfraResultBytes caps a rendered get_hosts or get_kubernetes_workloads
// result. limit bounds the row count, but label values (and the links built
// from them) are unbounded, so only the rendered size bounds model context.
const maxInfraResultBytes = 32 << 10

// infraRows is the row list of an infra tool result.
type infraRows[T any] struct {
	key    string // result field holding the rows; also the noun in the hint
	rows   []T
	narrow string // how to narrow the call when rows are omitted
}

// marshalInfraResult renders out with the rows and "returned" set to the rows
// kept. Past maxInfraResultBytes it keeps the longest prefix of whole rows that
// fits (at least one, so the top row is always reported) and adds
// omitted_for_size and a hint naming what was dropped.
func marshalInfraResult[T any](out map[string]any, r infraRows[T]) ([]byte, error) {
	out[r.key], out["returned"] = r.rows, len(r.rows)
	payload, err := json.Marshal(out)
	if err != nil || len(payload) <= maxInfraResultBytes {
		return payload, err
	}
	// Size the rest of the result at its largest: no count or hint can render
	// longer than with every row omitted.
	setOmitted(out, r, 0)
	base, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	size, keep := len(base), 0
	for _, row := range r.rows {
		b, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		if keep > 0 {
			size++ // comma
		}
		if size+len(b) > maxInfraResultBytes && keep > 0 {
			break
		}
		size += len(b)
		keep++
	}
	setOmitted(out, r, keep)
	return json.Marshal(out)
}

func setOmitted[T any](out map[string]any, r infraRows[T], keep int) {
	omitted := len(r.rows) - keep
	out[r.key], out["returned"], out["omitted_for_size"] = r.rows[:keep], keep, omitted
	out["hint"] = fmt.Sprintf("%d of %d %s omitted to fit the %d-byte result limit. %s",
		omitted, len(r.rows), r.key, maxInfraResultBytes, r.narrow)
}
