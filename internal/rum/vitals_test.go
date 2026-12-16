package rum

import (
	"regexp"
	"testing"
)

func TestVitalHelpers(t *testing.T) {
	v, ok := vitalByKey("  LCP ")
	if !ok || v.key != "lcp" || v.unit != "ms" {
		t.Fatalf("vitalByKey = (%+v, %v)", v, ok)
	}
	if _, ok := vitalByKey("unknown"); ok {
		t.Fatal("expected unknown vital to fail")
	}
	if got := v.rate(2500); got != "good" {
		t.Fatalf("rate(2500) = %q, want good", got)
	}
	if got := v.rate(3000); got != "needs-improvement" {
		t.Fatalf("rate(3000) = %q, want needs-improvement", got)
	}
	if got := v.rate(4500); got != "poor" {
		t.Fatalf("rate(4500) = %q, want poor", got)
	}

	re := regexp.MustCompile(sampleValue)
	for _, valid := range []string{"0", "0.12", "2450.5", "99999", "1.2e-05", "1e-4"} {
		if !re.MatchString(valid) {
			t.Errorf("sampleValue rejected valid %q", valid)
		}
	}
	for _, invalid := range []string{"", "100000", "1e6", "-5", "abc"} {
		if re.MatchString(invalid) {
			t.Errorf("sampleValue accepted invalid %q", invalid)
		}
	}
}
