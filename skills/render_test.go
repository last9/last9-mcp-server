package skills

import (
	"regexp"
	"strings"
	"testing"
)

func TestRenderKeepsRequiredServicePlaceholder(t *testing.T) {
	for _, skill := range []string{"diagnose-error-rate", "investigate-latency-spike"} {
		t.Run(skill, func(t *testing.T) {
			path := skill + "/SKILL.md"
			contents, err := Files.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := Render(path, contents)
			if err != nil {
				t.Fatal(err)
			}
			body := string(rendered)
			if regexp.MustCompile(`service_name=[,)\s]`).MatchString(body) {
				t.Fatalf("rendered required service as empty:\n%s", body)
			}
			if !strings.Contains(body, "service_name=<service>") {
				t.Fatalf("rendered body omits required service placeholder:\n%s", body)
			}
			if !strings.Contains(body, "Pick env from profile.deployment.envs") {
				t.Fatalf("rendered body omits optional-env branch:\n%s", body)
			}
		})
	}
}
