package sessionsignals

import "time"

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

type detector struct {
	calls       []Call
	window, cap int
	emitted     map[string]bool
}

func newDetector(window, cap int) *detector {
	return &detector{window: window, cap: cap, emitted: map[string]bool{}}
}

func (d *detector) add(call Call) []Signal {
	for i := len(d.calls) - 1; i >= 0; i-- {
		if d.calls[i].ToolName == call.ToolName {
			call.ArgumentsDiffer = d.calls[i].ArgumentHash != call.ArgumentHash
			break
		}
	}
	d.calls = append(d.calls, call)
	if len(d.calls) > d.window {
		d.calls = append([]Call(nil), d.calls[len(d.calls)-d.window:]...)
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
	key := name + "\x00" + call.ToolName
	if name == "" || d.emitted[key] {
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
	for i := len(d.calls) - 2; i >= 0; i-- {
		if d.calls[i].ToolName == tool {
			return &d.calls[i]
		}
	}
	return nil
}
func (d *detector) countToolErrors(tool string) int {
	n := 0
	for _, c := range d.calls {
		if c.ToolName == tool && (c.Outcome == OutcomeToolError || c.Outcome == OutcomeSystemError) {
			n++
		}
	}
	return n
}
func (d *detector) changedConsecutiveEmpty(tool string) int {
	n, last := 0, ""
	for i := len(d.calls) - 1; i >= 0; i-- {
		c := d.calls[i]
		if c.ToolName != tool {
			continue
		}
		if c.Outcome != OutcomeEmpty || (last != "" && c.ArgumentHash == last) {
			break
		}
		n++
		last = c.ArgumentHash
	}
	return n
}
