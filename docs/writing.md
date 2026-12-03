# Writing the manuals (ASD-STE100)

The user guide (`user-guide.md`), the installation guide (`install.md`), the administration guide (`admin.md`) and
troubleshooting (`troubleshooting.md`) and the private-deployment guide (`private-deployment.md`) use
**ASD-STE100 Simplified Technical English** (STE). The design pages (`concepts.md`, `security.md`,
`security-model.md`, `release.md`, `adr/`) are for engineers and use normal technical English.

Text on GitHub tickets also uses STE: issue bodies, issue and PR comments, PR descriptions and review comments
(`CLAUDE.md` §2). Code, commands, file names and quoted output stay as they are.

STE makes the manuals easy to read for people whose first language is not English, and easy to translate. Each
word has one meaning, and each procedure gives one action per step.

## Two types of text

| Type | Use it for | Rules |
|---|---|---|
| **Procedure** | a task the reader does | numbered steps; one instruction per step (two only if they occur at the same time); imperative (command) form; max. 20 words per sentence |
| **Description** | what a part is or does | max. 25 words per sentence; max. 6 sentences per paragraph; one topic per paragraph; start with the most important information |

Each task in a manual has this structure:

1. A heading that names the task with a verb: "Open the web UI", "Add an agent".
2. One sentence that says when to do the task (optional).
3. WARNING, CAUTION (before the step they apply to).
4. The numbered steps. After a step, a short result sentence if the reader must see something ("The UI shows a
   list of the agents.").
5. A NOTE (optional) for useful information that is not an instruction.

## Safety instructions

- **WARNING:** a risk to credentials, to security or to people. **CAUTION:** a risk of damage to data or to the
  system. **NOTE:** information that is not an instruction. A NOTE never contains a step.
- Project adaptation: in STE, WARNING means a risk of injury or death and CAUTION a risk of damage to equipment.
  This project uses WARNING also for a risk to credentials and security, because for software that is the most
  serious risk.
- Put a WARNING or a CAUTION immediately before the step it applies to. If a risk applies to a full task, put it
  before step 1 of that task.
- Start with a clear command, then give the risk: "Do not give an agent issues from unknown persons. At this time,
  an agent can read its forge token."

## Grammar rules (summary)

- Use an approved word only with its approved meaning and as its approved part of speech. For example, START is a
  verb, not a noun, and STEP is a noun for a step of a procedure only. Most violations of STE come from this rule.
- Use the active voice in procedures. In descriptions, use the active voice as much as possible. You can use the
  passive (with the past participle) in descriptions, but not frequently.
- Use the imperative (command) form for instructions: "Start the port-forward", not "The port-forward should be
  started".
- Use only these verb forms: infinitive, imperative, simple present, simple past, future, and the past participle
  (as an adjective, or in a passive description).
- Do not use the -ing form of a verb, except in a technical name ("port-forwarding" is not allowed; "port-forward"
  is a technical name).
- Use articles ("the", "a") and demonstratives ("this") before nouns where possible.
- Do not use more than three nouns in a noun cluster. Write "the token of the agent" if "the agent forge token
  secret" is too long.
- Write one topic in each sentence. Project policy: use a vertical list for three or more items (STE recommends
  vertical lists for complex text).
- Use the same word for the same thing everywhere. Do not use synonyms.

## Approved words: common substitutions

STE has a dictionary of approved words. These substitutions occur often in this project:

| Do not write | Write |
|---|---|
| utilize, leverage | use |
| ensure | make sure |
| prior to | before |
| subsequently | then, after |
| in order to | to |
| via | through, with |
| e.g. | for example |
| i.e. | that is |
| should (for an instruction) | (imperative) |
| may (for possibility) | can |
| enable | let, make ... possible |
| require | is necessary, must |
| perform | do |
| once (meaning when) | when, after |
| launch | start |
| obtain | get |

## Project technical names and technical verbs

STE lets a project add **technical names** (nouns) and **technical verbs** for its subject. Use these words with
the meaning given here, and only that meaning. Add a word in the same PR that uses it for the first time.

### Technical names

| Word | Meaning |
|---|---|
| add-on | a GKE feature that runs pods on the cluster nodes (for example Managed Prometheus or the Filestore CSI driver) |
| agent | one Claude Code worker with its own forge account |
| Agent object | the Kubernetes object (`agentdev.dev/v1alpha1`, kind `Agent`) that defines an agent |
| approval request | a request from an agent for a right it does not have; a person approves or denies it |
| authentik | the identity provider of an agentdev instance |
| bootstrap | the script `scripts/bootstrap-project.sh` that connects a project, or the Terraform bootstrap that makes a GCP project |
| botboard | the optional dashboard that shows the work of the agents as cards |
| branch | a git branch |
| certificate authority (CA) | the step-ca service that signs the SSH certificates of the executors |
| cluster | a Kubernetes cluster |
| concurrency | the number of items that one agent works on at the same time (`MAX_CONCURRENT`) |
| config.env | the file with the default settings of the helper scripts in `scripts/`. Since 1.3.0 the `kind` playbook does not read it |
| ContextForge | the MCP gateway in the platform namespace |
| cost unit | the price of one input token of the reference model (Sonnet); the Claude budget counts cost units (#196) |
| deployment repository | the private repository that contains the values of one production instance |
| drift | a difference between the servers and the protected branch, found by the scheduled drift check of an executor |
| fingerprint | the SHA-256 value of an SSH key, as `ssh-keygen -l` shows it |
| effort | the reasoning effort level of a Claude run (`claude --effort`): `low`, `medium`, `high`, `xhigh` or `max` (#564) |
| forge | the git hosting service (Gitea or GitHub) |
| forge token | the credential that lets an agent use its forge account |
| GitOps engine | a program in the cluster (Argo CD, Flux) that applies the manifests of a git repository or OCI artifact (#384) |
| guardrail | a check in the agent loop or the forge sidecar that stops a dangerous action |
| harness guide | the text that the operator writes for each agent: what agentdev gives the agent and what it does not give (#206) |
| host certificate | the certificate of a server SSH key, signed by the host CA |
| principal | a name in an SSH certificate that sshd compares with the principals file of a local user |
| probe | a short SSH connection of the operator that checks that a server is enrolled, or runs one server check |
| probe catalogue | the list of server checks of an executor (`spec.probes`) that agents can run with `server_check` |
| server check | one entry of the probe catalogue: a fixed command with argument patterns |
| reconcile | one pass of the operator over an Agent object, when it makes the agent pod and its files match the configuration |
| Job, Secret, Service, StatefulSet, Role, ResourceQuota | the Kubernetes objects with these names |
| instance | one installation of agentdev |
| toolchain | the language or tool files that the init container `toolchain` installs read-only for an agent (#499) |
| preset | a toolchain that the operator contains, for example `go` or `rust`; a new version is an agentdev release |
| custom toolchain | a toolchain that a deployment defines in its instance config, with pinned downloads (#598) |
| Debian package | a `.deb` file; a custom toolchain unpacks it without its install scripts |
| issue | a work item on the forge |
| `kind` | the local Kubernetes cluster tool (always written as code) |
| `kind.vars.yml` | the file with the local settings for the `kind` playbook, a copy of `infra/ansible/kind.example.vars.yml` in the repository root |
| Markdown | the text format with `#` headings, `-` lists, tables and fenced code blocks that the console shows as formatted text |
| MCP tool, MCP server | a tool for Claude that a Model Context Protocol server gives |
| model | the Claude model that a Claude run uses (`claude --model`), an alias such as `opus` or a full model name (#564) |
| operator | the agentdev operator program, which creates and updates agent pods from Agent objects. Never use this word for a person |
| pod | a Kubernetes pod |
| Prometheus, Loki | the metrics and log services that the observability tools read |
| poll interval | the time between two reads of the forge by an agent when webhooks do not operate |
| process pack | the files (`AGENTS.md`, templates, labels) that the bootstrap proposes to a project |
| observability tools | the read-only MCP tools `prometheus_query`, `loki_query` and `cloud_logging_query` that the pod `obs-mcp` gives |
| port-forward | a `kubectl port-forward` connection from the local computer to a service in the cluster |
| project | one forge repository with its agents |
| pull request (PR) | a request to merge a branch |
| quota | a limit for the pods, the CPU and the memory of the agents namespace |
| router | the agentdev service that receives forge webhooks and wakes agents |
| public port | the port of a service that a Gateway or a reverse proxy publishes (router: 8080, webhooks only) |
| internal port | the port of a service that only callers in the cluster use (router: 8081, `/status`, `/healthz`, `/register`, `/idle`) |
| health port | the port of a service that gives only its health status (router: 8082, `GET /healthz`), for the probes and the health check of the load balancer |
| playbook | an Ansible playbook, for example `infra/ansible/kind.yml` (local) or `infra/ansible/deploy.yml` (GKE) |
| tag | an Ansible tag that selects one part of a playbook, for example `--tags api`. Write "the tag `api`", not "step", because STEP alone is the STE noun for a step of a procedure |
| plain run | a run of the `kind` playbook without `--tags` (prereqs, cluster, forge, operator, agents) |
| run.sh step | one numbered script of the old installation, for example `./run.sh 11`. Removed in 1.3.0; use only in history and upgrade notes |
| scale to zero | the function of the router that stops an agent with no work and starts it when an event occurs |
| security finding | a possible security problem that code scanning (for example GitHub Advanced Security) shows in a thread of a pull request |
| SSHTarget object | the Kubernetes object (`agentdev.dev/v1alpha1`, kind `SSHTarget`) that defines one server of an executor |
| thread | a comment on a line of a pull request, with its replies |
| commit | one saved change of a git repository, identified by its sha |
| draft pull request | a pull request that is not ready for review or merge (on Gitea: a title that starts with `WIP:`) |
| commit status | the result (success, failure, error, pending) that a CI system records for one commit |
| security event | a record of an action that a guardrail stopped |
| SecurityEvent object | the Kubernetes object (`agentdev.dev/v1alpha1`, kind `SecurityEvent`) that the operator makes for each security event |
| guardrail | a check in agentdev that stops an action of an agent |
| job | one issue or one pull request that an agent works on |
| condition | an entry in the status of a Kubernetes object, for example `SecurityPaused` |
| SIEM | a security information and event management system that collects security events |
| webhook | an HTTP request that a service sends to a URL when an event occurs |
| Postgres | the PostgreSQL database of the instance |
| setting | a value in `kind.vars.yml` or `instance.yml` that changes how agentdev operates |
| sidecar | a second container in the agent pod |
| reaper | the periodic check of the API that ends chat sessions that did not start and deletes the Jobs of ended sessions (#568) |
| Claude proxy | the service `claude-proxy` that keeps the Claude credentials and sends the model requests of the agents to the Anthropic API |
| proxy key | the value that identifies an agent to the Claude proxy (Secret `agent-<name>-proxy`) |
| proxy credential | the user name and key with which the egress proxy identifies one agent and gives it its own hosts (Secret `agent-<name>-egress-proxy`, #599) |
| billing budget | the monthly cost limit of the Google Cloud project; it sends alerts, it does not stop spending |
| quota project | the Google Cloud project that a Google API charges for a request |
| token budget | old name of the budget, before 1.2.0 it counted raw tokens; now the budget counts cost units |
| specification (spec) | the project file, for example `my-project.yaml` |
| sync | one reconcile of an `McpProject` by the operator (was one run of `scripts/mcp-sync.sh`) |
| dialog | a small window of the web UI that asks you to confirm or to cancel an action |
| web UI | the agentdev management user interface |
| Gateway | the GKE Gateway (a Google Cloud load balancer) that the Ansible role `ingress` makes in `ingress.mode: gateway` |
| reverse proxy | a server outside the cluster that receives HTTPS requests and sends them to a Service in the cluster |
| external ingress | `ingress.mode: external`: a reverse proxy that you operate publishes the hosts, not the Gateway |
| forwarder | the pods or the address range from which a reverse proxy sends requests into the cluster (`ingress.forwarder`) |
| tailnet | a private Tailscale network |
| NetworkPolicy | the Kubernetes object that controls which pods and addresses can connect to a pod |
| CIDR range | a range of IP addresses in the form `a.b.c.d/n`, for example `100.64.0.0/10` |
| issuer | the URL that identifies the OIDC provider (authentik) in a token |
| header | a named value in an HTTP request or response, for example `Host` |
| subscription | one Claude login (a Claude credential Secret). Agents that use the same Secret use the same subscription |
| usage window | a period in which Claude counts the use of a subscription: 5 hours or 7 days |
| usage limit | a percent of a usage window. When the use is more, agents start no new runs |
| package manager | the program that installs the libraries of a build: `npm`, `pip`, `uv` or `go` |
| registry cache | the agentdev service `registry-cache` that keeps copies of npm, PyPI and Go packages for the agents (#203) |
| remote repository | an Artifact Registry repository that keeps copies of the packages of a public registry |
| upstream | the public registry from which a registry cache gets the packages, for example `registry.npmjs.org` |
| credential broker | the service that adds the value of a project secret to the requests of an agent; the agent does not get the value (#202) |
| External Secrets Operator | the program that copies a value from the secret store into a Kubernetes Secret |
| project secret | a credential that the agents of one project, or one agent, can use (`ProjectSecret` object, #202) |
| rotate | to replace the value of a credential with a new value |
| secret store | the place that keeps the values of project secrets: GCP Secret Manager on GKE, a Kubernetes namespace on `kind` |

Always write the name of the cluster tool as code: `kind`. In STE, "kind" alone is not approved (use TYPE).

These technical names are also allowed in the manuals with their usual meaning: browser, CORS, image (container
image), namespace, nginx, OIDC, password, PKCE, port, redirect URI, session, SSH tunnel, tab (browser tab), token,
user name, authentik blueprint, OIDC provider, public client, claim (a field in a token), authorization code, phase (of an agent: running, stopped and so on), API, CI, CRD, Docker, Gitea, GitHub App,
Helm chart, Ingress, JSON, MFA, NetworkPolicy, Postgres, Redis, tailnet, Terraform, Ansible, playbook, Secret Manager,
Dataplane V2, webhook, workflow, dry run, gateway, annotation, replica, volume, manifest, label (of an issue), card, log,
gVisor, node pool, VM (virtual machine), Workload Identity, SemVer, Spot (VM), billing (the payment account of a
Google Cloud project), state bucket, GKE, GCP, issuer (of a token), endpoint (of an API), certificate (TLS), cookie,
kindnet, Argo CD, Flux, terminal, Claude Code, push notification (a message that the browser shows when the web UI is
not open, #347), Web Push, VAPID key pair, push service, subscription (of a browser to push notifications), device,
field manager (the name that Kubernetes records for the writer of a field, #58), deployment repository,
condition (a status entry of a Kubernetes object, for example `Ready`, #386), health check (of Flux or Argo CD),
Kustomization (the Flux object that applies a directory of a Git repository), Lease (a Kubernetes lock object, #177), canary (the first agent of a
rollout, #176).

User interface labels are written in bold, exactly as the interface shows them, for example **Log in** on the
authentik page. A label is not a word of the text, so a label does not break the word rules.

### Technical verbs

| Verb | Meaning |
|---|---|
| approve | accept a pull request or an approval request |
| assign | give an issue to an agent account |
| clone | copy a git repository with `git clone` |
| click | push a button of a user interface with the mouse pointer |
| deploy | install a component into the cluster |
| deny | refuse an approval request |
| render | write the manifests of an instance to files, with no change to the cluster (`infra/ansible/render.yml`, #384) |
| drain | tell an agent to start no new job and let its running jobs finish (#174) |
| edit | change the text of a forge comment after you wrote it |
| enrol | prepare a server so that an executor can connect to it with SSH certificates |
| log in | start a session on authentik, on Gitea or on Google Cloud (`gcloud auth login`). The authentik and Gitea label is **Log in**. Do not use "sign in" for these. Use "sign in" only for the web UI |
| mute | stop the notifications of a project or a type (#347) |
| merge | add the changes of a pull request to the main branch |
| prune | delete the objects that Flux applied before and that are no longer in Git (#58) |
| publish | make a Service of the cluster available on a public or tailnet URL |
| pause | stop an agent until a person starts it again (STE alternative: stop) |
| git-push | send git commits to the forge with `git push`. STE approves PUSH only as "apply force to move", so write "send the commits" in the text, or `git push` as code |
| register | record a webhook, an agent or an App in the system that uses it |
| resume | start a paused agent again (STE alternative: start again) |
| resolve | mark a thread of a pull request as done |
| revoke | make a token not valid |
| sign in, sign out | start or end a session in the web UI |
| snooze | delay a notification, so that it comes again later (#347) |
| subscribe | ask for push notifications on a device (#347) |

## Before you merge a manual change

1. Make sure that each procedure has numbered steps with one instruction each.
2. Make sure that each WARNING and CAUTION is before its step.
3. Make sure that each sentence has no more than 20 words (procedure) or 25 words (description).
4. Make sure that each word that is not in the approved list is a technical name or a technical verb from this
   page.

The independent reviewer checks these points for each PR that changes a manual.
