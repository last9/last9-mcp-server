package skills

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
)

var scriptReference = regexp.MustCompile(`scripts/[A-Za-z0-9_.-]+`)

// TestReferencedScriptsShip fails when a skill tells the agent to run a script
// that is not bundled next to it.
func TestReferencedScriptsShip(t *testing.T) {
	err := fs.WalkDir(Files, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".md") {
			return err
		}
		data, err := Files.ReadFile(file)
		if err != nil {
			return err
		}
		skill := strings.SplitN(file, "/", 2)[0]
		for _, ref := range scriptReference.FindAllString(string(data), -1) {
			if _, err := fs.Stat(Files, path.Join(skill, ref)); err != nil {
				t.Errorf("%s references %s, which %s does not ship", file, ref, skill)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
