package main

import (
	"context"
	"os"
	"slices"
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

// psSpecValidate runs the CEL rules of the generated ProjectSecret CRD on spec (and oldSpec for updates), the same
// way the API server does.
func psSpecValidate(t *testing.T, spec, oldSpec map[string]any) []string {
	t.Helper()
	b, err := os.ReadFile("config/crd/agentdev.dev_projectsecrets.yaml")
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
	obj := map[string]any{"apiVersion": "agentdev.dev/v1alpha1", "kind": "ProjectSecret", "metadata": map[string]any{"name": "npm"}, "spec": spec}
	var old any
	if oldSpec != nil {
		old = map[string]any{"apiVersion": "agentdev.dev/v1alpha1", "kind": "ProjectSecret", "metadata": map[string]any{"name": "npm"}, "spec": oldSpec}
	}
	var out []string
	// enum and pattern (structural schema), as the API server checks them before CEL
	scope, _ := spec["scope"].(string)
	if !slices.Contains(enumOf(s.Properties["spec"].Properties["scope"]), scope) {
		out = append(out, "scope not in enum")
	}
	errs, _ := cel.NewValidator(s, true, celconfig.PerCallLimit).Validate(context.Background(), field.NewPath("root"), s, obj, old, celconfig.RuntimeCELCostBudget)
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func enumOf(s schema.Structural) []string {
	var r []string
	for _, e := range s.ValueValidation.Enum {
		r = append(r, e.Object.(string))
	}
	return r
}

func brokerSpec(kv ...string) map[string]any {
	m := map[string]any{"mode": "broker", "forge": "gitea", "broker": map[string]any{"upstream": "https://npm.example.com"}}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// #643: a v1.3.0 object (scope project, spec.project) stays valid unchanged, and so does an update that leaves its
// fields alone; the new names are valid; exactly one of repo and project is set; agent rules are kept.
func TestProjectSecretCRDDeprecatedProject(t *testing.T) {
	v130 := brokerSpec("scope", "project", "project", "acme/app")
	if errs := psSpecValidate(t, v130, nil); len(errs) != 0 {
		t.Fatalf("v1.3.0 object refused: %v", errs)
	}
	upd := brokerSpec("scope", "project", "project", "acme/app", "description", "rotated")
	if errs := psSpecValidate(t, upd, v130); len(errs) != 0 {
		t.Fatalf("update of a v1.3.0 object refused: %v", errs)
	}
	v130agent := brokerSpec("scope", "agent", "agent", "alice", "project", "acme/app")
	if errs := psSpecValidate(t, v130agent, nil); len(errs) != 0 {
		t.Fatalf("v1.3.0 scope agent object refused: %v", errs)
	}
	for name, spec := range map[string]map[string]any{
		"repo":                brokerSpec("scope", "repo", "repo", "acme/app"),
		"agent with repo":     brokerSpec("scope", "agent", "agent", "alice", "repo", "acme/app"),
		"scope repo, project": brokerSpec("scope", "repo", "project", "acme/app"),
		"scope project, repo": brokerSpec("scope", "project", "repo", "acme/app"),
	} {
		if errs := psSpecValidate(t, spec, nil); len(errs) != 0 {
			t.Errorf("%s refused: %v", name, errs)
		}
	}
	for name, c := range map[string]struct {
		spec, old map[string]any
		want      string
	}{
		"both":                {brokerSpec("scope", "repo", "repo", "acme/app", "project", "acme/app"), nil, "exactly one"},
		"neither":             {brokerSpec("scope", "repo"), nil, "exactly one"},
		"agent no repo":       {brokerSpec("scope", "agent", "agent", "alice"), nil, "exactly one"},
		"repo with agent":     {brokerSpec("scope", "repo", "repo", "acme/app", "agent", "alice"), nil, "no spec.agent"},
		"project with agent":  {brokerSpec("scope", "project", "project", "acme/app", "agent", "alice"), nil, "no spec.agent"},
		"agent missing agent": {brokerSpec("scope", "agent", "repo", "acme/app"), nil, "needs spec.agent"},
		"project to repo":     {brokerSpec("scope", "project", "repo", "acme/app"), v130, "immutable"},
		"scope to repo":       {brokerSpec("scope", "repo", "project", "acme/app"), v130, "immutable"},
		"other scope":         {brokerSpec("scope", "user", "repo", "acme/app"), nil, "enum"},
	} {
		errs := strings.Join(psSpecValidate(t, c.spec, c.old), "; ")
		if !strings.Contains(errs, c.want) {
			t.Errorf("%s: want %q, got %q", name, c.want, errs)
		}
	}
}
