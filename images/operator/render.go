package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

// approvals is "true" only with an API URL to ask (#67); anything else is off.
func (d Defaults) approvals() string {
	return strconv.FormatBool(d.Approvals == "true" && d.ApprovalsURL != "")
}

// render fills the StatefulSet from the Agent. It is the only definition of an agent's pod (the shell template it
// replaced is gone since #57); changes here reach every agent on the next reconcile.
func (r *AgentReconciler) render(a *v1.Agent, s *appsv1.StatefulSet, psecs ...v1.ProjectSecret) {
	n, ns := a.Name, a.Namespace
	forgeSecret := a.Spec.ForgeSecret
	if forgeSecret == "" {
		forgeSecret = "agent-" + n
	}
	image := r.D.WorkerImage // never from the Agent (see AgentSpec)
	forge := a.Spec.Forge
	if forge == "" {
		forge = "gitea"
	}
	maxc := a.Spec.MaxConcurrent
	if maxc == 0 {
		maxc = 2
	}
	maxTurns := a.Spec.MaxTurns // #336
	if maxTurns <= 0 {
		maxTurns = 40
	}
	labels := withCostLabels(map[string]string{"app": "coding-agent", "agent": n}, r.D.CostLabels)

	if s.Labels == nil {
		s.Labels = map[string]string{}
	}
	for k, v := range labels {
		s.Labels[k] = v
	}
	if s.Annotations == nil {
		s.Annotations = map[string]string{}
	}
	s.Annotations["agentdev/scale-to-zero"] = strconv.FormatBool(a.Spec.ScalesToZero())
	s.Annotations["agentdev/user"] = n
	s.Annotations["agentdev/repos"] = a.Spec.Repo
	s.Annotations["agentdev/forge"] = forge
	// Stakater Reloader (#381): a change of one of these Secrets changes the pod template. The StatefulSet is OnDelete,
	// so the operator's drain (#174) then replaces the pod after its jobs end: a rotation never kills a running job.
	s.Annotations[reloaderAnnotation] = r.reloadSecrets(a, forgeSecret)

	s.Spec.ServiceName = "agent-" + n
	// #174: the operator replaces outdated pods itself after draining them (drain.go), never the StatefulSet controller
	s.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}
	s.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"agent": n}}
	// keep the agent's state volume when the Agent is deleted: re-adding the agent resumes its work
	s.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
		WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType, WhenScaled: appsv1.RetainPersistentVolumeClaimRetentionPolicyType}
	if len(s.Spec.VolumeClaimTemplates) == 0 { // immutable after creation: Reconcile recreates a StatefulSet in another layout
		s.Spec.VolumeClaimTemplates = r.D.claimTemplates()
	}

	env := func(k, v string) corev1.EnvVar { return corev1.EnvVar{Name: k, Value: v} }
	secretKey := func(k, secret string, optional bool) corev1.EnvVar {
		sel := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: k}
		if optional { // unset, not false, when required: same pod template as the earlier template (adoption without restart)
			sel.Optional = ptr.To(true)
		}
		return corev1.EnvVar{Name: k, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: sel}}
	}
	s.Spec.Template.Labels = labels
	// #176: the template version, so the rollout knows which agents run an older one
	s.Spec.Template.Annotations = map[string]string{versionAnnotation: r.D.templateVersion()}
	p := &s.Spec.Template.Spec
	p.RuntimeClassName = ptr.To("gvisor")
	p.NodeSelector = map[string]string{"agentdev/pool": "sandboxes"}
	p.Tolerations = []corev1.Toleration{
		{Key: "agentdev/pool", Operator: corev1.TolerationOpEqual, Value: "sandboxes", Effect: corev1.TaintEffectNoSchedule},
		{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpEqual, Value: "gvisor", Effect: corev1.TaintEffectNoSchedule},
	}
	// #352: own service account per agent, but never its API token: only the projected claude-proxy token below
	p.ServiceAccountName = "agent-" + n
	p.AutomountServiceAccountToken = ptr.To(false)
	// #174: time for the loop's SIGTERM handler to save the work in progress of running jobs
	p.TerminationGracePeriodSeconds = ptr.To(r.D.graceSeconds())
	// fsGroup 1000: both containers can write the shared /state (the sidecar appends the wake file there)
	p.SecurityContext = &corev1.PodSecurityContext{RunAsUser: ptr.To[int64](1000), RunAsNonRoot: ptr.To(true), FSGroup: ptr.To[int64](1000)}
	// own process namespace per container (the default, set explicitly): the agent container cannot read the
	// sidecar's /proc/<pid>/environ, which is the point of the sidecar (#64, R4)
	p.ShareProcessNamespace = ptr.To(false)
	// the sidecar's own git mirror: only the sidecar mounts it, so nothing the agent writes is read by its git
	p.Volumes = []corev1.Volume{{Name: "forge", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: ptr.To(r.D.qty(r.D.ForgeMirrorLimit, defForgeMirrorLimit))}}},
		// usage pauses (#93): written by the operator, read by the loop before it starts a job; optional (no pauses yet)
		{Name: "usage", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: usageCM}, Optional: ptr.To(true), DefaultMode: ptr.To[int32](0o444)}}},
		// harness guide (#206): only this agent's key of agentdev-guides, read-only; optional, so a missing guide never
		// blocks the pod (the loop then runs with the security rules only)
		{Name: "guide", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: guidesCM}, Optional: ptr.To(true), DefaultMode: ptr.To[int32](0o444),
			Items: []corev1.KeyToPath{{Key: n, Path: "guide.md"}, {Key: npmrcKey(n), Path: "npmrc"}}}}},
		// drain (#174): the pod's own annotations, where the operator (or an admin) sets agentdev/drain
		{Name: "podinfo", VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{DefaultMode: ptr.To[int32](0o444),
			Items: []corev1.DownwardAPIVolumeFile{{Path: "annotations", FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations"}}}}}}}
	p.Volumes = append(append(append(p.Volumes, r.proxyTokenVolumes()...), r.brokerTokenVolumes()...), mergeAuditTokenVolumes(a)...)
	forgeURL, publicURL := r.D.ForgeURL, r.D.ForgePublicURL
	// forge credentials, only for the forge container: a Gitea token, or the GitHub App (#2) from the same per-agent
	// Secret agent-<name> (so the CEL binding of R21 still holds)
	forgeCreds := []corev1.EnvVar{secretKey("FORGE_TOKEN", forgeSecret, false)}
	if forge == "github" {
		forgeURL, publicURL = r.D.GitHubURL, r.D.GitHubURL
		// the private key is a file (Secret volume, forge container only), never an environment variable: a process
		// environment stays readable in /proc/<pid>/environ even after unsetenv (review of #128)
		forgeCreds = []corev1.EnvVar{secretKey("GITHUB_APP_ID", forgeSecret, false),
			env("GITHUB_APP_PRIVATE_KEY_FILE", "/var/run/agentdev/github-app/private-key.pem"),
			secretKey("GITHUB_INSTALLATION_ID", forgeSecret, true)}
	}
	forgeMounts := []corev1.VolumeMount{{Name: "state", MountPath: "/state"}, {Name: "forge", MountPath: "/forge"}}
	// #202: mode-env secret values, for the sidecar's redaction of approval text only (never the agent container)
	if src := redactSources(a, psecs); len(src) > 0 {
		p.Volumes = append(p.Volumes, corev1.Volume{Name: "redact", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			DefaultMode: ptr.To[int32](0o440), Sources: src}}})
		forgeMounts = append(forgeMounts, corev1.VolumeMount{Name: "redact", MountPath: redactDir, ReadOnly: true})
		forgeCreds = append(forgeCreds, env("REDACT_DIR", redactDir))
	}
	if forge == "github" {
		p.Volumes = append(p.Volumes, corev1.Volume{Name: "github-app", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: forgeSecret, DefaultMode: ptr.To[int32](0o400),
			Items: []corev1.KeyToPath{{Key: "GITHUB_APP_PRIVATE_KEY", Path: "private-key.pem"}}}}})
		forgeMounts = append(forgeMounts, corev1.VolumeMount{Name: "github-app", MountPath: "/var/run/agentdev/github-app", ReadOnly: true})
	}
	// toolchain (#499): /state/toolchain read-only in every container but the init container that installs it
	var tcMounts []corev1.VolumeMount
	if a.Spec.Toolchain != nil {
		tcMounts = []corev1.VolumeMount{toolchainMount()}
		forgeMounts = append(forgeMounts, toolchainMount())
	}
	forgeMounts = append(forgeMounts, mergeAuditTokenMounts(a)...) // #608: forge only, never the agent container
	common := []corev1.EnvVar{env("FORGE_URL", forgeURL), env("FORGE_USER", n), env("AGENT_NAME", n), env("REPO", a.Spec.Repo),
		env("WAKE_FILE", "/state/agent-wake"), env("FORGE_API", "http://127.0.0.1:7070")}
	// the kubelet creates a missing subPath directory as root; created here first, it belongs to the agent (uid 1000)
	p.InitContainers = []corev1.Container{{
		Name: "state-init", Image: image, ImagePullPolicy: corev1.PullPolicy(r.D.PullPolicy),
		TerminationMessagePath: corev1.TerminationMessagePathDefault, TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		Command:      stateInitCommand(a),
		VolumeMounts: []corev1.VolumeMount{{Name: "state", MountPath: "/state"}},
		SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true),
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi"),
				corev1.ResourceEphemeralStorage: resource.MustParse("16Mi")},
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi"),
				corev1.ResourceEphemeralStorage: resource.MustParse("64Mi")}},
	}}
	agentEnv := append(append(append(append([]corev1.EnvVar{}, common...), r.proxyEnv(a, false)...),
		env("POLL_SECONDS", r.D.PollSeconds), env("MAX_CONCURRENT", fmt.Sprint(maxc)), env("MAX_TURNS", fmt.Sprint(maxTurns)), env("REVIEWER", r.D.Reviewer),
		env("ROUTER_URL", routerURL(ns)),
		env("SCALE_TO_ZERO", strconv.FormatBool(a.Spec.ScalesToZero())), env("APPROVALS", r.D.approvals()),
		env("IDLE_SECONDS", r.D.IdleSeconds), env("BOTBOARD_URL", r.D.BotboardURL), env("FORGE_PUBLIC_URL", publicURL),
		corev1.EnvVar{Name: "READY_ISSUE", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "agent-" + n + "-project"}, Key: "READY_ISSUE", Optional: ptr.To(true)}}},
	), append(append(append(append(append(append(append(append(r.claudeProxyEnv(n), permissionEnv(a)...), r.toolsEnv(a)...), toolchainAgentEnv(a, r.D.Toolchains)...), modelEnv(a)...), diagnosticsEnv(a)...), retriesEnv(a)...), mergeEnv(a)...), append(r.brokerEnv(n), r.npmrcEnv()...)...)...)
	agentEnv = withCustomEnv(agentEnv, a, r.D.Toolchains)
	// project secrets last, and never under a name rendered above: with duplicate names the kubelet uses the last
	// entry, so a secret named like a platform variable (JOB_TIMEOUT, NO_PROXY) would override it (review of #272)
	agentEnv = append(agentEnv, secretEnv(a, psecs, envNames(agentEnv))...)
	if a.Spec.Toolchain != nil {
		ps, _ := presetsOf(a.Spec.Toolchain)
		p.InitContainers = append(p.InitContainers, r.toolchainInit(a, ps, r.toolchainDigest(s), r.toolchainWorkerImage(a, s)))
		p.Volumes = append(p.Volumes, toolchainTmpVolume())
	}
	p.Containers = []corev1.Container{{
		Name:                     "agent",
		Image:                    r.toolchainWorkerImage(a, s), // the tag, or with a toolchain its pinned digest (#538)
		ImagePullPolicy:          corev1.PullPolicy(r.D.PullPolicy),
		TerminationMessagePath:   corev1.TerminationMessagePathDefault, // API defaults: set so updates are no-ops
		TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		// no forge, wake or register token here: those are only in the forge container below (#64)
		Env: agentEnv,
		VolumeMounts: append(append([]corev1.VolumeMount{{Name: "state", MountPath: "/state"}, {Name: "state", MountPath: "/home/node/.claude", SubPath: "claude"},
			{Name: "usage", MountPath: "/etc/agentdev/usage", ReadOnly: true}, {Name: "guide", MountPath: "/etc/agentdev/guide", ReadOnly: true},
			{Name: "podinfo", MountPath: "/etc/agentdev/pod", ReadOnly: true}}, tcMounts...), append(r.proxyTokenMounts(), r.brokerTokenMounts()...)...),
		EnvFrom: append(r.claudeEnvFrom(a), registryProxyEnvFrom),
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("512Mi"),
				corev1.ResourceEphemeralStorage: r.D.qty(r.D.AgentEphemeralRequest, defAgentEphemeralRequest)},
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"),
				// writable layer (/tmp, caches outside /state): a runaway build is evicted, not the node's disk (#251)
				corev1.ResourceEphemeralStorage: r.D.qty(r.D.AgentEphemeralLimit, defAgentEphemeralLimit),
				// 3Gi fits 2 parallel items; ~1Gi per extra slot
				corev1.ResourceMemory: *resource.NewQuantity(int64(1+maxc)*(1<<30), resource.BinarySI)},
		},
	}, {
		Name:                     "forge",
		Image:                    r.D.ForgeImage, // never from the Agent, like the worker image
		ImagePullPolicy:          corev1.PullPolicy(r.D.PullPolicy),
		TerminationMessagePath:   corev1.TerminationMessagePathDefault,
		TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		Env: append(append(append(append([]corev1.EnvVar{}, common...), r.proxyEnv(a, true)...),
			env("ROUTER_URL", routerURL(ns)),
			env("SELF_URL", fmt.Sprintf("http://agent-%s.%s.svc.cluster.local:8080/", n, ns)),
			env("FORGE_KIND", forge), env("MIRROR_DIR", "/forge/repo.git"), env("USAGE_REPORTS", r.usageReports()),
			env("APPROVALS", r.D.approvals()), env("APPROVALS_URL", r.D.ApprovalsURL), env("APPROVAL_TIMEOUT_MINUTES", r.D.ApprovalTimeout),
			env("CLAUDE_PROXY_URL", r.D.ClaudeProxyURL), // #310: cost approvals read the job state from GET /status
			secretKey("WAKE_TOKEN", forgeSecret, true), secretKey("REGISTER_TOKEN", forgeSecret, true),
		), append(append(forgeCreds, mergeEnv(a)...), mergeAuditEnv(a)...)...),
		// the router's wake calls land here; the agent container has no listener any more
		Ports:        []corev1.ContainerPort{{Name: "webhook", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}},
		VolumeMounts: forgeMounts,
		// own UID (not the agent's 1000), group 1000 to share /state
		SecurityContext: &corev1.SecurityContext{RunAsUser: ptr.To[int64](1001), RunAsGroup: ptr.To[int64](1000),
			RunAsNonRoot: ptr.To(true), AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true),
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("20m"), corev1.ResourceMemory: resource.MustParse("64Mi"),
				corev1.ResourceEphemeralStorage: resource.MustParse("256Mi")},
			// the git mirror emptyDir counts here too: limit = mirror + a little writable layer
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("512Mi"),
				corev1.ResourceEphemeralStorage: r.D.qty(r.D.ForgeEphemeralLimit, defForgeEphemeralLimit)},
		},
	}}
}

// ephemeral-storage bounds (#251 part 3): the work tree lives on the state PVC, so node-local disk is only the
// writable layers and the sidecar's mirror. Past a limit the kubelet evicts the pod and the StatefulSet recreates it.
// Defaults; the operator env (AGENT_EPHEMERAL_REQUEST, AGENT_EPHEMERAL_LIMIT, FORGE_MIRROR_LIMIT,
// FORGE_EPHEMERAL_LIMIT) overrides them.
const (
	defAgentEphemeralRequest = "1Gi"
	defAgentEphemeralLimit   = "8Gi"
	defForgeMirrorLimit      = "4Gi"
	defForgeEphemeralLimit   = "5Gi"
)

// qty parses a configured quantity; an empty, invalid or non-positive value gives the default.
func (d Defaults) qty(v, def string) resource.Quantity {
	if q, err := resource.ParseQuantity(v); err == nil && q.Sign() > 0 {
		return q
	}
	return resource.MustParse(def)
}

// ruleChars: one rule of spec.permission.autoMode, as the CRD pattern (#500): no control characters.
var ruleChars = regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`)

// permissionValid is the operator's check behind the CRD rules (#500): "" when spec.permission is unset or valid.
func permissionValid(a *v1.Agent) string {
	p := a.Spec.Permission
	if p == nil {
		return ""
	}
	if p.Mode != "" && p.Mode != "dontAsk" && p.Mode != "auto" {
		return fmt.Sprintf("spec.permission.mode: %q is not dontAsk or auto", p.Mode)
	}
	m := p.AutoMode
	if m == nil {
		return ""
	}
	if p.Mode != "auto" {
		return "spec.permission.autoMode needs mode auto"
	}
	for name, l := range map[string][]string{"allow": m.Allow, "softDeny": m.SoftDeny, "environment": m.Environment} {
		if len(l) > 50 {
			return fmt.Sprintf("spec.permission.autoMode.%s: more than 50 rules", name)
		}
		for _, s := range l {
			if len(s) > 500 || !ruleChars.MatchString(s) {
				return fmt.Sprintf("spec.permission.autoMode.%s: a rule is empty, longer than 500 or has a control character", name)
			}
		}
	}
	return ""
}

// toolChars: one entry of spec.tools.allow, as the CRD pattern (#496): no control characters and no comma, since
// CLAUDE_TOOLS is a comma-separated list.
var toolChars = regexp.MustCompile(`^[^\x00-\x1f\x7f,]+$`)

// toolsValid is the operator's check behind the CRD rules (#496): "" when spec.tools is unset or valid.
func toolsValid(a *v1.Agent) string {
	t := a.Spec.Tools
	if t == nil {
		return ""
	}
	if len(t.Allow) > 50 {
		return "spec.tools.allow: more than 50 entries"
	}
	for _, s := range t.Allow {
		if len(s) > 200 || !toolChars.MatchString(s) {
			return "spec.tools.allow: an entry is empty, longer than 200 or has a comma or a control character"
		}
	}
	return ""
}

// modelChars: spec.model, as the CRD pattern (#564, #570): an alias (opus, sonnet, haiku, fable) or a full name of one
// of these claude-proxy price families (images/credproxy/prices.go), optionally with the context suffix [1m]. A typo
// is refused instead of counted at the highest multiplier, and the value never starts with a dash (never a flag).
var modelChars = regexp.MustCompile(`^(opus|sonnet|haiku|fable|claude-(opus|sonnet|haiku|fable)(-[a-z0-9]+)*)(\[1m\])?$`)

// effortLevels: the levels of `claude --effort` in the pinned Claude Code CLI (#564), as the CRD enum.
var effortLevels = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// modelValid is the operator's check behind the CRD rules (#564): "" when spec.model and spec.effort are unset or valid.
func modelValid(a *v1.Agent) string {
	if m := a.Spec.Model; m != "" && (len(m) > 80 || !modelChars.MatchString(m)) {
		return "spec.model: longer than 80, or not opus, sonnet, haiku, fable or a claude-<family>-... name (optional [1m])"
	}
	if e := a.Spec.Effort; e != "" && !effortLevels[e] {
		return "spec.effort: not one of low, medium, high, xhigh, max"
	}
	return ""
}

// modelEnv passes spec.model and spec.effort to the worker (#564) as AGENT_MODEL and AGENT_EFFORT, which become
// `claude --model` and `--effort`. Nothing when unset (the CLI's own default), so the pod template of an agent without
// the fields is unchanged (no restart on upgrade).
func modelEnv(a *v1.Agent) []corev1.EnvVar {
	var e []corev1.EnvVar
	if a.Spec.Model != "" {
		e = append(e, corev1.EnvVar{Name: "AGENT_MODEL", Value: a.Spec.Model})
	}
	if a.Spec.Effort != "" {
		e = append(e, corev1.EnvVar{Name: "AGENT_EFFORT", Value: a.Spec.Effort})
	}
	return e
}

// mergeLoginRe: a GitHub login (the sidecar checks it again).
var mergeLoginRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// mergeValid is the operator's check behind the CRD enums (#578): "" when spec.merge is unset or valid.
func mergeValid(a *v1.Agent) string {
	m := a.Spec.Merge
	if m == nil {
		return ""
	}
	if m.Mode != "" && m.Mode != "off" && m.Mode != "gated" {
		return "spec.merge.mode: not one of off, gated"
	}
	if m.Mode == "gated" && len(m.Approvers) == 0 {
		return "spec.merge.approvers: mode gated needs the owner logins whose approval allows a merge"
	}
	if len(m.Approvers) > 20 {
		return "spec.merge.approvers: at most 20"
	}
	for _, l := range m.Approvers {
		if !mergeLoginRe.MatchString(l) {
			return "spec.merge.approvers: not a forge login"
		}
	}
	if m.Mode == "gated" && len(m.Reviewers) == 0 {
		return "spec.merge.reviewers: mode gated needs the logins whose \"Reviewer: OK at <sha>\" line allows a merge"
	}
	if len(m.Reviewers) > 16 {
		return "spec.merge.reviewers: at most 16"
	}
	for _, l := range m.Reviewers {
		if !mergeLoginRe.MatchString(l) {
			return "spec.merge.reviewers: not a forge login"
		}
		if strings.EqualFold(l, a.Name) { // the agent's forge login (FORGE_USER) is its name
			return "spec.merge.reviewers: the agent's own forge login cannot be its reviewer"
		}
	}
	return ""
}

// mergeEnv passes spec.merge (#578) to the forge sidecar and the worker as MERGE_MODE=gated and
// MERGE_APPROVERS and MERGE_REVIEWERS (#608); the sidecar always merges with a merge commit (the loop asks the sidecar only after an owner approved, so other
// reviews are no security event; the sidecar decides). Nothing with mode
// off or unset, so the pod template of an agent without the field is unchanged (no restart on upgrade).
func mergeEnv(a *v1.Agent) []corev1.EnvVar {
	m := a.Spec.Merge
	if m == nil || m.Mode != "gated" {
		return nil
	}
	return []corev1.EnvVar{{Name: "MERGE_MODE", Value: "gated"}, {Name: "MERGE_APPROVERS", Value: strings.Join(m.Approvers, ",")},
		{Name: "MERGE_REVIEWERS", Value: strings.Join(m.Reviewers, ",")}}
}

// diagnosticsEnv passes spec.diagnostics to the worker (#588): DIAG_RESOURCES=true and DIAG_INTERVAL_SECONDS turn on
// the resource samples of each run. Nothing when off (the default), so the pod template of an agent without the field
// is unchanged (no restart on upgrade) and the worker adds no load.
func diagnosticsEnv(a *v1.Agent) []corev1.EnvVar {
	d := a.Spec.Diagnostics
	if d == nil || !d.Resources {
		return nil
	}
	e := []corev1.EnvVar{{Name: "DIAG_RESOURCES", Value: "true"}}
	if d.IntervalSeconds >= 5 && d.IntervalSeconds <= 3600 {
		e = append(e, corev1.EnvVar{Name: "DIAG_INTERVAL_SECONDS", Value: strconv.Itoa(int(d.IntervalSeconds))})
	}
	return e
}

// retriesEnv passes spec.retries.infrastructure to the worker (#593) as INFRA_RETRIES. Nothing when unset or at the
// default (2), so the pod template of an agent without the field is unchanged (no restart on upgrade).
func retriesEnv(a *v1.Agent) []corev1.EnvVar {
	n := infraRetries(a)
	if n == defaultInfraRetries {
		return nil
	}
	return []corev1.EnvVar{{Name: "INFRA_RETRIES", Value: strconv.Itoa(n)}}
}

// toolsEnv passes spec.tools.allow to the worker (#496, ADR 0010 D1) as CLAUDE_TOOLS_EXTRA, comma-joined; the worker
// appends it to CLAUDE_TOOLS. Nothing without entries, so the pod template of an agent without the field is unchanged
// (no restart on upgrade).
// The allow entries of the toolchain presets (#499) come first.
func (r *AgentReconciler) toolsEnv(a *v1.Agent) []corev1.EnvVar {
	extra := toolchainAllow(a, r.D.Toolchains)
	if a.Spec.Tools != nil {
		extra = append(extra, a.Spec.Tools.Allow...)
	}
	if len(extra) == 0 {
		return nil
	}
	return []corev1.EnvVar{{Name: "CLAUDE_TOOLS_EXTRA", Value: strings.Join(extra, ",")}}
}

// permissionEnv passes spec.permission to the worker (#500): CLAUDE_PERMISSION_MODE=auto and, with rules,
// CLAUDE_AUTO_MODE, the autoMode section of the Claude Code settings as JSON. Built here from the Agent only, never
// from the repository or issue text. Nothing for dontAsk, so the pod template of an agent without the field is
// unchanged (no restart on upgrade).
func permissionEnv(a *v1.Agent) []corev1.EnvVar {
	p := a.Spec.Permission
	if p == nil || p.Mode != "auto" {
		return nil
	}
	out := []corev1.EnvVar{{Name: "CLAUDE_PERMISSION_MODE", Value: "auto"}}
	if m := p.AutoMode; m != nil && len(m.Allow)+len(m.SoftDeny)+len(m.Environment) > 0 {
		section := map[string][]string{}
		for k, l := range map[string][]string{"allow": m.Allow, "soft_deny": m.SoftDeny, "environment": m.Environment} {
			if len(l) > 0 {
				section[k] = l
			}
		}
		b, _ := json.Marshal(section) // map keys are sorted: the same Agent gives the same pod template
		out = append(out, corev1.EnvVar{Name: "CLAUDE_AUTO_MODE", Value: string(b)})
	}
	return out
}

// graceSeconds: terminationGracePeriodSeconds of an agent pod (#174), 30..3600, default 300.
func (d Defaults) graceSeconds() int64 {
	if n, err := strconv.ParseInt(d.GraceSeconds, 10, 64); err == nil && n >= 30 && n <= 3600 {
		return n
	}
	return 300
}

// claimTemplates is the agent's volume layout (#173): one claim, state, on the agent StorageClass (empty: the cluster
// default) with the configured size (default 10Gi: a GCE disk is billed at 10 GB at least).
func (d Defaults) claimTemplates() []corev1.PersistentVolumeClaim {
	size := d.StateStorage
	if size == "" {
		size = "10Gi"
	}
	c := corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "state"},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}}}}
	if d.StorageClass != "" {
		c.Spec.StorageClassName = ptr.To(d.StorageClass)
	}
	return []corev1.PersistentVolumeClaim{c}
}

// sameLayout: the StatefulSet's claims have the names and StorageClass the operator renders now. The size is not
// compared: a new size applies to new agents (a PVC can grow in place), it is no reason to drop an agent's disk.
func sameLayout(have, want []corev1.PersistentVolumeClaim) bool {
	if len(have) != len(want) {
		return false
	}
	for i := range want {
		if have[i].Name != want[i].Name || ptr.Deref(have[i].Spec.StorageClassName, "") != ptr.Deref(want[i].Spec.StorageClassName, "") {
			return false
		}
	}
	return true
}

// proxyEnv points both containers at the egress proxy (#65): the NetworkPolicy lets agent pods reach only the proxy
// and in-cluster services, so anything that ignores the proxy simply fails. Cluster-internal names and loopback go
// direct (including claude-proxy, #66). Both spellings, because curl and git read only the lower-case http_proxy.
// Empty EgressProxy: no proxy (the earlier behaviour, for clusters without manifests/egress.yaml.tmpl).
//
// forge: the forge sidecar's proxy URL carries the credential of Secret egress-forge-proxy (expanded by the kubelet,
// never in the agent container); the proxy allows the forge hosts (GitHub) only with it, so they are the sidecar's.
// An agent with spec.egressHosts (#599): the agent container's proxy URL carries the agent's own credential (Secret
// agent-<name>-egress-proxy, agent_egress.go), which opens its own hosts only. Without the field: no credential.
func (r *AgentReconciler) proxyEnv(a *v1.Agent, forge bool) []corev1.EnvVar {
	if r.D.EgressProxy == "" {
		return nil
	}
	noProxy := "localhost,127.0.0.1,::1,.svc,.svc.cluster.local,.cluster.local"
	var out []corev1.EnvVar
	proxy := r.D.EgressProxy
	if forge {
		out = append(out, corev1.EnvVar{Name: "EGRESS_FORGE_KEY", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: forgeProxySecret}, Key: "password"}}})
		proxy = strings.Replace(proxy, "://", "://forge:$(EGRESS_FORGE_KEY)@", 1)
	} else if r.hasOwnEgress(a) {
		out = append(out, corev1.EnvVar{Name: "AGENT_EGRESS_KEY", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: agentEgressSecretName(a.Name)}, Key: "password"}}})
		proxy = strings.Replace(proxy, "://", "://agent-"+a.Name+":$(AGENT_EGRESS_KEY)@", 1)
	}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		out = append(out, corev1.EnvVar{Name: k, Value: proxy})
	}
	out = append(out, corev1.EnvVar{Name: "NO_PROXY", Value: noProxy}, corev1.EnvVar{Name: "no_proxy", Value: noProxy},
		// Claude Code telemetry and error reports are not on the allow-list; without this every run makes refusals
		corev1.EnvVar{Name: "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", Value: "1"})
	return out
}

const reloaderAnnotation = "secret.reloader.stakater.com/reload"

// reloadSecrets lists the Secrets an agent pod reads at start (env, file of the forge sidecar). The Claude credential
// itself is only in the proxy pod when the proxy is on.
func (r *AgentReconciler) reloadSecrets(a *v1.Agent, forgeSecret string) string {
	names := []string{forgeSecret, "agent-" + a.Name + "-mcp"}
	if r.D.EgressProxy != "" {
		names = append(names, forgeProxySecret)
	}
	if r.hasOwnEgress(a) {
		names = append(names, agentEgressSecretName(a.Name))
	}
	if r.D.ClaudeProxyURL != "" {
		names = append(names, "agent-"+a.Name+"-proxy")
	} else if a.Spec.ClaudeSecret != "" {
		names = append(names, a.Spec.ClaudeSecret)
	}
	return strings.Join(names, ",")
}

// forgeProxySecret holds the forge sidecar's egress proxy credential (manifests/egress.yaml.tmpl, #65).
const forgeProxySecret = "egress-forge-proxy"

// registryProxyEnvFrom: the package manager settings of the registry cache (#203): npm_config_registry,
// PIP_INDEX_URL, GOPROXY and so on, from the optional ConfigMap registry-proxy (Ansible role registry_cache). They are
// URLs of the in-cluster gateway, never a credential. Without the ConfigMap the package managers use the public
// registries through the egress proxy, as before. A changed ConfigMap reaches an agent at its next pod start.
var registryProxyEnvFrom = corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{
	LocalObjectReference: corev1.LocalObjectReference{Name: "registry-proxy"}, Optional: ptr.To(true)}}

// claudeEnvFrom: with the credential proxy (#66) the agent container gets no Claude Secret, only the optional MCP
// token (#14). Without it, exactly one Claude credential per agent (#5), as before.
func (r *AgentReconciler) claudeEnvFrom(a *v1.Agent) []corev1.EnvFromSource {
	mcp := corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "agent-" + a.Name + "-mcp"}, Optional: ptr.To(true)}}
	if r.D.ClaudeProxyURL != "" {
		return []corev1.EnvFromSource{mcp}
	}
	return []corev1.EnvFromSource{
		{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: a.Spec.ClaudeSecret}}}, mcp}
}

// claudeProxyEnv points Claude Code at the credential proxy (#66) with the agent's key. The key only identifies the
// agent to the proxy; the model can read it, but it is worth nothing outside the cluster.
func (r *AgentReconciler) claudeProxyEnv(n string) []corev1.EnvVar {
	if r.D.ClaudeProxyURL == "" {
		return nil
	}
	return []corev1.EnvVar{{Name: "ANTHROPIC_BASE_URL", Value: r.D.ClaudeProxyURL},
		{Name: "ANTHROPIC_AUTH_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "agent-" + n + "-proxy"}, Key: "ANTHROPIC_AUTH_TOKEN"}}}}
}

// Workload identity (#352): a projected service account token of the agent's own service account, audience
// claude-proxy, renewed by the kubelet. Only the agent container mounts it; the worker hands it to Claude Code through
// apiKeyHelper, and the proxy checks it with TokenReview. Without the credential proxy there is nothing to call.
const (
	proxyTokenVolume   = "proxy-token"
	ProxyTokenDir      = "/var/run/secrets/agentdev/proxy"
	proxyTokenAudience = "claude-proxy"
	proxyTokenSeconds  = 600
)

func (r *AgentReconciler) proxyTokenVolumes() []corev1.Volume {
	if r.D.ClaudeProxyURL == "" {
		return nil
	}
	return []corev1.Volume{{Name: proxyTokenVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: ptr.To[int32](0o444), // fsGroup gives group read; the agent runs as uid 1000
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: proxyTokenAudience, ExpirationSeconds: ptr.To[int64](proxyTokenSeconds), Path: "token"}}}}}}}
}

func (r *AgentReconciler) proxyTokenMounts() []corev1.VolumeMount {
	if r.D.ClaudeProxyURL == "" {
		return nil
	}
	return []corev1.VolumeMount{{Name: proxyTokenVolume, MountPath: ProxyTokenDir, ReadOnly: true}}
}

// usageReports: "off" when the Claude credential proxy reports usage (#66), so the sidecar refuses POST /usage.
func (r *AgentReconciler) usageReports() string {
	if r.D.ClaudeProxyURL != "" {
		return "off"
	}
	return "on"
}

// routerURL is the router's internal port (#214): registration and idle calls. Its public port 8080 serves only
// webhook deliveries.
func routerURL(ns string) string {
	return fmt.Sprintf("http://webhook-router.%s.svc.cluster.local:8081", ns)
}

// stateInitCommand: the directories of the state volume, created by the agent's UID before the kubelet mounts a
// subPath of them (it would create a missing one as root). With a toolchain (#499) also /state/toolchain and the
// caches; an agent without one keeps the earlier command, so its pod template is unchanged.
func stateInitCommand(a *v1.Agent) []string {
	if a.Spec.Toolchain == nil {
		return []string{"mkdir", "-p", "/state/claude"}
	}
	return []string{"mkdir", "-p", "/state/claude", toolchainDir, "/state/cache"}
}

// validateEphemeral checks the documented rule FORGE_EPHEMERAL_LIMIT >= FORGE_MIRROR_LIMIT (#251): the mirror emptyDir
// counts against the forge sidecar's ephemeral-storage limit, so a smaller limit evicts the pod before the mirror is
// full, and the StatefulSet recreates it in a loop. Checked on the effective values (empty or invalid: the defaults).
func (d Defaults) validateEphemeral() error {
	mirror, limit := d.qty(d.ForgeMirrorLimit, defForgeMirrorLimit), d.qty(d.ForgeEphemeralLimit, defForgeEphemeralLimit)
	if limit.Cmp(mirror) < 0 {
		return fmt.Errorf("FORGE_EPHEMERAL_LIMIT (%s) must be at least FORGE_MIRROR_LIMIT (%s): the git mirror counts against the forge sidecar's limit", limit.String(), mirror.String())
	}
	return nil
}

// Merge audit identity (#608, review of #641): the forge sidecar of a gated agent reports each merge and refusal to
// POST /internal/merges/<agent> on the API with a projected token of the agent's service account, audience
// agentdev-merge-audit, 10 minutes, renewed by the kubelet. Only the forge container mounts it (the agent container
// shares the pod address, so the address alone cannot tell the sidecar from the model), and the API checks it with
// TokenReview. Nothing without spec.merge gated, so the pod template of other agents is unchanged.
const (
	mergeAuditTokenVolume   = "merge-audit-token"
	MergeAuditTokenDir      = "/var/run/secrets/agentdev/merge-audit"
	mergeAuditTokenAudience = "agentdev-merge-audit"
)

func mergeAuditTokenVolumes(a *v1.Agent) []corev1.Volume {
	if mergeEnv(a) == nil {
		return nil
	}
	return []corev1.Volume{{Name: mergeAuditTokenVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: ptr.To[int32](0o444), // as the other projected tokens: the forge runs as uid 1001; only it mounts the volume
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: mergeAuditTokenAudience, ExpirationSeconds: ptr.To[int64](proxyTokenSeconds), Path: "token"}}}}}}}
}

func mergeAuditTokenMounts(a *v1.Agent) []corev1.VolumeMount {
	if mergeEnv(a) == nil {
		return nil
	}
	return []corev1.VolumeMount{{Name: mergeAuditTokenVolume, MountPath: MergeAuditTokenDir, ReadOnly: true}}
}

func mergeAuditEnv(a *v1.Agent) []corev1.EnvVar {
	if mergeEnv(a) == nil {
		return nil
	}
	return []corev1.EnvVar{{Name: "MERGE_AUDIT_TOKEN_FILE", Value: MergeAuditTokenDir + "/token"}}
}
