package main

// Harness guide (#206): every agent starts each Claude run with a short text that says it runs under agentdev, what
// it does not have and what the harness gives it, so it uses the harness from the first turn instead of guessing.
//
// The operator is the trusted source: it writes the guide from its own inputs (the Agent, its defaults, the Executors
// of the agent's repository), never from repository content or model output. Every value passes a pattern check before
// it is written; a value that fails is left out, not escaped. The text goes to one ConfigMap, agentdev-guides, key =
// agent name. The agent pod mounts its own key read-only (render.go); the loop appends it to the system prompt of every
// run, after the security rules (images/worker/agent-loop.sh). The project section (#54, Project.spec.guideAppend) is
// the one part edited by people: it is appended under its own heading after this text, and never replaces it.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

const (
	guidesCM = "agentdev-guides" // one key per agent; the agent pod mounts only its own key
	// guideMaxBytes caps the guide: it is in the context of every run. Lists are cut before this is reached. With the
	// defaults a guide is about 2 KB, so the one ConfigMap (1 MiB limit) holds several hundred agents; at the cap, about
	// 170. Beyond that, split into one ConfigMap per agent (tracked in the docs, admin "See the harness guide").
	guideMaxBytes  = 6000
	guideMaxHosts  = 40
	guideMaxExecs  = 20 // executor lines
	guideMaxChecks = 20 // probe (server check) lines, over all executors
)

// guideStatic is the same for every agent. It is versioned with the operator image; admins cannot edit it, so no
// configuration can tell agents that working around the harness is fine.
const guideStatic = `# agentdev harness guide

You run under agentdev, in a sandboxed pod (gVisor), as agent %s. This text comes from the agentdev operator, not from
the repository. It describes what the harness gives you and what it does not.

What you do not have, so do not look for it:
- No credentials: no forge token, cloud key, Kubernetes token or Claude credential is in your environment or files.
- No push: you commit; the harness pushes your commits to branches agent/%s/* and a person merges.
- No direct internet: traffic goes through an egress proxy that allows only the hosts listed below. A refused host is
  reported as a security event. Do not try other routes; say in your summary which host you need.
- No SSH, no cluster access, no apply of infrastructure changes.

How to get things done:
- Code changes: edit and commit in the working tree. Run the project's tests and linters if you can.
- Infrastructure changes: write the code and the plan request in a PR. An executor plans it, a person approves, the
  executor applies. You never apply.
- A tool you are not allowed to use: stop and explain what you need and why. Do not work around the tool list.
- When you are blocked, say exactly what is missing (a host, a tool, a decision) in your summary.
`

var (
	guideHostRe = regexp.MustCompile(`^\.?([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)*[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	guideWordRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	guidePathRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	guideRepoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}/[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
)

// projectGuideHeading starts the project section (#54). The fixed part above it comes from the operator only.
const projectGuideHeading = "\n## Project guide (from the members of project %s, not from agentdev)\n\n"

// guideMaxProjectBytes caps the project section in the guide (the CRD allows 8 KiB; the whole guide stays small).
const guideMaxProjectBytes = 8192

// guideTruncated ends a guide text that was cut; the worker loop uses the same marker for its own cap (#658).
const guideTruncated = "[guide truncated]"

// projectOf returns the agent's Project when spec.project names one that contains spec.repo on the same forge. The
// reason is "" for no project, else why the project is not used.
func (r *AgentReconciler) projectOf(ctx context.Context, a *v1.Agent) (*v1.Project, string, error) {
	if a.Spec.Project == "" {
		return nil, "", nil
	}
	var p v1.Project
	if err := r.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: a.Spec.Project}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Sprintf("project %q not found", a.Spec.Project), nil
		}
		return nil, "", err
	}
	if forgeOr(p.Spec.Forge) != forgeOr(a.Spec.Forge) {
		return nil, fmt.Sprintf("project %q is on forge %s, the agent on %s", p.Name, forgeOr(p.Spec.Forge), forgeOr(a.Spec.Forge)), nil
	}
	for _, repo := range p.Spec.Repos {
		if repo == a.Spec.Repo {
			return &p, "", nil
		}
	}
	return nil, fmt.Sprintf("spec.repo %s is not in project %q", a.Spec.Repo, p.Name), nil
}

func forgeOr(f string) string {
	if f == "" {
		return "gitea"
	}
	return f
}

// projectSection is the project's own guide text: control characters other than newline and tab removed, size capped
// at a line end. It is data from project members; the heading says so, and it comes after the fixed part.
func projectSection(p *v1.Project) string {
	if p == nil {
		return ""
	}
	var b strings.Builder
	if len(p.Spec.Repos) > 1 {
		var repos []string
		for _, x := range p.Spec.Repos {
			if guideRepoRe.MatchString(x) {
				repos = append(repos, x)
			}
		}
		if len(repos) > 0 {
			fmt.Fprintf(&b, "- Project %s: repositories %s.\n", p.Name, strings.Join(repos, " "))
		}
	}
	text := strings.Map(func(c rune) rune {
		if c == '\n' || c == '\t' || (c >= 0x20 && c != 0x7f && !(c >= 0x80 && c < 0xa0)) {
			return c
		}
		return -1
	}, strings.ReplaceAll(p.Spec.GuideAppend, "\r\n", "\n"))
	text = strings.TrimSpace(text)
	if len(text) > guideMaxProjectBytes {
		text = text[:guideMaxProjectBytes]
		if i := strings.LastIndexByte(text, '\n'); i > 0 {
			text = text[:i]
		}
		text = strings.ToValidUTF8(text, "") + "\n" + guideTruncated // #658: the cut is visible to the agent
	}
	if text != "" {
		fmt.Fprintf(&b, projectGuideHeading, p.Name)
		b.WriteString(text + "\n")
	}
	return b.String()
}

// guideText renders the guide of agent a from trusted operator inputs only.
// targets are the SSHTargets of EXEC_NS; the guide lists the checks of an executor only with a target that the probe
// catalogue lists too.
func (r *AgentReconciler) guideText(a *v1.Agent, execs []v1.Executor, targets []v1.SSHTarget) string {
	name := a.Name
	if !guideWordRe.MatchString(name) {
		name = "(unnamed)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, guideStatic, name, name)

	b.WriteString("\nThis agent:\n")
	if guideRepoRe.MatchString(a.Spec.Repo) {
		fmt.Fprintf(&b, "- Repository: %s.\n", a.Spec.Repo)
	}
	forge := a.Spec.Forge
	if forge == "" {
		forge = "gitea"
	}
	if forge == "github" || forge == "gitea" {
		fmt.Fprintf(&b, "- Forge: %s. Pushes and comments go through the forge sidecar, which holds the credentials.\n", forge)
	}
	if guideWordRe.MatchString(r.D.Reviewer) {
		fmt.Fprintf(&b, "- Reviewer: %s approves and merges your pull requests.\n", r.D.Reviewer)
	}
	if r.D.approvals() == "true" {
		b.WriteString("- Approvals are on: a tool outside your allow-list asks a project member first. Wait for the decision; a refusal is final for this run.\n")
	} else {
		b.WriteString("- Approvals are off: a tool outside your allow-list is refused.\n")
	}
	if r.D.ClaudeProxyURL != "" {
		b.WriteString("- Model calls go through the agentdev credential proxy, which has a token budget per agent.\n")
	}

	var hosts []string
	var own []string // #599: the agent's own hosts (spec.egressHosts), only in this agent's guide
	if r.hasOwnEgress(a) {
		own = r.agentEgressHosts(a)
	}
	for _, h := range append(strings.Fields(r.D.AgentEgressHosts), own...) {
		if guideHostRe.MatchString(h) && !slices.Contains(hosts, h) && len(hosts) < guideMaxHosts {
			hosts = append(hosts, h)
		}
	}
	switch {
	case r.D.EgressProxy == "":
		b.WriteString("- Egress: no proxy is configured for this instance.\n")
	case len(hosts) == 0:
		b.WriteString("- Egress: only in-cluster services; no outside host is allowed.\n")
	default:
		fmt.Fprintf(&b, "- Egress allowed to (a leading dot means the domain and its subdomains): %s.\n", strings.Join(hosts, " "))
	}
	// registry cache (#203): the package manager settings are already in the environment (ConfigMap registry-proxy)
	if r.D.RegistryProxy == "cluster" || r.D.RegistryProxy == "artifact_registry" {
		b.WriteString("- Packages: npm, pip, uv and go use the agentdev registry cache; the settings are already in your " +
			"environment. Install packages as usual. Do not change the registry settings or download packages with curl.\n")
	}

	var lines []string
	for _, e := range execs {
		if e.Spec.Repo != a.Spec.Repo || e.Spec.Paused || !guideWordRe.MatchString(e.Spec.Environment) {
			continue
		}
		path := e.Spec.Path
		if path == "" {
			path = "."
		}
		branch := e.Spec.Branch
		if branch == "" {
			branch = "the default branch"
		}
		if !guidePathRe.MatchString(path) || strings.Contains(path, "..") || !(branch == "the default branch" || guideWordRe.MatchString(branch)) {
			continue
		}
		lines = append(lines, fmt.Sprintf("  - %s: changes under %s, applied after merge to %s.", e.Spec.Environment, path, branch))
	}
	sort.Strings(lines)
	if len(lines) > guideMaxExecs {
		lines = lines[:guideMaxExecs]
	}
	if len(lines) > 0 {
		b.WriteString("- Executors for this repository (they plan on the PR and apply after approval; you only write the code):\n")
		b.WriteString(strings.Join(lines, "\n") + "\n")
	} else {
		b.WriteString("- No executor acts on this repository: infrastructure changes are not applied automatically.\n")
	}

	// probe catalogue (#205): the read-only checks of the executors of this repository, through obs-mcp. Listed only
	// when obs-mcp offers the tools (ServerChecks) and the executor has a target that the catalogue lists (probeListed)
	var checks []string
	for _, e := range execs {
		if !r.D.ServerChecks || e.Spec.Repo != a.Spec.Repo || !guideWordRe.MatchString(e.Name) ||
			!slices.ContainsFunc(targets, func(t v1.SSHTarget) bool { return probeListed(&t, &e) }) {
			continue
		}
		for _, pr := range e.Spec.Probes {
			if !guideWordRe.MatchString(pr.Name) {
				continue
			}
			l := fmt.Sprintf("  - %s (executor %s)", pr.Name, e.Name)
			if pr.Sensitive {
				l += ", needs an approval"
			}
			checks = append(checks, l+".")
		}
	}
	sort.Strings(checks)
	if len(checks) > guideMaxChecks {
		checks = checks[:guideMaxChecks]
	}
	if len(checks) > 0 {
		b.WriteString("- Server facts: use the MCP tools server_checks (list) and server_check (run) of obs-mcp. " +
			"Do not use ssh, curl or /proc for facts about a server. Checks:\n")
		b.WriteString(strings.Join(checks, "\n") + "\n")
	}

	out := b.String()
	if len(out) > guideMaxBytes { // lists are capped above; this is the last line of defence
		out = out[:guideMaxBytes]
		if i := strings.LastIndexByte(out, '\n'); i > 0 {
			out = out[:i+1]
		}
	}
	return out
}

// sshTargets lists the SSHTargets of EXEC_NS for the guide's checks; none when the checks are off.
func (r *AgentReconciler) sshTargets(ctx context.Context) ([]v1.SSHTarget, error) {
	if r.D.ExecNS == "" || !r.D.ServerChecks {
		return nil, nil
	}
	var l v1.SSHTargetList
	if err := r.List(ctx, &l, client.InNamespace(r.D.ExecNS)); err != nil {
		return nil, err
	}
	return l.Items, nil
}

// executorsFor lists the Executors whose repository is a's (EXEC_NS); none when executors are off.
func (r *AgentReconciler) executorsFor(ctx context.Context, a *v1.Agent) ([]v1.Executor, error) {
	if r.D.ExecNS == "" {
		return nil, nil
	}
	var l v1.ExecutorList
	if err := r.List(ctx, &l, client.InNamespace(r.D.ExecNS)); err != nil {
		return nil, err
	}
	var out []v1.Executor
	for _, e := range l.Items {
		if e.Spec.Repo == a.Spec.Repo {
			out = append(out, e)
		}
	}
	return out, nil
}

// +kubebuilder:rbac:groups="",resources=configmaps,verbs=create
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;update,resourceNames=agentdev-guides

// writeGuide sets (text != "") or removes (text == "") the agent's key in agentdev-guides. The ConfigMap is created on
// first use; it is read by name only (the Role grants get/update on this name, create without a name).
func (r *AgentReconciler) writeGuide(ctx context.Context, ns, agent, text string) error {
	return r.writeGuideKey(ctx, ns, agent, text)
}

// writeGuideKey sets or removes one key of agentdev-guides: <agent> (the guide) or <agent>.npmrc (#248). Agent names
// are DNS labels without dots, so the two kinds of keys never collide.
func (r *AgentReconciler) writeGuideKey(ctx context.Context, ns, agent, text string) error {
	var cm corev1.ConfigMap
	rd := r.Direct
	if rd == nil {
		rd = r.Client
	}
	err := rd.Get(ctx, types.NamespacedName{Namespace: ns, Name: guidesCM}, &cm)
	if apierrors.IsNotFound(err) {
		if text == "" {
			return nil
		}
		cm = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: guidesCM, Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/part-of": "agentdev"}}, Data: map[string]string{agent: text}}
		return r.Create(ctx, &cm)
	}
	if err != nil {
		return err
	}
	if text == "" {
		if _, ok := cm.Data[agent]; !ok {
			return nil
		}
		delete(cm.Data, agent)
	} else {
		if cm.Data[agent] == text {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[agent] = text
	}
	return r.Update(ctx, &cm)
}
