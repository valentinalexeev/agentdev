package main

// Rolling agent rollout (#176). The operator's agent template has a version: a short hash of its settings (images,
// URLs, limits: everything in Defaults). When the version changes (an upgrade), agents move to it a few at a time:
//
//  1. the canary first (ROLLOUT_CANARY; empty or not eligible: the first eligible agent by name). Eligible: not paused
//     and not blocked. A stopped (scaled-to-zero) canary is started for the gate; after a passed gate it goes back to the idle path
//     (the router stops it when it has no job), after a failed gate the operator stops it again (#262 review F3, F4).
//     No eligible agent: the rollout holds (Waiting, reason NoCanary) until one is. The canary is sticky: once it is
//     Updating it stays the canary (status.rollout.canary) until its gate passes or fails; paused or blocked mid-gate,
//     the rollout holds (Waiting, reason CanaryPaused) instead of moving a second agent;
//  2. the health gate: the canary's new pod must be ready and keep all containers running, without a restart, for
//     ROLLOUT_GATE_SECONDS (default 120). The worker exits at start when its forge identity, forge access or Claude
//     fails, so a broken image or setting restarts the container and fails the gate. The check is the operator's own
//     reading of the pod status (kubelet), not anything the model can write (reviewer checklist item 4);
//  3. then the other agents, at most ROLLOUT_MAX_UNAVAILABLE at a time (default 1, capped at agents-1), each drained first (#174).
//     Agents without a pod (scaled to zero, paused) move at once after the canary passed;
//  4. a failed gate (a restart, or not healthy within ROLLOUT_GATE_TIMEOUT_MINUTES, default 15) stops the rollout:
//     the agent is Failed and goes back to its previous template (annotation agentdev/previous-template; a running
//     job is drained first, #174), every agent not yet moved keeps its old template (Halted). Rollback is the previous
//     settings (revert the deployment PR): that is a new version and the same rollout runs back.
//
// Per agent the state is status.rollout {version, phase, reason}; scripts/rollout-wait.sh and the playbook read it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

const (
	versionAnnotation = "agentdev/version" // on the pod template: the template version it was rendered from

	RolloutCurrent  = "Current"  // the agent runs (or will start with) the current version, gate passed
	RolloutUpdating = "Updating" // moved to the current version; the gate is not passed yet
	RolloutWaiting  = "Waiting"  // on an older version; waits for the canary or a free slot
	RolloutFailed   = "Failed"   // the gate failed on this agent; the rollout stopped
	RolloutHalted   = "Halted"   // on an older version; the rollout stopped because another agent failed
)

// RolloutConfig: the knobs of the rollout (ROLLOUT_* environment of the operator).
type RolloutConfig struct {
	Canary         string
	MaxUnavailable int
	Gate           time.Duration
	GateTimeout    time.Duration
}

func (c RolloutConfig) withDefaults() RolloutConfig {
	if c.MaxUnavailable < 1 {
		c.MaxUnavailable = 1
	}
	if c.Gate <= 0 {
		c.Gate = 120 * time.Second
	}
	if c.GateTimeout <= 0 {
		c.GateTimeout = 15 * time.Minute
	}
	return c
}

// templateVersion: the version of the agent template the operator renders now. Every setting in Defaults is in it,
// except the custom toolchain catalogue (#598): defining a toolchain changes no pod by itself (only Agents that name it,
// like any spec change), so it must not start a rollout of every agent.
func (d Defaults) templateVersion() string {
	d.Toolchains = nil
	b, _ := json.Marshal(d) // map keys are sorted: stable
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])[:12]
}

// reasonGatePassed: the reason of an agent that passed the health gate with a running new pod. Only such an agent
// lets the rest of the fleet move (a Current without a pod, "no pod: ...", does not).
const reasonGatePassed = "health gate passed"

// reasonNoCanary: the rollout holds because no agent can be the canary (every agent is paused or blocked).
const reasonNoCanary = "NoCanary"

// effectiveMaxUnavailable: ROLLOUT_MAX_UNAVAILABLE capped at max(1, agents-1), so a batch never takes every agent at
// once and at least one agent keeps the previous template until the gate has passed.
func (c RolloutConfig) effectiveMaxUnavailable(agents int) int {
	limit := agents - 1
	if limit < 1 {
		limit = 1
	}
	if c.MaxUnavailable > limit {
		return limit
	}
	return c.MaxUnavailable
}

// reasonCanaryPaused: the rollout holds because the canary was paused or blocked during its health gate. The canary
// is sticky (#262 review F2): it is not replaced mid-gate, so no second agent takes the unproven template.
const reasonCanaryPaused = "CanaryPaused"

// canaryEligible: the agent can carry the health gate: not paused and not blocked. A stopped (scaled-to-zero) agent is
// eligible: the operator starts it for the gate and stops it again after (#262 review F1).
func canaryEligible(a *v1.Agent, sts *appsv1.StatefulSet) bool {
	return !a.Spec.Paused && sts != nil && sts.Annotations["agentdev/blocked"] != "true" && sts.Annotations["agentdev/paused"] != "true"
}

// stickyCanary: the agent recorded as the canary of version ver that has not passed or failed its gate yet ("" none).
func stickyCanary(agents []v1.Agent, ver string) string {
	for i := range agents {
		if st := agents[i].Status.Rollout; st != nil && st.Version == ver && st.Canary && st.Phase == RolloutUpdating {
			return agents[i].Name
		}
	}
	return ""
}

// canaryOf: the canary of version ver and whether it is held (paused or blocked mid-gate). An agent already Updating as
// the canary of ver stays the canary until its gate passes or fails (persisted in status.rollout.canary, so an
// operator restart keeps it). Otherwise the configured canary if eligible, else the first eligible agent by name; ""
// when no agent is eligible. stsOf returns an agent's StatefulSet (nil: none yet).
func (c RolloutConfig) canaryOf(agents []v1.Agent, ver string, stsOf func(*v1.Agent) *appsv1.StatefulSet) (string, bool) {
	if name := stickyCanary(agents, ver); name != "" {
		for i := range agents {
			if agents[i].Name == name {
				return name, !canaryEligible(&agents[i], stsOf(&agents[i]))
			}
		}
	}
	names := make([]string, 0, len(agents))
	for i := range agents {
		a := &agents[i]
		if !canaryEligible(a, stsOf(a)) {
			continue
		}
		if a.Name == c.Canary {
			return a.Name, false
		}
		names = append(names, a.Name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", false
	}
	return names[0], false
}

// canary: the canary of the agents in the namespace, read with the StatefulSets this operator owns.
func (r *AgentReconciler) canary(ctx context.Context, agents []v1.Agent) (string, bool, error) {
	var err error
	name, held := r.Rollout.withDefaults().canaryOf(agents, r.D.templateVersion(), func(a *v1.Agent) *appsv1.StatefulSet {
		var s appsv1.StatefulSet
		switch e := r.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: "agent-" + a.Name}, &s); {
		case e == nil:
			return &s
		case !apierrors.IsNotFound(e) && err == nil:
			err = e
		}
		return nil
	})
	return name, held, err
}

// listAgents: all agents of the namespace, uncached when possible (see mayMove).
func (r *AgentReconciler) listAgents(ctx context.Context, namespace string) ([]v1.Agent, error) {
	reader := r.Direct
	if reader == nil {
		reader = r.Client
	}
	var list v1.AgentList
	if err := reader.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// mayMove decides whether agent a (whose StatefulSet renders an older version) may take the current version now.
// It reads the rollout status of all agents, which this operator wrote (the only writer of Agent status). The read
// is uncached (Direct): the cache can lag behind the Updating status that the previous reconcile wrote, and then two
// agents would move with ROLLOUT_MAX_UNAVAILABLE=1. Reconciles run one at a time (MaxConcurrentReconciles 1), so the
// API server already has the status of every agent moved before. canary is the current canary ("" none eligible),
// canaryHeld: it was paused or blocked mid-gate. The fleet moves only after some agent passed the health gate on this
// version with a running pod.
func (r *AgentReconciler) mayMove(a *v1.Agent, agents []v1.Agent, canary string, canaryHeld, hasPod bool) (bool, string, string) {
	cfg := r.Rollout.withDefaults()
	ver := r.D.templateVersion()
	busy, gatePassed := 0, false
	for _, o := range agents {
		st := o.Status.Rollout
		if st == nil || st.Version != ver {
			continue
		}
		switch st.Phase {
		case RolloutFailed:
			return false, RolloutHalted, fmt.Sprintf("the rollout of %s stopped: agent %s failed (%s)", ver, o.Name, st.Reason)
		case RolloutUpdating:
			if o.Name != a.Name {
				busy++
			}
		case RolloutCurrent:
			if st.Reason == reasonGatePassed {
				gatePassed = true
			}
		}
	}
	maxUnavail := cfg.effectiveMaxUnavailable(len(agents))
	switch {
	case !gatePassed && canary == "":
		return false, RolloutWaiting, reasonNoCanary + ": no agent can be the canary (every agent is paused or blocked); the rollout holds"
	case !gatePassed && canaryHeld:
		return false, RolloutWaiting, fmt.Sprintf("%s: the canary %s was paused or blocked during its health gate; the rollout holds until it is resumed", reasonCanaryPaused, canary)
	case !gatePassed && a.Name == canary:
		return true, "", ""
	case !gatePassed:
		return false, RolloutWaiting, fmt.Sprintf("waits for the canary %s", canary)
	case !hasPod:
		return true, "", "" // nothing to drain or check now: the next start uses the new template
	case busy >= maxUnavail:
		return false, RolloutWaiting, fmt.Sprintf("waits for a free slot (%d of %d agents updating)", busy, maxUnavail)
	}
	return true, "", ""
}

// gate checks an agent whose template is at the current version. Returns the phase (Current, Updating, Failed) and
// a reason. Sticky: a Failed agent stays Failed for this version.
func (r *AgentReconciler) gate(ctx context.Context, a *v1.Agent, sts *appsv1.StatefulSet, isCanary bool) (string, string, time.Duration, error) {
	cfg := r.Rollout.withDefaults()
	ver := r.D.templateVersion()
	if st := a.Status.Rollout; st != nil && st.Version == ver {
		if st.Phase == RolloutFailed || st.Phase == RolloutCurrent {
			return st.Phase, st.Reason, 0, nil // decided for this version; Current is not taken back
		}
	}
	var pod corev1.Pod
	err := r.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: sts.Name + "-0"}, &pod)
	if apierrors.IsNotFound(err) {
		// no pod: a stopped agent has nothing to check now. The canary is the exception: the gate needs a pod, so the
		// reconciler starts it once (the idle timer stops it again), unless it is paused or blocked.
		// A pod that cannot start (unschedulable, image pull) exists as Pending and fails the gate timeout below.
		// The canary never counts as Current without a pod: only a passed gate on a running pod lets the fleet move.
		if isCanary {
			return RolloutUpdating, "starting the canary for the health gate", 10 * time.Second, nil
		}
		return RolloutCurrent, "no pod: the next start uses the new template", 0, nil
	}
	if err != nil {
		return "", "", 0, err
	}
	// the pod must carry this version itself: the StatefulSet's update revision can lag behind a template change
	if pod.Annotations[versionAnnotation] != ver || sts.Status.UpdateRevision == "" ||
		pod.Labels[appsv1.ControllerRevisionHashLabelKey] != sts.Status.UpdateRevision || pod.DeletionTimestamp != nil {
		return RolloutUpdating, "draining the old pod (#174)", 15 * time.Second, nil
	}
	for _, c := range pod.Status.ContainerStatuses {
		if c.RestartCount > 0 {
			why := "restarted"
			if t := c.LastTerminationState.Terminated; t != nil {
				why = fmt.Sprintf("exited %d (%s)", t.ExitCode, t.Reason)
			}
			return RolloutFailed, fmt.Sprintf("container %s of the new pod %s", c.Name, why), 0, nil
		}
	}
	now := r.now()
	started := pod.CreationTimestamp.Time
	if !podReady(&pod) {
		if now.Sub(started) > cfg.GateTimeout {
			return RolloutFailed, fmt.Sprintf("the new pod is not ready after %s", cfg.GateTimeout), 0, nil
		}
		return RolloutUpdating, "waiting for the new pod to be ready", 10 * time.Second, nil
	}
	readySince := started
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			readySince = c.LastTransitionTime.Time
		}
	}
	if left := cfg.Gate - now.Sub(readySince); left > 0 {
		return RolloutUpdating, fmt.Sprintf("health gate: ready since %s, %s to go", readySince.UTC().Format(time.RFC3339), left.Round(time.Second)), left, nil
	}
	return RolloutCurrent, reasonGatePassed, 0, nil
}

// rolloutPending: an upgrade of this agent to version ver is in progress (it was on another version, or moved and has
// not passed or failed the gate yet). A new agent, or one from before #176 (no rollout status), is not an upgrade.
func rolloutPending(a *v1.Agent, ver string) bool {
	st := a.Status.Rollout
	return st != nil && (st.Version != ver || st.Phase == RolloutUpdating)
}

// templateVersionOf: the version the StatefulSet's template was rendered from ("" before #176).
func templateVersionOf(s *appsv1.StatefulSet) string {
	return s.Spec.Template.Annotations[versionAnnotation]
}

func envDuration(k string, unit time.Duration, def time.Duration) time.Duration {
	if n, err := strconv.Atoi(env(k, "")); err == nil && n > 0 {
		return time.Duration(n) * unit
	}
	return def
}

// previousTemplateAnnotation on an agent StatefulSet: the pod template (JSON) it had before the rollout moved it to
// the current version. A failed gate puts it back (#262 review F3); a passed gate removes it.
const previousTemplateAnnotation = "agentdev/previous-template"

// rollBack handles an agent whose gate failed on the current version (#262 review F3). It puts the StatefulSet back on
// the template it had before the move (the OnDelete drain, #174, then replaces the new pod) and, when the operator
// started the canary for the gate (startedForGate), returns it to 0 replicas. It never kills a running job (#262
// review F4): a ready pod is drained first, like any replacement, and stopped when its jobs ended or after
// DRAIN_MAX_MINUTES. A pod that is not ready (crash loop, Pending) runs no job and stops at once. stopped: the
// canary is back at its normal scale (or was never started for the gate), so the mark can be cleared.
func (r *AgentReconciler) rollBack(ctx context.Context, a *v1.Agent, sts *appsv1.StatefulSet, startedForGate bool) (restored, stopped bool, err error) {
	l := log.FromContext(ctx).WithValues("agent", a.Name)
	patch := client.MergeFrom(sts.DeepCopy())
	changed := false
	if prev, ok := sts.Annotations[previousTemplateAnnotation]; ok {
		var tpl corev1.PodTemplateSpec
		if err := json.Unmarshal([]byte(prev), &tpl); err == nil {
			sts.Spec.Template = tpl
			restored = true
			l.Info("health gate failed: the agent goes back to its previous template")
		}
		delete(sts.Annotations, previousTemplateAnnotation)
		changed = true
	}
	stopped = true
	if startedForGate && sts.Spec.Replicas != nil && *sts.Spec.Replicas > 0 && a.Spec.ScalesToZero() && !a.Spec.Paused {
		stop, err := r.canaryIdle(ctx, a, sts)
		if err != nil {
			return restored, false, err
		}
		if stop {
			sts.Spec.Replicas = ptr.To[int32](0)
			changed = true
			l.Info("health gate failed: the canary started for it is stopped again")
		} else {
			stopped = false
		}
	}
	if changed {
		if err := r.Patch(ctx, sts, patch); err != nil {
			return false, false, err
		}
	}
	return restored, stopped, nil
}

// canaryIdle: the canary's pod runs no job, so it can stop. No pod, or a pod that is not running and ready (crash loop,
// Pending), runs none. A ready pod is drained (#174, the same mark as a replacement): it stops once its sidecar
// reported its jobs ended, or after DRAIN_MAX_MINUTES (work in progress stays on the state volume).
func (r *AgentReconciler) canaryIdle(ctx context.Context, a *v1.Agent, sts *appsv1.StatefulSet) (bool, error) {
	var pod corev1.Pod
	err := r.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: sts.Name + "-0"}, &pod)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !podReady(&pod) || r.Drains.Drained(pod.UID) {
		return true, nil
	}
	since, marked := drainSince(&pod)
	if !marked {
		patch := client.MergeFrom(pod.DeepCopy())
		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}
		pod.Annotations[drainAnnotation] = strconv.FormatInt(r.now().Unix(), 10)
		if err := r.Patch(ctx, &pod, patch); err != nil {
			return false, fmt.Errorf("mark pod for drain: %w", err)
		}
		return false, nil
	}
	return r.now().Sub(since) >= r.D.drainMax(), nil
}

// forgetPreviousTemplate: the gate passed, the previous template is not needed any more.
func (r *AgentReconciler) forgetPreviousTemplate(ctx context.Context, sts *appsv1.StatefulSet) error {
	if _, ok := sts.Annotations[previousTemplateAnnotation]; !ok {
		return nil
	}
	patch := client.MergeFrom(sts.DeepCopy())
	delete(sts.Annotations, previousTemplateAnnotation)
	return r.Patch(ctx, sts, patch)
}
