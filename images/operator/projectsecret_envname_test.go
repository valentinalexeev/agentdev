package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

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
		if errs := psSpecValidate(t, envSpec(n, "rotated"), v130); len(errs) != 0 {
			t.Errorf("%s: update of a v1.3.0 object refused: %v", n, errs)
		}
		if errs := strings.Join(psSpecValidate(t, v130, nil), "; "); !strings.Contains(errs, "reserved variable name") {
			t.Errorf("%s: new object not refused: %q", n, errs)
		}
		if errs := strings.Join(psSpecValidate(t, v130, envSpec("DB_PASSWORD", "")), "; "); !strings.Contains(errs, "reserved variable name") {
			t.Errorf("%s: rename to a reserved name not refused: %q", n, errs)
		}
	}
	if errs := psSpecValidate(t, envSpec("DB_PASSWORD", ""), nil); len(errs) != 0 {
		t.Errorf("allowed name refused: %v", errs)
	}
	if errs := psSpecValidate(t, envSpec("SENTRY_DSN", ""), envSpec("PYTHONPATH", "")); len(errs) != 0 {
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
	if n := reservedEvents(rec); n != 1 {
		t.Fatalf("want one ReservedEnvName event, got %d", n)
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
	if n := reservedEvents(rec); n != 0 {
		t.Errorf("%d ReservedEnvName events after rename", n)
	}
}

// reservedEvents drains rec and counts the ReservedEnvName Warnings (a v1.3.0 object also gets Deprecated, #643).
func reservedEvents(rec *record.FakeRecorder) int {
	n := 0
	for {
		select {
		case e := <-rec.Events:
			if strings.HasPrefix(e, corev1.EventTypeWarning+" ReservedEnvName ") {
				n++
			}
		default:
			return n
		}
	}
}
