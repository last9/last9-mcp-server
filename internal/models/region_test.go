package models

import (
	"strings"
	"testing"
)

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

func TestConfigResolveRegion(t *testing.T) {
	base := Config{
		Region:             "us-east-1",
		DatasourceName:     "us-ds",
		PrometheusReadURL:  "https://us.example/prom",
		PrometheusUsername: "us-user",
		PrometheusPassword: "us-pass",
		ClusterID:          "cluster-us",
		Datasources: []DatasourceInfo{
			{Region: "eu-west-1", Name: "eu-ds", ReadURL: "https://eu.example/prom", Username: "eu-user", Password: "eu-pass", ClusterID: "cluster-eu"},
			{Region: "ap-south-1", Name: "ap-ds-1", ClusterID: "cluster-ap-1"},
			{Region: "ap-south-1", Name: "ap-ds-2", ClusterID: "cluster-ap-2"},
		},
	}

	got, err := base.ResolveRegion("  ")
	if err != nil || got.Region != "us-east-1" || got.ClusterID != "cluster-us" {
		t.Fatalf("blank region: got (%q, %q, %v), want unchanged default", got.Region, got.ClusterID, err)
	}
	got, err = base.ResolveRegion(" us-east-1 ")
	if err != nil || got.Region != "us-east-1" || got.ClusterID != "cluster-us" {
		t.Fatalf("default region: got (%q, %q, %v), want unchanged default", got.Region, got.ClusterID, err)
	}
	got, err = base.ResolveRegion(" eu-west-1 ")
	if err != nil {
		t.Fatalf("eu-west-1: %v", err)
	}
	if got.Region != "eu-west-1" || got.DatasourceName != "eu-ds" || got.PrometheusReadURL != "https://eu.example/prom" || got.PrometheusUsername != "eu-user" || got.PrometheusPassword != "eu-pass" || got.ClusterID != "cluster-eu" {
		t.Fatalf("eu-west-1 resolved unexpected config: %+v", got)
	}
	if base.Region != "us-east-1" || base.ClusterID != "cluster-us" {
		t.Fatalf("ResolveRegion mutated original config: %+v", base)
	}
	if _, err := base.ResolveRegion("eu-central-1"); err == nil || !strings.Contains(err.Error(), "no datasource found") {
		t.Fatalf("missing region err = %v, want no datasource found", err)
	}
	if _, err := base.ResolveRegion("ap-south-1"); err == nil || !strings.Contains(err.Error(), "multiple datasources found") {
		t.Fatalf("ambiguous region err = %v, want multiple datasources found", err)
	}
}
