package utils

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	credentialTextPattern = regexp.MustCompile(
		`(?i)\b([[:alnum:]_.-]*(` + CredentialKeyAlternation + `|cookie)\b(?:\\?["'])?\s*[:=]\s*)((?:\\?["'])?)(?:(?:bearer|basic)\s+)?`,
	)
	bareAuthorizationPattern = regexp.MustCompile(`(?i)\b(?:bearer\s+[\p{L}\p{N}_.~+/-]{8,}={0,2}|basic\s+[A-Za-z0-9+/]{12,}={0,2})`)
)

// RedactCredentialText replaces credential values while retaining surrounding text.
func RedactCredentialText(value, replacement string) string {
	var redacted strings.Builder
	for offset := 0; offset < len(value); {
		match := credentialTextPattern.FindStringSubmatchIndex(value[offset:])
		if match == nil {
			redacted.WriteString(value[offset:])
			break
		}
		valueStart := offset + match[1]
		redacted.WriteString(value[offset : offset+match[0]])
		redacted.WriteString(value[offset+match[2] : offset+match[3]])
		redacted.WriteString(replacement)

		quote := byte(0)
		escapedDelimiter := false
		if match[6] >= 0 && match[7] > match[6] {
			delimiter := value[offset+match[6] : offset+match[7]]
			quote = delimiter[len(delimiter)-1]
			escapedDelimiter = len(delimiter) == 2
		}
		offset = credentialTextValueEnd(value, valueStart, quote, escapedDelimiter)
	}
	return bareAuthorizationPattern.ReplaceAllStringFunc(redacted.String(), func(match string) string {
		separator := strings.IndexFunc(match, unicode.IsSpace)
		if separator < 0 {
			return match
		}
		valueStart := separator
		for valueStart < len(match) && isASCIIWhitespace(match[valueStart]) {
			valueStart++
		}
		if strings.EqualFold(match[:separator], "basic") && !strings.ContainsAny(match[valueStart:], "0123456789=") {
			return match
		}
		return match[:valueStart] + replacement
	})
}

func credentialTextValueEnd(value string, start int, quote byte, escapedDelimiter bool) int {
	escaped := false
	for i := start; i < len(value); i++ {
		if quote != 0 {
			if value[i] == quote && escaped == escapedDelimiter {
				return i + 1
			}
			escaped = value[i] == '\\' && !escaped
			if value[i] != '\\' {
				escaped = false
			}
			continue
		}
		if strings.ContainsRune("\"',}]", rune(value[i])) || isASCIIWhitespace(value[i]) {
			return i
		}
	}
	return len(value)
}

func isASCIIWhitespace(value byte) bool {
	switch value {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	default:
		return false
	}
}
