package skills

import (
	"embed"
	"fmt"
	"strings"
)

// Files contains every Agent Skill and its references.
//
//go:embed */SKILL.md */references/*.md */scripts/*
var Files embed.FS

var readFile = Files.ReadFile

// Body returns a skill document without its YAML frontmatter.
func Body(path string) (string, error) {
	data, err := readFile(path)
	if err != nil {
		return "", err
	}
	delimiter := "---\n"
	if strings.HasPrefix(string(data), "---\r\n") {
		delimiter = "---\r\n"
	} else if !strings.HasPrefix(string(data), delimiter) {
		return string(data), nil
	}
	parts := strings.SplitN(string(data), delimiter, 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("%s: unterminated frontmatter", path)
	}
	return parts[2], nil
}

// MustBody returns Body(path) and panics if an embedded source is invalid.
func MustBody(path string) string {
	body, err := Body(path)
	if err != nil {
		panic(err)
	}
	return body
}
