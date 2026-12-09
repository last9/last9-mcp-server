package skills

import (
	"strings"
	"testing"
)

func TestBodyStripsCRLFFrontmatter(t *testing.T) {
	const path = "on-call-runbook/SKILL.md"
	want, err := Body(path)
	if err != nil {
		t.Fatal(err)
	}
	source, err := Files.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	readFile = func(string) ([]byte, error) {
		return []byte(strings.ReplaceAll(string(source), "\n", "\r\n")), nil
	}
	t.Cleanup(func() { readFile = Files.ReadFile })

	body, err := Body(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(body, "---\r\n") {
		t.Fatal("Body retained CRLF frontmatter")
	}
	if body != strings.ReplaceAll(want, "\n", "\r\n") {
		t.Fatal("Body changed CRLF workflow content")
	}
}
