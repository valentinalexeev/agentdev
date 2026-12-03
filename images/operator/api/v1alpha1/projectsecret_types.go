package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Scoped secrets store (#202, ADR 0003 D1/D2). A ProjectSecret says who may use a credential and how it is delivered;
// it never holds the value. The value lives in the instance secret backend (GCP Secret Manager on GKE, a Kubernetes
// Secret in the store namespace on kind) under the remote key agentdev-ps-<name>, written only by the API (write-only:
// set, rotate, delete). The operator syncs it with External Secrets Operator into the Secret ps-<name> next to the
// broker; agent pods never mount it (mode broker).
//
// Scopes in the first release (owner decision on #202): repo (every agent of the repository, spec.repo) and agent
// (one agent). user follows with #26; instance stays with the admin's Ansible Secrets. #643 renamed scope project and
// spec.project (v1.3.0) to repo; the old names stay valid but deprecated until 2.0.0 (#648).

// ProjectSecretBroker is mode broker: the credential broker (generalised credproxy) adds the credential to requests
// for one upstream. The agent calls the broker as the tool's base URL; it never sees the value.
type ProjectSecretBroker struct {
	// Upstream base URL the broker forwards to, https only, for example https://npm.pkg.github.com.
	// +kubebuilder:validation:Pattern=`^https://[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`
	// +kubebuilder:validation:MaxLength=300
	Upstream string `json:"upstream"`
	// Request header that carries the credential.
	// +kubebuilder:validation:Pattern=`^[A-Za-z][A-Za-z0-9-]{0,63}$`
	// +kubebuilder:default=Authorization
	Header string `json:"header,omitempty"`
	// How the value is written into the header: bearer ("Bearer <value>"), basic ("Basic <value>", the value is
	// already user:password in base64) or raw (the value as is).
	// +kubebuilder:validation:Enum=bearer;basic;raw
	// +kubebuilder:default=bearer
	Scheme string `json:"scheme,omitempty"`
	// npm scope served by this upstream, for example @acme (private registries, #248). The operator then writes an
	// npm config for every agent in scope that gets @acme/* packages through the broker with the agent's key; other
	// packages keep the default registry (or the registry cache, #203). The upstream must be an npm registry.
	// +optional
	// +kubebuilder:validation:Pattern=`^@[a-z0-9][-a-z0-9._]{0,99}$`
	NpmScope string `json:"npmScope,omitempty"`
}

// ProjectSecretEnv is mode env: the value becomes an environment variable of the agent container, readable by the
// model. Explicit opt-in (owner decision on #202): riskAccepted must be true, the risk is recorded (docs/security.md),
// and the value is redacted from approval text.
type ProjectSecretEnv struct {
	// Variable name. Reserved names are refused (one regular expression, the same in the API, images/api/secrets.go,
	// checked by TestReservedEnvMatchesCRD): every variable agentdev sets on the agent container (REPO, JOB_TIMEOUT,
	// MAX_BUDGET_USD, MAX_TURNS, NO_PROXY, ...), the prefixes AGENTDEV_, ANTHROPIC_, CLAUDE_, FORGE_, GIT_, OTEL_ and the like, and
	// loader and trust hooks (LD_*, NODE_*, JAVA_*, PYTHONSTARTUP, SSL_CERT_FILE, PROMPT_COMMAND, ...). The operator
	// also drops any name it already renders, whatever this list says (secretEnv).
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Z0-9_]{0,63}$`
	// +kubebuilder:validation:MaxLength=64
	// v1.3.0 compatibility (#652): the list grew after v1.3.0, so an update that keeps the name of a stored object is
	// accepted even if the name is reserved now; new objects and changed names follow the rule. The operator never
	// injects such a name (condition EnvNameReserved, reason ReservedEnvName): the admin must rename the secret.
	// +kubebuilder:validation:XValidation:rule="(oldSelf.hasValue() && self == oldSelf.value()) || !self.matches('^((AGENTDEV|ANTHROPIC|CLAUDE|FORGE|GIT|GH|GITHUB|SSH|KUBE|KUBERNETES|OTEL|EGRESS|AGENT|DIAG|INFRA|MERGE|LD|DYLD|NPM_CONFIG|PIP|SSL|CURL|REQUESTS|JAVA|JDK|NODE|PYTHON|PERL|RUBY|BUNDLE|GEM)_[A-Z0-9_]*|PATH|HOME|SHELL|USER|TMPDIR|ENV|BASH_ENV|PROMPT_COMMAND|PS[0-4]|IFS|CDPATH|EDITOR|VISUAL|PAGER|GNUPGHOME|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|PYTHONSTARTUP|PYTHONPATH|PYTHONHOME|PERL5OPT|PERL5LIB|RUBYOPT|RUBYLIB|REPO|REVIEWER|READY_ISSUE|POLL_SECONDS|IDLE_SECONDS|MAX_CONCURRENT|SCALE_TO_ZERO|ROUTER_URL|BOTBOARD_URL|APPROVALS|APPROVALS_URL|APPROVAL_TIMEOUT_MINUTES|WAKE_FILE|SELF_URL|MIRROR_DIR|USAGE_REPORTS|WAKE_TOKEN|REGISTER_TOKEN|REDACT_DIR|JOB_TIMEOUT|MAX_BUDGET_USD|MAX_TURNS)$')",message="reserved variable name",optionalOldSelf=true
	Name string `json:"name"`
	// Must be true: the person who sets it accepts that the model can read the value.
	// +kubebuilder:validation:XValidation:rule="self == true",message="mode env needs riskAccepted: true"
	RiskAccepted bool `json:"riskAccepted"`
}

// ProjectSecretSpec is written by the API for project maintainers (or by admins). Scope, owner and mode never change:
// delete and add again.
//
// Field and scope (#643): spec.repo and scope repo replace spec.project and scope project, which shipped in v1.3.0
// and stay valid until 2.0.0 (#648). Exactly one of repo and project is set. There is deliberately no pairing of
// scope and field: scopes repo and project mean the same and both fields name the same repository, so a v1.3.0
// object (scope project, spec.project) and a new one (scope repo, spec.repo) are both valid unchanged; a pairing rule
// would only refuse equivalent mixes and make nothing safer.
// +kubebuilder:validation:XValidation:rule="has(self.repo) != has(self.project)",message="set exactly one of spec.repo and spec.project (deprecated)"
// +kubebuilder:validation:XValidation:rule="self.scope == 'agent' || !has(self.agent)",message="scope repo (or project, deprecated) needs no spec.agent"
// +kubebuilder:validation:XValidation:rule="self.scope != 'agent' || has(self.agent)",message="scope agent needs spec.agent and spec.repo (the agent's repository)"
// +kubebuilder:validation:XValidation:rule="self.mode != 'broker' || (has(self.broker) && !has(self.env))",message="mode broker needs spec.broker and no spec.env"
// +kubebuilder:validation:XValidation:rule="self.mode != 'env' || (has(self.env) && !has(self.broker))",message="mode env needs spec.env and no spec.broker"
// +kubebuilder:validation:XValidation:rule="self.scope == oldSelf.scope && self.mode == oldSelf.mode && (has(self.repo) ? has(oldSelf.repo) && self.repo == oldSelf.repo : !has(oldSelf.repo)) && (has(self.project) ? has(oldSelf.project) && self.project == oldSelf.project : !has(oldSelf.project)) && (has(self.agent) ? has(oldSelf.agent) && self.agent == oldSelf.agent : !has(oldSelf.agent)) && (has(self.forge) ? has(oldSelf.forge) && self.forge == oldSelf.forge : !has(oldSelf.forge))",message="scope, repo, project, agent, forge and mode are immutable"
type ProjectSecretSpec struct {
	// repo (every agent of the repository), agent (one agent), or project: deprecated: use repo; removed in 2.0.0.
	// project behaves exactly like repo.
	// +kubebuilder:validation:Enum=repo;agent;project
	Scope string `json:"scope"`
	// Forge of spec.repo. A repository is identified by (forge, owner/name): acme/app on in-cluster Gitea, where
	// anyone may create the org, is not acme/app on GitHub.
	// +kubebuilder:validation:Enum=gitea;github
	// +kubebuilder:default=gitea
	// +optional
	Forge string `json:"forge,omitempty"`
	// Repository whose agents may use it, owner/name. Scope repo: every agent of it. Scope agent: the agent's
	// repository when the secret was created; the secret applies only while the agent still works on it, so an agent
	// recreated under the same name for another repository does not inherit it.
	// +optional
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`
	// +kubebuilder:validation:MaxLength=201
	Repo string `json:"repo,omitempty"`
	// deprecated: use repo; removed in 2.0.0. The v1.3.0 name of spec.repo, same meaning and pattern. Set only one.
	// +optional
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`
	// +kubebuilder:validation:MaxLength=201
	Project string `json:"project,omitempty"`
	// Agent that may use it (scope agent).
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=40
	Agent string `json:"agent,omitempty"`
	// Delivery mode. identity, executor and ssh (ADR 0003 D2) store no value here: Workload Identity, the Executor's
	// exec-* Secrets and the SSH CA (#204).
	// +kubebuilder:validation:Enum=broker;env
	Mode string `json:"mode"`
	// +optional
	Broker *ProjectSecretBroker `json:"broker,omitempty"`
	// +optional
	Env *ProjectSecretEnv `json:"env,omitempty"`
	// Free text for people, shown in the UI. Never the value.
	// +optional
	// +kubebuilder:validation:MaxLength=200
	Description string `json:"description,omitempty"`
}

// ProjectSecretStatus is written by the operator.
type ProjectSecretStatus struct {
	// pending (no value yet or not synced), ready (synced into ps-<name>), error.
	// +optional
	Phase string `json:"phase,omitempty"`
	// Reason for pending or error, from External Secrets Operator. Never contains the value.
	// +optional
	Message string `json:"message,omitempty"`
	// Name of the synced Secret, ps-<name>.
	// +optional
	SecretName string `json:"secretName,omitempty"`
	// When the value was last synced (External Secrets Operator's refresh time).
	// +optional
	SyncedAt *metav1.Time `json:"syncedAt,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Ready (#386): True when synced, False when pending or error. Flux and Argo CD health checks read it.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=psec
// +kubebuilder:printcolumn:name="Scope",type=string,JSONPath=`.spec.scope`
// +kubebuilder:printcolumn:name="Repo",type=string,JSONPath=`.spec.repo`
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.spec.agent`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 50",message="ProjectSecret name must be at most 50 characters"
// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="ProjectSecret name must be a DNS label"
type ProjectSecret struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProjectSecretSpec   `json:"spec"`
	Status ProjectSecretStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ProjectSecretList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProjectSecret `json:"items"`
}

func init() { SchemeBuilder.Register(&ProjectSecret{}, &ProjectSecretList{}) }
