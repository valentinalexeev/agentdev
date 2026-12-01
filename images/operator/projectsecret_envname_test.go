package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/yaml"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

// envNameCEL runs the CEL rules of the generated ProjectSecret CRD on spec (and oldSpec for an update) the way the
// API server does (approach of TestProjectSecretCRDDeprecatedProject, #647).
func envNameCEL(t *testing.T, spec, oldSpec map[string]any) []string {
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
	wrap := func(sp map[string]any) map[string]any {
		return map[string]any{"apiVersion": "agentdev.dev/v1alpha1", "kind": "ProjectSecret", "metadata": map[string]any{"name": "db"}, "spec": sp}
	}
	var old any
	if oldSpec != nil {
		old = wrap(oldSpec)
	}
	errs, _ := cel.NewValidator(s, true, celconfig.PerCallLimit).Validate(context.Background(), field.NewPath("root"), s, wrap(spec), old, celconfig.RuntimeCELCostBudget)
	var out []string
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func envSpec(name, desc string) map[string]any {
	m := map[string]any{"scope": "project", "project": "acme/app", "forge": "gitea", "mode": "env",
		"env": map[string]any{"name": name, "riskAccepted": true}}
	if desc != "" {
		m["description"] = desc
	}
	return m
}

// v1.3.0's rule of spec.env.name (tag v1.3.0, projectsecret_types.go), for the names below.
var v130Reserved = regexp.MustCompile(`^(AGENTDEV|ANTHROPIC|CLAUDE|FORGE|GIT|GH|GITHUB|SSH|KUBE|KUBERNETES)_|^(PATH|HOME|HTTP_PROXY|HTTPS_PROXY|NO_PROXY|LD_PRELOAD|LD_LIBRARY_PATH|NODE_OPTIONS|BASH_ENV|ENV)$`)

// #652: names v1.3.0 accepted and 1.4.0 reserves (fdb0b26d and later). A stored v1.3.0 object keeps passing CEL on
// an update that leaves the name alone; a new object or a renamed one is refused.
func TestProjectSecretEnvNameV130Update(t *testing.T) {
	for _, n := range []string{"PYTHONPATH", "NODE_EXTRA_CA_CERTS", "JAVA_TOOL_OPTIONS", "OTEL_EXPORTER_OTLP_ENDPOINT", "SSL_CERT_FILE",
		"PROMPT_COMMAND", "REPO", "JOB_TIMEOUT", "MAX_TURNS", "LD_AUDIT"} {
		if v130Reserved.MatchString(n) {
			t.Fatalf("%s was already reserved in v1.3.0", n)
		}
		if !reservedEnvRe.MatchString(n) {
			t.Fatalf("%s is not reserved now", n)
		}
		v130 := envSpec(n, "")
		if errs := envNameCEL(t, envSpec(n, "rotated"), v130); len(errs) != 0 {
			t.Errorf("%s: update of a v1.3.0 object refused: %v", n, errs)
		}
		if errs := strings.Join(envNameCEL(t, v130, nil), "; "); !strings.Contains(errs, "reserved variable name") {
			t.Errorf("%s: new object not refused: %q", n, errs)
		}
		if errs := strings.Join(envNameCEL(t, v130, envSpec("DB_PASSWORD", "")), "; "); !strings.Contains(errs, "reserved variable name") {
			t.Errorf("%s: rename to a reserved name not refused: %q", n, errs)
		}
	}
	if errs := envNameCEL(t, envSpec("DB_PASSWORD", ""), nil); len(errs) != 0 {
		t.Errorf("allowed name refused: %v", errs)
	}
	if errs := envNameCEL(t, envSpec("SENTRY_DSN", ""), envSpec("PYTHONPATH", "")); len(errs) != 0 {
		t.Errorf("rename away from a reserved name refused: %v", errs)
	}
}

// The operator's copy of the rule is the CRD rule.
func TestOperatorReservedEnvMatchesCRD(t *testing.T) {
	b, err := os.ReadFile("api/v1alpha1/projectsecret_types.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`!self\.matches\('([^']*)'\)`).FindSubmatch(b)
	if m == nil || string(m[1]) != reservedEnvRe.String() {
		t.Fatalf("operator rule differs from the CRD rule")
	}
}

// #652: a stored mode-env secret with a now reserved name is not injected; the ProjectSecret gets EnvNameReserved
// (reason ReservedEnvName) and one Warning event per generation.
func TestProjectSecretReservedEnvName(t *testing.T) {
	a := &v1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "alice", Namespace: ns}, Spec: v1.AgentSpec{Repo: "o/r"}}
	mk := func(name, env string) v1.ProjectSecret {
		return v1.ProjectSecret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: v1.ProjectSecretSpec{Scope: "project", Project: "o/r", Mode: "env", Env: &v1.ProjectSecretEnv{Name: env, RiskAccepted: true}}}
	}
	got := secretEnv(a, []v1.ProjectSecret{mk("py", "PYTHONPATH"), mk("db", "DB_PASSWORD")}, nil)
	if len(got) != 1 || got[0].Name != "DB_PASSWORD" {
		t.Fatalf("env: %+v", got)
	}

	r, c, ps := psFixture()
	ps.Spec = mk("npm", "PYTHONPATH").Spec
	if err := c.Update(context.Background(), ps); err != nil {
		t.Fatal(err)
	}
	rec := record.NewFakeRecorder(10)
	r.Recorder = rec
	key := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "npm"}}
	for range 3 {
		if _, err := r.Reconcile(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	}
	var have v1.ProjectSecret
	if err := c.Get(context.Background(), key.NamespacedName, &have); err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(have.Status.Conditions, EnvNameReservedCondition)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != "ReservedEnvName" || !strings.Contains(cond.Message, "PYTHONPATH") {
		t.Fatalf("condition: %+v", cond)
	}
	if n := len(rec.Events); n != 1 {
		t.Fatalf("want one event, got %d", n)
	}
	if e := <-rec.Events; !strings.HasPrefix(e, corev1.EventTypeWarning+" ReservedEnvName ") {
		t.Errorf("event %q", e)
	}

	// renamed (new generation): condition False, no further event
	have.Spec.Env.Name, have.Generation = "PY_PATH", have.Generation+1
	if err := c.Update(context.Background(), &have); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), key.NamespacedName, &have); err != nil {
		t.Fatal(err)
	}
	if cond := meta.FindStatusCondition(have.Status.Conditions, EnvNameReservedCondition); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Errorf("after rename: %+v", cond)
	}
	if len(rec.Events) != 0 {
		t.Errorf("event after rename")
	}
}
