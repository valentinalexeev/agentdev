package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

// R139 (#54): Project.spec.guideAppend is trusted admin text in every agent's guide. No manifest or Ansible file may
// grant any access to projects (or a wildcard resource) except the operator's read-only rule. The scan does not depend
// on the YAML layout: every RBAC resource entry named projects or "*" counts, inline (resources: [...]) or as a block
// list item (- projects), and only the one allowed line may match. A new rule of any shape fails until reviewed here.
func TestNobodyWritesProjects(t *testing.T) {
	var files []string
	for _, g := range []string{"../../manifests/*", "../../infra/ansible/*.yml", "../../infra/ansible/templates/*",
		"../../infra/ansible/tasks/*", "../../infra/ansible/roles/*/*/*", "../../infra/ansible/roles/*/*/*/*"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 20 {
		t.Fatalf("too few files found: %d", len(files))
	}
	const allowed = "- {apiGroups: [agentdev.dev], resources: [projects], verbs: [get, list, watch]}"
	inline := regexp.MustCompile(`resources:\s*\[[^\]]*(\bprojects\b|["']?\*["']?)`)
	block := regexp.MustCompile(`^\s*-\s*["']?(projects|\*)["']?\s*(#.*)?$`)
	seen := 0
	for _, f := range files {
		if st, err := os.Stat(f); err != nil || st.IsDir() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !inline.MatchString(line) && !block.MatchString(line) {
				continue
			}
			if strings.TrimSpace(line) == allowed && strings.HasSuffix(f, "manifests/operator.yaml.tmpl") {
				seen++
				continue
			}
			t.Errorf("%s:%d: RBAC entry on projects or *: %s", f, i+1, strings.TrimSpace(line))
		}
	}
	if seen != 1 {
		t.Errorf("operator read-only projects rule found %d times, want 1", seen)
	}
	// the generated operator role: projects only in a get/list/watch rule
	b, err := os.ReadFile("config/rbac/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		Rules []struct {
			Resources []string `json:"resources"`
			Verbs     []string `json:"verbs"`
		} `json:"rules"`
	}
	if err := yaml.Unmarshal(b, &role); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			if res == "projects" || res == "*" {
				found = found || res == "projects"
				for _, v := range r.Verbs {
					if v != "get" && v != "list" && v != "watch" {
						t.Errorf("generated role grants %s on %s", v, res)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("operator role does not list projects")
	}
}

// #54: a Project name is a DNS label of at most 50 characters, as McpProject (CEL rule of the generated CRD).
func TestProjectNameCapped(t *testing.T) {
	b, err := os.ReadFile("config/crd/agentdev.dev_projects.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatal(err)
	}
	var internal apiextensions.JSONSchemaProps
	if err := apiextv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &internal, nil); err != nil {
		t.Fatal(err)
	}
	s, err := schema.NewStructural(&internal)
	if err != nil {
		t.Fatal(err)
	}
	for name, ok := range map[string]bool{"shop": true, strings.Repeat("a", 50): true, strings.Repeat("a", 51): false, "Shop": false} {
		obj := map[string]any{"apiVersion": "agentdev.dev/v1alpha1", "kind": "Project", "metadata": map[string]any{"name": name},
			"spec": map[string]any{"forge": "gitea", "repos": []any{"acme/web"}}}
		errs, _ := cel.NewValidator(s, true, celconfig.PerCallLimit).Validate(context.Background(), field.NewPath("root"), s, obj, nil, celconfig.RuntimeCELCostBudget)
		if (len(errs) == 0) != ok {
			t.Errorf("name %q: errors %v, want ok=%v", name, errs, ok)
		}
	}
}
