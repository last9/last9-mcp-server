package apm

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RangeStep is a range-query step in seconds. Callers also send Prometheus
// durations ("15m", "1d"), which are converted rather than rejected.
type RangeStep int64

var promDayWeekDuration = regexp.MustCompile(`^(\d+)([dw])$`)

func (s *RangeStep) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*s = 0
		return nil
	}
	if len(data) == 0 || data[0] != '"' {
		var seconds int64
		if err := json.Unmarshal(data, &seconds); err != nil {
			return fmt.Errorf("step must be whole seconds or a duration like \"15m\"; got %s", data)
		}
		*s = RangeStep(seconds)
		return nil
	}
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	seconds, err := parseRangeStep(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*s = RangeStep(seconds)
	return nil
}

func parseRangeStep(raw string) (int64, error) {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return seconds, nil
	}
	if m := promDayWeekDuration.FindStringSubmatch(raw); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		if m[2] == "w" {
			return n * 7 * 86400, nil
		}
		return n * 86400, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d%time.Second != 0 {
		return 0, fmt.Errorf("step must be whole seconds or a duration like \"60s\", \"15m\", \"1h\" or \"1d\"; got %q", raw)
	}
	return int64(d / time.Second), nil
}
