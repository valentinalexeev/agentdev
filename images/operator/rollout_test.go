package main

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

// rolloutOf reads the agent's status.rollout.
func rolloutOf(t *testing.T, c client.Client, name string) v1.RolloutStatus {
	t.Helper()
	var a v1.Agent
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, &a); err != nil {
		t.Fatal(err)
	}
	if a.Status.Rollout == nil {
		return v1.RolloutStatus{}
	}
	return *a.Status.Rollout
}

// fakeNewPod plays the StatefulSet controller and the kubelet: pod 0 at the StatefulSet's current revision, ready
// since readySince, with the given restart count.
func fakeNewPod(t *testing.T, c client.Client, name string, readySince time.Time, restarts int32) {
	t.Helper()
	ctx := context.Background()
	s := getSTS(t, c, name)
	rev := "rev-" + templateVersionOf(s)
	s.Status.UpdateRevision = rev
	if err := c.Status().Update(ctx, s); err != nil {
		t.Fatal(err)
	}
	_ = c.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "agent-" + name + "-0", Namespace: ns}})
	p := agentPod(name, rev)
	p.UID = types.UID("pod-" + name + "-" + rev)
	p.Annotations = map[string]string{versionAnnotation: templateVersionOf(s)}
	p.CreationTimestamp = metav1.NewTime(readySince)
	p.Status.Conditions[0].LastTransitionTime = metav1.NewTime(readySince)
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "agent", RestartCount: restarts}, {Name: "forge"}}
	if restarts > 0 {
		p.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}
	}
	if err := c.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
}

func alwaysOn(a *v1.Agent) { a.Spec.ScaleToZero = ptr.To(false) }

// three running agents on version A; the operator moves to version B
func rolloutSetup(t *testing.T) (*AgentReconciler, client.Client, *time.Time) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	r, c := setup(t, agent("ann", alwaysOn), agent("bob", alwaysOn), agent("cid", alwaysOn))
	r.Now, r.Drains = func() time.Time { return now }, &DrainSignals{}
	r.Rollout = RolloutConfig{Gate: 2 * time.Minute, GateTimeout: 15 * time.Minute}
	for _, n := range []string{"ann", "bob", "cid"} {
		reconcile(t, r, n)
		fakeNewPod(t, c, n, now.Add(-time.Hour), 0)
		reconcile(t, r, n)
		if p := rolloutOf(t, c, n).Phase; p != RolloutCurrent {
			t.Fatalf("%s on version A: phase %q", n, p)
		}
	}
	r.D.WorkerImage = "worker:B" // the upgrade
	return r, c, &now
}

func reconcileAll(t *testing.T, r *AgentReconciler) {
	for _, n := range []string{"ann", "bob", "cid"} {
		reconcile(t, r, n)
	}
}

func imageOf(t *testing.T, c client.Client, name string) string {
	return getSTS(t, c, name).Spec.Template.Spec.Containers[0].Image
}

func TestRolloutCanaryThenOneAtATime(t *testing.T) {
	r, c, now := rolloutSetup(t)
	r.Rollout.Canary = "bob"
	reconcileAll(t, r)
	if imageOf(t, c, "bob") != "worker:B" || imageOf(t, c, "ann") != "worker:dev" || imageOf(t, c, "cid") != "worker:dev" {
		t.Fatal("only the canary may move first")
	}
	if p := rolloutOf(t, c, "ann"); p.Phase != RolloutWaiting {
		t.Fatalf("ann: %+v, want Waiting for the canary", p)
	}
	// the canary's new pod is ready, but the gate time has not passed
	fakeNewPod(t, c, "bob", *now, 0)
	*now = now.Add(time.Minute)
	reconcileAll(t, r)
	if rolloutOf(t, c, "bob").Phase != RolloutUpdating || imageOf(t, c, "ann") != "worker:dev" {
		t.Fatal("gate not passed yet: nobody else moves")
	}
	*now = now.Add(2 * time.Minute)
	reconcileAll(t, r) // bob passes; ann moves (one at a time), cid waits for the slot
	if rolloutOf(t, c, "bob").Phase != RolloutCurrent {
		t.Fatalf("canary: %+v", rolloutOf(t, c, "bob"))
	}
	reconcileAll(t, r)
	first, second := "ann", "cid"
	if imageOf(t, c, "ann") != "worker:B" {
		first, second = "cid", "ann"
	}
	if imageOf(t, c, first) != "worker:B" || imageOf(t, c, second) != "worker:dev" {
		t.Fatalf("batch of 1: ann %s, cid %s", imageOf(t, c, "ann"), imageOf(t, c, "cid"))
	}
	if p := rolloutOf(t, c, second); p.Phase != RolloutWaiting {
		t.Fatalf("%s: %+v, want Waiting for a slot", second, p)
	}
	fakeNewPod(t, c, first, *now, 0)
	*now = now.Add(3 * time.Minute)
	reconcileAll(t, r)
	reconcileAll(t, r)
	if imageOf(t, c, second) != "worker:B" {
		t.Fatalf("%s did not move after %s passed", second, first)
	}
	fakeNewPod(t, c, second, *now, 0)
	*now = now.Add(3 * time.Minute)
	reconcileAll(t, r)
	for _, n := range []string{"ann", "bob", "cid"} {
		if p := rolloutOf(t, c, n); p.Phase != RolloutCurrent || p.Version != r.D.templateVersion() {
			t.Fatalf("%s: %+v", n, p)
		}
	}
}

// staleAgents plays a lagging controller cache: List of Agents returns a snapshot taken earlier.
type staleAgents struct {
	client.Client
	snap v1.AgentList
}

func (s *staleAgents) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if al, ok := l.(*v1.AgentList); ok {
		s.snap.DeepCopyInto(al)
		return nil
	}
	return s.Client.List(ctx, l, opts...)
}

func TestRolloutSlotIgnoresStaleCache(t *testing.T) {
	r, c, now := rolloutSetup(t)
	r.Rollout.Canary = "bob"
	reconcileAll(t, r)
	fakeNewPod(t, c, "bob", *now, 0)
	*now = now.Add(3 * time.Minute)
	reconcile(t, r, "bob")
	if rolloutOf(t, c, "bob").Phase != RolloutCurrent {
		t.Fatalf("canary: %+v", rolloutOf(t, c, "bob"))
	}
	// the cache keeps this state: ann and cid Waiting, so it never shows the Updating status of the first one to move
	stale := &staleAgents{Client: c}
	if err := c.List(context.Background(), &stale.snap); err != nil {
		t.Fatal(err)
	}
	r.Client, r.Direct = stale, c
	reconcile(t, r, "ann")
	reconcile(t, r, "cid")
	if imageOf(t, c, "ann") != "worker:B" || imageOf(t, c, "cid") != "worker:dev" {
		t.Fatalf("batch of 1 with a stale cache: ann %s, cid %s", imageOf(t, c, "ann"), imageOf(t, c, "cid"))
	}
	if p := rolloutOf(t, c, "cid"); p.Phase != RolloutWaiting {
		t.Fatalf("cid: %+v, want Waiting for a slot", p)
	}
}

func TestRolloutStopsOnFailedCanary(t *testing.T) {
	r, c, now := rolloutSetup(t) // canary: first by name, ann
	reconcileAll(t, r)
	fakeNewPod(t, c, "ann", *now, 2) // the broken image restarts
	reconcileAll(t, r)
	if p := rolloutOf(t, c, "ann"); p.Phase != RolloutFailed || p.Reason == "" {
		t.Fatalf("canary: %+v, want Failed with a reason", p)
	}
	*now = now.Add(time.Hour)
	reconcileAll(t, r)
	for _, n := range []string{"bob", "cid"} {
		if imageOf(t, c, n) != "worker:dev" {
			t.Fatalf("%s moved after the canary failed", n)
		}
		if p := rolloutOf(t, c, n); p.Phase != RolloutHalted {
			t.Fatalf("%s: %+v, want Halted", n, p)
		}
	}
	// rollback: the previous settings are a new version again; the canary moves back first and the rest follow
	r.D.WorkerImage = "worker:dev"
	reconcileAll(t, r)
	if imageOf(t, c, "ann") != "worker:dev" {
		t.Fatal("rollback did not move the canary back")
	}
	if p := rolloutOf(t, c, "bob"); p.Phase == RolloutHalted {
		t.Fatalf("bob still halted after the rollback: %+v", p)
	}
}

func TestRolloutGateTimeout(t *testing.T) {
	r, c, now := rolloutSetup(t)
	reconcileAll(t, r)
	fakeNewPod(t, c, "ann", *now, 0)
	var p corev1.Pod
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "agent-ann-0"}, &p)
	p.Status.Conditions[0].Status = corev1.ConditionFalse
	_ = c.Status().Update(context.Background(), &p)
	*now = now.Add(16 * time.Minute)
	reconcileAll(t, r)
	if st := rolloutOf(t, c, "ann"); st.Phase != RolloutFailed {
		t.Fatalf("never ready: %+v, want Failed", st)
	}
}

func TestStoppedAgentsMoveAfterCanary(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r, c := setup(t, agent("ann", alwaysOn), agent("zed", nil)) // zed scales to zero
	r.Now = func() time.Time { return now }
	r.Rollout = RolloutConfig{Gate: time.Minute}
	reconcile(t, r, "ann")
	reconcile(t, r, "zed")
	fakeNewPod(t, c, "ann", now.Add(-time.Hour), 0)
	s := getSTS(t, c, "zed")
	s.Spec.Replicas = ptr.To[int32](0) // the router stopped it
	_ = c.Update(context.Background(), s)
	reconcile(t, r, "ann")
	reconcile(t, r, "zed")
	r.D.WorkerImage = "worker:B"
	reconcile(t, r, "ann")
	reconcile(t, r, "zed")
	if imageOf(t, c, "zed") != "worker:dev" {
		t.Fatal("a stopped agent must also wait for the canary")
	}
	fakeNewPod(t, c, "ann", now, 0)
	now = now.Add(2 * time.Minute)
	reconcile(t, r, "ann")
	reconcile(t, r, "zed")
	if imageOf(t, c, "zed") != "worker:B" {
		t.Fatal("stopped agent did not move after the canary")
	}
	if *getSTS(t, c, "zed").Spec.Replicas != 0 {
		t.Fatal("moving a stopped agent must not start it")
	}
}

func TestTemplateVersionFollowsSettings(t *testing.T) {
	d := Defaults{WorkerImage: "a"}
	v := d.templateVersion()
	if v != (Defaults{WorkerImage: "a"}).templateVersion() || v == (Defaults{WorkerImage: "b"}).templateVersion() {
		t.Fatal("version must be stable and change with the settings")
	}
	running := func(*v1.Agent) *appsv1.StatefulSet {
		return &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)}}
	}
	if got, _ := (RolloutConfig{Canary: "x"}).canaryOf([]v1.Agent{*agent("b", nil), *agent("a", nil)}, "v", running); got != "a" {
		t.Fatal("unknown canary: the first agent by name")
	}
	_ = appsv1.OnDeleteStatefulSetStrategyType
}

// #577 x #176: an agent held on its old template by the rollout is still stopped by a pause; the hold never keeps a
// paused agent running and never starts it for the gate.
func TestHeldAgentStillPauses(t *testing.T) {
	r, c, _ := rolloutSetup(t)
	r.Rollout.Canary = "bob"
	reconcileAll(t, r)
	if p := rolloutOf(t, c, "ann").Phase; p != RolloutWaiting {
		t.Fatalf("ann: %q, want Waiting", p)
	}
	var a v1.Agent
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "ann"}, &a); err != nil {
		t.Fatal(err)
	}
	a.Spec.Paused = true
	if err := c.Update(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, "ann")
	s := getSTS(t, c, "ann")
	if s.Spec.Replicas == nil || *s.Spec.Replicas != 0 {
		t.Fatalf("held and paused: replicas %v, want 0", s.Spec.Replicas)
	}
	if s.Annotations["agentdev/paused"] != "true" || imageOf(t, c, "ann") != "worker:dev" {
		t.Fatalf("held and paused: annotations %v image %s", s.Annotations, imageOf(t, c, "ann"))
	}
}

// #262 review: a paused or blocked agent is never the canary; a stopped (scaled-to-zero) agent is eligible.
func TestCanarySkipsIneligibleAgents(t *testing.T) {
	sts := map[string]*appsv1.StatefulSet{
		"ann": {ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"agentdev/blocked": "true"}}, Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)}},
		"bob": {Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)}},
		"cid": {Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](0)}},
		"dan": {Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)}},
		"eve": {ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"agentdev/paused": "true"}}, Spec: appsv1.StatefulSetSpec{Replicas: ptr.To[int32](0)}},
	}
	of := func(a *v1.Agent) *appsv1.StatefulSet { return sts[a.Name] }
	paused := func(a *v1.Agent) { a.Spec.Paused = true }
	agents := []v1.Agent{*agent("eve", nil), *agent("dan", nil), *agent("cid", nil), *agent("bob", paused), *agent("ann", nil)}
	pick := func(cfg RolloutConfig, list []v1.Agent) string { n, _ := cfg.canaryOf(list, "v", of); return n }
	if got := pick(RolloutConfig{}, agents); got != "cid" {
		t.Fatalf("canary %q, want cid (ann blocked, bob paused; cid stopped but eligible)", got)
	}
	for _, c := range []string{"ann", "bob", "eve"} {
		if got := pick(RolloutConfig{Canary: c}, agents); got != "cid" {
			t.Fatalf("configured canary %s is paused or blocked: got %q, want cid", c, got)
		}
	}
	if got := pick(RolloutConfig{Canary: "dan"}, agents); got != "dan" {
		t.Fatalf("eligible configured canary: got %q", got)
	}
	if got := pick(RolloutConfig{}, []v1.Agent{agents[0], agents[3], agents[4]}); got != "" {
		t.Fatalf("every agent paused or blocked: got %q, want none", got)
	}
}

// #262 review: a paused configured canary does not let the fleet move ungated; the next eligible agent is the canary
// and the others wait for its health gate.
func TestPausedCanaryIsReplaced(t *testing.T) {
	r, c, now := rolloutSetup(t)
	r.Rollout.Canary = "ann"
	var a v1.Agent
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "ann"}, &a); err != nil {
		t.Fatal(err)
	}
	a.Spec.Paused = true
	if err := c.Update(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	reconcileAll(t, r)
	reconcileAll(t, r)
	if imageOf(t, c, "ann") != "worker:dev" || imageOf(t, c, "bob") != "worker:B" || imageOf(t, c, "cid") != "worker:dev" {
		t.Fatalf("paused canary: ann %s bob %s cid %s, want only bob moved", imageOf(t, c, "ann"), imageOf(t, c, "bob"), imageOf(t, c, "cid"))
	}
	for _, n := range []string{"ann", "cid"} {
		if p := rolloutOf(t, c, n); p.Phase != RolloutWaiting {
			t.Fatalf("%s: %+v, want Waiting for the canary bob", n, p)
		}
	}
	fakeNewPod(t, c, "bob", *now, 0)
	*now = now.Add(3 * time.Minute)
	reconcileAll(t, r)
	reconcileAll(t, r)
	if rolloutOf(t, c, "bob").Reason != reasonGatePassed || imageOf(t, c, "cid") != "worker:B" {
		t.Fatalf("after bob passed: bob %+v, cid %s", rolloutOf(t, c, "bob"), imageOf(t, c, "cid"))
	}
}

// #262 review F1: an idle scale-to-zero fleet (every agent stopped, the default) still upgrades: the canary is started
// for the gate, passes it, is stopped again, and the stopped agents then move without being started.
func TestIdleFleetCompletesRollout(t *testing.T) {
	r, c, now := rolloutSetup(t)
	for _, n := range []string{"ann", "bob", "cid"} {
		var a v1.Agent
		_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: n}, &a)
		a.Spec.ScaleToZero = nil // the default: the router owns replicas
		if err := c.Update(context.Background(), &a); err != nil {
			t.Fatal(err)
		}
		s := getSTS(t, c, n)
		s.Spec.Replicas = ptr.To[int32](0) // idle: the router stopped it
		if err := c.Update(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		_ = c.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "agent-" + n + "-0", Namespace: ns}})
	}
	reconcileAll(t, r)
	reconcileAll(t, r)
	if imageOf(t, c, "ann") != "worker:B" || *getSTS(t, c, "ann").Spec.Replicas != 1 {
		t.Fatalf("canary ann: image %s replicas %d, want started on worker:B", imageOf(t, c, "ann"), *getSTS(t, c, "ann").Spec.Replicas)
	}
	if st := rolloutOf(t, c, "ann"); st.Phase != RolloutUpdating || !st.Canary || !st.StartedForGate {
		t.Fatalf("canary ann: %+v, want Updating canary startedForGate", st)
	}
	for _, n := range []string{"bob", "cid"} {
		if imageOf(t, c, n) != "worker:dev" || rolloutOf(t, c, n).Phase != RolloutWaiting {
			t.Fatalf("%s moved before the gate: %s %+v", n, imageOf(t, c, n), rolloutOf(t, c, n))
		}
	}
	fakeNewPod(t, c, "ann", *now, 0)
	*now = now.Add(3 * time.Minute)
	reconcileAll(t, r)
	reconcileAll(t, r)
	if st := rolloutOf(t, c, "ann"); st.Reason != reasonGatePassed {
		t.Fatalf("canary ann: %+v, want gate passed", st)
	}
	// #262 review F4: the operator does not force 0 after a passed gate; the idle path (router /idle) stops it, so a
	// job the router woke it for during the gate is never killed
	if st := rolloutOf(t, c, "ann"); st.StartedForGate {
		t.Fatalf("canary ann: %+v, startedForGate must be cleared after the gate passed", st)
	}
	if n := *getSTS(t, c, "ann").Spec.Replicas; n != 1 || !podExists(t, c, "ann") {
		t.Fatalf("canary ann: replicas %d after the gate, want 1 (handed to the idle path, pod kept)", n)
	}
	for _, n := range []string{"bob", "cid"} {
		if imageOf(t, c, n) != "worker:B" || *getSTS(t, c, n).Spec.Replicas != 0 {
			t.Fatalf("%s: image %s replicas %d, want worker:B and still stopped", n, imageOf(t, c, n), *getSTS(t, c, n).Spec.Replicas)
		}
	}
}

// NoCanary now means every agent is paused or blocked: nobody moves.
func TestNoCanaryHoldsRollout(t *testing.T) {
	r, c, _ := rolloutSetup(t)
	for _, n := range []string{"ann", "bob", "cid"} {
		var a v1.Agent
		_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: n}, &a)
		a.Spec.Paused = true
		if err := c.Update(context.Background(), &a); err != nil {
			t.Fatal(err)
		}
	}
	reconcileAll(t, r)
	reconcileAll(t, r)
	for _, n := range []string{"ann", "bob", "cid"} {
		if imageOf(t, c, n) != "worker:dev" || *getSTS(t, c, n).Spec.Replicas != 0 {
			t.Fatalf("%s moved or started without a canary", n)
		}
		if p := rolloutOf(t, c, n); p.Phase != RolloutWaiting || !strings.HasPrefix(p.Reason, reasonNoCanary) {
			t.Fatalf("%s: %+v, want Waiting NoCanary", n, p)
		}
	}
}

// #262 review F2: the canary is sticky. Paused mid-gate, it stays the canary and the rollout holds (CanaryPaused);
// no second agent takes the unproven template. A fresh reconciler (operator restart) keeps the same canary.
func TestCanaryStickyWhenPausedMidGate(t *testing.T) {
	r, c, now := rolloutSetup(t)
	reconcileAll(t, r)
	if st := rolloutOf(t, c, "ann"); st.Phase != RolloutUpdating || !st.Canary {
		t.Fatalf("ann: %+v, want Updating canary", st)
	}
	var a v1.Agent
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "ann"}, &a)
	a.Spec.Paused = true
	if err := c.Update(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	_ = c.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "agent-ann-0", Namespace: ns}})
	r2 := &AgentReconciler{Client: r.Client, Direct: r.Direct, D: r.D, Rollout: r.Rollout, Now: r.Now, Drains: &DrainSignals{}} // restart
	for _, rr := range []*AgentReconciler{r, r2} {
		reconcileAll(t, rr)
		reconcileAll(t, rr)
		for _, n := range []string{"bob", "cid"} {
			if imageOf(t, c, n) != "worker:dev" {
				t.Fatalf("%s moved while the canary ann is paused mid-gate", n)
			}
			if p := rolloutOf(t, c, n); p.Phase != RolloutWaiting || !strings.HasPrefix(p.Reason, reasonCanaryPaused) {
				t.Fatalf("%s: %+v, want Waiting CanaryPaused", n, p)
			}
		}
		if st := rolloutOf(t, c, "ann"); st.Phase != RolloutUpdating || !st.Canary || !strings.HasPrefix(st.Reason, reasonCanaryPaused) {
			t.Fatalf("ann: %+v, want Updating canary CanaryPaused", st)
		}
		if *getSTS(t, c, "ann").Spec.Replicas != 0 {
			t.Fatal("a paused canary must stay stopped")
		}
	}
	// resumed: ann continues its gate, then the fleet moves
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "ann"}, &a)
	a.Spec.Paused = false
	_ = c.Update(context.Background(), &a)
	reconcileAll(t, r2)
	fakeNewPod(t, c, "ann", *now, 0)
	*now = now.Add(3 * time.Minute)
	reconcileAll(t, r2)
	reconcileAll(t, r2)
	if rolloutOf(t, c, "ann").Reason != reasonGatePassed || imageOf(t, c, "bob") != "worker:B" {
		t.Fatalf("after resume: ann %+v bob %s", rolloutOf(t, c, "ann"), imageOf(t, c, "bob"))
	}
}

// #262 review: max_unavailable is capped at max(1, agents-1).
func TestMaxUnavailableCapped(t *testing.T) {
	for _, tc := range []struct{ set, agents, want int }{
		{1, 3, 1}, {2, 3, 2}, {3, 3, 2}, {10, 3, 2}, {5, 2, 1}, {5, 1, 1}, {5, 0, 1}, {1, 1, 1},
	} {
		if got := (RolloutConfig{MaxUnavailable: tc.set}).withDefaults().effectiveMaxUnavailable(tc.agents); got != tc.want {
			t.Errorf("max_unavailable %d with %d agents: %d, want %d", tc.set, tc.agents, got, tc.want)
		}
	}
}

// #262 review: the slot check uses the capped value: with 3 agents and max_unavailable 10, two updating agents fill
// every slot (cap 2), so the third waits.
func TestMayMoveUsesCappedSlots(t *testing.T) {
	r := &AgentReconciler{D: Defaults{WorkerImage: "w"}, Rollout: RolloutConfig{MaxUnavailable: 10}}
	ver := r.D.templateVersion()
	with := func(n, phase, reason string) v1.Agent {
		a := agent(n, nil)
		a.Status.Rollout = &v1.RolloutStatus{Version: ver, Phase: phase, Reason: reason}
		return *a
	}
	// 3 agents, max_unavailable 10: cap 2. Canary ann passed; bob updating: cid may move (busy 1 < 2)
	agents := []v1.Agent{with("ann", RolloutCurrent, reasonGatePassed), with("bob", RolloutUpdating, ""), with("cid", RolloutWaiting, "")}
	if ok, phase, _ := r.mayMove(&agents[2], agents, "ann", false, true); !ok {
		t.Fatalf("cap 2, busy 1: want move, got %s", phase)
	}
	agents[0].Status.Rollout.Phase = RolloutUpdating
	agents = append(agents, with("dan", RolloutCurrent, reasonGatePassed)) // 4 agents: cap 3, busy 2: cid moves
	if ok, _, _ := r.mayMove(&agents[2], agents, "dan", false, true); !ok {
		t.Fatal("4 agents, cap 3, busy 2: want move")
	}
	// 4 agents, max_unavailable 2: busy 2 fills the slots
	r.Rollout.MaxUnavailable = 2
	if ok, phase, _ := r.mayMove(&agents[2], agents, "dan", false, true); ok || phase != RolloutWaiting {
		t.Fatalf("max 2, busy 2: want Waiting, got %v %s", ok, phase)
	}
	// a Current without a passed gate (no pod) does not open the fleet
	r.Rollout.MaxUnavailable = 1
	nopod := []v1.Agent{with("ann", RolloutCurrent, "no pod: the next start uses the new template"), with("bob", RolloutWaiting, "")}
	if ok, phase, _ := r.mayMove(&nopod[1], nopod, "", false, true); ok || phase != RolloutWaiting {
		t.Fatalf("podless Current, no canary: want Waiting NoCanary, got %v %s", ok, phase)
	}
	if ok, _, reason := r.mayMove(&nopod[1], nopod, "ann", true, true); ok || !strings.HasPrefix(reason, reasonCanaryPaused) {
		t.Fatalf("held canary: want CanaryPaused, got %v %s", ok, reason)
	}
}

func podExists(t *testing.T, c client.Client, name string) bool {
	t.Helper()
	return !podGone(t, c, name)
}

// idleFleet: three scale-to-zero agents, stopped, on version A; the operator moves to version B.
func idleFleet(t *testing.T) (*AgentReconciler, client.Client, *time.Time) {
	t.Helper()
	r, c, now := rolloutSetup(t)
	for _, n := range []string{"ann", "bob", "cid"} {
		var a v1.Agent
		_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: n}, &a)
		a.Spec.ScaleToZero = nil
		if err := c.Update(context.Background(), &a); err != nil {
			t.Fatal(err)
		}
		s := getSTS(t, c, n)
		s.Spec.Replicas = ptr.To[int32](0)
		if err := c.Update(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		_ = c.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "agent-" + n + "-0", Namespace: ns}})
	}
	reconcileAll(t, r)
	reconcileAll(t, r)
	if st := rolloutOf(t, c, "ann"); !st.StartedForGate || *getSTS(t, c, "ann").Spec.Replicas != 1 || imageOf(t, c, "ann") != "worker:B" {
		t.Fatalf("canary ann: %+v, want started for the gate on worker:B", st)
	}
	return r, c, now
}

// assertRolledBack: the failed canary is at 0 replicas on its old template, Failed with a reason, the rest Halted.
func assertRolledBack(t *testing.T, r *AgentReconciler, c client.Client, why string) {
	t.Helper()
	st := rolloutOf(t, c, "ann")
	if st.Phase != RolloutFailed || !strings.Contains(st.Reason, why) || !strings.Contains(st.Reason, "previous template") || st.StartedForGate {
		t.Fatalf("canary ann: %+v, want Failed (%s), back on the previous template, mark cleared", st, why)
	}
	s := getSTS(t, c, "ann")
	if *s.Spec.Replicas != 0 || imageOf(t, c, "ann") != "worker:dev" || templateVersionOf(s) == r.D.templateVersion() {
		t.Fatalf("canary ann: replicas %d image %s, want 0 on the old template", *s.Spec.Replicas, imageOf(t, c, "ann"))
	}
	if _, ok := s.Annotations[previousTemplateAnnotation]; ok {
		t.Fatal("the previous template annotation must be removed after the rollback")
	}
	for _, n := range []string{"bob", "cid"} {
		if imageOf(t, c, n) != "worker:dev" || rolloutOf(t, c, n).Phase != RolloutHalted {
			t.Fatalf("%s: %s %+v, want Halted on worker:dev", n, imageOf(t, c, n), rolloutOf(t, c, n))
		}
	}
}

// #262 review F3: a canary started from zero that crash-loops goes back to 0 on its old template.
func TestCrashLoopCanaryStartedForGateRollsBack(t *testing.T) {
	r, c, now := idleFleet(t)
	fakeNewPod(t, c, "ann", *now, 3) // exits at start: crash loop, never idle
	var p corev1.Pod
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "agent-ann-0"}, &p)
	p.Status.Conditions[0].Status = corev1.ConditionFalse
	_ = c.Status().Update(context.Background(), &p)
	reconcileAll(t, r)
	reconcileAll(t, r)
	assertRolledBack(t, r, c, "exited 1")
	*now = now.Add(time.Hour)
	reconcileAll(t, r)
	assertRolledBack(t, r, c, "exited 1")
}

// #262 review F3: a canary started from zero that stays Pending times out and goes back to 0 on its old template.
func TestPendingCanaryStartedForGateRollsBack(t *testing.T) {
	r, c, now := idleFleet(t)
	fakeNewPod(t, c, "ann", *now, 0)
	var p corev1.Pod
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "agent-ann-0"}, &p)
	p.Status.Phase = corev1.PodPending
	p.Status.Conditions[0].Status = corev1.ConditionFalse
	_ = c.Status().Update(context.Background(), &p)
	*now = now.Add(16 * time.Minute)
	reconcileAll(t, r)
	reconcileAll(t, r)
	assertRolledBack(t, r, c, "not ready")
}

// #262 review F3: an operator restart mid-gate keeps startedForGate (status), so the failed canary is still stopped.
func TestOperatorRestartMidGateStillStopsCanary(t *testing.T) {
	r, c, now := idleFleet(t)
	r2 := &AgentReconciler{Client: r.Client, Direct: r.Direct, D: r.D, Rollout: r.Rollout, Now: r.Now, Drains: &DrainSignals{}}
	reconcileAll(t, r2) // the new operator, still mid-gate
	if st := rolloutOf(t, c, "ann"); !st.StartedForGate || st.Phase != RolloutUpdating {
		t.Fatalf("after restart: %+v, want Updating startedForGate", st)
	}
	fakeNewPod(t, c, "ann", *now, 2)
	var p corev1.Pod
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "agent-ann-0"}, &p)
	p.Status.Conditions[0].Status = corev1.ConditionFalse // crash loop: not ready
	_ = c.Status().Update(context.Background(), &p)
	reconcileAll(t, r2)
	reconcileAll(t, r2)
	assertRolledBack(t, r2, c, "exited 1")
}

// #262 review F3+F4: a canary the router woke for real work during the gate is drained, not killed, after a failed
// gate: replicas stay 1 until its jobs ended, then 0.
func TestFailedCanaryWithJobIsDrainedNotKilled(t *testing.T) {
	r, c, now := idleFleet(t)
	fakeNewPod(t, c, "ann", now.Add(-time.Minute), 0) // ready, running a job
	r.Rollout.Gate = time.Hour
	reconcileAll(t, r)
	// the agent container restarts once but is ready again and still running its job
	var p corev1.Pod
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "agent-ann-0"}, &p)
	p.Status.ContainerStatuses[1].RestartCount = 1
	_ = c.Status().Update(context.Background(), &p)
	reconcileAll(t, r)
	if st := rolloutOf(t, c, "ann"); st.Phase != RolloutFailed || !st.StartedForGate {
		t.Fatalf("ann: %+v, want Failed, still marked until it is stopped", st)
	}
	if *getSTS(t, c, "ann").Spec.Replicas != 1 || !podExists(t, c, "ann") {
		t.Fatal("a ready canary with a running job was stopped without a drain")
	}
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "agent-ann-0"}, &p)
	if _, marked := drainSince(&p); !marked {
		t.Fatal("the canary pod was not marked for drain")
	}
	withRevision(t, c, "ann", "rev-old") // the StatefulSet controller saw the restored template
	r.Drains.Mark(p.UID, *now)            // the job ended: the sidecar reported drained
	reconcileAll(t, r)                    // the drain (#174) replaces the pod
	reconcileAll(t, r)                    // no pod: back to 0
	if st := rolloutOf(t, c, "ann"); st.StartedForGate || *getSTS(t, c, "ann").Spec.Replicas != 0 {
		t.Fatalf("after the drain: %+v replicas %d, want 0 and mark cleared", st, *getSTS(t, c, "ann").Spec.Replicas)
	}
}

// #262 review F4: a canary the router woke for real work during the gate keeps running after the gate passed.
func TestPassedCanaryWithJobKeepsRunning(t *testing.T) {
	r, c, now := idleFleet(t)
	fakeNewPod(t, c, "ann", *now, 0) // woken for a job too
	*now = now.Add(3 * time.Minute)
	reconcileAll(t, r)
	reconcileAll(t, r)
	if st := rolloutOf(t, c, "ann"); st.Reason != reasonGatePassed || st.StartedForGate {
		t.Fatalf("ann: %+v", st)
	}
	if *getSTS(t, c, "ann").Spec.Replicas != 1 || !podExists(t, c, "ann") {
		t.Fatal("the passed canary was stopped while it may run a job")
	}
	if _, ok := getSTS(t, c, "ann").Annotations[previousTemplateAnnotation]; ok {
		t.Fatal("previous template kept after a passed gate")
	}
}
