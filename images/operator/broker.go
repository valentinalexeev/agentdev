package main

// Credential broker wiring (#202, ADR 0003 D2 mode broker). The broker is the credproxy image with MODE=broker
// (Deployment credential-broker, manifests/credential-broker.yaml.tmpl). The operator keeps two things of it current:
//
//   - ConfigMap credential-broker-routes, key routes.json: for every ProjectSecret in mode broker its upstream, header,
//     scheme and the agents allowed to use it (scope agent: that agent; scope repo: every Agent whose spec.repo is
//     the secret's spec.repo). The broker re-reads it on every request.
//   - the projected volume "values" of the Deployment: one optional source per broker secret, ps-<name> key value as
//     file <name>. A new or removed secret changes the pod template (one restart of the broker); a rotated value
//     arrives in the mounted file without one.
//
// The operator never reads a ps-* Secret: it only names them.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;update,resourceNames=credential-broker-routes
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;update;patch,resourceNames=credential-broker

const (
	brokerName      = "credential-broker"
	brokerRoutesCM  = "credential-broker-routes"
	brokerRoutesKey = "routes.json"
	brokerValuesVol = "values"
)

type brokerRoute struct {
	Upstream string   `json:"upstream"`
	Header   string   `json:"header"`
	Scheme   string   `json:"scheme"`
	Agents   []string `json:"agents"`
}

// allowedAgents: the agents that may use a ProjectSecret, sorted.
func allowedAgents(ps *v1.ProjectSecret, agents []v1.Agent) []string {
	out := []string{}
	for i := range agents {
		if usableBy(ps, &agents[i]) {
			out = append(out, agents[i].Name)
		}
	}
	sort.Strings(out)
	return out
}

func orGitea(f string) string {
	if f == "" {
		return "gitea"
	}
	return f
}

// usableBy: the ProjectSecret applies to agent a. A repository is (forge, owner/name): acme/app on in-cluster Gitea,
// where anyone may create the org, is not acme/app on GitHub. Scope agent also needs the agent to still work on the
// repository recorded at creation, so an agent recreated under the same name for another repository does not
// inherit the secret (review of #272).
func usableBy(ps *v1.ProjectSecret, a *v1.Agent) bool {
	repo := psRepo(&ps.Spec)
	if repo == "" || repo != a.Spec.Repo || orGitea(ps.Spec.Forge) != orGitea(a.Spec.Forge) {
		return false
	}
	return psRepoScoped(&ps.Spec) || (ps.Spec.Scope == "agent" && ps.Spec.Agent == a.Name)
}

// psRepo is the effective repository: spec.repo, else the deprecated spec.project (v1.3.0; #643, removal #648).
func psRepo(s *v1.ProjectSecretSpec) string {
	if s.Repo != "" {
		return s.Repo
	}
	return s.Project
}

// psRepoScoped: scope repo, or the deprecated scope project, which behaves exactly the same (#643).
func psRepoScoped(s *v1.ProjectSecretSpec) bool { return s.Scope == "repo" || s.Scope == "project" }

// psDeprecated names the deprecated names a ProjectSecret uses (spec.project, scope project), "" when none.
func psDeprecated(s *v1.ProjectSecretSpec) string {
	var d []string
	if s.Project != "" {
		d = append(d, "spec.project")
	}
	if s.Scope == "project" {
		d = append(d, "scope project")
	}
	return strings.Join(d, " and ")
}

// brokerRoutes renders routes.json and the value sources for all broker secrets.
func brokerRoutes(secrets []v1.ProjectSecret, agents []v1.Agent) (string, []corev1.VolumeProjection) {
	routes := map[string]brokerRoute{}
	var names []string
	for i := range secrets {
		ps := &secrets[i]
		if ps.Spec.Mode != "broker" || ps.Spec.Broker == nil || !ps.DeletionTimestamp.IsZero() {
			continue
		}
		h, s := ps.Spec.Broker.Header, ps.Spec.Broker.Scheme
		if h == "" {
			h = "Authorization"
		}
		if s == "" {
			s = "bearer"
		}
		routes[ps.Name] = brokerRoute{Upstream: ps.Spec.Broker.Upstream, Header: h, Scheme: s, Agents: allowedAgents(ps, agents)}
		names = append(names, ps.Name)
	}
	sort.Strings(names)
	src := []corev1.VolumeProjection{}
	for _, n := range names {
		src = append(src, corev1.VolumeProjection{Secret: &corev1.SecretProjection{
			LocalObjectReference: corev1.LocalObjectReference{Name: ProjectSecretPrefix + n}, Optional: ptr.To(true),
			Items: []corev1.KeyToPath{{Key: ProjectSecretKey, Path: n}}}})
	}
	b, _ := json.Marshal(routes) // map keys are sorted: same input, same text
	return string(b), src
}

// BrokerSync is a manager.Runnable that keeps the broker's routes and value volume current.
type BrokerSync struct {
	Client client.Client
	// Direct reads the ConfigMap and the Deployment uncached: the Role grants get on these names only, not list/watch
	Direct client.Reader
	NS     string
	Every  time.Duration
}

func (s *BrokerSync) Start(ctx context.Context) error {
	t := time.NewTicker(s.Every)
	defer t.Stop()
	for {
		if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
			log.FromContext(ctx).Error(err, "credential broker sync")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (s *BrokerSync) Sync(ctx context.Context) error {
	var pl v1.ProjectSecretList
	if err := s.Client.List(ctx, &pl, client.InNamespace(s.NS)); err != nil {
		return err
	}
	var al v1.AgentList
	if err := s.Client.List(ctx, &al, client.InNamespace(s.NS)); err != nil {
		return err
	}
	routes, sources := brokerRoutes(pl.Items, al.Items)

	var cm corev1.ConfigMap
	err := s.Direct.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: brokerRoutesCM}, &cm)
	switch {
	case apierrors.IsNotFound(err):
		cm = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: brokerRoutesCM, Namespace: s.NS,
			Labels: map[string]string{"app.kubernetes.io/part-of": "agentdev"}}, Data: map[string]string{brokerRoutesKey: routes}}
		if err := s.Client.Create(ctx, &cm); err != nil {
			return err
		}
	case err != nil:
		return err
	case cm.Data[brokerRoutesKey] != routes:
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[brokerRoutesKey] = routes
		if err := s.Client.Update(ctx, &cm); err != nil {
			return err
		}
	}

	var dep appsv1.Deployment
	if err := s.Direct.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: brokerName}, &dep); err != nil {
		return client.IgnoreNotFound(err) // broker not deployed: routes only
	}
	vols := dep.Spec.Template.Spec.Volumes
	for i := range vols {
		if vols[i].Name != brokerValuesVol || vols[i].Projected == nil {
			continue
		}
		if equality.Semantic.DeepEqual(vols[i].Projected.Sources, sources) ||
			(len(vols[i].Projected.Sources) == 0 && len(sources) == 0) {
			return nil
		}
		vols[i].Projected.Sources = sources
		log.FromContext(ctx).Info("credential broker secrets changed", "count", len(sources))
		return s.Client.Update(ctx, &dep)
	}
	return nil
}

// brokerEnv: the agent container calls the broker with a projected token of its own service account (audience
// credential-broker, 10 minutes, renewed by the kubelet), read from AGENTDEV_BROKER_TOKEN_FILE on each call. No key:
// the broker checks the token with TokenReview (#202, R128). Nothing without a broker URL.
func (r *AgentReconciler) brokerEnv(string) []corev1.EnvVar {
	if r.D.BrokerURL == "" {
		return nil
	}
	return []corev1.EnvVar{{Name: "AGENTDEV_BROKER_URL", Value: r.D.BrokerURL},
		{Name: "AGENTDEV_BROKER_TOKEN_FILE", Value: BrokerTokenDir + "/token"}}
}

const (
	brokerTokenVolume   = "broker-token"
	BrokerTokenDir      = "/var/run/secrets/agentdev/broker"
	brokerTokenAudience = "credential-broker"
)

// brokerTokenVolumes: the projected token for the broker, only with a broker URL; only the agent container mounts it.
func (r *AgentReconciler) brokerTokenVolumes() []corev1.Volume {
	if r.D.BrokerURL == "" {
		return nil
	}
	return []corev1.Volume{{Name: brokerTokenVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: ptr.To[int32](0o444),
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: brokerTokenAudience, ExpirationSeconds: ptr.To[int64](proxyTokenSeconds), Path: "token"}}}}}}}
}

func (r *AgentReconciler) brokerTokenMounts() []corev1.VolumeMount {
	if r.D.BrokerURL == "" {
		return nil
	}
	return []corev1.VolumeMount{{Name: brokerTokenVolume, MountPath: BrokerTokenDir, ReadOnly: true}}
}

// reservedEnvRe is the CRD rule of spec.env.name (TestOperatorReservedEnvMatchesCRD). Since #652 the CRD accepts an
// unchanged name on update even when it became reserved after v1.3.0 (the list grew); such a secret is never injected
// (reservedEnvName), the ProjectSecret gets the condition EnvNameReserved and the admin must rename it.
var reservedEnvRe = regexp.MustCompile(`^((AGENTDEV|ANTHROPIC|CLAUDE|FORGE|GIT|GH|GITHUB|SSH|KUBE|KUBERNETES|OTEL|EGRESS|AGENT|DIAG|INFRA|MERGE|LD|DYLD|NPM_CONFIG|PIP|SSL|CURL|REQUESTS|JAVA|JDK|NODE|PYTHON|PERL|RUBY|BUNDLE|GEM)_[A-Z0-9_]*|PATH|HOME|SHELL|USER|TMPDIR|ENV|BASH_ENV|PROMPT_COMMAND|PS[0-4]|IFS|CDPATH|EDITOR|VISUAL|PAGER|GNUPGHOME|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|PYTHONSTARTUP|PYTHONPATH|PYTHONHOME|PERL5OPT|PERL5LIB|RUBYOPT|RUBYLIB|REPO|REVIEWER|READY_ISSUE|POLL_SECONDS|IDLE_SECONDS|MAX_CONCURRENT|SCALE_TO_ZERO|ROUTER_URL|BOTBOARD_URL|APPROVALS|APPROVALS_URL|APPROVAL_TIMEOUT_MINUTES|WAKE_FILE|SELF_URL|MIRROR_DIR|USAGE_REPORTS|WAKE_TOKEN|REGISTER_TOKEN|REDACT_DIR|JOB_TIMEOUT|MAX_BUDGET_USD|MAX_TURNS)$`)

// reservedEnvName: ps is in mode env and names a reserved variable (only possible for objects stored before 1.4.0).
func reservedEnvName(ps *v1.ProjectSecret) bool {
	return ps.Spec.Mode == "env" && ps.Spec.Env != nil && reservedEnvRe.MatchString(ps.Spec.Env.Name)
}

// secretEnv: ProjectSecrets in mode env for this agent become variables of the agent container (explicit opt-in,
// riskAccepted, ADR 0003 D2). Optional: a value not synced yet never blocks the pod. Sorted by variable name; when two
// secrets name the same variable the first by name wins and the other is left out. Names in taken (the variables
// agentdev renders itself) and reserved names (#652) are always left out, whatever the CRD rule lets through; shadowedSecrets reports them.
func secretEnv(a *v1.Agent, secrets []v1.ProjectSecret, taken map[string]bool) []corev1.EnvVar {
	sorted := append([]v1.ProjectSecret(nil), secrets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	seen := map[string]bool{}
	var out []corev1.EnvVar
	for i := range sorted {
		ps := &sorted[i]
		if ps.Spec.Mode != "env" || ps.Spec.Env == nil || !ps.Spec.Env.RiskAccepted || !usableBy(ps, a) || seen[ps.Spec.Env.Name] || reservedEnvName(ps) ||
			taken[ps.Spec.Env.Name] || taken[strings.ToLower(ps.Spec.Env.Name)] {
			continue
		}
		seen[ps.Spec.Env.Name] = true
		out = append(out, corev1.EnvVar{Name: ps.Spec.Env.Name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: ProjectSecretPrefix + ps.Name}, Key: ProjectSecretKey, Optional: ptr.To(true)}}})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func envNames(env []corev1.EnvVar) map[string]bool {
	m := make(map[string]bool, len(env))
	for _, e := range env {
		m[e.Name] = true
	}
	return m
}

// shadowedSecrets: the mode-env secrets of agent a that name a variable agentdev sets itself on the rendered
// container c, so secretEnv left them out.
func shadowedSecrets(a *v1.Agent, secrets []v1.ProjectSecret, c *corev1.Container) []v1.ProjectSecret {
	var out []v1.ProjectSecret
	for _, ps := range secrets {
		if ps.Spec.Mode != "env" || ps.Spec.Env == nil || !usableBy(&ps, a) {
			continue
		}
		for _, e := range c.Env {
			if strings.EqualFold(e.Name, ps.Spec.Env.Name) && (e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil ||
				!strings.HasPrefix(e.ValueFrom.SecretKeyRef.Name, ProjectSecretPrefix)) {
				out = append(out, ps)
				break
			}
		}
	}
	return out
}

// reportShadowed records one SecurityEvent per ProjectSecret that tried to override a platform variable (high: only
// a repository admin can create one, and the CRD rule should have refused it).
func (r *AgentReconciler) reportShadowed(ctx context.Context, a *v1.Agent, secrets []v1.ProjectSecret, c *corev1.Container) {
	for _, ps := range shadowedSecrets(a, secrets, c) {
		h := sha256.Sum256([]byte("secret-env-reserved\x00" + string(a.UID) + "\x00" + string(ps.UID) + "\x00" + ps.Spec.Env.Name))
		spec := v1.SecurityEventSpec{Schema: v1.SchemaV1, Source: "operator", Rule: "secret-env-reserved", Severity: "high",
			Agent: a.Name, Action: "ProjectSecret " + ps.Name + " names " + ps.Spec.Env.Name + ", a variable agentdev sets: left out",
			Time: metav1.Now(), Pod: "agent-" + a.Name + "-0", Container: "agent", Hash: hex.EncodeToString(h[:])}
		ev := &v1.SecurityEvent{ObjectMeta: metav1.ObjectMeta{Name: eventName(spec), Namespace: a.Namespace,
			Labels: map[string]string{"agent": a.Name, "agentdev/severity": spec.Severity, "agentdev/source": spec.Source}}, Spec: spec}
		if err := r.Create(ctx, ev); err != nil && !apierrors.IsAlreadyExists(err) {
			log.FromContext(ctx).Error(err, "security event not recorded", "rule", spec.Rule, "projectsecret", ps.Name)
		}
	}
}

// secretsFor lists the ProjectSecrets that apply to agent a; none when the store is off.
func (r *AgentReconciler) secretsFor(ctx context.Context, a *v1.Agent) ([]v1.ProjectSecret, error) {
	if !r.D.Secrets {
		return nil, nil
	}
	var l v1.ProjectSecretList
	if err := r.List(ctx, &l, client.InNamespace(a.Namespace)); err != nil {
		return nil, err
	}
	var out []v1.ProjectSecret
	for _, ps := range l.Items {
		if usableBy(&ps, a) && ps.DeletionTimestamp.IsZero() {
			out = append(out, ps)
		}
	}
	return out, nil
}

// agentsOfSecret: the Agents a ProjectSecret applies to.
func (r *AgentReconciler) agentsOfSecret(ctx context.Context, o client.Object) []ctrlreconcile.Request {
	ps, ok := o.(*v1.ProjectSecret)
	if !ok {
		return nil
	}
	var l v1.AgentList
	if err := r.List(ctx, &l, client.InNamespace(ps.Namespace)); err != nil {
		log.FromContext(ctx).Error(err, "cannot list agents for a ProjectSecret change", "projectsecret", ps.Name)
		return nil
	}
	var out []ctrlreconcile.Request
	for i := range l.Items {
		if usableBy(ps, &l.Items[i]) {
			out = append(out, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: l.Items[i].Namespace, Name: l.Items[i].Name}})
		}
	}
	return out
}

// secretsGuide tells the agent which broker secrets it may use and how (harness guide, #206). Names and upstream hosts
// only, never a value; at most guideMaxExecs lines.
func (r *AgentReconciler) secretsGuide(ctx context.Context, a *v1.Agent) string {
	if r.D.BrokerURL == "" || !r.D.Secrets {
		return ""
	}
	l := v1.ProjectSecretList{}
	if err := r.List(ctx, &l, client.InNamespace(a.Namespace)); err != nil {
		return ""
	}
	var lines []string
	for i := range l.Items {
		ps := &l.Items[i]
		if ps.Spec.Mode != "broker" || ps.Spec.Broker == nil || !usableBy(ps, a) || !guideWordRe.MatchString(ps.Name) {
			continue
		}
		u, err := url.Parse(ps.Spec.Broker.Upstream)
		if err != nil || !guideHostRe.MatchString(u.Hostname()) {
			continue
		}
		lines = append(lines, fmt.Sprintf("  - %s: %s/s/%s/ in place of https://%s%s", ps.Name, r.D.BrokerURL, ps.Name, u.Host, u.EscapedPath()))
	}
	if len(lines) == 0 {
		return ""
	}
	sort.Strings(lines)
	if len(lines) > guideMaxExecs {
		lines = lines[:guideMaxExecs]
	}
	return "- Credentials: use these base URLs; the broker adds the credential. Authenticate with the token in the file " +
		"$AGENTDEV_BROKER_TOKEN_FILE, read it again for each call (Bearer token, or the password of basic auth). You never see the credential itself:\n" + strings.Join(lines, "\n") + "\n"
}

// redactDir: where the forge sidecar finds the mode-env values it removes from approval text (#202).
const redactDir = "/var/run/agentdev/redact"

// redactSources: one optional projected source per mode-env ProjectSecret of the agent, same order as secretEnv.
func redactSources(a *v1.Agent, secrets []v1.ProjectSecret) []corev1.VolumeProjection {
	var out []corev1.VolumeProjection
	for _, e := range secretEnv(a, secrets, nil) { // every mode-env value, also a shadowed one: redacting more is safe
		ref := e.ValueFrom.SecretKeyRef
		out = append(out, corev1.VolumeProjection{Secret: &corev1.SecretProjection{LocalObjectReference: ref.LocalObjectReference,
			Optional: ptr.To(true), Items: []corev1.KeyToPath{{Key: ProjectSecretKey, Path: ref.Name}}}})
	}
	return out
}

// npmrcKey: the key of agentdev-guides with the agent's npm config (#248). Agent names have no dots.
func npmrcKey(agent string) string { return agent + ".npmrc" }

// npmrcPath: where the agent container reads it (the guide volume), set as NPM_CONFIG_GLOBALCONFIG.
const npmrcPath = "/etc/agentdev/guide/npmrc"

// npmrcText: private npm registries of agent a (#248). Every broker secret in its scope with spec.broker.npmScope maps
// that scope to the broker; npm sends the agent's projected broker token (expanded by npm from $AGENTDEV_BROKER_TOKEN,
// which the agent sets from $AGENTDEV_BROKER_TOKEN_FILE for the npm call, so the file holds no credential; #272) and the
// broker checks it with TokenReview and adds the registry token. Sorted by scope; when two secrets name the same scope the first
// by name wins. "" when there is nothing to write.
func npmrcText(brokerURL string, a *v1.Agent, secrets []v1.ProjectSecret) string {
	if brokerURL == "" {
		return ""
	}
	sorted := append([]v1.ProjectSecret(nil), secrets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	u, err := url.Parse(brokerURL)
	if err != nil || u.Host == "" {
		return ""
	}
	seen := map[string]bool{}
	var lines []string
	for i := range sorted {
		ps := &sorted[i]
		if ps.Spec.Mode != "broker" || ps.Spec.Broker == nil || !npmScopeRe.MatchString(ps.Spec.Broker.NpmScope) ||
			!usableBy(ps, a) || !ps.DeletionTimestamp.IsZero() || seen[ps.Spec.Broker.NpmScope] || !guideWordRe.MatchString(ps.Name) {
			continue
		}
		seen[ps.Spec.Broker.NpmScope] = true
		base := strings.TrimRight(brokerURL, "/") + "/s/" + ps.Name + "/"
		lines = append(lines, fmt.Sprintf("%s:registry=%s\n//%s%s/s/%s/:_authToken=${AGENTDEV_BROKER_TOKEN}\n",
			ps.Spec.Broker.NpmScope, base, u.Host, strings.TrimRight(u.EscapedPath(), "/"), ps.Name))
	}
	if len(lines) == 0 {
		return ""
	}
	sort.Strings(lines)
	return "# private npm registries of this agent (#248), written by the operator; no credential in this file.\n" +
		"# Run npm as: AGENTDEV_BROKER_TOKEN=$(cat \"$AGENTDEV_BROKER_TOKEN_FILE\") npm ci\n" +
		strings.Join(lines, "")
}

var npmScopeRe = regexp.MustCompile(`^@[a-z0-9][-a-z0-9._]{0,99}$`)

// npmrcEnv points npm at the operator-written config (global level: the agent's own ~/.npmrc still wins). Only with
// the broker; the file may be absent (no private registry), which npm ignores.
func (r *AgentReconciler) npmrcEnv() []corev1.EnvVar {
	if r.D.BrokerURL == "" {
		return nil
	}
	return []corev1.EnvVar{{Name: "NPM_CONFIG_GLOBALCONFIG", Value: npmrcPath}}
}
