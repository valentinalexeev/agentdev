// agentdev operator (#47): reconciles Agent resources (agentdev.dev/v1alpha1) into agent StatefulSets and Services.
// Day-2 lifecycle (add, remove, pause) moves here from scripts; cluster bootstrap stays outside (#4).
package main

import (
	"context"
	"flag"
	"os"
	"strconv"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1 "github.com/valentinalexeev/agentdev/images/operator/api/v1alpha1"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func main() {
	// executor Job helpers (#69): the same binary hashes and verifies plan files
	if code, ok := planHelper(os.Args[1:], os.Stdout); ok {
		os.Exit(code)
	}
	// read-only observability MCP tools (#205): same image, own Deployment (manifests/obs-mcp.yaml.tmpl)
	if len(os.Args) > 1 && os.Args[1] == "obs-mcp" {
		os.Exit(runObsMCP(os.Stdout))
	}
	// optional setup of an external Gitea (#442): same image, Job forge-init-<hash> (infra/ansible/tasks/forge_init.yml)
	if len(os.Args) > 1 && os.Args[1] == "forge-init" {
		os.Exit(runForgeInit(os.Stdout))
	}
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")

	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1.AddToScheme(scheme)

	ns := env("AGENTS_NS", "coding-agents")
	execNS := os.Getenv("EXEC_NS") // deterministic executors (#69); empty: off
	// SSH CA (#204, R133): step-ca and its key Secret in their own namespace, never in EXEC_NS (unnamed secrets get there)
	sshCANS := env("SSH_CA_NS", "agentdev-ssh-ca")
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Cache:                  cacheOptions(ns, execNS), // per kind: agents namespace, executor kinds in EXEC_NS (#161)
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: ":8081",
		// #177: during an operator update the old and the new pod run side by side; only the holder of the Lease
		// reconciles and runs the collector, usage and executor loops (all leader-only runnables). Released on a clean
		// stop, so the new pod takes over at once instead of after the lease duration.
		LeaderElection:                leaderElection(),
		LeaderElectionID:              "agentdev-operator",
		LeaderElectionNamespace:       os.Getenv("OPERATOR_NAMESPACE"),
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		log.Error(err, "manager")
		os.Exit(1)
	}
	r := &AgentReconciler{Client: mgr.GetClient(), Direct: mgr.GetAPIReader(), D: Defaults{
		WorkerImage:        env("WORKER_IMAGE", "ghcr.io/valentinalexeev/agentdev-worker:latest"),
		ForgeImage:         env("FORGE_IMAGE", "ghcr.io/valentinalexeev/agentdev-forge:latest"),
		PullPolicy:         env("IMAGE_PULL_POLICY", "IfNotPresent"),
		ForgeURL:           os.Getenv("FORGE_URL"),
		ForgePublicURL:     os.Getenv("FORGE_PUBLIC_URL"),
		GitHubURL:          env("GITHUB_URL", "https://github.com"),
		Reviewer:           os.Getenv("REVIEWER"),
		BotboardURL:        os.Getenv("BOTBOARD_URL"),
		PollSeconds:        env("POLL_SECONDS", "20"),
		IdleSeconds:        env("IDLE_SECONDS", "900"),
		Approvals:          env("APPROVALS", "false"),
		ApprovalsURL:       os.Getenv("APPROVALS_URL"),
		ApprovalTimeout:    env("APPROVAL_TIMEOUT_MINUTES", "30"),
		EgressProxy:        os.Getenv("EGRESS_PROXY"),
		ClaudeProxyURL:     os.Getenv("CLAUDE_PROXY_URL"),
		ClaudeUpstreamHost: os.Getenv("CLAUDE_UPSTREAM_HOST"),
		CostLabels:         parseCostLabels(os.Getenv("COST_LABELS")),
		StorageClass:       os.Getenv("AGENT_STORAGE_CLASS"), // #173; empty: cluster default
		StateStorage:       env("AGENT_STATE_STORAGE", "10Gi"),
		AgentEgressHosts:   os.Getenv("AGENT_EGRESS_HOSTS"), // harness guide text (#206)
		RegistryProxy:      os.Getenv("REGISTRY_PROXY"),     // harness guide text (#206, #203)
		// #625: own egress hosts never cover these while the registry cache is on
		RegistryUpstreamHosts: os.Getenv("REGISTRY_UPSTREAM_HOSTS"),
		ServerChecks:          os.Getenv("OBS_MCP_PROBES") == "true", // harness guide lists server checks (#206, #205)
		ExecNS:                execNS,
		// #251 part 3: empty or invalid gives the default (render.go)
		AgentEphemeralRequest: os.Getenv("AGENT_EPHEMERAL_REQUEST"),
		AgentEphemeralLimit:   os.Getenv("AGENT_EPHEMERAL_LIMIT"),
		ForgeMirrorLimit:      os.Getenv("FORGE_MIRROR_LIMIT"),
		ForgeEphemeralLimit:   os.Getenv("FORGE_EPHEMERAL_LIMIT"),
		GraceSeconds:          env("AGENT_GRACE_SECONDS", "300"),
		DrainMaxMinutes:       env("DRAIN_MAX_MINUTES", "60"),
		Secrets:               os.Getenv("SECRETS_STORE") != "",
		BrokerURL:             os.Getenv("CREDENTIAL_BROKER_URL"),
	}, Drains: &DrainSignals{}, ns: ns,
		// rolling rollout of a new agent template (#176)
		Rollout: RolloutConfig{Canary: os.Getenv("ROLLOUT_CANARY"), MaxUnavailable: envInt("ROLLOUT_MAX_UNAVAILABLE", 1),
			Gate:        envDuration("ROLLOUT_GATE_SECONDS", time.Second, 120*time.Second),
			GateTimeout: envDuration("ROLLOUT_GATE_TIMEOUT_MINUTES", time.Minute, 15*time.Minute)}}
	// #251: a forge limit below its mirror evicts agent pods in a loop; refuse the configuration instead
	if err := r.D.validateEphemeral(); err != nil {
		log.Error(err, "configuration")
		os.Exit(1)
	}
	// #598: the deployment's custom toolchains. A malformed TOOLCHAINS stops the operator; an invalid entry only makes
	// the Agents that name it InvalidToolchain.
	tcs, err := parseToolchains(os.Getenv("TOOLCHAINS"), os.Getenv("SETUP_EGRESS_HOSTS"))
	if err != nil {
		log.Error(err, "configuration")
		os.Exit(1)
	}
	for name, c := range tcs {
		if c.err != "" {
			log.Info("custom toolchain is invalid", "toolchain", name, "reason", c.err)
		}
	}
	r.D.Toolchains = tcs
	if err := r.SetupWithManager(mgr); err != nil {
		log.Error(err, "controller")
		os.Exit(1)
	}
	// security events (#70): follow agent pod logs, record SecurityEvents, auto-pause
	cs, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		log.Error(err, "clientset")
		os.Exit(1)
	}
	// subscription usage limits (#93): fed by the collector, re-evaluated every 30 s (thresholds, window resets)
	DefaultFiveHour = envPct("USAGE_FIVE_HOUR", DefaultFiveHour)
	DefaultWeekly = envPct("USAGE_WEEKLY", DefaultWeekly)
	usage := &Usage{Client: mgr.GetClient(), Direct: mgr.GetAPIReader(), NS: ns, Now: time.Now}
	if err := mgr.Add(usage); err != nil {
		log.Error(err, "usage")
		os.Exit(1)
	}
	// #196 (ADR 0002 D4): OpenTelemetry metrics on a separate port (9464), scraper only; "off" disables
	if addr := env("METRICS_LISTEN", ":9464"); addr != "off" {
		h, shutdown, err := newOperatorMetrics(os.Getenv("TELEMETRY_OTLP_URL"), usage.pausedNow)
		if err != nil {
			log.Error(err, "metrics")
			os.Exit(1)
		}
		if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
			return serveOperatorMetrics(ctx, addr, h, shutdown)
		})); err != nil {
			log.Error(err, "metrics")
			os.Exit(1)
		}
	}
	col := &Collector{Client: mgr.GetClient(), Direct: mgr.GetAPIReader(), NS: ns, Logs: kubeLogs(cs), Now: time.Now, Usage: usage,
		Drains: r.Drains, Requeue: r.requeueAgent, Recorder: mgr.GetEventRecorderFor("agentdev-operator"), //nolint:staticcheck // core/v1 Events: the Role grants events in the core group only
		ProxyUsage: os.Getenv("CLAUDE_PROXY_URL") != "",
		C: SecurityConfig{
			PauseAfter:        envInt("SECURITY_PAUSE_AFTER", 5),
			Retention:         time.Duration(envInt("SECURITY_RETENTION_DAYS", 30)) * 24 * time.Hour,
			MaxPerAgent:       envInt("SECURITY_MAX_PER_AGENT", 500),
			RatePerMin:        envInt("SECURITY_RATE_PER_MIN", 10),
			RateBurst:         envInt("SECURITY_RATE_BURST", 20),
			ApprovalRetention: time.Duration(envInt("APPROVAL_RETENTION_DAYS", 90)) * 24 * time.Hour,
			Rescan:            15 * time.Second,
		}}
	if err := mgr.Add(col); err != nil {
		log.Error(err, "security collector")
		os.Exit(1)
	}
	// external forwarder watch (#213): off unless FORWARDER_NS and FORWARDER_SELECTOR are set (ingress.forwarder)
	if fns, sel := os.Getenv("FORWARDER_NS"), parseSelector(os.Getenv("FORWARDER_SELECTOR")); fns != "" && sel != nil {
		fw := &ForwarderWatch{Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(), NS: fns, Selector: sel, EventsNS: ns,
			After: time.Duration(envInt("FORWARDER_NOT_READY_MINUTES", 10)) * time.Minute, Every: 30 * time.Second, Now: time.Now}
		if err := mgr.Add(fw); err != nil {
			log.Error(err, "forwarder watch")
			os.Exit(1)
		}
	}
	if execNS != "" {
		if execNS == ns {
			log.Error(nil, "EXEC_NS must not be the agents namespace: write credentials never live next to agents")
			os.Exit(1)
		}
		ex := &ExecutorPoller{Client: mgr.GetClient(), Direct: mgr.GetAPIReader(), Logs: kubePodLogs(cs), Now: time.Now,
			C: ExecConfig{NS: execNS, AgentsNS: ns, CostLabels: parseCostLabels(os.Getenv("COST_LABELS")), HelperImage: env("OPERATOR_IMAGE", "ghcr.io/valentinalexeev/agentdev-operator:latest"),
				GitImage: env("FORGE_IMAGE", "ghcr.io/valentinalexeev/agentdev-forge:latest"), PullPolicy: env("IMAGE_PULL_POLICY", "IfNotPresent"),
				ForgeURL: os.Getenv("FORGE_URL"), GitHubAPI: os.Getenv("GITHUB_API_URL"), GitHubURL: os.Getenv("GITHUB_URL"),
				Poll:       time.Duration(envInt("EXECUTOR_POLL_SECONDS", 60)) * time.Second,
				Lookback:   time.Duration(envInt("EXECUTOR_LOOKBACK_HOURS", 24)) * time.Hour,
				Retention:  time.Duration(envInt("EXECUTOR_RETENTION_DAYS", 30)) * 24 * time.Hour,
				Storage:    env("EXECUTOR_PLAN_STORAGE", "1Gi"),
				ApplyStart: time.Duration(envInt("EXECUTOR_APPLY_START_MINUTES", 30)) * time.Minute,
				// executor egress (#135): proxy URL and the hosts every executor may reach
				EgressProxy:     os.Getenv("EXECUTOR_EGRESS_PROXY"),
				EgressHosts:     strings.Fields(os.Getenv("EXECUTOR_EGRESS_HOSTS")),
				EgressMaxEvents: envInt("SECURITY_RATE_BURST", 20)},
			EgressLogs: kubeSinceLogs(cs), SSHCA: sshCAFromSecret(mgr.GetAPIReader(), sshCANS)}
		if err := mgr.Add(ex); err != nil {
			log.Error(err, "executor poller")
			os.Exit(1)
		}
		// probe catalogue (#205): server_check of obs-mcp, only with PROBE_LISTEN and a token file
		ex.Forge = ex.defaultForge
		if ps, listen, err := probeServerFromEnv(ex); err != nil {
			log.Error(err, "probe server")
		} else if ps != nil {
			if err := mgr.Add(probeRunnable{s: ps, listen: listen}); err != nil {
				log.Error(err, "probe server")
				os.Exit(1)
			}
			log.Info("probe catalogue on", "listen", listen)
		}
		log.Info("deterministic executors on", "namespace", execNS)
		if sshCANS == execNS || sshCANS == ns {
			log.Error(nil, "SSH_CA_NS must be its own namespace: the operator may read Secrets in EXEC_NS and the agents namespace")
			os.Exit(1)
		}
		// SSH server enrolment (#204): SSHTargets in EXEC_NS; idle until scripts/ssh-ca-init.sh made the CA Secrets
		if err := mgr.Add(newSSHEnroller(mgr.GetClient(), mgr.GetAPIReader(), execNS, sshCANS)); err != nil {
			log.Error(err, "ssh enroller")
			os.Exit(1)
		}
	}
	// scoped secrets store (#202): ProjectSecret -> ExternalSecret ps-<name>; off without SECRETS_STORE
	if store := os.Getenv("SECRETS_STORE"); store != "" {
		psr := &ProjectSecretReconciler{Client: mgr.GetClient(), NS: ns, Store: store,
			Refresh:  time.Duration(envInt("SECRETS_REFRESH_SECONDS", 60)) * time.Second,
			Property: os.Getenv("SECRETS_REMOTE_PROPERTY"),
			Recorder: mgr.GetEventRecorderFor("agentdev-operator")} //nolint:staticcheck // core/v1 Events, as for Agents
		if err := psr.SetupWithManager(mgr); err != nil {
			log.Error(err, "projectsecret controller")
			os.Exit(1)
		}
		if err := mgr.Add(&BrokerSync{Client: mgr.GetClient(), Direct: mgr.GetAPIReader(), NS: ns, Every: 15 * time.Second}); err != nil {
			log.Error(err, "credential broker sync")
			os.Exit(1)
		}
		log.Info("scoped secrets store on", "store", store)
	}
	// MCP per project (#383, was scripts/mcp-sync.sh): McpProject -> ContextForge; MCP_CONTEXTFORGE_URL=off disables
	if on, err := setupMcpProjects(mgr, ns, os.Getenv); err != nil {
		log.Error(err, "mcpproject controller")
		os.Exit(1)
	} else if on {
		log.Info("mcp projects on")
	}
	_ = mgr.AddHealthzCheck("healthz", healthz.Ping)
	// ready only once the caches synced (#161): a cache that cannot list/watch never syncs, so rollout status (kind.yml,
	// deploy.yml) fails on kind and GKE alike instead of passing before the crash loop
	_ = mgr.AddReadyzCheck("readyz", cacheSynced(mgr.GetCache()))
	log.Info("agentdev-operator starting", "namespace", ns)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Error(err, "run")
		os.Exit(1)
	}
}

// leaderElection: on unless LEADER_ELECT=false (local runs outside a cluster) or no OPERATOR_NAMESPACE is known.
func leaderElection() bool {
	return os.Getenv("LEADER_ELECT") != "false" && os.Getenv("OPERATOR_NAMESPACE") != ""
}

// envPct reads a percent 1..100; any other value keeps def.
func envPct(k string, def int) int {
	if n := envInt(k, def); n >= 1 && n <= 100 {
		return n
	}
	return def
}
