package sessionsignals

import (
	"crypto/sha256"
	"time"
)

const (
	OutcomeOK                  = "ok"
	OutcomeToolError           = "tool_error"
	OutcomeSystemError         = "system_error"
	OutcomeValidation          = "validation_rejected"
	OutcomeDeadline            = "deadline"
	OutcomeEmpty               = "empty"
	ErrorClassNone             = "none"
	ErrorClassTool             = "tool_error"
	ErrorClassSystem           = "system_error"
	ErrorClassValidation       = "validation"
	ErrorClassDeadline         = "deadline"
	ErrorClassUnknown          = "unknown"
	SignalRepeatedToolError    = "repeated_tool_error"
	SignalRetryAfterValidation = "retry_after_validation_error"
	SignalDeadlineExceeded     = "deadline_exceeded"
	SignalRepeatedEmptyResult  = "repeated_empty_result"
)

type Call struct {
	ToolName        string
	StartTime       time.Time
	Duration        time.Duration
	Outcome         string
	ErrorClass      string
	ArgumentHash    string
	argHash         [sha256.Size]byte
	hasArgHash      bool
	ArgumentsDiffer bool
	TraceID         string
}

type Signal struct {
	Signal     string
	ToolName   string
	Outcome    string
	ErrorClass string
	Count      int
	TraceIDs   []string
}

type signalKey struct {
	signal string
	tool   string
}

type detector struct {
	calls       []Call
	head        int
	window, cap int
	emitted     map[signalKey]bool
}

func newDetector(window, cap int) *detector {
	capacity := window
	if capacity < 0 {
		capacity = 0
	}
	return &detector{calls: make([]Call, 0, capacity), window: window, cap: cap, emitted: map[signalKey]bool{}}
}

func sameArgs(a, b Call) bool {
	if a.hasArgHash || b.hasArgHash {
		return a.hasArgHash && b.hasArgHash && a.argHash == b.argHash
	}
	return a.ArgumentHash == b.ArgumentHash
}

func (d *detector) latest(offset int) *Call {
	idx := d.head + len(d.calls) - 1 - offset
	if idx >= len(d.calls) {
		idx -= len(d.calls)
	}
	return &d.calls[idx]
}

func (d *detector) add(call Call) []Signal {
	for i := range len(d.calls) {
		if prev := d.latest(i); prev.ToolName == call.ToolName {
			call.ArgumentsDiffer = !sameArgs(*prev, call)
			break
		}
	}
	if d.window > 0 && len(d.calls) == d.window {
		d.calls[d.head] = call
		d.head++
		if d.head == d.window {
			d.head = 0
		}
	} else {
		d.calls = append(d.calls, call)
	}
	if len(d.emitted) >= d.cap {
		return nil
	}
	var name string
	count := 1
	switch call.Outcome {
	case OutcomeDeadline:
		name = SignalDeadlineExceeded
	case OutcomeOK, OutcomeEmpty:
		if previous := d.previousSameTool(call.ToolName); previous != nil && previous.Outcome == OutcomeValidation && call.ArgumentsDiffer {
			name = SignalRetryAfterValidation
			count = 2
		}
	}
	if name == "" && (call.Outcome == OutcomeToolError || call.Outcome == OutcomeSystemError) {
		count = d.countToolErrors(call.ToolName)
		if count >= 3 {
			name = SignalRepeatedToolError
		}
	}
	if name == "" && call.Outcome == OutcomeEmpty {
		count = d.changedConsecutiveEmpty(call.ToolName)
		if count >= 3 {
			name = SignalRepeatedEmptyResult
		}
	}
	if name == "" {
		return nil
	}
	key := signalKey{signal: name, tool: call.ToolName}
	if d.emitted[key] {
		return nil
	}
	d.emitted[key] = true
	traceIDs := []string{}
	if call.TraceID != "" {
		traceIDs = append(traceIDs, call.TraceID)
	}
	return []Signal{{Signal: name, ToolName: call.ToolName, Outcome: call.Outcome, ErrorClass: call.ErrorClass, Count: count, TraceIDs: traceIDs}}
}

func (d *detector) previousSameTool(tool string) *Call {
	for i := 1; i < len(d.calls); i++ {
		if c := d.latest(i); c.ToolName == tool {
			return c
		}
	}
	return nil
}
func (d *detector) countToolErrors(tool string) int {
	n := 0
	for i := range d.calls {
		c := d.calls[i]
		if c.ToolName == tool && (c.Outcome == OutcomeToolError || c.Outcome == OutcomeSystemError) {
			n++
		}
	}
	return n
}
func (d *detector) changedConsecutiveEmpty(tool string) int {
	n := 0
	var last Call
	hasLast := false
	for i := range len(d.calls) {
		c := d.latest(i)
		if c.ToolName != tool {
			continue
		}
		if c.Outcome != OutcomeEmpty || (hasLast && sameArgs(*c, last)) {
			break
		}
		n++
		last = *c
		hasLast = true
	}
	return n
}
