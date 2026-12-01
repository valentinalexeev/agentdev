package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// fakeMergeTokens: "merge-<agent>" is that agent's merge audit token; "broker-alice" and "proxy-alice" are alice's
// tokens of the other audiences (TokenReview with audience agentdev-merge-audit refuses them); anything else is
// refused; "down" is an API server error.
type fakeMergeTokens struct{}

func (fakeMergeTokens) MergeAgent(_ context.Context, tok string) (string, error) {
	if tok == "down" {
		return "", context.DeadlineExceeded
	}
	if a, ok := strings.CutPrefix(tok, "merge-"); ok {
		return a, nil
	}
	return "", errMergeToken
}

// review of #641: the agent container shares the pod address, so a record needs the sidecar's merge audit token;
// each refusal writes nothing
func TestMergeAuditTokenRefusals(t *testing.T) {
	m := &memAudit{}
	withAuditDB(t, m)
	old := auditOut
	auditOut = &bytes.Buffer{}
	t.Cleanup(func() { auditOut = old })
	_, wr := detailEnv(t)
	in := mergeIngest(wr.store.(agentLister), fakePodIPs{"alice": {"10.0.0.1"}, "bob": {"10.0.0.2"}}, fakeMergeTokens{})
	for _, c := range []struct {
		name, auth string
		code       int
	}{
		{"no token", "", 401},
		{"empty bearer", "Bearer ", 401},
		{"basic auth", "Basic bWVyZ2UtYWxpY2U=", 401},
		{"token without Bearer", "merge-alice", 401},
		{"broker token (audience credential-broker)", "Bearer broker-alice", 401},
		{"claude-proxy token", "Bearer proxy-alice", 401},
		{"garbage", "Bearer x.y.z", 401},
		{"another agent's token", "Bearer merge-bob", 403},
		{"token review unavailable", "Bearer down", 503},
	} {
		r := httptest.NewRequest("POST", "/internal/merges/alice", strings.NewReader(mergeRecord))
		r.SetPathValue("agent", "alice")
		r.RemoteAddr = "10.0.0.1:5555"
		if c.auth != "" {
			r.Header.Set("Authorization", c.auth)
		}
		w := httptest.NewRecorder()
		in.ServeHTTP(w, r)
		if w.Code != c.code {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.code)
		}
	}
	// bob's own token from alice's pod address: the token names bob, the address is not bob's
	r := httptest.NewRequest("POST", "/internal/merges/bob", strings.NewReader(mergeRecord))
	r.SetPathValue("agent", "bob")
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("Authorization", "Bearer merge-bob")
	w := httptest.NewRecorder()
	in.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("bob's token from alice's pod: %d", w.Code)
	}
	if len(m.rows) != 0 {
		t.Fatalf("a refused record was stored: %d entries", len(m.rows))
	}
	// no reviewer configured (nil): refused, never open
	in = mergeIngest(wr.store.(agentLister), fakePodIPs{"alice": {"10.0.0.1"}}, nil)
	r = httptest.NewRequest("POST", "/internal/merges/alice", strings.NewReader(mergeRecord))
	r.SetPathValue("agent", "alice")
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("Authorization", "Bearer merge-alice")
	w = httptest.NewRecorder()
	in.ServeHTTP(w, r)
	if w.Code != 401 || len(m.rows) != 0 {
		t.Fatalf("without a token reviewer: %d, %d rows", w.Code, len(m.rows))
	}
}

// the TokenReview mapping: authenticated, the merge audit audience, and a service account agent-<name> of the agents
// namespace; nothing else maps to an agent
func TestMergeAgentFromReview(t *testing.T) {
	ok := authv1.TokenReviewStatus{Authenticated: true, Audiences: []string{mergeAuditAudience},
		User: authv1.UserInfo{Username: "system:serviceaccount:coding-agents:agent-alice"}}
	if a, err := mergeAgentFromReview(ok, "coding-agents"); err != nil || a != "alice" {
		t.Fatalf("own token: %q %v", a, err)
	}
	for name, mut := range map[string]func(*authv1.TokenReviewStatus){
		"not authenticated":     func(s *authv1.TokenReviewStatus) { s.Authenticated = false },
		"error":                 func(s *authv1.TokenReviewStatus) { s.Error = "x" },
		"broker audience":       func(s *authv1.TokenReviewStatus) { s.Audiences = []string{"credential-broker"} },
		"claude-proxy audience": func(s *authv1.TokenReviewStatus) { s.Audiences = []string{"claude-proxy"} },
		"no audience":           func(s *authv1.TokenReviewStatus) { s.Audiences = nil },
		"other namespace":       func(s *authv1.TokenReviewStatus) { s.User.Username = "system:serviceaccount:other:agent-alice" },
		"not an agent account":  func(s *authv1.TokenReviewStatus) { s.User.Username = "system:serviceaccount:coding-agents:default" },
		"api service account": func(s *authv1.TokenReviewStatus) {
			s.User.Username = "system:serviceaccount:agentdev-platform:agentdev-api"
		},
		"bad agent name":         func(s *authv1.TokenReviewStatus) { s.User.Username = "system:serviceaccount:coding-agents:agent-Bad_x" },
		"a user, not an account": func(s *authv1.TokenReviewStatus) { s.User.Username = "alice" },
		"empty agent name":       func(s *authv1.TokenReviewStatus) { s.User.Username = "system:serviceaccount:coding-agents:agent-" },
	} {
		st := ok
		st.Audiences = append([]string(nil), ok.Audiences...)
		mut(&st)
		if a, err := mergeAgentFromReview(st, "coding-agents"); err != errMergeToken || a != "" {
			t.Errorf("%s: %q %v", name, a, err)
		}
	}
}

// kubeMergeReviewer asks the API server with the merge audit audience only
func TestKubeMergeReviewerAudience(t *testing.T) {
	c := fake.NewSimpleClientset()
	var asked []string
	c.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		tr := a.(k8stesting.CreateAction).GetObject().(*authv1.TokenReview)
		asked = tr.Spec.Audiences
		tr.Status = authv1.TokenReviewStatus{Authenticated: tr.Spec.Token == "good", Audiences: tr.Spec.Audiences,
			User: authv1.UserInfo{Username: "system:serviceaccount:coding-agents:agent-alice"}}
		return true, tr, nil
	})
	k := &kubeMergeReviewer{c: c, ns: "coding-agents"}
	if a, err := k.MergeAgent(context.Background(), "good"); err != nil || a != "alice" {
		t.Fatalf("good: %q %v", a, err)
	}
	if len(asked) != 1 || asked[0] != "agentdev-merge-audit" {
		t.Fatalf("audiences asked: %v", asked)
	}
	if _, err := k.MergeAgent(context.Background(), "bad"); err != errMergeToken {
		t.Fatalf("bad: %v", err)
	}
}

const mergeRecord = `{"repo":"owner/x","pr":12,"sha":"0123456789abcdef0123456789abcdef01234567","base":"main","method":"merge",` +
	`"approver":"Wendy","reviewer":"rev-bot","checks":["ci: success"],"mergeCommit":"89abcdef0123456789abcdef0123456789abcdef","result":"merged"}`

// a refusal by the sidecar (#608): no reviewer line for the head
const refusalRecord = `{"repo":"owner/x","pr":12,"sha":"0123456789abcdef0123456789abcdef01234567","base":"main","method":"merge",` +
	`"approver":"Wendy","checks":null,"result":"refused","reason":"merge refused: no comment starting with \"Reviewer: OK at 0123\""}`

func TestMergeAuditIngest(t *testing.T) {
	m := &memAudit{}
	withAuditDB(t, m)
	var out bytes.Buffer
	old := auditOut
	auditOut = &out
	t.Cleanup(func() { auditOut = old })
	_, wr := detailEnv(t)
	in := mergeIngest(wr.store.(agentLister), fakePodIPs{"alice": {"10.0.0.1"}, "bob": {"10.0.0.2"}}, fakeMergeTokens{})
	post := func(from, agent, body string) int {
		r := httptest.NewRequest("POST", "/internal/merges/"+agent, strings.NewReader(body))
		r.SetPathValue("agent", agent)
		r.RemoteAddr = from + ":5555"
		r.Header.Set("Authorization", "Bearer merge-"+agent)
		w := httptest.NewRecorder()
		in.ServeHTTP(w, r)
		return w.Code
	}
	if c := post("10.0.0.1", "alice", mergeRecord); c != 204 {
		t.Fatalf("own pod: %d", c)
	}
	if len(m.rows) != 1 {
		t.Fatalf("stored %d entries, want 1", len(m.rows))
	}
	var e struct {
		Action, Agent, Result, Grant string
		Who                          struct{ ForgeUser, Username string }
		Request                      mergeAuditRecord
	}
	if err := json.Unmarshal(m.rows[0].rec.Entry, &e); err != nil {
		t.Fatal(err)
	}
	if e.Action != "agent-merge" || e.Agent != "alice" || e.Result != "ok" || e.Who.ForgeUser != "" || e.Who.Username != "agent:alice" ||
		e.Request.PR != 12 || e.Request.ReportedReviewer != "rev-bot" || e.Request.ReportedApprover != "Wendy" || e.Request.Source != "forge-sidecar" || e.Request.Result != "merged" || e.Grant != "owner-approval+reviewer (reported by sidecar)" || e.Request.Checks[0] != "ci: success" {
		t.Fatalf("entry: %+v", e)
	}
	if !strings.Contains(out.String(), `AGENTDEV_AUDIT {`) {
		t.Fatal("stdout audit line missing")
	}
	for _, c := range []struct {
		name, from, agent, body string
		code                    int
	}{
		{"another agent's pod", "10.0.0.2", "alice", mergeRecord, 403},
		{"not an agent pod", "10.0.0.9", "alice", mergeRecord, 403},
		{"another agent's repository", "10.0.0.2", "bob", mergeRecord, 403},
		{"bad agent", "10.0.0.1", "Bad_Name", mergeRecord, 400},
		{"no checks", "10.0.0.1", "alice", strings.Replace(mergeRecord, `["ci: success"]`, `[]`, 1), 400},
		{"squash", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"method":"merge"`, `"method":"squash"`, 1), 400},
		{"bad sha", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"sha":"0123`, `"sha":"X123`, 1), 400},
		{"bad base", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"base":"main"`, `"base":"../x"`, 1), 400},
		{"bad approver", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"Wendy"`, `"a b"`, 1), 400},
		{"bot approver", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"Wendy"`, `"w[bot]"`, 1), 400},
		{"bad reviewer", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"rev-bot"`, `"rev[app]"`, 1), 400},
		{"merge without reviewer", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"reviewer":"rev-bot",`, ``, 1), 400},
		{"no result", "10.0.0.1", "alice", strings.Replace(mergeRecord, `,"result":"merged"`, ``, 1), 400},
		{"other result", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"result":"merged"`, `"result":"maybe"`, 1), 400},
		{"merged with a reason", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"result":"merged"`, `"result":"merged","reason":"x"`, 1), 400},
		{"refusal without a reason", "10.0.0.1", "alice", strings.Replace(refusalRecord, `,"reason":"merge refused: no comment starting with \"Reviewer: OK at 0123\""`, ``, 1), 400},
		{"refusal from another agent's pod", "10.0.0.2", "alice", refusalRecord, 403},
		{"control char in a check", "10.0.0.1", "alice", strings.Replace(mergeRecord, `ci: success`, `ci\nx`, 1), 400},
		{"unknown field", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"pr":12`, `"pr":12,"x":1`, 1), 400},
		{"pr 0", "10.0.0.1", "alice", strings.Replace(mergeRecord, `"pr":12`, `"pr":0`, 1), 400},
	} {
		if got := post(c.from, c.agent, c.body); got != c.code {
			t.Errorf("%s: %d, want %d", c.name, got, c.code)
		}
	}
	if len(m.rows) != 1 {
		t.Fatalf("a refused record was stored: %d entries", len(m.rows))
	}
}

// #608: a refusal is an agent-merge entry with result denied, the reason and what the sidecar knew
func TestMergeAuditRefusal(t *testing.T) {
	m := &memAudit{}
	withAuditDB(t, m)
	old := auditOut
	auditOut = &bytes.Buffer{}
	t.Cleanup(func() { auditOut = old })
	_, wr := detailEnv(t)
	in := mergeIngest(wr.store.(agentLister), fakePodIPs{"alice": {"10.0.0.1"}}, fakeMergeTokens{})
	r := httptest.NewRequest("POST", "/internal/merges/alice", strings.NewReader(refusalRecord))
	r.SetPathValue("agent", "alice")
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("Authorization", "Bearer merge-alice")
	w := httptest.NewRecorder()
	in.ServeHTTP(w, r)
	if w.Code != 204 || len(m.rows) != 1 {
		t.Fatalf("refusal: %d, %d rows", w.Code, len(m.rows))
	}
	var e struct {
		Action, Agent, Result, Grant string
		Who                          struct{ ForgeUser, Username string }
		Request                      mergeAuditRecord
	}
	if err := json.Unmarshal(m.rows[0].rec.Entry, &e); err != nil {
		t.Fatal(err)
	}
	if e.Action != "agent-merge" || e.Result != "denied" || e.Grant != "" || e.Request.Result != "refused" ||
		!strings.Contains(e.Request.Reason, "Reviewer: OK") || e.Request.SHA == "" || e.Who.ForgeUser != "" || e.Request.ReportedApprover != "Wendy" {
		t.Fatalf("entry: %+v", e)
	}
}
