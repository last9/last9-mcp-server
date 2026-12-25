package utils

import "testing"

func TestNormalizeLogIndexRejectsUnsupportedValues(t *testing.T) {
	if _, err := NormalizeLogIndex("physical:idx-123"); err == nil {
		t.Fatal("NormalizeLogIndex() expected an error for unsupported index format")
	}
}

func TestNormalizeLogIndexTreatsDefaultAsOmitted(t *testing.T) {
	for index, want := range map[string]string{
		"physical_index:default":    "",
		" physical_index: default ": "",
		"physical_index:payments":   "physical_index:payments",
		"rehydration_index:default": "rehydration_index:default",
	} {
		if got, err := NormalizeLogIndex(index); err != nil || got != want {
			t.Errorf("NormalizeLogIndex(%q) = %q, %v; want %q", index, got, err, want)
		}
	}
}
