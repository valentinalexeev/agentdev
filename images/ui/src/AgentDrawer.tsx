// Agent drawer (#344, docs/console-ux.md §7): overview with a "waiting on" panel, recent jobs as a timeline, usage,
// settings and the harness guide. Opened by #agents/<name>, so a link to one agent can be shared. Everything the
// API returns here comes from trusted sources (Agent object, pods, approvals, usage pauses, operator guide), except
// job titles and approval tools, which people or agents wrote on the forge: all of it is rendered as plain text.
import { useCallback, useEffect, useState } from 'react'
import {
  getAgentDetail, patchAgent, statusOf, Unauthorized, formatBudget, maxConcurrentError, type AgentDetail, type AgentPermission, type Job, type WaitingItem,
} from './api'
import { ATTN_LABEL } from './model'
import { useData } from './useData'
import { forgeHref } from './links'
import { ago, left, outcomeText, runLogHash } from './format'
import { AgentTag, Attention, Drawer, Empty, Icon, Lamp, RuleLists } from './ui'

type Tab = 'overview' | 'jobs' | 'usage' | 'settings' | 'permission' | 'guide'
const ALL_TABS: [Tab, string][] = [['overview', 'Overview'], ['jobs', 'Jobs'], ['usage', 'Usage'], ['settings', 'Settings'], ['permission', 'Permission'], ['guide', 'Guide']]

export function AgentDrawer({ name, token, onExpired, onClose }: { name: string; token: string; onExpired: () => void; onClose: () => void }) {
  const d = useData()
  const [detail, setDetail] = useState<AgentDetail | null>(null)
  const [error, setError] = useState('')
  const [tab, setTab] = useState<Tab>('overview')
  const [tick, setTick] = useState(0)
  const view = d.allAgents.find((a) => a.name === name)
  // the Permission tab only when the API sends the field (agentdev-admins, #505)
  const TABS = ALL_TABS.filter(([t]) => t !== 'permission' || !!detail?.permission)

  useEffect(() => {
    let alive = true
    getAgentDetail(token, name)
      .then((r) => { if (alive) { setDetail(r); setError('') } })
      .catch((e) => {
        if (!alive) return
        if (e instanceof Unauthorized) onExpired()
        else setError(statusOf(e) === 404 ? 'not-found' : (e as Error).message)
      })
    return () => { alive = false }
    // d.at: read the detail again after every update of the console data
  }, [token, name, onExpired, tick, d.at])

  const reload = useCallback(() => { setTick((n) => n + 1); d.reload() }, [d])

  // arrow keys move between the tabs (WAI-ARIA tabs pattern)
  const onTabKey = (e: React.KeyboardEvent) => {
    const i = TABS.findIndex(([t]) => t === tab)
    const n = e.key === 'ArrowRight' ? (i + 1) % TABS.length : e.key === 'ArrowLeft' ? (i + TABS.length - 1) % TABS.length : -1
    if (n < 0) return
    e.preventDefault()
    setTab(TABS[n][0])
    document.getElementById(`agent-tab-${TABS[n][0]}`)?.focus()
  }

  return (
    <Drawer title={<>Agent <AgentTag name={name} /></>} onClose={onClose}>
      {error === 'not-found'
        ? <Empty title="Agent not found">The agent does not exist, or you have no write access to one of its repositories.</Empty>
        : error && !detail
          ? <p className="agd-error" role="alert">Cannot read the agent: {error}</p>
          : !detail ? <p className="agd-muted">Loading…</p> : (
            <>
              <div className="agd-filters" style={{ gap: 'var(--space-3)' }}>
                {view ? <Lamp phase={view.life} /> : <Lamp phase={detail.phase} />}
                {view && <Attention attn={view.attn} label={ATTN_LABEL[view.attn]} />}
                <span className="agd-code">{(detail.repos ?? []).join(', ')}</span>
              </div>
              {error && <p className="agd-error" role="alert">Cannot update: {error}. The data below can be old.</p>}
              <div role="tablist" aria-label={`Details of ${name}`} className="agd-tabs" style={{ padding: 0, background: 'none', overflowX: 'auto' }} onKeyDown={onTabKey}>
                {TABS.map(([t, label]) => (
                  <button key={t} id={`agent-tab-${t}`} role="tab" type="button" aria-selected={tab === t} aria-controls={`agent-panel-${t}`}
                    tabIndex={tab === t ? 0 : -1} className={`agd-tab ${tab === t ? 'agd-tab-on' : ''}`} onClick={() => setTab(t)}>
                    {label}{t === 'overview' && detail.waitingOn.length > 0 && <span className="agd-count">{detail.waitingOn.length}</span>}
                  </button>
                ))}
              </div>
              <div role="tabpanel" id={`agent-panel-${tab}`} aria-labelledby={`agent-tab-${tab}`} style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-4)' }}>
                {tab === 'overview' && <Overview a={detail} now={d.now} />}
                {tab === 'jobs' && <Jobs jobs={detail.recentJobs} now={d.now} name={name} />}
                {tab === 'usage' && <UsageTab a={detail} pause={d.usage?.pauses?.[name]} now={d.now} />}
                {tab === 'settings' && <Settings a={detail} token={token} onExpired={onExpired} onDone={reload} />}
                {tab === 'permission' && detail.permission && <PermissionTab p={detail.permission} />}
                {tab === 'guide' && (detail.guide
                  ? <><p className="agd-muted" style={{ margin: 0, fontSize: 13 }}>The operator writes this guide from the Agent object and the harness. Copy it into an issue or a review to tell the agent how to work.</p>
                    <pre className="agd-code agd-guide">{detail.guide}</pre></>
                  : <Empty title="No guide yet">The operator writes the guide when it reconciles the agent.</Empty>)}
              </div>
            </>)}
    </Drawer>
  )
}

const WAIT: Record<string, string> = {
  approval: 'Your decision', 'usage-pause': 'Usage limit', paused: 'Paused by a person', blocked: 'Blocked by the operator', invalid: 'The Agent object is not valid',
}

function Overview({ a, now }: { a: AgentDetail; now: number }) {
  return (
    <>
      <section className="agd-section" aria-labelledby="ag-wait">
        <h3 className="agd-section-title" id="ag-wait">Waiting on</h3>
        {a.waitingOn.length === 0
          ? <p className="agd-muted" style={{ margin: 0 }}>Nothing. The agent works or waits for new issues.</p>
          : <ul className="agd-inbox">{a.waitingOn.map((w, i) => <WaitRow key={`${w.kind}${w.ref ?? i}`} w={w} now={now} />)}</ul>}
      </section>
      <section className="agd-section" aria-labelledby="ag-pods">
        <h3 className="agd-section-title" id="ag-pods">Pods</h3>
        {a.pods.length === 0
          ? <p className="agd-muted" style={{ margin: 0 }}>No pods. The agent is idle (scaled to zero) and wakes on new work. This is normal.</p>
          : <dl className="agd-dl">{a.pods.map((p) => (
            <div key={p.name} style={{ display: 'contents' }}>
              <dt className="agd-code">{p.name}</dt>
              <dd>{p.phase}{p.ready ? ', ready' : ', not ready'}{p.reason ? ` (${p.reason})` : ''}{p.restarts ? `, ${p.restarts} restarts` : ''}
                {p.started && <span className="agd-muted">, started {ago(Date.parse(p.started), now)}</span>}</dd>
            </div>))}</dl>}
      </section>
      <dl className="agd-dl">
        <dt>Forge</dt><dd>{a.forge ?? '–'}</dd>
        <dt>Max. concurrent</dt><dd>{a.maxConcurrent ?? 2}</dd>
        <dt>Model</dt><dd>{a.model || 'default'} · {a.effort ? `${a.effort} effort` : 'default effort'}</dd>
        <dt>Scale to zero</dt><dd>{a.scaleToZero ? 'yes' : 'no'}</dd>
        {a.permission && <><dt>Permission mode</dt><dd className="agd-code">{a.permission.mode}</dd></>}
        <dt>Events 7 d</dt><dd>{a.securityEvents
          ? <a className="agd-link" href={`#security?agent=${encodeURIComponent(a.name)}`}>{a.securityEvents} security events</a> : '0'}</dd>
      </dl>
    </>
  )
}

function WaitRow({ w, now }: { w: WaitingItem; now: number }) {
  const until = w.until ? Date.parse(w.until) : 0
  return (
    <li className="agd-item" style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 'var(--space-2) var(--space-3)' }}>
      <div style={{ minWidth: 0, flex: '1 1 200px' }}>
        <strong>{WAIT[w.kind] ?? w.kind}</strong>
        {(w.reason || w.job) && <div className="agd-muted" style={{ fontSize: 13, overflowWrap: 'anywhere' }}>{[w.kind === 'paused' ? '' : w.reason, w.job && `job ${w.job}`, w.repo].filter(Boolean).join(' · ')}</div>}
      </div>
      <div className="agd-row-actions" style={{ alignItems: 'center' }}>
        {w.kind === 'approval' && w.ref && <a className="agd-btn agd-btn-sm" href={`#approvals?open=${encodeURIComponent(w.ref)}`}>Decide</a>}
        {w.kind === 'usage-pause' && <a className="agd-btn agd-btn-sm" href="#usage">Usage</a>}
        {until > 0 && <span className="agd-data">{left(until, now)}</span>}
      </div>
    </li>
  )
}

// PermissionTab (#505): the permission mode and the classifier rules, read-only. An administrator changes them in the
// Agent object (Ansible or Git); every change is in the audit log.
function PermissionTab({ p }: { p: AgentPermission }) {
  return (
    <>
      <dl className="agd-dl">
        <dt>Mode</dt><dd className="agd-code">{p.mode}</dd>
      </dl>
      <p className="agd-muted" style={{ margin: 0, fontSize: 13 }}>
        {p.mode === 'auto'
          ? 'A classifier of Claude Code decides a tool call outside the allow-list. With approvals on, a call that it blocks goes to a person.'
          : 'A tool call outside the allow-list is refused, or asked through approvals.'}
        {' '}Change the mode in the Agent object (Ansible or Git). The audit log has every change.
      </p>
      {p.mode === 'auto' && (p.autoMode
        ? <section className="agd-section" aria-labelledby="ag-rules"><h3 className="agd-section-title" id="ag-rules">Classifier rules</h3><RuleLists r={p.autoMode} /></section>
        : <p className="agd-muted" style={{ margin: 0 }}>No own rules: the classifier uses the default rules of Claude Code.</p>)}
    </>
  )
}

const PHASE_LABEL: Record<string, string> = { queued: 'plan', build: 'build', review: 'review', done: 'done' }

function Jobs({ jobs, now, name }: { jobs: Job[]; now: number; name: string }) {
  if (jobs.length === 0) return <Empty title="No recent jobs">Assign an issue to {name} on the forge. The job shows here.</Empty>
  return (
    <ol className="agd-timeline" aria-label={`Recent jobs of ${name}`}>
      {jobs.map((j) => {
        const failed = j.phase === 'done' && j.outcome !== 'merged'
        return (
          <li key={j.id} className={`agd-tl ${j.phase === 'review' ? 'agd-tl-person' : failed ? 'agd-tl-alert' : 'agd-tl-agent'}`}>
            <span className="agd-tl-time">{ago(Date.parse(j.updated), now).replace(' ago', '')}</span>
            <span className="agd-tl-mark" aria-hidden="true" />
            <div className="agd-tl-text">
              <div>{j.title || '(no title)'}</div>
              <div className="agd-muted">
                {PHASE_LABEL[j.phase] ?? j.phase}{outcomeText(j) && `: ${outcomeText(j)}`}
                {j.issue ? <> · {forgeHref(j.url, j.forge) ? <a className="agd-link" href={forgeHref(j.url, j.forge)} target="_blank" rel="noreferrer noopener">issue #{j.issue}</a> : `issue #${j.issue}`}</> : null}
                {j.pr ? <> · {forgeHref(j.prUrl, j.forge) ? <a className="agd-link" href={forgeHref(j.prUrl, j.forge)} target="_blank" rel="noreferrer noopener">PR #{j.pr}</a> : `PR #${j.pr}`}</> : null}
                {' · '}<a className="agd-link" href={runLogHash(j)}>{j.phase === 'build' || j.phase === 'queued' ? 'Watch the run' : 'Run log'}</a>
              </div>
            </div>
          </li>
        )
      })}
    </ol>
  )
}

function UsageTab({ a, pause, now }: { a: AgentDetail; pause?: { until: number; reason: string }; now: number }) {
  const pct = a.budgetLimit && a.budgetUsed !== undefined ? Math.round((a.budgetUsed / a.budgetLimit) * 100) : null
  return (
    <>
      <dl className="agd-dl">
        <dt>Claude units 24 h</dt><dd className="agd-data">{formatBudget(a) || 'not reported'}{pct !== null ? ` (${pct}%)` : ''}</dd>
        <dt>Usage pause</dt><dd>{pause && pause.until * 1000 > now ? `${pause.reason}, until ${new Date(pause.until * 1000).toLocaleString()}` : 'none'}</dd>
      </dl>
      <p className="agd-muted" style={{ margin: 0, fontSize: 13 }}>The credential proxy counts the units. Limits per subscription are on the <a className="agd-link" href="#usage">Usage</a> page.</p>
    </>
  )
}

function Settings({ a, token, onExpired, onDone }: { a: AgentDetail; token: string; onExpired: () => void; onDone: () => void }) {
  const [max, setMax] = useState(String(a.maxConcurrent ?? 2))
  const [stz, setStz] = useState(a.scaleToZero ?? true)
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null)
  const err = maxConcurrentError(Number(max))
  const run = async (what: string, patch: Parameters<typeof patchAgent>[2]) => {
    setBusy(true); setMsg(null)
    try { await patchAgent(token, a.name, patch); setMsg({ ok: true, text: `${what}: done. Your name is in the audit log.` }); onDone() } catch (e) {
      if (e instanceof Unauthorized) onExpired()
      else setMsg({ ok: false, text: `${what}: ${(e as Error).message}` })
    } finally { setBusy(false) }
  }
  if (a.managed === false) return <p className="agd-muted" style={{ margin: 0 }}>This agent has no Agent object. Change it in the deployment repository.</p>
  return (
    <>
      <div className="agd-row-actions">
        {a.paused
          ? <button className="agd-btn" type="button" disabled={busy} onClick={() => run(`Resume ${a.name}`, { paused: false })}><Icon name="play" />Resume</button>
          : <button className="agd-btn" type="button" disabled={busy} onClick={() => run(`Pause ${a.name}`, { paused: true })}><Icon name="pause" />Pause</button>}
      </div>
      {a.source === 'git'
        ? <p className="agd-muted" style={{ margin: 0 }}>This agent comes from Git. Change its settings in the deployment repository.</p>
        : <form className="agd-form" onSubmit={(e) => { e.preventDefault(); if (!err) run(`Change ${a.name}`, { maxConcurrent: Number(max), scaleToZero: stz }) }}>
        <label className="agd-field"><span>Max. concurrent</span>
          <input className="agd-input" type="number" min={1} max={8} required value={max} aria-invalid={!!err} onChange={(e) => setMax(e.target.value)} />
          <small>Issues and pull requests the agent works on at the same time, 1 to 8.</small></label>
        <label className="agd-check"><input type="checkbox" checked={stz} onChange={(e) => setStz(e.target.checked)} /> Scale to zero</label>
        {err && <span className="agd-error">{err}</span>}
        <div><button className="agd-btn agd-btn-primary" type="submit" disabled={busy || !!err}>Save</button></div>
      </form>}
      {msg && <p className={msg.ok ? 'agd-muted' : 'agd-error'} role={msg.ok ? 'status' : 'alert'} style={{ margin: 0 }}>{msg.text}</p>}
    </>
  )
}
