package main

// Audit of agent merges (#608, the gated merge of #578): the forge sidecar merges the agent's own PR after the owner
// approved its exact head and an independent reviewer passed it, then reports the merge to the internal listener: POST /internal/merges/{agent}. The API
// writes it as an "agent-merge" audit entry (an AGENTDEV_AUDIT line and a row of api_audit, audit.go), so GET
// /api/audit lists agent merges with the other writes. The sidecar's own stdout line stays as a second copy.
//
// Trust: the entry is the sidecar's report. The caller must be a running pod of that agent (the rule of the run log,
// runlog.go), and the repository must be one of the agent's, so an agent cannot write a merge entry for another agent.
// Inside its own pod the model could reach the listener too; the entry is a record only, it never reaches a decision.
// The forge keeps the authoritative record of the merge (the merge commit and its PR).

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const (
	mergeAuditMaxBody   = 64 << 10
	mergeAuditMaxChecks = 1000 // the sidecar refuses a merge with more than 1000 check runs
)

var (
	mergeSHARe      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	mergeLoginRe    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)           // a GitHub login
	mergeRefRe      = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
)

// mergeAudit is the body the sidecar sends (its mergeResult, images/forge/merge.go).
type mergeAudit struct {
	Repo     string   `json:"repo"`
	PR       int64    `json:"pr"`
	SHA      string   `json:"sha"`
	Base     string   `json:"base"`
	Method   string   `json:"method"`
	Approver string   `json:"approver"`
	Reviewer string   `json:"reviewer,omitempty"` // #608; optional: a sidecar of #578 does not send it
	Checks   []string `json:"checks"`
	Merged   string   `json:"mergeCommit,omitempty"`
	Result   string   `json:"result"`           // merged | refused (#608)
	Reason   string   `json:"reason,omitempty"` // the refusal
}

// valid: a merge names everything (head, base, approver, reviewer, checks, merge commit optional); a refusal names
// what the sidecar knew when it refused (an early refusal has no head yet) and a reason.
func (m *mergeAudit) valid() bool {
	opt := func(re *regexp.Regexp, v string) bool { return v == "" || re.MatchString(v) }
	if !validRepo(m.Repo) || m.PR < 1 || m.Method != "merge" || !opt(mergeSHARe, m.SHA) || !opt(mergeRefRe, m.Base) ||
		strings.Contains(m.Base, "..") || !opt(mergeLoginRe, m.Approver) || !opt(mergeLoginRe, m.Reviewer) ||
		len(m.Checks) > mergeAuditMaxChecks || !opt(mergeSHARe, m.Merged) || len(m.Reason) > 500 ||
		strings.ContainsFunc(m.Reason, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	switch m.Result {
	case "merged":
		if m.SHA == "" || m.Base == "" || m.Approver == "" || m.Reviewer == "" || len(m.Checks) == 0 || m.Reason != "" {
			return false
		}
	case "refused":
		if m.Reason == "" || m.Merged != "" {
			return false
		}
	default:
		return false
	}
	for _, c := range m.Checks {
		if c == "" || len(c) > 200 || strings.ContainsFunc(c, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return false
		}
	}
	return true
}

// mergeIngest: POST /internal/merges/{agent} {mergeAudit}, from the agent's forge sidecar: each gated merge (result
// ok) and each refusal (result denied). 204 when recorded. Authenticated as the run log: the caller's address must be
// a running pod of that agent.
func mergeIngest(agents agentLister, pods agentPodIPs) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentName := r.PathValue("agent")
		if !agentNameRe.MatchString(agentName) || len(agentName) > 63 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad agent"})
			return
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		ips, err := pods.AgentPodIPs(r.Context(), agentName)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "cannot check the caller"})
			return
		}
		if !slices.Contains(ips, host) {
			log.Printf("merge audit for %s refused: caller is not a pod of that agent", agentName)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		var in mergeAudit
		dec := json.NewDecoder(io.LimitReader(r.Body, mergeAuditMaxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || !in.valid() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad merge record"})
			return
		}
		a, ok := findAgent(r.Context(), agents, agentName)
		if !ok || !slices.ContainsFunc(a.Repos, func(s string) bool { return strings.EqualFold(s, in.Repo) }) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "not a repository of this agent"})
			return
		}
		result, grant := "ok", "owner-approval+reviewer"
		if in.Result == "refused" {
			result, grant = "denied", ""
		}
		audit(auditEntry{Who: auditWho{ForgeUser: in.Approver}, Action: "agent-merge", Agent: agentName, Result: result,
			Grant: grant, Request: in})
		w.WriteHeader(http.StatusNoContent)
	})
}
