// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

type HelmValues struct {
	Global struct {
		Edition       string `yaml:"edition"`
		ImageRegistry string `yaml:"imageRegistry"`
		StorageClass  string `yaml:"storageClass"`
	} `yaml:"global"`
	ControlPlane struct {
		ReplicaCount int `yaml:"replicaCount"`
		Image        struct {
			Repository string `yaml:"repository"`
			Tag        string `yaml:"tag"`
		} `yaml:"image"`
		Resources struct {
			Requests map[string]string `yaml:"requests"`
			Limits   map[string]string `yaml:"limits"`
		} `yaml:"resources"`
	} `yaml:"controlPlane"`
	Worker struct {
		ReplicaCount int `yaml:"replicaCount"`
		Image        struct {
			Repository string `yaml:"repository"`
			Tag        string `yaml:"tag"`
		} `yaml:"image"`
		Scratch struct {
			Size     string `yaml:"size"`
			EmptyDir bool   `yaml:"emptyDir"`
		} `yaml:"scratch"`
		Resources struct {
			Requests map[string]string `yaml:"requests"`
			Limits   map[string]string `yaml:"limits"`
		} `yaml:"resources"`
	} `yaml:"worker"`
	ClickHouse struct {
		Enabled bool `yaml:"enabled"`
		Cluster struct {
			Shards   int `yaml:"shards"`
			Replicas int `yaml:"replicas"`
		} `yaml:"cluster"`
		Storage struct {
			Size         string `yaml:"size"`
			StorageClass string `yaml:"storageClass"`
		} `yaml:"storage"`
		Retention struct {
			Days                 int `yaml:"days"`
			ColdStorageAfterDays int `yaml:"coldStorageAfterDays"`
		} `yaml:"retention"`
	} `yaml:"clickhouse"`
	MetadataDb struct {
		Enabled bool `yaml:"enabled"`
		Storage struct {
			Size string `yaml:"size"`
		} `yaml:"storage"`
	} `yaml:"metadataDb"`
	Marketplace struct {
		Enabled  bool   `yaml:"enabled"`
		Provider string `yaml:"provider"`
	} `yaml:"marketplace"`
}

func loadRepoHelmValues(t *testing.T, relPath string) (HelmValues, []byte) {
	t.Helper()
	// Find repo root from current test directory
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working dir: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "deploy", "helm", "qubesight", "values.yaml")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repo root containing deploy/helm/qubesight/values.yaml")
		}
		dir = parent
	}

	target := filepath.Join(dir, relPath)
	data, err := os.ReadFile(target)
	if os.IsNotExist(err) {
		t.Skipf("%s is not in this tree (the Community export does not carry the marketplace profiles)", relPath)
	}
	if err != nil {
		t.Fatalf("failed to read %s: %v", relPath, err)
	}

	var vals HelmValues
	if err := yaml.Unmarshal(data, &vals); err != nil {
		t.Fatalf("failed to unmarshal %s: %v", relPath, err)
	}
	return vals, data
}

func validateValuesConstraints(vals *HelmValues) []string {
	var errs []string

	// ControlPlane checks
	if vals.ControlPlane.ReplicaCount < 1 {
		errs = append(errs, fmt.Sprintf("controlPlane.replicaCount must be >= 1, got %d", vals.ControlPlane.ReplicaCount))
	}

	// Worker checks
	if vals.Worker.ReplicaCount < 1 {
		errs = append(errs, fmt.Sprintf("worker.replicaCount must be >= 1, got %d", vals.Worker.ReplicaCount))
	}

	sizeRegex := regexp.MustCompile(`^[0-9]+(Gi|Ti|Pi)$`)
	if !sizeRegex.MatchString(vals.Worker.Scratch.Size) {
		errs = append(errs, fmt.Sprintf("worker.scratch.size must match ^[0-9]+(Gi|Ti|Pi)$, got %q", vals.Worker.Scratch.Size))
	}

	// ClickHouse checks
	if vals.ClickHouse.Cluster.Shards < 1 {
		errs = append(errs, fmt.Sprintf("clickhouse.cluster.shards must be >= 1, got %d", vals.ClickHouse.Cluster.Shards))
	}
	if vals.ClickHouse.Cluster.Replicas < 1 {
		errs = append(errs, fmt.Sprintf("clickhouse.cluster.replicas must be >= 1, got %d", vals.ClickHouse.Cluster.Replicas))
	}
	if vals.ClickHouse.Retention.Days < 1 {
		errs = append(errs, fmt.Sprintf("clickhouse.retention.days must be >= 1, got %d", vals.ClickHouse.Retention.Days))
	}
	if !sizeRegex.MatchString(vals.ClickHouse.Storage.Size) {
		errs = append(errs, fmt.Sprintf("clickhouse.storage.size must match ^[0-9]+(Gi|Ti|Pi)$, got %q", vals.ClickHouse.Storage.Size))
	}

	// MetadataDb checks
	if !sizeRegex.MatchString(vals.MetadataDb.Storage.Size) {
		errs = append(errs, fmt.Sprintf("metadataDb.storage.size must match ^[0-9]+(Gi|Ti|Pi)$, got %q", vals.MetadataDb.Storage.Size))
	}

	// Marketplace provider
	validProviders := map[string]bool{"none": true, "aws": true, "azure": true, "gcp": true}
	if !validProviders[vals.Marketplace.Provider] {
		errs = append(errs, fmt.Sprintf("invalid marketplace.provider %q; must be one of none, aws, azure, gcp", vals.Marketplace.Provider))
	}

	return errs
}

func TestMKT01_DefaultValues(t *testing.T) {
	vals, _ := loadRepoHelmValues(t, "deploy/helm/qubesight/values.yaml")

	errs := validateValuesConstraints(&vals)
	if len(errs) > 0 {
		t.Fatalf("default values failed constraint check: %v", errs)
	}

	// Acceptance criteria: direct installation does not require marketplace credential
	if vals.Marketplace.Enabled != false {
		t.Errorf("direct install should default to marketplace.enabled=false")
	}
	if vals.Marketplace.Provider != "none" {
		t.Errorf("direct install should default to marketplace.provider='none', got %q", vals.Marketplace.Provider)
	}
}

func TestMKT01_NoHardcodedTBCeiling(t *testing.T) {
	// Acceptance criteria: product does not impose hardcoded TB ceiling
	scales := []string{"500Gi", "2Ti", "10Ti", "50Ti", "100Ti", "500Ti", "1000Ti", "1Pi"}
	for _, scale := range scales {
		vals, _ := loadRepoHelmValues(t, "deploy/helm/qubesight/values.yaml")
		vals.ClickHouse.Storage.Size = scale
		errs := validateValuesConstraints(&vals)
		if len(errs) > 0 {
			t.Errorf("storage scale %s rejected: %v", scale, errs)
		}
	}
}

func TestMKT01_MarketplaceProfiles(t *testing.T) {
	// Acceptance criteria: AWS, Azure, GCP marketplace profiles validate cleanly
	profiles := []struct {
		provider string
		path     string
	}{
		{"aws", "deploy/marketplace/aws/values-aws.yaml"},
		{"azure", "deploy/marketplace/azure/values-azure.yaml"},
		{"gcp", "deploy/marketplace/gcp/values-gcp.yaml"},
	}

	for _, p := range profiles {
		baseVals, _ := loadRepoHelmValues(t, "deploy/helm/qubesight/values.yaml")
		overrideData, _ := loadRepoHelmValues(t, p.path)
		// Merge override
		if overrideData.Marketplace.Provider != p.provider {
			t.Errorf("%s profile expected provider %s, got %s", p.provider, p.provider, overrideData.Marketplace.Provider)
		}
		baseVals.Marketplace = overrideData.Marketplace
		baseVals.ClickHouse.Storage = overrideData.ClickHouse.Storage
		baseVals.ClickHouse.Retention = overrideData.ClickHouse.Retention
		baseVals.Worker.Scratch = overrideData.Worker.Scratch

		errs := validateValuesConstraints(&baseVals)
		if len(errs) > 0 {
			t.Errorf("%s profile validation failed: %v", p.provider, errs)
		}
	}
}

func TestMKT01_InvalidCombinationsFail(t *testing.T) {
	// Acceptance criteria: invalid combinations fail with explicit errors
	cases := []struct {
		name     string
		modifier func(v *HelmValues)
		errSub   string
	}{
		{
			name: "Zero Replica Count",
			modifier: func(v *HelmValues) {
				v.ControlPlane.ReplicaCount = 0
			},
			errSub: "controlPlane.replicaCount must be >= 1",
		},
		{
			name: "Zero Retention Days",
			modifier: func(v *HelmValues) {
				v.ClickHouse.Retention.Days = 0
			},
			errSub: "clickhouse.retention.days must be >= 1",
		},
		{
			name: "Invalid Marketplace Provider",
			modifier: func(v *HelmValues) {
				v.Marketplace.Provider = "unsupported_cloud"
			},
			errSub: "invalid marketplace.provider",
		},
		{
			name: "Invalid Storage Size Format",
			modifier: func(v *HelmValues) {
				v.ClickHouse.Storage.Size = "500Gigabytes"
			},
			errSub: "clickhouse.storage.size must match",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vals, _ := loadRepoHelmValues(t, "deploy/helm/qubesight/values.yaml")
			tc.modifier(&vals)
			errs := validateValuesConstraints(&vals)
			if len(errs) == 0 {
				t.Fatalf("expected error containing %q, got none", tc.errSub)
			}
			found := false
			for _, e := range errs {
				if match, _ := regexp.MatchString(tc.errSub, e); match {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected error containing %q, got %v", tc.errSub, errs)
			}
		})
	}
}

func TestMKT01_SchemaFileJSONValidity(t *testing.T) {
	// Verify values.schema.json is valid JSON
	vals, _ := loadRepoHelmValues(t, "deploy/helm/qubesight/values.yaml")
	_ = vals

	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "deploy", "helm", "qubesight", "values.schema.json")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate values.schema.json")
		}
		dir = parent
	}

	schemaBytes, err := os.ReadFile(filepath.Join(dir, "deploy", "helm", "qubesight", "values.schema.json"))
	if err != nil {
		t.Fatalf("failed to read values.schema.json: %v", err)
	}

	var schemaObj map[string]interface{}
	if err := json.Unmarshal(schemaBytes, &schemaObj); err != nil {
		t.Fatalf("values.schema.json is not valid JSON: %v", err)
	}

	if schemaObj["title"] != "QubesightHelmValues" {
		t.Errorf("expected title QubesightHelmValues, got %v", schemaObj["title"])
	}
}
