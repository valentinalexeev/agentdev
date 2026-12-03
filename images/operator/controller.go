package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

// Defaults is the cluster-wide part of an agent (the operator env from kind.vars.yml or instance.yml).
type Defaults struct {
	WorkerImage, ForgeImage, PullPolicy, ForgeURL, ForgePublicURL, Reviewer, BotboardURL string
	GitHubURL                                                                            string // FORGE_URL of forge: github agents (#2)
	PollSeconds, IdleSeconds                                                             string
	EgressProxy                                                                          string // http://egress-proxy...:3128, empty = none (#65)
	// approvals (#67): on/off, the API's internal URL the sidecar asks, and the timeout in minutes
	Approvals, ApprovalsURL, ApprovalTimeout string
	// ClaudeProxyURL (#66): when set, the agent container gets no Claude credential; it calls this URL as
	// ANTHROPIC_BASE_URL with its per-agent key (Secret agent-<name>-proxy). Empty: the credential Secret is mounted
	// as before (deprecated rollback path).
	ClaudeProxyURL string
	// ClaudeUpstreamHost: the Claude API host only claude-proxy reaches (CLAUDE_UPSTREAM_HOST, Ansible
	// claude_proxy_upstream_host). Empty: api.anthropic.com. An agent's own egress hosts never cover it (#599, R64).
	ClaudeUpstreamHost string
	// CostLabels (#184): service/environment on the StatefulSet and the pod (COST_LABELS); never override own labels
	CostLabels map[string]string
	// agent volume (#173): StorageClass (empty: cluster default) and size of the one state claim
	StorageClass, StateStorage string
	// harness guide (#206): the hosts the agents' egress proxy allows (AGENT_EGRESS_HOSTS, space separated, for the text
	// only; the proxy enforces its own list) and the executors' namespace (EXEC_NS, empty: executors off)
	AgentEgressHosts, ExecNS string
	// RegistryProxy (#203, REGISTRY_PROXY): off, cluster or artifact_registry; the guide names the cache when it is on
	RegistryProxy string
	// RegistryUpstreamHosts (#625, REGISTRY_UPSTREAM_HOSTS, space separated): the public registries the cache replaces
	// (registry_proxy_upstream_hosts). While RegistryProxy is on, an agent's own egress hosts never cover them.
	RegistryUpstreamHosts string
	// ServerChecks (#206, OBS_MCP_PROBES): obs-mcp is deployed with PROBE_URL, so the guide may list server checks
	ServerChecks bool
	// ephemeral-storage of agent pods (#251 part 3): agent request and limit, forge mirror emptyDir and forge limit;
	// empty or invalid: the defaults in render.go
	AgentEphemeralRequest, AgentEphemeralLimit, ForgeMirrorLimit, ForgeEphemeralLimit string
	// drain before replace (#174): grace period of an agent pod in seconds (default 300) and the longest wait for
	// running jobs before an outdated pod is replaced anyway, in minutes (default 60)
	GraceSeconds, DrainMaxMinutes string
	// scoped secrets (#202): ProjectSecrets apply to agents (SECRETS_STORE set); BrokerURL is the credential broker
	// agents call (AGENTDEV_BROKER_URL), empty = no broker
	Secrets   bool
	BrokerURL string
	// custom toolchains of the deployment (#598): TOOLCHAINS, checked against SETUP_EGRESS_HOSTS (toolchain_custom.go)
	Toolchains map[string]*customToolchain
}

type AgentReconciler struct {
	client.Client
	// Direct reads PVCs uncached (the cache holds PVCs of EXEC_NS only); nil: the client
	Direct client.Reader
	D      Defaults
	// Drains: pods whose forge sidecar reported that their jobs ended (#174); nil: replace only on the timeout
	Drains *DrainSignals
	Now    func() time.Time
	// Rollout: canary, batch size and health gate of a new agent template version (#176)
	Rollout RolloutConfig
	wake    chan event.GenericEvent
	ns      string // agents namespace, for requeueAgent
}

// +kubebuilder:rbac:groups=agentdev.dev,resources=agents;agents/status,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=agentdev.dev,resources=projects,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;patch;delete

// Reconcile makes the agent's Service and StatefulSet match its spec. Children carry an owner reference, so deleting
// the Agent removes them (Kubernetes garbage collection); the state volume is kept (StatefulSet PVC retention) so a
// re-created agent resumes, as with the scripts. Replicas: paused or blocked = 0; with scale-to-zero the router owns
// replicas once the agent exists, so the operator only sets them on creation.
func (r *AgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	l := log.FromContext(ctx)
	var a v1.Agent
	if err := r.Get(ctx, req.NamespacedName, &a); err != nil {
		// deleted: drop its harness guide (#206), npm config (#248) and its own egress rule (#599)
		if apierrors.IsNotFound(err) {
			if err := r.syncAgentEgress(ctx, req.Namespace, nil); err != nil {
				return ctrl.Result{}, err
			}
			if err := r.writeGuideKey(ctx, req.Namespace, npmrcKey(req.Name), ""); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.writeGuide(ctx, req.Namespace, req.Name, "")
		}
		return ctrl.Result{}, err
	}
	// second line of defence behind the CRD rules: never mount another agent's credentials (fail closed)
	if msg := secretsBound(&a); msg != "" {
		l.Info("refusing agent", "agent", a.Name, "reason", msg)
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse,
			Reason: "SecretNotBound", Message: msg, ObservedGeneration: a.Generation})
		meta.SetStatusCondition(&a.Status.Conditions, agentReady("invalid", false, "SecretNotBound", msg, a.Generation))
		a.Status.Phase, a.Status.ObservedGeneration = "invalid", a.Generation
		return ctrl.Result{}, r.Status().Update(ctx, &a)
	}
	// same for the tool allow-list (#496): entries without commas or control characters (fail closed)
	if msg := toolsValid(&a); msg != "" {
		l.Info("refusing agent", "agent", a.Name, "reason", msg)
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse,
			Reason: "InvalidTools", Message: msg, ObservedGeneration: a.Generation})
		meta.SetStatusCondition(&a.Status.Conditions, agentReady("invalid", false, "InvalidTools", msg, a.Generation))
		a.Status.Phase, a.Status.ObservedGeneration = "invalid", a.Generation
		return ctrl.Result{}, r.Status().Update(ctx, &a)
	}
	// same for the toolchain (#499): only catalogue versions, $TOOLCHAIN paths, refresh of at least 1h (fail closed)
	if msg := toolchainValid(&a, r.D.Toolchains); msg != "" {
		l.Info("refusing agent", "agent", a.Name, "reason", msg)
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse,
			Reason: "InvalidToolchain", Message: msg, ObservedGeneration: a.Generation})
		meta.SetStatusCondition(&a.Status.Conditions, agentReady("invalid", false, "InvalidToolchain", msg, a.Generation))
		a.Status.Phase, a.Status.ObservedGeneration = "invalid", a.Generation
		return ctrl.Result{}, r.Status().Update(ctx, &a)
	}
	// same for the permission mode (#500): only dontAsk or auto, rules without control characters (fail closed)
	if msg := permissionValid(&a); msg != "" {
		l.Info("refusing agent", "agent", a.Name, "reason", msg)
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse,
			Reason: "InvalidPermission", Message: msg, ObservedGeneration: a.Generation})
		meta.SetStatusCondition(&a.Status.Conditions, agentReady("invalid", false, "InvalidPermission", msg, a.Generation))
		a.Status.Phase, a.Status.ObservedGeneration = "invalid", a.Generation
		return ctrl.Result{}, r.Status().Update(ctx, &a)
	}
	// same for spec.merge (#578): mode off or gated, gated needs approvers and reviewers (#608) (fail closed)
	if msg := mergeValid(&a); msg != "" {
		l.Info("refusing agent", "agent", a.Name, "reason", msg)
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse,
			Reason: "InvalidMerge", Message: msg, ObservedGeneration: a.Generation})
		meta.SetStatusCondition(&a.Status.Conditions, agentReady("invalid", false, "InvalidMerge", msg, a.Generation))
		a.Status.Phase, a.Status.ObservedGeneration = "invalid", a.Generation
		return ctrl.Result{}, r.Status().Update(ctx, &a)
	}
	// same for the model and the effort (#564): a model name of safe characters, a known effort level (fail closed)
	if msg := modelValid(&a); msg != "" {
		l.Info("refusing agent", "agent", a.Name, "reason", msg)
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse,
			Reason: "InvalidModel", Message: msg, ObservedGeneration: a.Generation})
		meta.SetStatusCondition(&a.Status.Conditions, agentReady("invalid", false, "InvalidModel", msg, a.Generation))
		a.Status.Phase, a.Status.ObservedGeneration = "invalid", a.Generation
		return ctrl.Result{}, r.Status().Update(ctx, &a)
	}

	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "agent-" + a.Name, Namespace: a.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Spec.Selector = map[string]string{"agent": a.Name}
		svc.Spec.Ports = []corev1.ServicePort{{Name: "webhook", Port: 8080, TargetPort: intstr.FromString("webhook")}}
		return controllerutil.SetControllerReference(&a, svc, r.Scheme())
	}); err != nil {
		return ctrl.Result{}, fmt.Errorf("service: %w", err)
	}

	// workload identity (#352): the agent's own service account, before the pod that names it. No token is mounted
	// from it automatically; the pod gets only a projected token with audience claude-proxy (render.go).
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "agent-" + a.Name, Namespace: a.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sa, func() error {
		sa.AutomountServiceAccountToken = ptr.To(false)
		if sa.Labels == nil {
			sa.Labels = map[string]string{}
		}
		sa.Labels["app"], sa.Labels["agent"] = "coding-agent", a.Name
		return controllerutil.SetControllerReference(&a, sa, r.Scheme())
	}); err != nil {
		return ctrl.Result{}, fmt.Errorf("service account: %w", err)
	}

	// proxy key (#381): agent-<name>-proxy from claude-proxy-signing, before the pod that reads it
	if _, err := r.ensureProxyKey(ctx, &a); err != nil {
		return ctrl.Result{}, err
	}

	// setup proxy credential (#499): agent-<name>-setup-proxy, before the pod whose init container reads it
	if err := r.ensureSetupProxyKey(ctx, &a); err != nil {
		return ctrl.Result{}, err
	}

	// own egress hosts (#599): the agent's key and Squid rule in egress-agent-proxy, and agent-<name>-egress-proxy,
	// before the pod whose agent container reads it
	if err := r.syncAgentEgress(ctx, a.Namespace, &a); err != nil {
		return ctrl.Result{}, err
	}

	// harness guide (#206): written before the pod that mounts it. The mount is optional, so a failure here never blocks
	// the StatefulSet: it is logged and retried, and the pod starts with the security rules only meanwhile.
	guideRetry := false
	execs, err := r.executorsFor(ctx, &a)
	var proj *v1.Project
	if err == nil {
		var why string
		proj, why, err = r.projectOf(ctx, &a)
		if err == nil {
			setProjectCondition(&a, why)
		}
	}
	var targets []v1.SSHTarget
	if err == nil {
		targets, err = r.sshTargets(ctx)
	}
	if err == nil {
		err = r.writeGuide(ctx, a.Namespace, a.Name, r.guideText(&a, execs, targets)+r.secretsGuide(ctx, &a)+projectSection(proj))
	}
	if err != nil {
		l.Error(err, "harness guide not written, will retry", "agent", a.Name)
		guideRetry = true
	}

	psecs, err := r.secretsFor(ctx, &a)
	if err != nil {
		return ctrl.Result{}, err
	}
	// private npm registries (#248): the agent's npm config next to its guide, same optional mount
	if err := r.writeGuideKey(ctx, a.Namespace, npmrcKey(a.Name), npmrcText(r.D.BrokerURL, &a, psecs)); err != nil {
		l.Error(err, "npm config not written, will retry", "agent", a.Name)
		guideRetry = true
	}
	if wait, err := r.relayout(ctx, &a); err != nil || wait {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, err
	}

	tcDigest := r.toolchainPodDigest(ctx, &a) // #538: the worker image digest the toolchain install ran with
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "agent-" + a.Name, Namespace: a.Namespace}}
	// rolling rollout (#176): an agent on an older template version moves only when the canary and the batch allow it
	ver := r.D.templateVersion()
	hold, holdPhase, holdReason := false, "", ""
	isCanary, canaryHeld := false, false
	{
		agents, err := r.listAgents(ctx, a.Namespace)
		if err != nil {
			return ctrl.Result{}, err
		}
		var canary string
		canary, canaryHeld, err = r.canary(ctx, agents)
		if err != nil {
			return ctrl.Result{}, err
		}
		isCanary = canary == a.Name
		var cur appsv1.StatefulSet
		switch err := r.Get(ctx, client.ObjectKeyFromObject(sts), &cur); {
		case apierrors.IsNotFound(err): // new agent: the current version at once
		case err != nil:
			return ctrl.Result{}, err
		case templateVersionOf(&cur) != ver:
			hasPod := cur.Spec.Replicas != nil && *cur.Spec.Replicas > 0
			ok, phase, reason := r.mayMove(&a, agents, canary, canaryHeld, hasPod)
			hold, holdPhase, holdReason = !ok, phase, reason
		}
	}
	// #577: a security pause for many low or medium events keeps the pod until its running jobs have ended
	if err := r.Get(ctx, client.ObjectKeyFromObject(sts), sts); client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("statefulset: %w", err)
	}
	// a stopped canary started for the gate (#262 review F1): remembered in status until it is back to its normal scale:
	// handed back to the idle path when the gate passed, stopped again when it failed (#262 review F3)
	prev := a.Status.Rollout
	failed := prev != nil && prev.Version == ver && prev.Phase == RolloutFailed
	startedForGate := prev != nil && prev.Version == ver && (prev.Phase == RolloutUpdating || failed) && prev.StartedForGate
	if failed { // the gate failed on this agent: it keeps (or goes back to) its previous template
		hold, holdPhase, holdReason = true, RolloutFailed, prev.Reason
	}
	rsCanary := failed && prev.Canary
	holdPaused, pauseAfter, err := r.pauseDrain(ctx, &a, sts)
	if err != nil {
		return ctrl.Result{}, err
	}
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, sts, func() error {
		r.noteToolchainDigest(&a, sts, tcDigest)
		blocked := sts.Annotations["agentdev/blocked"] == "true"
		creating := sts.ResourceVersion == "" // not yet in the API server
		current := sts.Spec.Replicas          // what the router or a previous reconcile set
		wasPaused := sts.Annotations["agentdev/paused"] == "true"
		if !hold { // a held agent keeps its old template (#176); pause, block and replicas below still apply
			// the template before the move, so a failed gate can put the agent back on it (#262 review F3)
			var prevTemplate []byte
			if !creating && templateVersionOf(sts) != ver {
				if prevTemplate, err = json.Marshal(sts.Spec.Template); err != nil {
					return err
				}
			}
			r.render(&a, sts, psecs...)
			if prevTemplate != nil {
				sts.Annotations[previousTemplateAnnotation] = string(prevTemplate)
			}
		} else if sts.Annotations == nil {
			sts.Annotations = map[string]string{}
		}
		if a.Spec.Paused {
			sts.Annotations["agentdev/paused"] = "true"
		} else {
			delete(sts.Annotations, "agentdev/paused")
		}
		switch {
		case a.Spec.Paused && holdPaused && !blocked && current != nil:
			sts.Spec.Replicas = current // drain first (#577): stopped by a later reconcile
		case a.Spec.Paused || blocked:
			sts.Spec.Replicas = ptr.To[int32](0)
		case creating || wasPaused || !a.Spec.ScalesToZero() || current == nil:
			// resume starts the agent once; with scale-to-zero it stops again when idle
			sts.Spec.Replicas = ptr.To[int32](1)
		default: // scale-to-zero and existing: the router owns replicas
			sts.Spec.Replicas = current
		}
		// the canary of a new version runs once so the health gate can check it (#176); idle, it stops again
		if isCanary && !hold && !a.Spec.Paused && !blocked && rolloutPending(&a, ver) {
			if sts.Spec.Replicas != nil && *sts.Spec.Replicas == 0 && !creating {
				startedForGate = true
			}
			sts.Spec.Replicas = ptr.To[int32](1)
		}
		return controllerutil.SetControllerReference(&a, sts, r.Scheme())
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("statefulset: %w", err)
	}
	if op != controllerutil.OperationResultNone {
		l.Info("statefulset "+string(op), "agent", a.Name)
	}

	for i := range sts.Spec.Template.Spec.Containers {
		if c := &sts.Spec.Template.Spec.Containers[i]; c.Name == "agent" && len(psecs) > 0 {
			r.reportShadowed(ctx, &a, psecs, c)
		}
	}

	// drain before replace (#174): an outdated pod is replaced by the operator once its jobs ended (OnDelete)
	after, updated, err := r.rollout(ctx, &a, sts)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("rollout: %w", err)
	}
	// rollout state (#176): held agents wait or are halted; moved ones go through the health gate
	rs := &v1.RolloutStatus{Version: ver, Phase: holdPhase, Reason: holdReason, Canary: rsCanary}
	if hold {
		if after == 0 || after > 30*time.Second {
			after = 30 * time.Second
		}
	} else {
		phase, reason, wait, err := r.gate(ctx, &a, sts, isCanary)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("health gate: %w", err)
		}
		rs.Phase, rs.Reason = phase, reason
		rs.Canary = isCanary
		if isCanary && canaryHeld && phase == RolloutUpdating {
			rs.Reason = reasonCanaryPaused + ": paused or blocked during the health gate; the rollout holds until it is resumed"
		}
		if phase == RolloutUpdating && isCanary {
			rs.StartedForGate = startedForGate
		}
		// a passed gate hands a canary started for it back to the normal idle path (#262 review F4): the agent asks the
		// router to stop it after IDLE_SECONDS without a job, so a job the router woke it for during the gate finishes.
		if phase == RolloutCurrent {
			if err := r.forgetPreviousTemplate(ctx, sts); err != nil {
				return ctrl.Result{}, fmt.Errorf("previous template: %w", err)
			}
		}
		if phase == RolloutFailed && (a.Status.Rollout == nil || a.Status.Rollout.Phase != RolloutFailed) {
			l.Info("rollout stopped: the health gate failed", "agent", a.Name, "version", ver, "reason", reason)
		}
		if wait > 0 && (after == 0 || wait < after) {
			after = wait
		}
	}
	// a failed gate (#262 review F3): back to the previous template, and a canary started for the gate back to 0
	if rs.Phase == RolloutFailed {
		restored, stopped, err := r.rollBack(ctx, &a, sts, startedForGate)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("roll back the failed agent: %w", err)
		}
		rs.StartedForGate = startedForGate && !stopped
		if restored && !failed {
			rs.Reason += "; the agent is back on its previous template"
		}
		if rs.StartedForGate && (after == 0 || after > 10*time.Second) {
			after = 10 * time.Second
		}
	}
	tc, tcErr := r.observeToolchain(ctx, &a)
	if tcErr != nil {
		l.Error(tcErr, "toolchain report not recorded, will retry", "agent", a.Name)
	}
	if err := r.updateStatus(ctx, &a, sts, tc, rs, updated); err != nil {
		return ctrl.Result{}, err
	}
	if pauseAfter > 0 && (after == 0 || pauseAfter < after) {
		after = pauseAfter
	}
	// refresh (#499): reconcile when the agent's epoch changes; the new template then waits for idle (drain)
	if d := r.toolchainNextRefresh(&a); d > 0 && (after == 0 || d < after) {
		after = d
	}
	if tcErr != nil && (after == 0 || after > 30*time.Second) {
		after = 30 * time.Second
	}
	if guideRetry && (after == 0 || after > 30*time.Second) {
		after = 30 * time.Second
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// relayout moves an agent to the current volume layout (#173). volumeClaimTemplates are immutable, so a StatefulSet
// in another layout (the two claims state and claude of 1.0.0-rc, or another StorageClass) is deleted with its pod
// and its old claims; the next reconcile creates it again with one new claim. The agent's local state is lost (open
// branches stay on the forge). wait: not done yet, reconcile again later.
func (r *AgentReconciler) relayout(ctx context.Context, a *v1.Agent) (wait bool, err error) {
	key := types.NamespacedName{Namespace: a.Namespace, Name: "agent-" + a.Name}
	var sts appsv1.StatefulSet
	switch err := r.Get(ctx, key, &sts); {
	case apierrors.IsNotFound(err):
	case err != nil:
		return false, err
	case sts.DeletionTimestamp != nil:
		return true, nil
	case len(sts.Spec.VolumeClaimTemplates) == 0 || sameLayout(sts.Spec.VolumeClaimTemplates, r.D.claimTemplates()):
		return false, nil
	default:
		log.FromContext(ctx).Info("volume layout changed: recreating the statefulset and its volumes", "agent", a.Name)
		if err := r.Delete(ctx, &sts, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
			return false, err
		}
		for _, c := range sts.Spec.VolumeClaimTemplates {
			pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: c.Name + "-" + key.Name + "-0", Namespace: a.Namespace}}
			if err := r.Delete(ctx, pvc); client.IgnoreNotFound(err) != nil {
				return false, err
			}
		}
		return true, nil
	}
	// no StatefulSet: wait until the old claims are gone, so the new pod does not get a volume that is being deleted
	reader := r.Direct
	if reader == nil {
		reader = r.Client
	}
	var pvc corev1.PersistentVolumeClaim
	switch err := reader.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: "state-" + key.Name + "-0"}, &pvc); {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return pvc.DeletionTimestamp != nil, nil
}

func (r *AgentReconciler) updateStatus(ctx context.Context, a *v1.Agent, sts *appsv1.StatefulSet, tc *v1.AgentToolchainStatus, rs *v1.RolloutStatus, extra ...metav1.Condition) error {
	want := int32(0)
	if sts.Spec.Replicas != nil {
		want = *sts.Spec.Replicas
	}
	// a copy: equalStatus compares against a.Status, so the new conditions must not be written into it first
	s := v1.AgentStatus{Ready: sts.Status.ReadyReplicas, ObservedGeneration: a.Generation,
		Conditions: append([]metav1.Condition(nil), a.Status.Conditions...), Toolchain: tc, Rollout: rs}
	for _, c := range extra {
		meta.SetStatusCondition(&s.Conditions, c)
	}
	switch {
	case sts.Annotations["agentdev/blocked"] == "true":
		s.Phase = "blocked"
	case a.Spec.Paused:
		s.Phase = "paused"
	case want == 0:
		s.Phase = "stopped"
	case sts.Status.ReadyReplicas >= want:
		s.Phase = "running"
	default:
		s.Phase = "starting"
	}
	// a person resumed an agent the security collector paused (#70): keep the reason, mark it no longer in force
	if c := meta.FindStatusCondition(s.Conditions, "SecurityPaused"); c != nil && c.Status == metav1.ConditionTrue && !a.Spec.Paused {
		by := pausedBy(a)
		meta.SetStatusCondition(&s.Conditions, metav1.Condition{Type: "SecurityPaused", Status: metav1.ConditionFalse,
			Reason: "Resumed", Message: clip("resumed by "+by+" after: "+c.Message, 32768), ObservedGeneration: a.Generation})
		log.FromContext(ctx).Info("agent resumed after a security pause", "agent", a.Name, "by", by, "reason", c.Reason)
	}
	meta.SetStatusCondition(&s.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionTrue,
		Reason: "Applied", Message: "service and statefulset match the spec", ObservedGeneration: a.Generation})
	meta.SetStatusCondition(&s.Conditions, agentReady(s.Phase, true, "", "", a.Generation))
	if cs := sts.Spec.Template.Spec.Containers; len(cs) > 0 {
		s.Image = cs[0].Image // the version the agent runs at its next wake (#386)
	}
	if equalStatus(a.Status, s) {
		return nil
	}
	a.Status = s
	if err := r.Status().Update(ctx, a); err != nil {
		return err // a conflict is retried by controller-runtime with backoff
	}
	return nil
}

// pausedBy names the writer of spec.paused (#577): the field manager that set it last, from managedFields, so the
// Resumed condition and the operator log say who lifted a security pause (the API writes as agentdev-api, kubectl
// as kubectl-edit or kubectl-patch). "unknown" when no manager owns the field.
func pausedBy(a *v1.Agent) string {
	by, at := "unknown", time.Time{}
	for _, m := range a.ManagedFields {
		if m.FieldsV1 == nil || m.Manager == "" {
			continue
		}
		var f struct {
			Spec map[string]json.RawMessage `json:"f:spec"`
		}
		if json.Unmarshal(m.FieldsV1.Raw, &f) != nil || f.Spec["f:paused"] == nil {
			continue
		}
		if t := m.Time; by == "unknown" || t != nil && t.After(at) {
			by = clip(m.Manager, 128)
			if t != nil {
				at = t.Time
			}
		}
	}
	return by
}

func equalStatus(x, y v1.AgentStatus) bool {
	if !equality.Semantic.DeepEqual(x.Toolchain, y.Toolchain) || !equality.Semantic.DeepEqual(x.Rollout, y.Rollout) {
		return false
	}
	if x.Phase != y.Phase || x.Ready != y.Ready || x.Image != y.Image || x.ObservedGeneration != y.ObservedGeneration || len(x.Conditions) != len(y.Conditions) {
		return false
	}
	for _, c := range y.Conditions {
		o := meta.FindStatusCondition(x.Conditions, c.Type)
		if o == nil || o.Status != c.Status || o.Reason != c.Reason || o.ObservedGeneration != c.ObservedGeneration {
			return false
		}
	}
	return true
}

// requeueAgent asks the controller to reconcile one agent now (the collector saw its drain report, #174).
func (r *AgentReconciler) requeueAgent(agent string) {
	if r.wake == nil {
		return
	}
	select {
	case r.wake <- event.GenericEvent{Object: &v1.Agent{ObjectMeta: metav1.ObjectMeta{Name: agent, Namespace: r.ns}}}:
	default: // full: the periodic requeue of a draining agent picks it up
	}
}

func (r *AgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.wake = make(chan event.GenericEvent, 64)
	b := ctrl.NewControllerManagedBy(mgr).For(&v1.Agent{}).Owns(&appsv1.StatefulSet{}).Owns(&corev1.Service{}).Owns(&corev1.ServiceAccount{}).
		WatchesRawSource(source.Channel(r.wake, &handler.EnqueueRequestForObject{}))
	if r.D.ExecNS != "" {
		// an Executor changes the harness guide of the agents on its repository (#206)
		b = b.Watches(&v1.Executor{}, handler.EnqueueRequestsFromMapFunc(r.agentsOfExecutor))
		if r.D.ServerChecks {
			// an SSHTarget that becomes Ready (or not) changes the checks in the guide
			b = b.Watches(&v1.SSHTarget{}, handler.EnqueueRequestsFromMapFunc(r.agentsOfSSHTarget))
		}
	}
	if r.D.Secrets {
		// a ProjectSecret in mode env changes the pod of the agents it applies to (#202)
		b = b.Watches(&v1.ProjectSecret{}, handler.EnqueueRequestsFromMapFunc(r.agentsOfSecret))
	}
	// a Project changes the guide and the ProjectValid condition of the agents that name it (#54)
	b = b.Watches(&v1.Project{}, handler.EnqueueRequestsFromMapFunc(r.agentsOfProject))
	return b.Named("agent").Complete(r)
}

// agentsOfProject: the Agents whose spec.project names the Project.
func (r *AgentReconciler) agentsOfProject(ctx context.Context, o client.Object) []ctrlreconcile.Request {
	var l v1.AgentList
	if err := r.List(ctx, &l, client.InNamespace(o.GetNamespace())); err != nil {
		log.FromContext(ctx).Error(err, "project: cannot list agents", "project", o.GetName())
		return nil
	}
	var out []ctrlreconcile.Request
	for _, a := range l.Items {
		if a.Spec.Project == o.GetName() {
			out = append(out, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: a.Namespace, Name: a.Name}})
		}
	}
	return out
}

// setProjectCondition records whether spec.project is in use: no condition without a project, False with the reason.
func setProjectCondition(a *v1.Agent, why string) {
	switch {
	case a.Spec.Project == "":
		meta.RemoveStatusCondition(&a.Status.Conditions, "ProjectValid")
	case why != "":
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "ProjectValid", Status: metav1.ConditionFalse,
			Reason: "NotInProject", Message: why, ObservedGeneration: a.Generation})
	default:
		meta.SetStatusCondition(&a.Status.Conditions, metav1.Condition{Type: "ProjectValid", Status: metav1.ConditionTrue,
			Reason: "InProject", Message: "spec.repo is a repository of project " + a.Spec.Project, ObservedGeneration: a.Generation})
	}
}

// agentsOfExecutor: the Agents that work on the Executor's repository.
func (r *AgentReconciler) agentsOfExecutor(ctx context.Context, o client.Object) []ctrlreconcile.Request {
	e, ok := o.(*v1.Executor)
	if !ok {
		return nil
	}
	var l v1.AgentList
	if err := r.List(ctx, &l); err != nil {
		log.FromContext(ctx).Error(err, "harness guide: cannot list agents for an executor change", "executor", e.Name)
		return nil
	}
	var out []ctrlreconcile.Request
	for _, a := range l.Items {
		if a.Spec.Repo == e.Spec.Repo {
			out = append(out, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: a.Namespace, Name: a.Name}})
		}
	}
	return out
}

// agentsOfSSHTarget: the Agents on the repository of the target's Executor.
func (r *AgentReconciler) agentsOfSSHTarget(ctx context.Context, o client.Object) []ctrlreconcile.Request {
	t, ok := o.(*v1.SSHTarget)
	if !ok {
		return nil
	}
	var e v1.Executor
	if err := r.Get(ctx, types.NamespacedName{Namespace: t.Namespace, Name: t.Spec.Executor}, &e); err != nil {
		return nil
	}
	return r.agentsOfExecutor(ctx, &e)
}

// secretsBound returns why the Agent's Secret references are not allowed, or "". An agent may use only its own
// token Secret (agent-<name>) and its own Claude Secret (claude-<name>) or the shared one (claude-shared).
func secretsBound(a *v1.Agent) string {
	if f := a.Spec.ForgeSecret; f != "" && f != "agent-"+a.Name {
		return fmt.Sprintf("spec.forgeSecret %q is not this agent's (agent-%s)", f, a.Name)
	}
	if c := a.Spec.ClaudeSecret; c != "claude-shared" && c != "claude-"+a.Name {
		return fmt.Sprintf("spec.claudeSecret %q is neither claude-shared nor claude-%s", c, a.Name)
	}
	return ""
}
