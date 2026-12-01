package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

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
	in := mergeIngest(wr.store.(agentLister), fakePodIPs{"alice": {"10.0.0.1"}, "bob": {"10.0.0.2"}})
	post := func(from, agent, body string) int {
		r := httptest.NewRequest("POST", "/internal/merges/"+agent, strings.NewReader(body))
		r.SetPathValue("agent", agent)
		r.RemoteAddr = from + ":5555"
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
		Who                          struct{ ForgeUser string }
		Request                      mergeAudit
	}
	if err := json.Unmarshal(m.rows[0].rec.Entry, &e); err != nil {
		t.Fatal(err)
	}
	if e.Action != "agent-merge" || e.Agent != "alice" || e.Result != "ok" || e.Who.ForgeUser != "Wendy" ||
		e.Request.PR != 12 || e.Request.Reviewer != "rev-bot" || e.Request.Result != "merged" || e.Grant != "owner-approval+reviewer" || e.Request.Checks[0] != "ci: success" {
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
	in := mergeIngest(wr.store.(agentLister), fakePodIPs{"alice": {"10.0.0.1"}})
	r := httptest.NewRequest("POST", "/internal/merges/alice", strings.NewReader(refusalRecord))
	r.SetPathValue("agent", "alice")
	r.RemoteAddr = "10.0.0.1:5555"
	w := httptest.NewRecorder()
	in.ServeHTTP(w, r)
	if w.Code != 204 || len(m.rows) != 1 {
		t.Fatalf("refusal: %d, %d rows", w.Code, len(m.rows))
	}
	var e struct {
		Action, Agent, Result, Grant string
		Who                          struct{ ForgeUser string }
		Request                      mergeAudit
	}
	if err := json.Unmarshal(m.rows[0].rec.Entry, &e); err != nil {
		t.Fatal(err)
	}
	if e.Action != "agent-merge" || e.Result != "denied" || e.Grant != "" || e.Request.Result != "refused" ||
		!strings.Contains(e.Request.Reason, "Reviewer: OK") || e.Request.SHA == "" || e.Who.ForgeUser != "Wendy" {
		t.Fatalf("entry: %+v", e)
	}
}
