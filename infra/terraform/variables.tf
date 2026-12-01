variable "project_id" {
  description = "GCP project id of this agentdev instance (created by bootstrap/)."
  type        = string
}

variable "region" {
  description = "Region for the cluster, registry and network, e.g. europe-west4."
  type        = string
}

variable "zone" {
  description = "Zone for the zonal GKE cluster (zonal keeps the control plane within the GKE free tier), e.g. europe-west4-a."
  type        = string
}

variable "cluster_name" {
  type    = string
  default = "agentdev"
}

variable "create_artifact_registry" {
  description = "Create the Artifact Registry Docker repo, its API and IAM roles. The Ansible roles pull images from GHCR (image_registry), so false is enough unless you mirror images yourself."
  type        = bool
  default     = true
}

variable "system_machine_type" {
  description = "Node type for the always-on system pool (router, forge connector, operator, management UI)."
  type        = string
  default     = "e2-standard-2"
}

variable "agent_machine_type" {
  description = "Node type for the gVisor agent pool. Each agent pod requests ~0.2 CPU / 512Mi and can burst to 2 CPU / 2Gi."
  type        = string
  default     = "e2-standard-4"
}

variable "agent_pool_max_nodes" {
  description = "Upper bound for the agent pool autoscaler. The pool scales to zero when no agents run."
  type        = number
  default     = 3
}

variable "agent_pool_spot" {
  description = "Use Spot VMs for agent nodes (cheaper, can be preempted; agents resume from their PVC state)."
  type        = bool
  default     = true
}

variable "labels" {
  description = "Labels on every resource (#184), merged over service = \"agentdev\". Set environment to dev, stage or prod. GCP rules: lower-case keys and values."
  type        = map(string)
  default     = {}
  validation {
    condition     = alltrue([for k, v in var.labels : can(regex("^[a-z][a-z0-9_-]{0,62}$", k)) && can(regex("^[a-z0-9_-]{0,63}$", v))])
    error_message = "labels: keys must match ^[a-z][a-z0-9_-]{0,62}$ and values ^[a-z0-9_-]{0,63}$ (GCP label rules, lower case)."
  }
  validation {
    condition     = !contains(keys(var.labels), "environment") || contains(["dev", "stage", "prod"], lookup(var.labels, "environment", ""))
    error_message = "labels.environment must be dev, stage or prod."
  }
}
variable "system_pool_spot" {
  description = "Use Spot VMs for the system pool (about 60-70% cheaper). When Google reclaims the node, router, operator and proxies are down for about a minute; polling (poll_seconds) picks up missed webhooks. Changing it replaces the pool."
  type        = bool
  default     = false
}
variable "system_pool_min_nodes" {
  description = "Minimum node count of the system pool autoscaler (#313). 0 lets scripts/cluster-stop.sh keep the pool at 0 nodes, and a later terraform apply does not start a node again. With platform pods, the autoscaler keeps at least one node."
  type        = number
  default     = 1
  validation {
    condition     = var.system_pool_min_nodes >= 0 && var.system_pool_min_nodes <= 2 && floor(var.system_pool_min_nodes) == var.system_pool_min_nodes
    error_message = "system_pool_min_nodes must be a whole number from 0 to 2 (the maximum of the system pool)."
  }
}

# Cluster add-ons (#208). Lean by default: the system pool is sized for the platform, so add-ons agentdev does not use
# are off. Every add-on costs CPU and memory on the system pool nodes. Set an input back to keep an old cluster as it was.
variable "gateway_enabled" {
  description = "Keep the GKE load balancer controller and the Gateway API channel. null (default): on when public_hosts is set, off when it is empty. true with an empty public_hosts keeps them anyway. false with public_hosts is refused: the Gateway and the managed certificate need the GKE load balancer."
  type        = bool
  default     = null
  validation {
    condition     = var.gateway_enabled != false || length(var.public_hosts) == 0
    error_message = "gateway_enabled = false needs an empty public_hosts: the Gateway and the managed certificate need the GKE load balancer."
  }
}

variable "enable_managed_prometheus" {
  description = "Google Managed Service for Prometheus on the cluster (operator and a collector on every node). agentdev does not use it, so it is off by default."
  type        = bool
  default     = false
}

variable "enable_filestore_csi" {
  description = "Filestore CSI driver add-on (a pod on every node and a controller). agentdev uses persistent disks only, so it is off by default."
  type        = bool
  default     = false
}

variable "monitoring_components" {
  description = "GKE monitoring components. The default [\"SYSTEM_COMPONENTS\"] leaves out POD, DAEMONSET, DEPLOYMENT and STATEFULSET, which run kube-state-metrics. null keeps the GKE default list. Must include SYSTEM_COMPONENTS. Cloud Logging is not an input: it carries the security events (#70)."
  type        = list(string)
  default     = ["SYSTEM_COMPONENTS"]
  validation {
    condition     = var.monitoring_components == null || contains(coalesce(var.monitoring_components, []), "SYSTEM_COMPONENTS")
    error_message = "monitoring_components must include SYSTEM_COMPONENTS (GKE requires it)."
  }
}

variable "create_budget" {
  description = "Create the monthly billing budget, its notification channels and the roles/billing.costsManager grant for the automation account on billing_account_id (#199). The first apply needs billing.accounts.setIamPolicy on the billing account. false = none of these."
  type        = bool
  default     = true
}

variable "budget_amount_usd" {
  description = "Monthly billing budget, in budget_currency (the name is historical); alerts at 50/90/100%. The budget alerts, it does not stop spending."
  type        = number
  default     = 150
}

variable "budget_currency" {
  description = "ISO 4217 currency of the budget. Must equal the billing account currency, else the Budgets API answers 400 with no detail."
  type        = string
  default     = "USD"
  validation {
    condition     = can(regex("^[A-Z]{3}$", var.budget_currency))
    error_message = "budget_currency must be a 3-letter ISO 4217 code such as USD or EUR."
  }
}

variable "billing_account_id" {
  description = "Billing account the budget is attached to (format 012345-6789AB-CDEF01). Needed only for the budget."
  type        = string
}

variable "budget_alert_emails" {
  description = "Extra e-mail recipients for budget alerts (billing admins always get them)."
  type        = list(string)
  default     = []
}

variable "github_repository" {
  description = "owner/repo of the DEPLOYMENT repository whose GitHub Actions on main may use the automation service account (Workload Identity Federation)."
  type        = string
}

variable "create_plan_identity" {
  description = "Create the read-only plan identity for deployment PRs (#291): service account agentdev-plan, Workload Identity pool github-pr for pull_request runs of github_repository, read access to the state bucket. Opt-in (#421): the apply account needs one-time owner grants first (docs/admin.md \"Show the plan on deployment pull requests\")."
  type        = bool
  default     = false
}

variable "plan_state_bucket" {
  description = "State bucket the plan identity may read; null = \"<project_id>-tfstate\" (the bucket bootstrap/ creates)."
  type        = string
  default     = null
}

variable "public_hosts" {
  description = "DNS names of the public HTTPS entry point (#120): the webhook host and the UI host (can be the same). Each needs a DNS A record to webhook_ip. Empty: no certificate, no public entry point."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for h in var.public_hosts : can(regex("^([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\\.)+[a-z]{2,63}$", h))])
    error_message = "public_hosts: lower-case DNS names without scheme, port, path or wildcard."
  }
}

variable "cloud_armor" {
  description = "Attach a Cloud Armor policy (size limit, per-IP rate limit) to the public backends. Costs about $5/month plus $1 per rule."
  type        = bool
  default     = false
}

variable "cloud_armor_requests_per_minute" {
  description = "Cloud Armor: requests per minute per client IP before 429."
  type        = number
  default     = 300
}

variable "public_max_request_bytes" {
  description = "Cloud Armor: largest accepted request body (Content-Length) in bytes. The router accepts at most 5 MB."
  type        = number
  default     = 5000000
}

# Node boot disks (#170). Size defaults to the GKE default (100 GB); type defaults to pd-standard (owner decision on
# PR #191), so a pool created with the GKE default pd-balanced is replaced once. Changing any of these replaces the
# node pool (nodes are recreated; agents resume from their PVCs).
variable "system_disk_size_gb" {
  description = "Boot disk size (GB) of system pool nodes. They hold only images and ephemeral pod data; 30 is enough. Changing it replaces the pool."
  type        = number
  default     = 100
  validation {
    condition     = var.system_disk_size_gb >= 10
    error_message = "system_disk_size_gb must be at least 10 (GKE minimum)."
  }
}

variable "system_disk_type" {
  description = "Boot disk type of system pool nodes: pd-standard, pd-balanced or pd-ssd. Changing it replaces the pool."
  type        = string
  default     = "pd-standard"
  validation {
    condition     = contains(["pd-standard", "pd-balanced", "pd-ssd"], var.system_disk_type)
    error_message = "system_disk_type must be pd-standard, pd-balanced or pd-ssd."
  }
}

variable "agent_disk_size_gb" {
  description = "Boot disk size (GB) of agent pool nodes (worker image plus gVisor overhead; 50 is enough). Changing it replaces the pool."
  type        = number
  default     = 100
  validation {
    condition     = var.agent_disk_size_gb >= 10
    error_message = "agent_disk_size_gb must be at least 10 (GKE minimum)."
  }
}

variable "agent_disk_type" {
  description = "Boot disk type of agent pool nodes: pd-standard, pd-balanced or pd-ssd. Changing it replaces the pool."
  type        = string
  default     = "pd-standard"
  validation {
    condition     = contains(["pd-standard", "pd-balanced", "pd-ssd"], var.agent_disk_type)
    error_message = "agent_disk_type must be pd-standard, pd-balanced or pd-ssd."
  }
}

# ---------- platform secrets (#381) ----------
variable "external_secrets" {
  description = "Platform secrets through the External Secrets Operator (#381): generate the secrets in Secret Manager and make the per-namespace reader accounts. Set together with external_secrets.mode: external in instance.yml. Default false: nothing from secrets.tf, as in 1.1."
  type        = bool
  default     = false
}
variable "agent_names" {
  description = "Agent names (the `agents[].name` of instance.yml). Terraform makes the wake token agent-<name>-wake-token of each one once (#381)."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for a in var.agent_names : can(regex("^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$", a))])
    error_message = "agent_names: DNS labels (lower-case letters, digits, -)."
  }
}

variable "keep_existing_secret_values" {
  description = "Generated secrets that already have a value (an upgrade from 1.1.x, where the playbook made them). Terraform adds no version for these names, so the values stay. See imports.tf.example of the deployment template."
  type        = list(string)
  default     = []
}

variable "forge_init" {
  description = "The forge-init Job of an external Gitea runs (forge_init.enabled in instance.yml, #442). The platform reader may then read gitea-admin-token and github-app-webhook-secret (#459). Needs external_secrets = true."
  type        = bool
  default     = false
}

variable "platform_extra_secret_ids" {
  description = "More Secret Manager ids the platform namespace may read (for example the forwarder pre-auth key funnel-sidecar-authkey). A trailing * is a prefix."
  type        = list(string)
  default     = []
}

variable "project_secrets" {
  description = "Project secrets (#202) with external_secrets: Google service accounts for External Secrets Operator (read) and the API (write-only), limited to Secret Manager secrets agentdev-ps-*. Copy `terraform output project_secrets` into instance.yml."
  type        = bool
  default     = true
}

variable "platform_namespace" {
  type    = string
  default = "agentdev-platform"
}

variable "agents_namespace" {
  type    = string
  default = "coding-agents"
}

variable "executors_namespace" {
  type    = string
  default = "agentdev-executors"
}

variable "forwarder_namespace" {
  description = "Namespace of the deployed forwarder (instance.yml ingress.forwarder.namespace with deploy, #316). Empty: no forwarder secrets reader."
  type        = string
  default     = ""
}

variable "forwarder_authkey_secret" {
  description = "Secret Manager id of the forwarder pre-auth key (ingress.forwarder.deploy.authkey_secret)."
  type        = string
  default     = "funnel-sidecar-authkey"
}

variable "registry_proxy" {
  description = "Create Artifact Registry remote repositories (npm, PyPI, Go) as the agents' package cache (#203), a reader service account with IAM per repository, and its Workload Identity binding. Needs create_artifact_registry. Set the Ansible registry_proxy to artifact_registry to use them."
  type        = bool
  default     = false
  validation {
    condition     = !var.registry_proxy || var.create_artifact_registry
    error_message = "registry_proxy needs create_artifact_registry = true. Without Artifact Registry use the in-cluster caches (Ansible registry_proxy: cluster)."
  }
}
