package utils

import "testing"

func TestNormalizeLogIndexRejectsUnsupportedValues(t *testing.T) {
	if _, err := NormalizeLogIndex("physical:idx-123"); err == nil {
		t.Fatal("NormalizeLogIndex() expected an error for unsupported index format")
	}
}
