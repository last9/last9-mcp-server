package models

import "testing"

func TestConfigWithRegion(t *testing.T) {
	base := Config{Region: "us-east-1"}
	if got := base.WithRegion("eu-west-1").Region; got != "eu-west-1" {
		t.Fatalf("override region = %q, want eu-west-1", got)
	}
	if got := base.WithRegion("").Region; got != "us-east-1" {
		t.Fatalf("default region = %q, want us-east-1", got)
	}
	if base.Region != "us-east-1" {
		t.Fatalf("WithRegion mutated original config: %q", base.Region)
	}
}
