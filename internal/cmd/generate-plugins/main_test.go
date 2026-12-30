package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopySkillsPreservesExecutableScripts(t *testing.T) {
	out := t.TempDir()
	t.Chdir("../../..")
	if err := copySkills(out); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"last9-emit-telemetry/scripts/last9-emit-telemetry.sh",
		"last9-api/scripts/last9.py",
	} {
		info, err := os.Stat(filepath.Join(out, rel))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s mode = %v, want executable like its source", rel, info.Mode().Perm())
		}
	}
	info, err := os.Stat(filepath.Join(out, "last9-emit-telemetry", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 != 0 {
		t.Errorf("SKILL.md mode = %v, want non-executable", info.Mode().Perm())
	}
}
