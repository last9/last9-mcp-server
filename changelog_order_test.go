package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestPrioritizeChangelogScript(t *testing.T) {
	output, err := exec.Command("bash", "scripts/prioritize-changelog_test.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("prioritize changelog test: %v\n%s", err, output)
	}
}

func TestValidateAgentSkillsScript(t *testing.T) {
	output, err := exec.Command("bash", "scripts/validate-agent-skills_test.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("validate Agent Skills script test: %v\n%s", err, output)
	}
}

func TestPullRequestChecksChangelogOrder(t *testing.T) {
	workflow, err := os.ReadFile(".github/workflows/test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	content := string(workflow)
	if !strings.Contains(content, "PR_NUMBER: ${{ github.event.pull_request.number }}") ||
		!strings.Contains(content, `scripts/prioritize-changelog.sh "$PR_NUMBER"`) {
		t.Fatal("pull request workflow does not check changelog order via PR_NUMBER env var")
	}
}
