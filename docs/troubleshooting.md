# Troubleshooting

## Find the cause of a problem

1. Show the pods:
   `kubectl -n coding-agents get pods`
2. Show the log of the agent loop and the forge sidecar:
   `kubectl -n coding-agents logs -f -l app=coding-agent --prefix --all-containers`
3. Show the log of the router:
   `kubectl -n coding-agents logs deploy/webhook-router`
4. Find the symptom in the tables below and do the procedure.

NOTE: On `kind`, "run the tag `<tag>`" means this command:
`ansible-playbook infra/ansible/kind.yml -e @kind.vars.yml --tags <tag>`. Load the secrets before it:
`set -a; source .env; set +a`. A `kind` setting such as `MCP_PROJECTS` is in `kind.vars.yml`.

## Agents and issues

| Symptom | Cause | Procedure |
|---|---|---|
| The agent log shows `claude-proxy: the token budget of agent ... is used`. | The agent used its token budget for 24 hours (#66). | 1. Wait. The agent continues when the 24-hour window has free tokens. 2. Or set a larger budget (admin.md, *Claude proxy and token budget*). |
| The agent log shows `claude-proxy: missing or wrong agent key`. | The Secret `agent-<name>-proxy` does not agree with the signing key. | 1. Deploy again: run the tag `agents` (kind), or a pull request in the deployment repository. 2. Start the agent again. |
| The agent log shows `claude-proxy: no Claude credential for agent`. | The proxy has no `claude-shared` and no `claude-<name>`. | 1. Add the credential (admin.md, *Give an agent its own Claude credential*). 2. Deploy again. |
| The playbook stops with `has no recognised Claude credential`. | The Secret Manager secret has no line `CLAUDE_CODE_OAUTH_TOKEN=...` or `ANTHROPIC_API_KEY=...`. For example, it has only the token. | 1. Add a new version with the key name: `CLAUDE_CODE_OAUTH_TOKEN=<token>`. 2. Deploy again. |
| The forge sidecar log shows the security event `usage-report-refused`. | The agent image is older than the proxy. Or a tool in the agent pod sent a usage report. | 1. Update the agent images (the tag `agents` on kind, or the playbook). 2. If the images are new, read the job and look for an injection attempt. |
| The agent log shows `claude-proxy: upstream not reachable`. | The proxy cannot connect to `api.anthropic.com`. | 1. Run `kubectl -n coding-agents logs deploy/claude-proxy`. 2. Examine the NetworkPolicy `claude-proxy` and the DNS of the cluster. |
| The agent does not write a comment on an assigned issue. | The assignee is not the exact login of the agent. Or the agent does not run. Or the forge token is not valid. | 1. Examine the assignee. 2. Run `kubectl -n coding-agents get pods`. 3. If the log shows `cannot authenticate to forge`, give the agent a new forge token. |
| The agent does not start an assigned issue. The log shows `label not added by a writer, skipped`. | The person who assigned the issue (Gitea) or added the label (GitHub) last does not have write permission on the repository (#237). | 1. Make sure that a person with write permission assigns the issue again. 2. Or give that person write permission. |
| The agent asks a question, but the issue has no `needs-decision` label. The log shows `could not add the label needs-decision`. | The label does not exist in the repository (#236). | 1. Make the label `needs-decision` in the repository. The agent adds it to the next question. |
| The agent log shows the security event `label-not-allowed` or `comment-not-own`. | The agent tried to change a label that is not on its list, or to edit a comment of a different author (#236). | 1. Read the issue or the review of the job and look for an injection attempt. |
| The agent writes a comment, but does not open a pull request. | The Claude call failed (credential, quota). Or the agent made no change. Or the agent asks a question or is blocked. | 1. Read the log of the agent. If the agent made no change, the issue shows "could not produce a change". 2. If the issue shows "I need a decision", write your answer in a comment. |
| The bootstrap issue shows `not ready`. | The check in the list failed (permission to send commits to the forge, tracker, Claude). | 1. Correct that item. 2. Start the agent again. The agent writes a new report only when the result changes. |
| Agents react only each `POLL_SECONDS`. | Webhooks do not get to the router. Or the agent is not registered. | 1. If the router log shows `rejected delivery (signature)`, make the webhook secrets the same. 2. Make sure that `/status` of the router lists the agent. |
| A request to `/status` or `/healthz` of the router gives 404. | Since #214, the public port 8080 of the router accepts only webhooks. | 1. Use the internal port 8081, for example `kubectl -n coding-agents exec deploy/webhook-router -- node -e "require('http').get('http://localhost:8081/status',r=>r.pipe(process.stdout))"`. |
| The router pod is not ready, or the load balancer shows the webhook backend as unhealthy. | The probe or the health check does not use the health port 8082 (#218). Or a NetworkPolicy blocks port 8082. Or the router image is older than the manifests. | 1. Make sure that the probes and the HealthCheckPolicy `webhook-router` use port 8082. 2. Deploy again with the playbook of the same release as `image_tag`. |
| The playbook stops with `post-deploy smoke test (#213)`. | A public host does not answer as expected. Or the pods of the forwarder are not Ready. For example, the auth key of a tailnet ingress expired. Or the managed certificate is not active yet. | 1. Read the URL and the answer in the message. 2. If a forwarder pod is not Ready, read its log and correct it (for example, a new auth key). 3. If the answer is `-1`, examine DNS, the certificate and the reverse proxy. 4. Run the playbook again. To skip the test one time, set `ingress.smoke: false` (admin.md, *Post-deploy smoke test*). |
| The router log shows `no agent among [...]`. | The event is about a person who has no agent. | No procedure. This is correct for issues that are not assigned to an agent. |
| The agent pod shows `OOMKilled`. | The agent has too many items at the same time for its memory limit. | 1. Decrease `MAX_CONCURRENT`, or increase the memory limit. |
| The agent stopped and does not start again. | Scale to zero is on, and no event for the agent occurred. | 1. Assign an issue or write a comment. 2. Find `scaled ... -> 1` and errors in the router log. |
| The new operator pod is running, but no agent changes. Its log shows `attempting to acquire leader lease`. | The old operator pod still holds the Lease `agentdev-operator` (#177). | 1. Wait. The Lease ends 15 seconds after the old pod stops. 2. If the old pod hangs, delete it. |
| The agent log shows `Claude proxy not reachable: waiting`. | The Claude proxy restarts (an update), or it does not run. | 1. Wait up to `CLAUDE_PROXY_WAIT` seconds. 2. If the message continues, run `kubectl -n coding-agents get pods -l app=claude-proxy`. |
| `scripts/rollout-wait.sh` or the playbook shows `rollout STOPPED: agent ... failed`. | The new version failed the health check on that agent (#176): a container restarted, or the pod was not ready in time. | 1. Read the agent log: `kubectl -n coding-agents logs agent-<name>-0 -c agent --previous`. 2. Correct the setting, or revert the upgrade pull request. The rollout starts again with the canary. |
| The canary shows `Updating` with the reason `the canary is paused` or `the canary is blocked`. | The canary cannot run, so the health check cannot start (#176). The other agents wait. | 1. Resume the canary, or remove the `agentdev/blocked` annotation from its StatefulSet. 2. Or set a different `canary` and re-run the playbook. |
| Agents show `Waiting` for a long time after an upgrade. | The canary or the agent before it is still `Updating`: it drains a running job (#174) or its health check runs. | 1. Wait. 2. Examine the agent that shows `Updating`. |
| An agent stays on the old image after an upgrade. Its `Updated` condition shows `Draining`. | The agent has a running job (#174). | 1. Wait. The operator replaces the pod after the job, or after `DRAIN_MAX_MINUTES`. 2. To replace it now, delete the pod: `kubectl -n coding-agents delete pod agent-<name>-0`. The job continues on the new pod. |
| The agent does not start new work. The log shows `drain requested: no new jobs`. | The pod has the annotation `agentdev/drain`. | 1. If no upgrade runs, remove the annotation: `kubectl -n coding-agents annotate pod agent-<name>-0 agentdev/drain-`. |
| The agent log shows `continuing an interrupted job`. | The pod stopped while the job ran (#175). The job continues from its last step. | No procedure. If the log then shows `could not resume Claude session`, the transcript is gone and Claude starts the task again. |
| The agent tries the same item again after a delay. | The job failed. The delay increases up to a maximum. | 1. Read the log of the agent. It shows the failure and `retry in Ns`. |
| The bootstrap stops with a message about branch protection. | The repository has a rule already. The bootstrap keeps the rule. | 1. Keep the rule, or run the bootstrap again with `REPLACE_BRANCH_PROTECTION=1`. |
| The agent log shows `push to agent/<name>/... failed: push refused: ... protected path`. | The change touches `.github/workflows/` (or a different `PROTECTED_PATHS` entry). | No procedure. This is the design (#64): a person makes that change. The issue shows "could not produce a change". |
| The agent log shows `AGENTDEV_SECURITY_EVENT` lines. | A guardrail stopped an action. The JSON gives the rule and the action. | 1. For `high`, read the issue or the review of the job and look for an injection attempt. 2. Also examine `medium` git-config and hook events after a Claude run. |
| A build or a download in the agent fails with `403` or `CONNECT tunnel failed`. | The host is not on the egress allow-list (#65). | 1. Find the host in the log of `egress-proxy` (refer to *Egress allow-list* in admin.md). 2. If the project needs the host, add it to the allow-list. |
| A tool in the agent cannot connect, but the proxy log shows no line for it. | The tool does not use `HTTPS_PROXY`. The NetworkPolicy stops the direct connection. | 1. Set the proxy for the tool (for example in its configuration file). |
| All agents cannot connect to the internet after the GKE deploy. The proxy log shows DNS errors. | The policy `egress-proxy-dns` is missing. | 1. Run the playbook again. 2. Run `kubectl -n coding-agents get networkpolicy egress-proxy-dns`. |
| The playbook stops with `FQDNNetworkPolicy is not available`. | The cluster does not have FQDN network policy. | 1. Apply `infra/terraform`. 2. On a Standard cluster, run `kubectl -n kube-system rollout restart ds anetd`. |
| `egress-proxy` shows `OOMKilled`. | Squid uses more memory than its limit. | 1. Increase the memory limit in `manifests/egress.yaml.tmpl`. |
| The agent does not start new work. The log shows `subscription usage limit: new runs paused`. | The subscription is at the usage limit, or Claude refused a run because of its rate limit. | 1. On the **Usage** page, find the reason and the end time. 2. Wait for the end time. Or an administrator increases the global usage limit. |
| The agent log shows `sync: the forge sidecar failed`. | The `forge` container does not run, or it cannot connect to the forge. | 1. Run `kubectl -n coding-agents logs agent-<name>-0 -c forge`. 2. Examine `FORGE_TOKEN` in the Secret `agent-<name>`. |

## Executors

| Symptom | Cause | Procedure |
|---|---|---|
| The pull request shows no `agentdev/trusted-plan` status. | The pull request does not change a file below `spec.path`. Or the executor is paused or `invalid`. | 1. Run `kubectl -n agentdev-executors get executors`. 2. Read the condition `Ready` of the executor. |
| The executor shows the phase `error`. | The forge token is not valid, or the forge cannot be reached. | 1. Read the message of the condition `Ready`. 2. Replace `FORGE_TOKEN` in `exec-<name>-forge`. |
| The run shows `no plan hash from the helper container`. | The plan command did not write `$(PLAN_FILE)`. | 1. Correct `spec.plan.command`. |
| The apply Job fails in the container `verify`. | The plan file is not the approved file. | Do not apply. Examine the namespace for changes, and make a new pull request. |
| The executor shows the phase `invalid` with the reason `DuplicateEnvironment`. | An other `Executor` has the same `spec.environment`. Only the oldest one runs. | 1. Delete the duplicate `Executor`, or give it its own environment. |
| A pull request gets no plan, and its branch is in a fork. | Pull requests from forks are not planned by default. | 1. Push the branch to the repository, or set `spec.allowForkPRs: true` (read admin.md first). |
| The checkout of a merge or apply run takes long. | The commit is more than 200 commits deep on the branch. The checkout then fetches the full history of the branch. | No action. The checkout fetches only the protected branch, never a commit by id. |
| The run shows `executor spec changed since the merge plan` or the apply run shows `executor spec changed since the approval`. | The `Executor` was changed (image, commands, credentials, repository, branch or path) after the plan. | 1. Make sure that the change was intended. 2. Merge a new commit to plan again. |
| The run shows `approval decided more than 30m0s ago, apply not started` or `approval decided after its deadline`. | The operator was not running after the decision, or the decision came after `spec.approvalHours`. | 1. Merge a new commit to plan again. |
| The run shows `approval does not match the merge plan`. | The approval request was changed or replaced. | This is a security event (`executor.refused`, high). Examine who can write approvals. |

## Interactive sessions

| Symptom | Cause | Procedure |
|---|---|---|
| `agent-chat.sh` shows that the session has no chat. | The clone failed, or Claude did not start. | 1. Run `kubectl -n coding-agents logs <pod>`. 2. Examine the chat token and the Claude secret. |
| A chat session stopped automatically. | No person was connected for `IDLE_SECONDS`, or the session got to the maximum of 8 h. | 1. Start a new session. Each session has a new clone. |
| A chat session cannot send commits. | This is the design: a session can only read and write issues. | 1. Write an issue and assign it to an agent. |

## MCP tools

| Symptom | Cause | Procedure |
|---|---|---|
| The readiness shows `mcp: ContextForge did not list this project's tools`. | ContextForge does not run, or a server in `mcp:` is not available. | 1. Run `kubectl -n agentdev-platform get pods`. 2. Run `kubectl -n coding-agents describe mcpp <project>` and read the message. |
| `scripts/bootstrap-project.sh` stops with `has mcp: but ContextForge is not deployed`. Or the agents do not get MCP tools. | ContextForge is deployed only for the project specifications in `MCP_PROJECTS` (kind) or `mcp_projects` (GKE). | 1. Add the path of the specification to `MCP_PROJECTS` in `kind.vars.yml`, or to `mcp_projects` in `ansible/instance.yml`. 2. Run the tag `mcp` (kind) or the playbook (GKE) again. |
| `kubectl -n coding-agents get mcpp` shows `Ready` `False`. Or the agents do not get MCP tools. | The `McpProject` status gives the reason: `HostNotAllowed` (a server is not in the allow-list), `ContextForgeUnavailable` (ContextForge is not deployed, or the admin login failed), `NoTools` (a server does not answer), `SyncFailed` (the message names the step). | 1. Run `kubectl -n coding-agents describe mcpp <project>` and read the message. 2. For `ContextForgeUnavailable`, make sure that the specification is in `MCP_PROJECTS` (kind) or `mcp_projects` (GKE) and run the tag `mcp` (kind) or the playbook (GKE). 3. For `NoTools`, make sure that the MCP server pods operate. The operator tries again every minute. |
| An `McpProject` shows `HostNotAllowed`. | The server is not in the allow-list. | 1. Make sure that you trust the server (`docs/security.md` R51). 2. Add its host to `MCP_ALLOWED_HOSTS` (kind) or `mcp_allowed_hosts` (GKE). 3. Run the tags `mcp,operator` (kind) or the playbook (GKE): the operator gets the new list. |
| The agent does not have a new tool. | The pod started before the sync. | 1. Run `kubectl -n coding-agents delete pod agent-<name>-0`. |

## authentik, API and web UI

| Symptom | Cause | Procedure |
|---|---|---|
| The authentik login page shows again after each login. | The port-forward uses http. The session cookies are only for https. | 1. Start the port-forward to port `443`. 2. Use https://localhost:9443/. |
| The API gives 401 for a new token. | The issuer of the token is not the same as `API_OIDC_ISSUER`. You logged in through a different URL. | Do one of these procedures. A: Log in through the URL in `API_OIDC_ISSUER`. B: Set `API_OIDC_ISSUER` to your URL. Then run the tag `api` again. |
| External ingress: the authentik login page goes to `http://` or to the Service name. | The reverse proxy does not send `X-Forwarded-Proto` or the public `Host`, or its address is not in `authentik_trusted_proxy_cidrs`. | 1. Set the headers `Host`, `X-Forwarded-Proto: https` and `X-Forwarded-For` on the reverse proxy. 2. Add its source range to `authentik_trusted_proxy_cidrs`. 3. Run the playbook again. Refer to *Use an external ingress* in the administration guide. |
| A SecurityEvent with source `ingress` and rule `forwarder-not-ready` (agent `ingress-forwarder`). | No pod of the external forwarder (`ingress.forwarder`) was Ready for `ingress.forwarder_not_ready_minutes`. The public hosts do not answer. An example cause is an expired auth key of the forwarder. | 1. Examine the pods: `kubectl -n <forwarder namespace> get pods -l <pod_selector>`. 2. Read the logs of the forwarder pod. 3. Repair the cause (for example, a new auth key). 4. Make sure that the operator log shows `external forwarder is Ready again`. |
| External ingress: the reverse proxy gets a timeout from `agentdev-ui` or `authentik-server`. | The default-deny NetworkPolicy of the platform namespace stops the reverse proxy. `ingress.forwarder` is not set, or it does not select the reverse proxy. | 1. Set `ingress.forwarder` (`namespace`, `pod_selector` or `cidrs`). 2. Run the playbook again. 3. Examine the policies: `kubectl -n agentdev-platform get networkpolicy agentdev-ui-from-forwarder -o yaml`. |
| The playbook stops at "Check the ingress mode and hosts". | `ingress.mode` is not `gateway` or `external`, or `ingress.host` is not set or is not a plain DNS name. | Correct the `ingress` values in `instance.yml`. |
| In the web UI, **Sign in** does nothing. The browser console shows a CORS error. | The address of the web UI is not a strict redirect URI of the `agentdev` client. | 1. In `manifests/authentik-blueprint-agentdev.yaml`, add `http(s)://<ui host>/callback` as `strict`. 2. Run the tag `authentik` again. |

## Approvals

| Symptom | Cause | Action |
|---|---|---|
| The agent waits, and a `/approve` comment has no effect | The comment is edited, the id is wrong, or the commenter does not have write access | Write a new comment with the correct id. Make sure that you have write access to the repository. |
| No request gets a decision | The API does not have a forge token, or `APPROVALS` is not set on the API | Refer to *Turn on approvals* in the administration guide. Examine the log of `deploy/agentdev-api`. |
| A request shows "void" | The job ended, the issue or pull request closed, a new commit replaced the old commit, or the agent pod stopped | No action. If the agent needs the action again, it makes a new request. |
| No approvals comment | Web Push sent the request to a person with write access, so the agent wrote no comment. Or the job is not known, or the forge refused the comment | Open **Approvals** in the web UI. Examine the log of the `forge` container of the agent pod: "sent by Web Push, no forge comment" is the first cause. |
| A push is refused with `push-approval-pending` | Nobody made a decision in 14 minutes | Make a decision on the same request. The agent sends the same commit again in the next pass and uses the decision. |

## Deployment CI (GKE)

| Symptom | Cause | Procedure |
|---|---|---|
| The `preflight` job of the deployment CI stops at `get-credentials` or at `Required CRDs` with `NOT_FOUND` or `cluster agentdev not found`, and `infra` does not run. | The GKE cluster does not exist (a first install, or the cluster was deleted to stop the cost). The template from before #471 checks the cluster before `infra` can make it. | 1. Pin agentdev 1.2.0 or later (`ref=`, `image_tag`, `agentdev_ref`). 2. Copy `.github/workflows/deploy.yml` from `examples/deployment/gcp-gke` of that release. 3. Run the workflow again (Actions, deploy, Run workflow). `preflight` then does only the checks that need no cluster, `infra` makes the cluster, and `preflight-cluster` checks the CRDs. Do not apply `terraform/` locally. |
| `preflight-cluster` shows the notice `no cluster` and `deploy` or `render` continues. | `infra` ran, but the cluster is not there (an apply that made no cluster). | Examine the log of the `infra` job. The `deploy` job stops at `get-credentials` if the cluster is missing. |
| `preflight-cluster` stops with `cannot read the GKE cluster`. | `gcloud container clusters describe` failed for a reason that is not "not found" (permission, API). The checks are not skipped. | Examine the gcloud message in the log. Make sure that the automation account has `roles/container.admin`. |

## kind cluster (tag `cluster`)

| Symptom | Cause | Procedure |
|---|---|---|
| The tag `prereqs` or `cluster` stops with `kind v0.24 or later is needed`. | The installed `kind` is too old, or `kind version` shows no version. | 1. Install a new `kind`: `brew upgrade kind`. 2. Run the tag `cluster` again. |
| The shell shows `ansible-playbook: command not found`. | ansible-core is not installed. | 1. Install it: `pipx install ansible-core` (2.17 or later). 2. Run the playbook again. || `kind create cluster` stops with `port is already allocated` or `address already in use`. | A different program or a different `kind` cluster uses port 8080 or 3000 of the computer. `manifests/kind-config.yaml` (`extraPortMappings`) needs these ports. | 1. Stop the other program, or delete the other cluster: `kind delete cluster --name <name>`. 2. Or remove `extraPortMappings` from a copy of the configuration and set `kind_cluster_config` to the copy. Then use `kubectl port-forward` for the web pages. |

## agent-sandbox (tag `sandbox`)

| Symptom | Cause | Procedure |
|---|---|---|
| The tag `sandbox` stops at `Download the agent-sandbox release manifest`. | No access to github.com, or `AGENT_SANDBOX_VERSION` is not a release. | 1. Examine the version in `kind.vars.yml`. 2. Run the tag `sandbox` again. The manifest is kept in `~/.cache/agentdev` after the first download. |
| The tag `sandbox` stops with `No module named 'kubernetes'`. | The Python package of `kubernetes.core` is not installed for ansible. | 1. Install it: `pipx inject ansible-core kubernetes`. 2. Install the collection: `ansible-galaxy collection install -r infra/ansible/requirements.yml`. 3. Run the tag `sandbox` again. |
| The tag `sandbox` stops at `Warm pool has 1 ready sandbox` after 300 s. | The sandbox pod can not start (image not loaded, PVC not bound, or the sandbox node is full). | 1. Examine the pods: `kubectl --context kind-agentdev -n agents get pods,pvc`. 2. Examine the events: `kubectl --context kind-agentdev -n agents describe pod`. 3. Run the tag `sandbox` again. |

## Sandbox checks (tag `sandbox-test`)

| Symptom | Cause | Procedure |
|---|---|---|
| The tag `sandbox-test` stops at `Claim is Ready`. | The tag `sandbox` was not done, or the warm pool has no ready sandbox. | 1. Run the tag `sandbox` again. 2. Examine the pool: `kubectl --context kind-agentdev -n agents get sandboxwarmpool,sandbox,pods`. 3. Run the tag `sandbox-test` again. |
| The tag `sandbox-test` stops at `Isolation check` or `Pod uses the runtime class gvisor`. | The sandbox does not run under gVisor. | 1. Run the tag `cluster` again (it checks gVisor). 2. Examine `runtimeClassName` in `manifests/sandbox-template.yaml`. 3. Run the tag `sandbox-test` again. |
| The tag `sandbox-test` stops at `Suspend released the pod` or `Sandbox is Ready again`. | The controller did not suspend or resume the sandbox in 180 s. | 1. Examine the controller: `kubectl --context kind-agentdev -n agent-sandbox-system logs deploy/agent-sandbox-controller`. 2. Run the tag `sandbox-test` again. The tag sets the sandbox to `Running` and the warm pool to 1 also after a failure. |
| The tag `sandbox-test` says `Claude Code ran but hello.txt is missing`. | The API key is not valid, or the sandbox has no access to the Claude API. | 1. Examine the key. 2. Run the tag `sandbox` with `ANTHROPIC_API_KEY` exported. 3. Run the tag `sandbox-test` again. This is a warning, the tag does not fail. |

To claim a new sandbox, delete the claim of the tag: `kubectl --context kind-agentdev -n agents delete sandboxclaim agentdev-sandbox-test`.

## Forge (tag `forge`)

| Symptom | Cause | Procedure |
|---|---|---|
| The tag `forge` stops at `Gitea answers on http://localhost:3000`. | The kind cluster has no port mapping for 3000, or Gitea did not start. | 1. Examine the pod: `kubectl --context kind-agentdev -n forge get pods,pvc`. 2. If the cluster was made without `manifests/kind-config.yaml`, run the tag `cluster` again. 3. Run the tag `forge` again. |
| The tag `forge` stops at `Repo owner/playground` with status 401. | `FORGE_ADMIN_PASSWORD` is not the password of the existing owner account. | 1. Write the password that was used the first time in `.env`, and load `.env` again. 2. Run the tag `forge` again. |
| An agent can not push: the token in `.secrets/<agent>.token` is rejected. | The token file is from an older forge (the forge was made again). | 1. Delete `.secrets/<agent>.token`. 2. Run the tag `forge` again, it mints a new token. |

## SSH access for executors

| Symptom | Cause | Procedure |
|---|---|---|
| The SSHTarget stays `Pending` with `SSH CA: Secret step-ca-provisioner`. | The CA is not set up. | 1. Do the task "Set up the SSH certificate authority" in `admin.md`. 2. Wait one minute. |
| The SSHTarget shows `HostKeyMismatch`. | The server sent a host key with another fingerprint. | 1. On the server, run `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`. 2. If the fingerprint is the same as `status.observedFingerprint`, correct `spec.hostKeyFingerprint`. 3. If it is not the same, do not continue: another computer answers on that address. |
| The SSHTarget shows `Unreachable`. | The operator cannot open a TCP connection to the server, or the server has no ed25519 host key. | 1. Examine `spec.host` and `spec.port`. 2. Make sure that the firewall of the server lets the cluster connect. 3. Make sure that `/etc/ssh/ssh_host_ed25519_key` exists. |
| The SSHTarget stays `Enrolling` with `probe failed ... unable to authenticate`. | The snippet is not applied, or sshd did not load it. | 1. On the server, run `sshd -T \| grep -i trustedusercakeys`. 2. Apply the output of `scripts/ssh-enrol.sh <target>` again. 3. Read the sshd log: `journalctl -u ssh -n 50`. |
| The SSHTarget shows `probe failed ... ssh: no authorities for hostname` or `ssh: certificate signed by unrecognized authority`. | The server does not send the host certificate, or sends an old one. | 1. Run `scripts/ssh-enrol.sh <target>` again. The file has the current host certificate. 2. Apply it. 3. On the server, examine `HostCertificate` in `/etc/ssh/sshd_config.d/50-agentdev.conf`. |
| A merge plan or an apply fails with `ssh: spec.ssh is set but the executor has no Ready SSHTarget`. | No server of the executor is `Ready`. | 1. Run `kubectl -n agentdev-executors get sshtargets`. 2. Do the procedure for the phase that you see. 3. Merge a new commit to plan again. |
| Ansible says `PTY allocation request failed`. | The tool asks for a terminal, and the certificates permit none. | 1. Set `ANSIBLE_SSH_USETTY=False` (the executor sets it). 2. Do not use `-t` in your own `ssh` commands. |
| Ansible says `connect-proxy: the executor egress proxy refused`. | The host is not a `Ready` SSHTarget of this executor, or the proxy did not load the new rule yet. | 1. Examine `spec.executor` of the SSHTarget. 2. Wait 15 seconds plus one poll, then start the run again. |
| `sshd -t` fails after the snippet. | The sshd version is older than 8.2, or `sshd_config` has a `Match` block before the `Include` line. | 1. Read the error of `sshd -t`. 2. Move the `Include /etc/ssh/sshd_config.d/*.conf` line to the start of `/etc/ssh/sshd_config`. |

## Report a problem that continues

WARNING: Do not put credentials in the issue.

1. Open an issue with the **Incident** template.
2. Add the part of the log that shows the problem.
