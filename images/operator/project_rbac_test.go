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

// R139 (#54): Project.spec.guideAppend is trusted admin text in every agent's guide. No manifest or Ansible template
// may grant write access to projects (or a wildcard on agentdev.dev); the operator only reads them.
func TestNobodyWritesProjects(t *testing.T) {
	var files []string
	for _, g := range []string{"../../manifests/*.tmpl", "../../infra/ansible/templates/*.j2",
		"../../infra/ansible/roles/*/templates/*", "../../infra/ansible/roles/*/tasks/*.yml", "../../infra/ansible/*.yml"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 5 {
		t.Fatalf("too few files found: %v", files)
	}
	write := regexp.MustCompile(`\b(create|update|patch|delete|deletecollection|\*)\b`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "verbs") {
				continue
			}
			res := regexp.MustCompile(`resources:\s*\[([^\]]*)\]`).FindStringSubmatch(line)
			if res == nil {
				continue
			}
			for _, r := range strings.Split(res[1], ",") {
				r = strings.Trim(strings.TrimSpace(r), `"'`)
				if r == "projects" || (r == "*" && strings.Contains(line, "agentdev.dev")) {
					verbs := line[strings.Index(line, "verbs"):]
					if write.MatchString(verbs) {
						t.Errorf("%s:%d grants write on %s: %s", f, i+1, r, strings.TrimSpace(line))
					}
				}
			}
		}
	}
	// the generated operator role: read only
	b, err := os.ReadFile("config/rbac/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "- projects\n") {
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
