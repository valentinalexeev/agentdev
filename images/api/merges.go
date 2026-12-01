package main

// Audit of agent merges (#608, the gated merge of #578): the forge sidecar merges the agent's own PR after the owner
// approved its exact head and an independent reviewer passed it, then reports the merge to the internal listener: POST /internal/merges/{agent}. The API
// writes it as an "agent-merge" audit entry (an AGENTDEV_AUDIT line and a row of api_audit, audit.go), so GET
// /api/audit lists agent merges with the other writes. The sidecar's own stdout line stays as a second copy.
//
// Trust (review of #641): the agent container shares the pod address, so the address alone cannot tell the sidecar
// from the model. The sidecar sends a projected token of the agent's service account with its own audience
// (agentdev-merge-audit, 10 minutes), mounted only in the forge container (operator render.go; the API drops it from
// console chat pods). The API checks it with TokenReview, requires that audience and maps
// system:serviceaccount:<agents ns>:agent-<name> to exactly one agent; the entry's agent comes from the token, the
// path must name the same agent. No token, another audience (claude-proxy, credential-broker) or another agent's token:
// 401/403 and nothing is written. The caller must also be a running pod of that agent and the repository one of its own.
// The approver and reviewer stay the sidecar's report: they are in Request as reportedApprover/reportedReviewer, never
// in Who (Who names the agent). The forge keeps the authoritative record (the merge commit, its PR and comments).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	mergeAuditAudience  = "agentdev-merge-audit" // operator render.go: only the forge container of a gated agent has it
	mergeAuditMaxBody   = 64 << 10
	mergeAuditMaxChecks = 1000 // the sidecar refuses a merge with more than 1000 check runs
)

var (
	mergeSHARe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	mergeLoginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`) // a GitHub login
	mergeRefRe   = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,255}$`)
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

// mergeTokenReviewer resolves a merge audit token to the agent whose service account it belongs to ("" = refused).
type mergeTokenReviewer interface {
	MergeAgent(ctx context.Context, token string) (string, error)
}

var errMergeToken = errors.New("token refused")

// kubeMergeReviewer: TokenReview with the audience agentdev-merge-audit (the API's service account may create
// tokenreviews, ClusterRole agentdev-api-tokenreview). The token must be authenticated for that audience and its user
// must be system:serviceaccount:<ns>:agent-<name>; a claude-proxy or credential-broker token fails the audience.
type kubeMergeReviewer struct {
	c  kubernetes.Interface
	ns string
}

func (k *kubeMergeReviewer) MergeAgent(ctx context.Context, token string) (string, error) {
	tr, err := k.c.AuthenticationV1().TokenReviews().Create(ctx, &authv1.TokenReview{
		Spec: authv1.TokenReviewSpec{Token: token, Audiences: []string{mergeAuditAudience}}}, metav1.CreateOptions{})
	if err != nil {
		return "", err
	}
	return mergeAgentFromReview(tr.Status, k.ns)
}

// mergeAgentFromReview maps a TokenReview status to exactly one agent, or errMergeToken.
func mergeAgentFromReview(st authv1.TokenReviewStatus, ns string) (string, error) {
	if !st.Authenticated || st.Error != "" || !slices.Contains(st.Audiences, mergeAuditAudience) {
		return "", errMergeToken
	}
	prefix := "system:serviceaccount:" + ns + ":agent-"
	name, ok := strings.CutPrefix(st.User.Username, prefix)
	if !ok || !agentNameRe.MatchString(name) || len(name) > 63 {
		return "", errMergeToken
	}
	return name, nil
}

// mergeAuditRecord is what the API stores: the sidecar's report, with the identities it cannot check marked as reported.
type mergeAuditRecord struct {
	Repo             string   `json:"repo"`
	PR               int64    `json:"pr"`
	SHA              string   `json:"sha,omitempty"`
	Base             string   `json:"base,omitempty"`
	Method           string   `json:"method"`
	ReportedApprover string   `json:"reportedApprover,omitempty"` // reported by the sidecar, not checked by the API
	ReportedReviewer string   `json:"reportedReviewer,omitempty"` // reported by the sidecar, not checked by the API
	Checks           []string `json:"checks,omitempty"`
	Merged           string   `json:"mergeCommit,omitempty"`
	Result           string   `json:"result"`
	Reason           string   `json:"reason,omitempty"`
	Source           string   `json:"source"` // "forge-sidecar": the whole record is the sidecar's report
}

// mergeIngest: POST /internal/merges/{agent} {mergeAudit}, from the agent's forge sidecar: each gated merge (result
// ok) and each refusal (result denied). 204 when recorded. Authenticated by the merge audit token (Authorization:
// Bearer), which names the agent; the caller's address must also be a running pod of that agent.
func mergeIngest(agents agentLister, pods agentPodIPs, tokens mergeTokenReviewer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentName := r.PathValue("agent")
		if !agentNameRe.MatchString(agentName) || len(agentName) > 63 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad agent"})
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(tok) == "" || len(tok) > 16<<10 || tokens == nil {
			log.Printf("merge audit for %s refused: no merge audit token", agentName)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
			return
		}
		tokAgent, err := tokens.MergeAgent(r.Context(), strings.TrimSpace(tok))
		if errors.Is(err, errMergeToken) {
			log.Printf("merge audit for %s refused: token not valid for audience %s", agentName, mergeAuditAudience)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "cannot check the token"})
			return
		}
		if tokAgent != agentName {
			log.Printf("merge audit for %s refused: the token belongs to agent %s", agentName, tokAgent)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		ips, err := pods.AgentPodIPs(r.Context(), tokAgent)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "cannot check the caller"})
			return
		}
		if !slices.Contains(ips, host) {
			log.Printf("merge audit for %s refused: caller is not a pod of that agent", tokAgent)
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
		a, ok := findAgent(r.Context(), agents, tokAgent)
		if !ok || !slices.ContainsFunc(a.Repos, func(s string) bool { return strings.EqualFold(s, in.Repo) }) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "not a repository of this agent"})
			return
		}
		result, grant := "ok", "owner-approval+reviewer (reported by sidecar)"
		if in.Result == "refused" {
			result, grant = "denied", ""
		}
		rec := mergeAuditRecord{Repo: in.Repo, PR: in.PR, SHA: in.SHA, Base: in.Base, Method: in.Method,
			ReportedApprover: in.Approver, ReportedReviewer: in.Reviewer, Checks: in.Checks, Merged: in.Merged,
			Result: in.Result, Reason: in.Reason, Source: "forge-sidecar"}
		// Who is the agent (authenticated by its token), never a login from the body
		audit(auditEntry{Who: auditWho{Username: "agent:" + tokAgent},
			Action: "agent-merge", Agent: tokAgent, Result: result, Grant: grant, Request: rec})
		w.WriteHeader(http.StatusNoContent)
	})
}
