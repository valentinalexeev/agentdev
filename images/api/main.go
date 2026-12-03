// agentdev API (#46, #12): the management API behind authentik OIDC.
// Read: overview of the agents (state from Kubernetes). Write (#57 step 3): pause, resume, edit, create, delete Agents. Every /api call needs a valid OIDC bearer
// token from the configured issuer and audience; /healthz is open.
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type config struct {
	Issuer    string // OIDC issuer URL as it appears in tokens (the URL users log in through)
	Discovery string // where the API fetches the OIDC configuration (in-cluster authentik); defaults to Issuer
	Audience  string // OIDC client id of the API
	Namespace string // agents namespace
	Addr      string
	ForgeURL  string // forge API for the live permission check of writes (#57)
	AdminGrp  string // OIDC group that may create, delete and always pause agents
	// security events (#70)
	DatabaseURL string // platform Postgres (secret agentdev-api-db); empty: events kept in memory only (dev)
	DBMigrate   bool   // run schema.sql as the API login (no separate owner role; tests and standalone use)
	// SIEM outputs are read by outputsFromEnv (outputs.go) from the Secret agentdev-api-siem
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	cfg := config{
		Issuer:    os.Getenv("OIDC_ISSUER"),
		Discovery: os.Getenv("OIDC_DISCOVERY_URL"),
		Audience:  os.Getenv("OIDC_AUDIENCE"),
		Namespace: env("AGENTS_NS", "coding-agents"),
		Addr:      env("ADDR", ":8080"),
		ForgeURL:  os.Getenv("FORGE_URL"),
		AdminGrp:  env("ADMIN_GROUP", "agentdev-admins"),

		DatabaseURL: os.Getenv("DATABASE_URL"),
		DBMigrate:   os.Getenv("DATABASE_MIGRATE") == "true",
	}
	if cfg.Issuer == "" || cfg.Audience == "" {
		log.Fatal("OIDC_ISSUER and OIDC_AUDIENCE are required")
	}
	ctx := context.Background()
	verify, err := newVerifier(ctx, cfg.Issuer, cfg.Discovery, cfg.Audience)
	if err != nil {
		log.Fatalf("oidc: %v", err)
	}
	agents, err := newKubeAgents(cfg.Namespace)
	if err != nil {
		log.Fatalf("kubernetes: %v", err)
	}
	store, err := openStore(ctx, cfg)
	if err != nil {
		log.Fatalf("security events: %v", err)
	}
	// SIEM outputs (#70 webhook, #71 syslog over TLS and OTLP): outputs.go
	outs, err := outputsFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("security outputs: %v", err)
	}
	s := &sink{store: store, outs: outs}
	for _, o := range outs {
		go o.Run(ctx)
	}
	go watchSecurityEvents(ctx, agents.d, cfg.Namespace, s)
	go watchPermissions(ctx, agents.d, cfg.Namespace) // #505, #570: audit entry on a change of spec.permission, spec.model or spec.effort
	// FORGE_API_TOKEN (from the Secret agentdev-api-forge) only needs read access to the repositories. Without it every
	// write that needs the forge is refused (fail closed); the admin group can still pause agents.
	defaultFiveHour, defaultWeekly = envPct("USAGE_FIVE_HOUR", defaultFiveHour), envPct("USAGE_WEEKLY", defaultWeekly)
	gp := newGiteaPerms(cfg.ForgeURL, os.Getenv("FORGE_API_TOKEN"))
	// GitHub (#87): the App (GITHUB_APP_ID, GITHUB_APP_PRIVATE_KEY_FILE) or a read-only GITHUB_API_TOKEN. Without
	// either, every GitHub permission check fails closed (503); agentdev-admins can still pause, add and remove.
	gh, err := githubFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("github: %v", err)
	}
	perms := forgePerms{gitea: gp}
	if gh != nil {
		perms.github = gh
		log.Printf("github permission checks on %s (%s)", gh.api, map[bool]string{true: "App", false: "token"}[gh.key != nil])
	}
	wr := &writer{store: agents, perms: perms, adminGroup: cfg.AdminGrp, usage: agents,
		limits: agentLimits{Total: envCount("MAX_AGENTS"), PerUser: envCount("MAX_AGENTS_PER_USER")}, // #27, 0 = no cap
		events: store, source: mustAgentsSource()}
	agents.source = wr.source
	log.Printf("agents source: %s (#58)", wr.source)
	// #345, jobs.go; #519: fresh for 90 s (longer than the Work board's 60 s poll), served stale up to 10 min
	wr.jobs = newJobCache(forgeJobs{gitea: gp, github: gh}, 90*time.Second, 10*time.Minute)
	wr.platform = newPlatformChecker(agents, forgeProbeFrom(gp, gh), cfg.Namespace, env("PLATFORM_NS", "agentdev-platform"))
	if wr.limits.Total > 0 || wr.limits.PerUser > 0 {
		log.Printf("agent limits: max %d in total, %d per user (0 = none)", wr.limits.Total, wr.limits.PerUser)
	}
	switch vns, gp := os.Getenv("SECRETS_VALUES_NS"), os.Getenv("SECRETS_GCP_PROJECT"); { // project secrets (#202)
	case gp != "": // GKE: Secret Manager through Workload Identity, write-only IAM (secrets_gcp.go)
		wr.secrets = &secretsAPI{w: wr, ps: agents, values: newGCPValues(gp), agents: agents}
		log.Printf("project secrets on, values in Secret Manager of %s", gp)
	case vns != "": // kind: Kubernetes Secrets, write-only RBAC
		wr.secrets = &secretsAPI{w: wr, ps: agents, values: &kubeValues{k: agents, ns: vns}, agents: agents}
		log.Printf("project secrets on, values in namespace %s", vns)
	}
	imux := http.NewServeMux()            // the internal listener (INTERNAL_ADDR): agent pods only (NetworkPolicy)
	if os.Getenv("APPROVALS") == "true" { // #67: forge decisions, and the internal listener the agents' sidecars ask
		dc := newDecider(agents, agents, gp, perms)
		dc.github = gh
		dc.pods = agents
		for _, l := range strings.Split(os.Getenv("APPROVAL_DENY_ACCOUNTS"), ",") {
			if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
				dc.denyLogins[l] = true
				approvalDenyLogins[l] = true // the UI refuses the same accounts
			}
		}
		go dc.run(ctx, time.Duration(envInt("APPROVAL_POLL_SECONDS", 15))*time.Second)
		imux.Handle("GET /internal/approvals/{agent}/{id}", internalDecision(agents))
		imux.Handle("POST /internal/approvals/{agent}/{id}/void", internalVoid(agents))
	}
	// run log of jobs (#425, runlog.go): the agents' forge sidecars send run events to the internal listener; the
	// caller must be a running pod of that agent. Always on: the listener and its NetworkPolicy exist without approvals.
	var jes jobEventStore = &memJobEvents{}
	if pg, ok := store.(*pgStore); ok {
		jes = pg
	}
	wr.runlog = jes
	imux.Handle("POST /internal/run-events/{agent}", (&runLog{store: jes, agents: agents, pods: agents}).ingest())
	go pruneJobEvents(ctx, jes)
	// agent merges (#608, merges.go): the sidecar reports a gated merge with its merge audit token (TokenReview); the
	// caller must also be a running pod of that agent
	imux.Handle("POST /internal/merges/{agent}", mergeIngest(agents, agents, &kubeMergeReviewer{c: agents.c, ns: cfg.Namespace}))
	isrv := &http.Server{Addr: env("INTERNAL_ADDR", ":8081"), Handler: imux, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	go func() { log.Fatal(isrv.ListenAndServe()) }()
	if os.Getenv("CHAT_SESSIONS") == "true" { // console chat sessions (#346, chat.go)
		chatSvc = chatFromEnv(ctx, wr, agents, store, gh)
		// #571: the sidecar of a chat pod asks who allowed a label call (chat_labels.go)
		imux.Handle("POST /internal/chat/{id}/label-asked", chatSvc.labelAsked())
	}
	// notifications for each user (#347): NOTIFY_CHANNELS lists the channels on for this instance (webpush); the
	// NotificationChannel object in PLATFORM_NS gives the VAPID key and the allowed push hosts
	if chans := strings.Split(os.Getenv("NOTIFY_CHANNELS"), ","); slices.Contains(chans, "webpush") {
		ns, _ := store.(notifyStore)
		if ns == nil {
			ns = newMemNotify()
		}
		cs := &channelSource{k: agents, ns: env("PLATFORM_NS", "agentdev-platform"), enabled: true}
		go cs.run(ctx)
		var ar *approvalReader
		if os.Getenv("APPROVALS") == "true" {
			ar = &approvalReader{store: agents, w: wr, agents: agents}
		}
		p := newPusher(ns, wr, ar, cs.get)
		wr.notify = &notifyAPI{store: ns, w: wr, channels: cs.get, limit: newRateLimiter(30, time.Minute), push: p}
		go p.run(ctx)
		if ar != nil { // #523: the sidecar comments on the forge only when push reaches nobody (404 here: it comments)
			imux.Handle("GET /internal/approvals/{agent}/reach", internalReach(p, agents, agents))
		}
	}
	srv := &http.Server{Addr: cfg.Addr, Handler: routes(verify, agents, store, wr), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
	log.Printf("agentdev-api on %s, issuer %s, namespace %s", cfg.Addr, cfg.Issuer, cfg.Namespace)
	log.Fatal(srv.ListenAndServe())
}

// envPct reads a percent 1..100; any other value keeps def.
func envPct(k string, def int) int {
	if n := envInt(k, def); validPct(n) {
		return n
	}
	return def
}

// envCount reads a cap (#27): digits only, 0 or empty = no cap. Any other value stops the API at start (fail closed:
// a typo must not silently turn a limit off).
func envCount(k string) int {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || !digitsRe.MatchString(v) {
		log.Fatalf("%s must be a whole number 0 or more (0 = no limit), got %q", k, v)
	}
	return n
}

var digitsRe = regexp.MustCompile(`^[0-9]{1,6}$`)

// modelChoiceRe: a chat model choice (#570), the same rule as the operator's spec.model (images/operator/render.go
// modelChars): an alias or a full name of a claude-proxy price family, optional [1m]. effortChoices: claude --effort.
var (
	modelChoiceRe = regexp.MustCompile(`^(opus|sonnet|haiku|fable|claude-(opus|sonnet|haiku|fable)(-[a-z0-9]+)*)(\[1m\])?$`)
	effortChoices = []string{"low", "medium", "high", "xhigh", "max"}
)

func modelChoiceOK(v string) bool  { return len(v) <= 80 && modelChoiceRe.MatchString(v) }
func effortChoiceOK(v string) bool { return slices.Contains(effortChoices, v) }

// envChoices reads a comma-separated allow-list (#570, CHAT_MODELS, CHAT_EFFORTS); empty: none beyond the agent's own
// value. An entry that fails ok stops the API at start (fail closed: no arbitrary string reaches Claude or the proxy).
func envChoices(k string, ok func(string) bool) []string {
	out := []string{}
	for _, v := range strings.Split(os.Getenv(k), ",") {
		if v = strings.TrimSpace(v); v == "" || slices.Contains(out, v) {
			continue
		}
		if !ok(v) || len(out) >= 20 {
			log.Fatalf("%s: %q is not an allowed value (or more than 20 entries)", k, v)
		}
		out = append(out, v)
	}
	return out
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

// openStore connects to Postgres and runs the migrations, or falls back to memory when no database is configured.
func openStore(ctx context.Context, cfg config) (eventStore, error) {
	if cfg.DatabaseURL == "" {
		log.Printf("DATABASE_URL not set: security events and the audit trail are kept in memory only (lost on restart)")
		auditDB = &memAudit{}
		return newMemStore(), nil
	}
	pg, err := newPgStore(ctx, cfg.DatabaseURL, cfg.DBMigrate)
	if err != nil {
		return nil, err
	}
	if !cfg.DBMigrate { // the db-init Job owns the schema (#382): serve only once it applied this version
		if err := waitSchema(ctx, pg.db, schemaVersion(), schemaWait); err != nil {
			return nil, err
		}
	}
	go func() {
		for {
			if _, err := pg.Prune(ctx); err != nil {
				log.Printf("prune security_events: %v", err)
			}
			if _, err := pg.PruneAudit(ctx); err != nil {
				log.Printf("prune api_audit: %v", err)
			}
			if !sleepCtx(ctx, 24*time.Hour) {
				return
			}
		}
	}()
	auditDB = pg
	return pg, nil
}

// verifier checks a raw bearer token and returns the caller's identity.
type verifier func(ctx context.Context, raw string) (*identity, error)

type identity struct {
	Subject  string `json:"sub"`
	Username string `json:"preferred_username"`
	Email    string `json:"email"`
	// ForgeLogin* are the custom claims of scope "forge" (#88, #122), the only source of the forge user name:
	// forge_login_<kind> per forge kind, forge_login as the fallback (forgeUserOf).
	ForgeLogin       string   `json:"forge_login,omitempty"`
	ForgeLoginGitHub string   `json:"forge_login_github,omitempty"`
	ForgeLoginGitea  string   `json:"forge_login_gitea,omitempty"`
	Groups           []string `json:"groups,omitempty"` // authentik groups (profile scope); agentdev-admins is checked here
}

// agentLister returns the agents' current state.
type agentLister interface {
	List(ctx context.Context) ([]agent, error)
}

type agent struct {
	Name          string   `json:"name"`
	Repos         []string `json:"repos"`
	Forge         string   `json:"forge,omitempty"`
	Phase         string   `json:"phase"` // running | starting | stopped | paused | blocked | invalid
	Replicas      int32    `json:"replicas"`
	Ready         int32    `json:"ready"`
	Managed       bool     `json:"managed"` // an Agent object exists (#57); false: a StatefulSet from before the operator
	MaxConcurrent int32    `json:"maxConcurrent,omitempty"`
	// spec.model and spec.effort (#570): the Claude model and effort of the agent's runs and the default of its chat
	// sessions; empty: Claude Code's default
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	ScaleToZero bool   `json:"scaleToZero"`
	Paused      bool   `json:"paused"`
	// api | git (#58): a Git-owned Agent is read-only in the API except pause and resume; empty for managed: false
	Source string `json:"source,omitempty"`
	// SecurityEvents in the last 7 days (#70)
	SecurityEvents int `json:"securityEvents"`
	// Claude tokens in the last 24 h and the agent's limit (0 = none), from the credential proxy (#66, budget.go)
	BudgetUsed  *int64 `json:"budgetUsed,omitempty"`
	BudgetLimit *int64 `json:"budgetLimit,omitempty"`
}

func routes(verify verifier, agents agentLister, events eventStore, wr *writer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.Handle("GET /api/me", auth(verify, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, r.Context().Value(ctxIdentity{}))
	})))
	mux.Handle("GET /api/agents", auth(verify, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, err := agents.List(r.Context())
		if err != nil {
			log.Printf("list agents: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "cannot read agents"})
			return
		}
		// R35 (#380): an admin sees every agent; any other user only the agents with a repository where the user has
		// write access on the forge (the rule of GET /api/security-events). wr nil (tests only): no filter.
		if wr != nil {
			id, _ := r.Context().Value(ctxIdentity{}).(*identity)
			if names := wr.visibleAgents(r.Context(), id); names != nil {
				keep := make(map[string]bool, len(names))
				for _, n := range names {
					keep[n] = true
				}
				vis := make([]agent, 0, len(list))
				for _, a := range list {
					if keep[a.Name] {
						vis = append(vis, a)
					}
				}
				list = vis
			}
		}
		// counter badge on the overview (#70): events of the last 7 days per agent
		if events != nil {
			counts, err := events.Counts(r.Context(), time.Now().Add(-7*24*time.Hour))
			if err != nil {
				log.Printf("count security events: %v", err)
			}
			for i := range list {
				list[i].SecurityEvents = counts[list[i].Name]
			}
		}
		addBudgets(r.Context(), list) // #66
		if wr == nil {
			writeJSON(w, http.StatusOK, map[string]any{"agents": list})
			return
		}
		// repo, scope=mine, limit and cursor (#345, scope.go); without them the answer is as before
		q := r.URL.Query()
		id, _ := r.Context().Value(ctxIdentity{}).(*identity)
		sc, err := wr.scopeOf(r.Context(), id, q)
		if err == nil && q.Get("limit") == "" && q.Get("cursor") == "" && q.Get("repo") == "" && !sc.mine {
			writeJSON(w, http.StatusOK, map[string]any{"agents": list})
			return
		}
		pg, perr := parsePage(q, 1<<20)
		if err == nil {
			err = perr
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		kept := list[:0]
		for _, a := range list {
			if sc.agent(a) {
				kept = append(kept, a)
			}
		}
		span, next := pg.slice(len(kept))
		resp := map[string]any{"agents": kept[span[0]:span[1]]}
		if next != "" {
			resp["next_cursor"] = next
		}
		writeJSON(w, http.StatusOK, resp)
	})))
	// R35 (#308): admins see every event, other users only the events of the agents they own (forge write access)
	mux.Handle("GET /api/security-events", auth(verify, listSecurityEvents(events, wr)))
	if wr != nil { // writes to Agent objects (#57 step 3), see write.go
		mux.Handle("GET /api/jobs", auth(verify, http.HandlerFunc(wr.listJobs)))                                    // #345, jobs.go
		mux.Handle("GET /api/stream", auth(verify, wr.stream()))                                                    // #345, stream.go (SSE)
		mux.Handle("GET /api/jobs/{agent}/{job}/events", auth(verify, http.HandlerFunc(wr.listRunEvents)))          // #425
		mux.Handle("GET /api/jobs/{agent}/{job}/events/stream", auth(verify, http.HandlerFunc(wr.streamRunEvents))) // #425
		mux.Handle("GET /api/agents/{name}", auth(verify, http.HandlerFunc(wr.agentDetail)))                        // #344, detail.go
		if wr.platform != nil {
			mux.Handle("GET /api/platform", auth(verify, wr.platform.handler(wr.adminGroup))) // #344, admins only
		}
		mux.Handle("PATCH /api/agents/{name}", auditAuth("patch", auth(verify, http.HandlerFunc(wr.patch))))
		mux.Handle("POST /api/agents", auditAuth("create", auth(verify, http.HandlerFunc(wr.create))))
		mux.Handle("GET /api/audit", auth(verify, listAudit(auditDB, wr.adminGroup))) // #91, admins only
		mux.Handle("DELETE /api/agents/{name}", auditAuth("delete", auth(verify, http.HandlerFunc(wr.delete))))
		if as, ok := wr.store.(approvalStore); ok { // approvals (#67, approvals.go): forge comments or the UI
			ar := &approvalReader{store: as, w: wr, agents: agents}
			mux.Handle("GET /api/approvals", auth(verify, http.HandlerFunc(ar.list)))
			mux.Handle("GET /api/approvals/{name}", auth(verify, http.HandlerFunc(ar.get)))
			mux.Handle("POST /api/approvals/{name}/decision", auditAuth("approval-decision", auth(verify, http.HandlerFunc(ar.decide))))
		}
	}
	if wr != nil && wr.notify != nil { // notifications for each user (#347), notify.go and push.go
		n := wr.notify
		mux.Handle("GET /api/push/vapid-public-key", auth(verify, http.HandlerFunc(n.vapidKey)))
		mux.Handle("POST /api/push/subscriptions", auth(verify, http.HandlerFunc(n.subscribe)))
		mux.Handle("DELETE /api/push/subscriptions", auth(verify, http.HandlerFunc(n.unsubscribe)))
		mux.Handle("GET /api/notify/settings", auth(verify, http.HandlerFunc(n.getSettings)))
		mux.Handle("PUT /api/notify/settings", auth(verify, http.HandlerFunc(n.putSettings)))
		// no OIDC token: the service worker has none. The signed, single-use action token is the credential; runAction
		// audits every outcome itself (auditAuth would log a 401 here as a missing bearer token)
		mux.Handle("POST /api/push/action", http.HandlerFunc(n.action))
	}
	if wr != nil && wr.usage != nil { // subscription usage limits (#93), see usage.go
		// every signed-in user, filtered by forge write access (review #102, R35 #308); Secret names for admins only
		mux.Handle("GET /api/usage", auth(verify, http.HandlerFunc(wr.getUsage)))
		mux.Handle("PUT /api/usage/global", auditAuth("set-limits", auth(verify, http.HandlerFunc(wr.putGlobal))))
		mux.Handle("PUT /api/usage/projects/{owner}/{repo}", auditAuth("set-limits", auth(verify, http.HandlerFunc(wr.putProject))))
	}
	if wr != nil && wr.secrets != nil { // project secrets (#202), write-only, see secrets.go
		s := wr.secrets
		mux.Handle("GET /api/secrets", auth(verify, http.HandlerFunc(s.list)))
		mux.Handle("POST /api/secrets", auditAuth("secret-create", auth(verify, http.HandlerFunc(s.create))))
		mux.Handle("PUT /api/secrets/{name}/value", auditAuth("secret-rotate", auth(verify, http.HandlerFunc(s.rotate))))
		mux.Handle("DELETE /api/secrets/{name}", auditAuth("secret-delete", auth(verify, http.HandlerFunc(s.remove))))
	}
	if chatSvc != nil && wr != nil {
		chatSvc.routes(mux, verify)
	}
	return mux
}

// chatSvc serves /api/sessions (#346); nil when CHAT_SESSIONS is not true.
var chatSvc *chatAPI

// chatFromEnv builds the chat service. A missing CHAT_TOKEN_KEY or worker image stops the API (fail closed).
func chatFromEnv(ctx context.Context, wr *writer, agents *kubeAgents, events eventStore, gh *githubForge) *chatAPI {
	key := os.Getenv("CHAT_TOKEN_KEY")
	if len(key) < 32 {
		log.Fatal("CHAT_SESSIONS=true needs CHAT_TOKEN_KEY (Secret agentdev-api-chat, 32 characters or more)")
	}
	// #424: the session pod is the agent's pod (its StatefulSet's template), so images, forge, Claude and egress
	// settings come from the operator; the API needs only the session limits
	jc := chatJobConfig{Namespace: agents.ns, WorkerImage: os.Getenv("CHAT_WORKER_IMAGE"),
		IdleSeconds: envInt("CHAT_IDLE_SECONDS", 1800), MaxSeconds: int64(envInt("CHAT_MAX_SECONDS", 28800))}
	if jc.WorkerImage == "" {
		log.Fatal("CHAT_SESSIONS=true needs CHAT_WORKER_IMAGE")
	}
	days := envInt("CHAT_RETENTION_DAYS", 30)
	chatRetentionDays = days
	var store chatStore = newMemChat()
	if pg, ok := events.(*pgStore); ok {
		store = pg
	}
	c := newChatAPI(ctx, wr, agents, store, &kubeChat{c: agents.c, cfg: jc},
		newForgeIssues(os.Getenv("FORGE_URL"), os.Getenv("CHAT_ISSUE_TOKEN"), gh),
		chatConfig{TokenKey: []byte(key), MaxTotal: envCount("CHAT_MAX_SESSIONS"), MaxPerUser: envCount("CHAT_MAX_SESSIONS_PER_USER"),
			Retention: time.Duration(days) * 24 * time.Hour, Models: envChoices("CHAT_MODELS", modelChoiceOK),
			Efforts:      envChoices("CHAT_EFFORTS", effortChoiceOK),
			StartTimeout: time.Duration(envInt("CHAT_START_TIMEOUT_SECONDS", 300)) * time.Second,
			ReapGrace:    time.Duration(envInt("CHAT_REAP_GRACE_SECONDS", 120)) * time.Second})
	c.resume()
	log.Printf("chat sessions on (idle end %ds, transcripts %d days)", jc.IdleSeconds, days)
	return c
}

type ctxIdentity struct{}

// auth accepts only a bearer token in the Authorization header. The API never reads cookies, so a cross-site form or
// request from another origin cannot act for a logged-in user (CSRF): the browser does not add this header by itself.

func auth(verify verifier, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		var raw string
		if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") { // scheme is case-insensitive (RFC 7235)
			raw = strings.TrimSpace(h[7:])
		}
		if raw == "" {
			w.Header().Set("WWW-Authenticate", `Bearer`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "login required"})
			return
		}
		id, err := verify(r.Context(), raw)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxIdentity{}, id)))
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
