package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// #568: only the starter or an admin removes, only an ended session, and a removed one is gone for everyone.
func TestChatRemoveEnded(t *testing.T) {
	e := newChatEnv(t)
	sid := e.start(t)
	if w := e.call("POST", "/api/sessions/"+sid+"/remove", "writer", ""); w.Code != http.StatusConflict {
		t.Fatalf("remove live: %d %s", w.Code, w.Body)
	}
	if w := e.call("DELETE", "/api/sessions/"+sid, "writer", ""); w.Code != 200 {
		t.Fatalf("end: %d", w.Code)
	}
	// the repo admin did not start it and is not in the admin group; the reader neither
	for _, tok := range []string{"reader", "admin"} {
		if w := e.call("POST", "/api/sessions/"+sid+"/remove", tok, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", tok, w.Code, w.Body)
		}
	}
	if w := e.call("GET", "/api/sessions/"+sid, "writer", ""); !strings.Contains(w.Body.String(), `"canRemove":true`) {
		t.Errorf("starter view: %s", w.Body)
	}
	if w := e.call("GET", "/api/sessions/"+sid, "reader", ""); !strings.Contains(w.Body.String(), `"canRemove":false`) {
		t.Errorf("reader view: %s", w.Body)
	}
	if w := e.call("POST", "/api/sessions/"+sid+"/remove", "writer", ""); w.Code != 200 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if a := e.lastAudit(t); a.Action != "chat-remove" || a.Result != "ok" {
		t.Errorf("audit: %+v", a)
	}
	for _, tok := range []string{"writer", "reader", "group"} {
		if w := e.call("GET", "/api/sessions/"+sid, tok, ""); w.Code != 404 {
			t.Errorf("%s still sees it: %d", tok, w.Code)
		}
		if w := e.call("GET", "/api/sessions", tok, ""); strings.Contains(w.Body.String(), sid) {
			t.Errorf("%s still lists it", tok)
		}
	}
	// the transcript stays in the store until the prune (append-only)
	if len(e.events(t, sid)) == 0 {
		t.Error("transcript deleted")
	}
	if w := e.call("POST", "/api/sessions/"+sid+"/remove", "writer", ""); w.Code != 404 {
		t.Errorf("second remove: %d", w.Code)
	}
}

func TestChatAdminRemovesAny(t *testing.T) {
	e := newChatEnv(t)
	sid := e.start(t)
	_ = e.c.store.EndSession(context.Background(), sid, "x", time.Now())
	if w := e.call("POST", "/api/sessions/"+sid+"/remove", "group", ""); w.Code != 200 {
		t.Fatalf("admin remove: %d %s", w.Code, w.Body)
	}
}

func TestChatRemoveEndedBulk(t *testing.T) {
	e := newChatEnv(t)
	a, b, live := e.start(t), e.start(t), e.start(t)
	_ = e.c.store.EndSession(context.Background(), a, "x", time.Now())
	_ = e.c.store.EndSession(context.Background(), b, "x", time.Now())
	// someone else's ended session
	ended := time.Now()
	_ = e.store.CreateSession(context.Background(), chatSession{ID: "chat-alice-0000beef", Agent: "alice", Repo: "owner/x", Forge: "gitea", StartedBy: "rita", StartedAt: time.Now(), EndedAt: &ended})
	if w := e.call("POST", "/api/sessions/remove-ended", "writer", `{"all":true}`); w.Code != 403 {
		t.Errorf("all as non-admin: %d", w.Code)
	}
	w := e.call("POST", "/api/sessions/remove-ended", "writer", "")
	var r struct{ Removed int }
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	if w.Code != 200 || r.Removed != 2 {
		t.Fatalf("own bulk: %d %s", w.Code, w.Body)
	}
	if s, _ := e.store.GetSession(context.Background(), live); s.RemovedAt != nil {
		t.Error("live session removed")
	}
	if s, _ := e.store.GetSession(context.Background(), "chat-alice-0000beef"); s.RemovedAt != nil {
		t.Error("other person's session removed")
	}
	w = e.call("POST", "/api/sessions/remove-ended", "group", `{"all":true}`)
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	if w.Code != 200 || r.Removed != 1 {
		t.Fatalf("admin bulk: %d %s", w.Code, w.Body)
	}
	if w := e.call("POST", "/api/sessions/remove-ended", "writer", `{"x":1}`); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
}

// #568 reaper: a stuck start ends as start-failed; a live session that answered is never touched; the Job of an
// ended session goes after the grace time; a second run changes nothing.
func TestChatReaper(t *testing.T) {
	e := newChatEnv(t)
	e.c.cfg.StartTimeout, e.c.cfg.ReapGrace = time.Minute, time.Minute
	e.c.stopPump("") // no-op
	active := e.start(t)
	e.server.mu.Lock()
	e.server.add("ready", "", map[string]any{})
	e.server.mu.Unlock()
	e.c.pumpOnce(active)
	// a stuck one: created directly, the cluster says not ready
	stuck := "chat-alice-0000dead"
	_ = e.store.CreateSession(context.Background(), chatSession{ID: stuck, Agent: "alice", Repo: "owner/x", Forge: "gitea", StartedBy: "wendy", StartedAt: time.Now().UTC()})
	e.cluster.mu.Lock()
	e.cluster.started = append(e.cluster.started, chatSession{ID: stuck})
	e.cluster.mu.Unlock()
	addr := &notReady{fakeChatCluster: e.cluster, id: stuck}
	e.c.cluster = addr

	// before the timeout: nothing
	if s, j := e.c.reapOnce(context.Background()); s != 0 || j != 0 {
		t.Fatalf("early reap: %d %d", s, j)
	}
	later := time.Now().UTC().Add(10 * time.Minute)
	e.c.nowFn = func() time.Time { return later }
	if s, _ := e.c.reapOnce(context.Background()); s != 1 {
		t.Fatalf("stuck not reaped: %d", s)
	}
	st, _ := e.store.GetSession(context.Background(), stuck)
	if st.EndedAt == nil || st.EndedReason != "start-failed" {
		t.Fatalf("stuck session: %+v", st)
	}
	if a, _ := e.store.GetSession(context.Background(), active); a.EndedAt != nil {
		t.Fatal("active session ended by the reaper")
	}
	e.cluster.mu.Lock()
	for _, id := range e.cluster.stopped {
		if id == active {
			t.Error("active Job deleted")
		}
	}
	e.cluster.mu.Unlock()
	// an ended session whose Job was left behind: deleted after the grace time, once
	_ = e.store.EndSession(context.Background(), active, "idle", later)
	if _, j := e.c.reapOnce(context.Background()); j != 0 {
		t.Fatal("Job deleted inside the grace time")
	}
	e.c.nowFn = func() time.Time { return later.Add(5 * time.Minute) }
	if _, j := e.c.reapOnce(context.Background()); j != 1 {
		t.Fatalf("leftover Job not deleted: %d", j)
	}
	if s, j := e.c.reapOnce(context.Background()); s != 0 || j != 0 {
		t.Fatalf("not idempotent: %d %d", s, j)
	}
}

// notReady: the session stuck has a Job but no ready pod.
type notReady struct {
	*fakeChatCluster
	id string
}

func (n *notReady) SessionAddr(ctx context.Context, id string) (string, error) {
	if id == n.id {
		return "", nil
	}
	return n.fakeChatCluster.SessionAddr(ctx, id)
}

// #568: a pod whose chat container exited (sidecar still running) is a gone session; SessionJobs lists console Jobs only.
func TestChatKubeExitedAndJobs(t *testing.T) {
	lbl := map[string]string{"app": "agent-chat", "agentdev/console": "true", "session": "chat-a-0000abcd"}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns", Labels: lbl},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "chat", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}},
			{Name: "forge", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
	jobs := []*batchv1.Job{
		{ObjectMeta: metav1.ObjectMeta{Name: "chat-a-0000abcd", Namespace: "ns", Labels: map[string]string{"app": "agent-chat", "agentdev/console": "true"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "chat-cli-x", Namespace: "ns", Labels: map[string]string{"app": "agent-chat"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "ns"}},
	}
	k := &kubeChat{c: fake.NewSimpleClientset(pod, jobs[0], jobs[1], jobs[2]), cfg: chatJobConfig{Namespace: "ns"}}
	if _, err := k.SessionAddr(context.Background(), "chat-a-0000abcd"); err != errChatGone {
		t.Errorf("exited chat container: %v", err)
	}
	js, err := k.SessionJobs(context.Background())
	if err != nil || len(js) != 1 || js[0].ID != "chat-a-0000abcd" {
		t.Errorf("jobs: %v %+v", err, js)
	}
}
