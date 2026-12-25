package traces

import (
	"bytes"
	"encoding/json"
)

const maxJSONScanDepth = 512

func skipJSONWS(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(data []byte, i int) (end int, hasEscape bool, ok bool) {
	if i >= len(data) || data[i] != '"' {
		return 0, false, false
	}
	i++
	for i < len(data) {
		c := data[i]
		if c == '"' {
			return i + 1, hasEscape, true
		}
		if c < 0x20 {
			return 0, false, false
		}
		if c == '\\' {
			hasEscape = true
			i++
			if i >= len(data) {
				return 0, false, false
			}
			switch data[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= len(data) {
					return 0, false, false
				}
				for j := 1; j <= 4; j++ {
					if !isHexByte(data[i+j]) {
						return 0, false, false
					}
				}
				i += 5
			default:
				return 0, false, false
			}
			continue
		}
		i++
	}
	return 0, false, false
}

func scanJSONNumber(data []byte, i int) (end int, ok bool) {
	n := len(data)
	if i >= n {
		return 0, false
	}
	if data[i] == '-' {
		i++
		if i >= n {
			return 0, false
		}
	}
	if data[i] == '0' {
		i++
	} else if data[i] >= '1' && data[i] <= '9' {
		i++
		for i < n && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < n && data[i] == '.' {
		i++
		if i >= n || data[i] < '0' || data[i] > '9' {
			return 0, false
		}
		for i < n && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	if i < n && (data[i] == 'e' || data[i] == 'E') {
		i++
		if i < n && (data[i] == '+' || data[i] == '-') {
			i++
		}
		if i >= n || data[i] < '0' || data[i] > '9' {
			return 0, false
		}
		for i < n && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	return i, true
}

func scanJSONValue(data []byte, i, depth int) (end int, ok bool) {
	if depth > maxJSONScanDepth || i >= len(data) {
		return 0, false
	}
	switch data[i] {
	case '"':
		end, _, ok = scanJSONString(data, i)
		return end, ok
	case '{':
		i = skipJSONWS(data, i+1)
		if i >= len(data) {
			return 0, false
		}
		if data[i] == '}' {
			return i + 1, true
		}
		for {
			keyEnd, _, ok := scanJSONString(data, i)
			if !ok {
				return 0, false
			}
			i = skipJSONWS(data, keyEnd)
			if i >= len(data) || data[i] != ':' {
				return 0, false
			}
			i = skipJSONWS(data, i+1)
			valEnd, ok := scanJSONValue(data, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONWS(data, valEnd)
			if i >= len(data) {
				return 0, false
			}
			if data[i] == '}' {
				return i + 1, true
			}
			if data[i] != ',' {
				return 0, false
			}
			i = skipJSONWS(data, i+1)
		}
	case '[':
		i = skipJSONWS(data, i+1)
		if i >= len(data) {
			return 0, false
		}
		if data[i] == ']' {
			return i + 1, true
		}
		for {
			valEnd, ok := scanJSONValue(data, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONWS(data, valEnd)
			if i >= len(data) {
				return 0, false
			}
			if data[i] == ']' {
				return i + 1, true
			}
			if data[i] != ',' {
				return 0, false
			}
			i = skipJSONWS(data, i+1)
		}
	case 't':
		if bytes.HasPrefix(data[i:], []byte("true")) {
			return i + 4, true
		}
		return 0, false
	case 'f':
		if bytes.HasPrefix(data[i:], []byte("false")) {
			return i + 5, true
		}
		return 0, false
	case 'n':
		if bytes.HasPrefix(data[i:], []byte("null")) {
			return i + 4, true
		}
		return 0, false
	default:
		return scanJSONNumber(data, i)
	}
}

func decodeJSONStringToken(raw []byte, hasEscape bool) (string, bool) {
	if !hasEscape {
		return string(raw[1 : len(raw)-1]), true
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}
