import {StrictMode, useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode} from 'react'
import {createRoot} from 'react-dom/client'
import {QueryClient, QueryClientProvider, useMutation, useQuery, useQueryClient} from '@tanstack/react-query'
import {AuthError, actionId, json, label, localTime, onUnauthorized, request, stamp, upload, type Action, type Campaign, type Document, type Finding, type Highest, type LinkedSession, type NextPreview, type Run, type Snapshot, type UploadProgress} from './api'
import {ModelsEditor, PreferencesEditor} from './model-form'
import {CampaignDirectory, Targets, useCampaigns} from './campaigns'
import {ResearchTrace, SourceLibrary} from './library'
import {ProcessingView} from './processing'
import {ProgressView} from './progress'
import './style.css'

const client = new QueryClient({defaultOptions: {queries: {retry: false, staleTime: 0}}})
const snapshotKey = ['snapshot']
const modelsKey = ['models']
const actionable = (r: Run) => !finished(r) && !/^(waiting|running|releasing|generating|queued)$/i.test(r.status) && !(r.private && r.approved)
const attention = (r: Run) => actionable(r) && (/held|review|interrupted|failed|blocked|approved/i.test(r.status) || (r.documents ?? []).some(d => /held|blocked|fail/i.test(d.state)))
const nextScan = (snapshot: Snapshot) => snapshot.scanConfigured === false ? 'Not configured' : snapshot.automation === false ? 'Nightly disabled' : stamp(snapshot.nextScan)
const finished = (r: Run) => /^(released|complete|completed|done)$/i.test(r.status)
function Status({value}: {value: string}) {return <span className="status">{label(value || 'Unknown')}</span>}
function ErrorNotice({error}: {error: Error | null}) {return error && <p role="alert" className="notice">{error.message} Your unsaved work is unchanged; refresh and retry if needed.</p>}
function Empty({children}: {children: ReactNode}) {return <p className="muted empty">{children}</p>}
function Heading({eyebrow, title, children}: {eyebrow: string; title: string; children?: ReactNode}) {return <header className="heading"><p className="eyebrow">{eyebrow}</p><h1>{title}</h1>{children && <p className="muted">{children}</p>}</header>}

function RunList({runs}: {runs: Run[]}) {
  if (!runs.length) return <Empty>No sessions in this list.</Empty>
  return <ul className="ledger-list">{runs.map(r => <li key={r.id}>
    <div className="date-stamp"><strong>{r.date || 'Undated'}</strong><span>Session {r.number}</span></div>
    <div className="run-name"><h3>{r.campaign || 'Untitled campaign'}</h3><p>{r.slot && `${r.slot} · `}{r.standalone ? 'Standalone' : r.private ? 'Private import' : 'Managed'} · <Status value={r.status}/></p>{r.reason && <p className="muted">{r.reason}</p>}</div>
    <div className="run-actions">
      <a className="button" href={viewHref('workbench', r.id)} aria-label={`Open ${r.campaign} session ${r.number}`}>Open session <span aria-hidden="true">→</span></a>
      <a className="button" href={viewHref('progress', r.id)} title={`View progress for ${r.campaign} session ${r.number}`}>View progress</a>
    </div>
  </li>)}</ul>
}
const reviewLevels: Highest[] = ['major', 'minor', 'suggestion', 'clean']
const plainSeverity = (text: string) => /^mechanical check:/i.test(text) ? 'major' : /^(suggestion|minor|major)\s*[:/]/i.exec(text)?.[1].toLowerCase()

function ReviewFindings({highest: reported, findings, plain = [], prefix, state, verdict}: {highest?: string; findings: Finding[]; plain?: string[]; prefix?: ReactNode; state?: string; verdict?: string}) {
  const unique = [...new Map(findings.map(f => [JSON.stringify([f.severity, f.code, f.description]), f])).values()]
  const plainBody = (f: string) => f.replace(/^(suggestion|minor|major)\s*[:/]\s*/i, '')
  const extra = [...new Map(plain.map(f => f.trim()).filter(Boolean).map(f => [JSON.stringify([plainSeverity(f), plainBody(f)]), f])).values()].filter(f => !unique.some(issue => {
    const severity = plainSeverity(f)
    return (!severity || severity === issue.severity) && [issue.description, `${issue.code}: ${issue.description}`].includes(plainBody(f))
  }))
  const levels = [reported === 'mechanical' ? 'major' : reported, ...unique.map(f => f.severity), ...extra.map(plainSeverity)]
  const highest = reviewLevels.find(level => levels.includes(level)) ?? 'Not recorded'
  const suggestions = unique.filter(f => f.severity === 'suggestion').length + extra.filter(f => (plainSeverity(f) ?? highest) === 'suggestion').length
  const count = unique.length + extra.length
  const issueCount = count - suggestions
  const counts = [(!suggestions || issueCount > 0) && `${issueCount} ${issueCount === 1 ? 'issue' : 'issues'}`, suggestions > 0 && `${suggestions} ${suggestions === 1 ? 'suggestion' : 'suggestions'}`].filter(Boolean).join(' · ')
  const summary = <>{prefix && <>{prefix} · </>}<strong className={highest === 'suggestion' ? 'muted' : 'review-level'}>Highest: {label(highest)}</strong> · {counts}{highest === 'suggestion' && state === 'accepted' && ' · Optional advice; no rewrite required'}</>
  const issues = <ul>{unique.map((f,i) => <li key={i}><strong>{label(f.severity)}</strong> · <code>{f.code}</code><p>{f.description}</p></li>)}{extra.map((f,i) => <li key={`plain-${i}`}>{f}</li>)}</ul>
  return <>{verdict && verdict !== highest && <p className="muted">Verdict: {label(verdict)}</p>}{!count ? <p className="review-findings">{summary}</p> : highest !== 'Not recorded' || prefix || verdict ? <details className="review-findings"><summary>{summary}</summary>{issues}</details> : <div className="review-findings"><p>{summary}</p>{issues}</div>}</>
}

function DocumentReview({doc}: {doc: Document}) {
  const findings = doc.review?.findings ?? []
  const plain = doc.findings ?? []
  const verdict = doc.review?.verdict
  if (!verdict && !findings.length && !plain.length) return <p className="muted">No review findings recorded.</p>
  return <ReviewFindings key={`${doc.kind}-${doc.revision}`} highest={verdict} verdict={verdict} findings={findings} plain={plain} state={doc.state}/>
}

function Activity({snapshot}: {snapshot: Snapshot}) {
  const events = [...(snapshot.events ?? [])].sort((a,b) => b.sequence - a.sequence)
  return events.length ? <ol className="activity">{events.map(e => {
    const run = snapshot.runs?.find(r => r.id === e.run)
    return <li key={e.sequence}>
      <time dateTime={e.at}>{stamp(e.at)}</time><div><strong>{label(e.stage)}</strong>{e.review ? <ReviewFindings prefix={<>{label(e.review.kind)} · Revision {e.review.revision} · {label(e.review.state)}</>} highest={e.review.highest} findings={e.review.findings ?? []} state={e.review.state}/> : <p>{e.detail}</p>}{e.run && <a className="text-button" href={viewHref('workbench', e.run)}>{run?.campaign ?? e.run}{run?.number != null && ` · Session ${run.number}`} <span aria-hidden="true">→</span></a>}</div>
    </li>
  })}</ol> : <Empty>No activity has been recorded.</Empty>
}

type View = 'morning' | 'sessions' | 'attention' | 'activity' | 'campaigns' | 'library' | 'import' | 'models' | 'workflow' | 'settings' | 'workbench' | 'progress'
const navigation: {id: View; name: string}[] = [{id:'morning',name:'Morning report'},{id:'sessions',name:'Sessions'},{id:'attention',name:'Attention'},{id:'activity',name:'Activity'},{id:'campaigns',name:'Campaigns'},{id:'library',name:'Source library'},{id:'import',name:'Import recording'},{id:'models',name:'Models'},{id:'settings',name:'Settings'}]
const views: View[] = [...navigation.map(n => n.id), 'workflow', 'workbench', 'progress']
type CampaignType = 'standalone' | 'linked'
function viewHref(view: View, run = '', campaign = '', type: CampaignType | '' = '') {
  const params = new URLSearchParams()
  if (view !== 'morning') params.set('view', view)
  if (run) params.set('run', run)
  if (campaign) params.set('campaign', campaign)
  if (campaign && type) params.set('type', type)
  const query = params.toString()
  return query ? `/?${query}` : '/'
}
type Route = {view: View; runId: string; campaignId: string | null; campaignType: CampaignType | null}
function currentRoute(): Route {
  const params = new URLSearchParams(window.location.search)
  const requested = params.get('view') ?? 'morning'
  const view = views.includes(requested as View) ? requested as View : 'morning'
  const id = (key: string) => {
    const value = params.get(key) ?? ''
    return value.length <= 200 && !/[\u0000-\u001f\u007f]/.test(value) ? value : ''
  }
  const type = params.get('type')
  return {view, runId: id('run'), campaignId: params.has('campaign') ? id('campaign') : null, campaignType: type === 'linked' || type === 'standalone' ? type : null}
}
const authMessages: Record<string,string> = {
  denied: 'Discord sign-in was denied because this account is not on the list. Ask a superadmin to add you, then try again.',
  cancelled: 'Discord sign-in was cancelled. Choose Sign in with Discord to try again.',
  failed: 'Discord sign-in failed. Choose Sign in with Discord to try again. If it keeps failing, ask a superadmin to check the sign-in setup.',
}

function PublicShell({children}: {children: ReactNode}) {
  return <div className="auth-shell"><main id="main" className="auth-page" tabIndex={-1}>{children}</main></div>
}

function SignedOut() {
  const auth = (new URLSearchParams(window.location.search).get('auth') ?? '').toLowerCase()
  const message = Object.hasOwn(authMessages, auth) ? authMessages[auth] : undefined
  return <PublicShell><section className="auth-panel" aria-labelledby="auth-title">
    <p className="eyebrow">Campaign operations</p>
    <h1 id="auth-title">GM Chronicler</h1>
    <p className="muted">Sign in with a Discord account listed as a Chronicler superadmin.</p>
    {message && <p className="notice" role="alert">{message}</p>}
    <a className="button primary auth-signin" href="/auth/login">Sign in with Discord</a>
  </section></PublicShell>
}

function App() {
  const qc = useQueryClient()
  const [route] = useState<Route>(currentRoute)
  const view = route.view
  const [connection, setConnection] = useState<'connecting'|'live'|'stale'>('connecting')
  const [dirty, setDirty] = useState(false)
  const [libraryBusy, setLibraryBusy] = useState(false)
  const [signedOut, setSignedOut] = useState(false)
  const [logoutBusy, setLogoutBusy] = useState(false)
  const [logoutError, setLogoutError] = useState('')
  const restoring = useRef(false)
  const heading = useRef<HTMLElement>(null)
  const query = useQuery({queryKey: snapshotKey, queryFn: () => request<Snapshot>('/snapshot'), enabled: !signedOut, refetchInterval: query => {
    if (view === 'settings' && query.state.data?.testModeBlocked) return 1000
    if (view === 'progress' && connection !== 'live') {
      const run = query.state.data?.runs?.find(item => item.id === route.runId)
      if (run && (run.canStop || run.canResume || /^(waiting|running|stopping|releasing|generating|queued)$/i.test(run.status))) return 3000
    }
    return false
  }})
  const authError = query.error instanceof AuthError
  const authenticated = !!query.data && !signedOut && !authError
  const loseAuth = useCallback(() => {
    setSignedOut(true); setDirty(false); setLogoutError(''); setConnection('stale')
    void qc.cancelQueries(); qc.clear()
  }, [qc])
  useEffect(() => onUnauthorized(loseAuth), [loseAuth])
  useEffect(() => { if (authError) loseAuth() }, [authError, loseAuth])
  useEffect(() => {
    if (!authenticated) return
    const sequence = qc.getQueryData<Snapshot>(snapshotKey)?.sequence ?? 0
    const stream = new EventSource(`/api/events?after=${sequence}`)
    let reconnecting = false
    const refetch = () => qc.fetchQuery({queryKey:snapshotKey,queryFn:()=> request<Snapshot>('/snapshot'),staleTime:0}).then(()=>{if(stream.readyState===EventSource.OPEN)setConnection('live')},error=>{if(!(error instanceof AuthError))setConnection('stale')})
    const refresh = () => {setConnection('connecting'); void refetch(); void qc.invalidateQueries({queryKey: modelsKey}); void qc.invalidateQueries({queryKey:['workflow']}); void qc.invalidateQueries({queryKey:['processing']})}
    stream.onopen = () => {reconnecting = false; refresh()}
    stream.onmessage = refresh
    stream.addEventListener('update', refresh)
    stream.addEventListener('snapshot', refresh)
    stream.addEventListener('event', refresh)
    stream.onerror = () => {
      setConnection('stale')
      if (reconnecting) return
      reconnecting = true
      void refetch()
    }
    return () => stream.close()
  }, [qc, authenticated])
  useEffect(() => {
    if (!dirty && !libraryBusy) return
    const warn = (event: BeforeUnloadEvent) => {
      if (restoring.current) return
      event.preventDefault(); event.returnValue = ''
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty, libraryBusy])
  useEffect(() => {
    const hide = (event: PageTransitionEvent) => {
      if (!event.persisted) return
      restoring.current = true
      document.documentElement.hidden = true
    }
    const restored = (event: PageTransitionEvent) => {
      if (!event.persisted) return
      restoring.current = true
      document.documentElement.hidden = true
      window.location.reload()
    }
    window.addEventListener('pagehide', hide)
    window.addEventListener('pageshow', restored)
    return () => {window.removeEventListener('pagehide', hide); window.removeEventListener('pageshow', restored)}
  }, [])
  useEffect(() => {
    if (!authenticated) return
    requestAnimationFrame(() => heading.current?.focus({preventScroll: true}))
  }, [authenticated])
  const snapshot = query.data
  const runs = [...(snapshot?.runs ?? [])].sort((a,b) => b.date.localeCompare(a.date) || b.number - a.number)
  const issues = runs.filter(attention)
  const next = issues[0] ?? runs.find(actionable)
  const scan = useMutation({mutationFn: () => request('/scan', json('POST', snapshot!.csrf, {})), onSuccess: () => qc.invalidateQueries({queryKey:snapshotKey})})
  const stale = query.isError || connection !== 'live'
  const signOut = async () => {
    if (dirty && !window.confirm('Discard unsaved changes and sign out?')) return
    setLogoutBusy(true); setLogoutError('')
    try {
      await request('/logout', {method:'POST', headers:{'X-CSRF-Token': snapshot?.csrf ?? ''}})
      if (window.location.search) window.history.replaceState(null, '', window.location.pathname)
      loseAuth()
    } catch (error) {
      if (!(error instanceof AuthError)) setLogoutError(error instanceof Error ? error.message : 'Sign out failed.')
    } finally { setLogoutBusy(false) }
  }
  if (signedOut || authError) return <SignedOut/>
  if (!snapshot) return query.isError
    ? <PublicShell><section className="auth-panel"><p className="eyebrow">Session ledger</p><h1>Could not read ledger</h1><ErrorNotice error={query.error}/><button onClick={() => void query.refetch()}>Try again</button></section></PublicShell>
    : <PublicShell><section className="auth-panel"><p role="status">Opening ledger…</p></section></PublicShell>
  return <><a className="skip" href="#main">Skip to content</a><div className="shell">
    <aside><div className="masthead"><p className="eyebrow">Campaign operations</p><div className="brand">GM Chronicler</div><p className="build-version">{__BUILD_VERSION__}</p><p className="muted">The session ledger</p></div>
      <nav aria-label="Main navigation">{navigation.map(n => <a key={n.id} href={viewHref(n.id)} className={view === n.id ? 'active' : ''} aria-current={view === n.id ? 'page' : undefined} aria-disabled={libraryBusy || undefined} onClick={libraryBusy ? event => event.preventDefault() : undefined}>{n.name}{n.id === 'attention' && issues.length > 0 && <span className="count">{issues.length}</span>}</a>)}</nav>
      <div className="sidebar-foot"><span className="eyebrow">Publication policy</span><p>Private imports never publish. Standalone campaigns release manually; managed scans and live linked imports follow Scheduler policy.</p></div>
    </aside>
    <main id="main" ref={heading} tabIndex={-1}>
      <div className="topline"><span className="eyebrow">Ledger / {view === 'workbench' ? 'Session workbench' : view === 'progress' ? 'Processing progress' : view === 'import' ? 'Manual intake' : view === 'workflow' ? 'Processing workflow' : navigation.find(n => n.id === view)?.name}</span><div className="topline-actions"><span role="status" className="connection">{query.isError || connection === 'stale' ? 'Updates interrupted' : connection === 'live' ? 'Live updates' : 'Connecting…'}</span><button className="signout" disabled={logoutBusy} onClick={() => void signOut()}>{logoutBusy ? 'Signing out…' : 'Sign out'}</button></div></div>
      {(query.isError || connection === 'stale') && <div className="notice" role="alert">Live information may be out of date. Your edits are kept. <button onClick={() => void query.refetch()} disabled={query.isFetching}>Refresh ledger</button></div>}
      {logoutError && <div className="notice" role="alert">{logoutError} You are still signed in. Try signing out again when connected.</div>}
        {view === 'morning' && <><Heading eyebrow={new Date().toLocaleDateString(undefined,{weekday:'long',year:'numeric',month:'long',day:'numeric'})} title="Morning report">Review the latest sessions before anything leaves the ledger.</Heading>
          <div className="morning-grid"><section className="lead"><p className="eyebrow">Next action</p>{next ? <><h2>{next.campaign} · session {next.number}</h2><p className="muted">{next.date} · {label(next.status)}{next.reason && ` — ${next.reason}`}</p><a className="button primary" href={viewHref('workbench', next.id)}>Open session workbench →</a></> : <><h2>Ledger is clear</h2><p className="muted">No session needs a decision right now. {snapshot.scanConfigured === false ? 'Open Campaigns to set up or import a standalone session. Scheduler and automatic scans are optional.' : 'Scan linked recordings or upload a recording from Campaigns.'}</p>{snapshot.scanConfigured === false ? <a className="button primary" href={viewHref('campaigns')}>Open campaigns →</a> : <button className="primary" disabled={scan.isPending || snapshot.scanning || stale} onClick={() => scan.mutate()}>{(scan.isPending || snapshot.scanning) ? 'Scanning…' : 'Scan for recordings'}</button>}</>}</section>
          <div className="summary"><div><span className="eyebrow">Sessions</span><strong>{runs.length}</strong><a className="text-button" href={viewHref('sessions')}>View ledger →</a></div><div><span className="eyebrow">Need attention</span><strong>{issues.length}</strong><a className="text-button" href={viewHref('attention')}>Review queue →</a></div><div><span className="eyebrow">Next scan</span><strong className="scan-date">{nextScan(snapshot)}</strong>{snapshot.scanConfigured === false ? <span className="muted">Scheduler and Drive optional</span> : <button disabled={scan.isPending || snapshot.scanning || stale} className="text-button" onClick={() => scan.mutate()}>{(scan.isPending || snapshot.scanning) ? 'Scanning…' : 'Scan now →'}</button>}</div></div></div><ErrorNotice error={scan.error}/>
          <section><div className="section-heading"><h2>Recent sessions</h2><a className="text-button" href={viewHref('sessions')}>All sessions →</a></div><RunList runs={runs.slice(0,5)}/></section></>}
        {view === 'sessions' && <><Heading eyebrow="Session index" title="Sessions">Recordings, drafts and release records by session date.</Heading><RunList runs={runs}/></>}
        {view === 'attention' && <><Heading eyebrow="Review queue" title="Attention">Sessions with unresolved work, findings or a local failure.</Heading><RunList runs={issues}/></>}
        {view === 'activity' && <><Heading eyebrow={`Ledger entry ${snapshot.sequence}`} title="Activity">Processing and release history, newest first.</Heading><Activity snapshot={snapshot}/></>}
        {view === 'campaigns' && <><Heading eyebrow="Campaign register" title="Campaigns">Set up standalone campaigns or find campaigns managed by Scheduler.</Heading><CampaignDirectory csrf={snapshot.csrf} stale={stale} testMode={!!snapshot.testMode} setDirty={setDirty} importHref={id => viewHref('import', '', id, 'standalone')} sessionsHref={viewHref('sessions')}/></>}

        {view === 'import' && <ImportForm key={route.campaignId ?? 'private'} campaignId={route.campaignId} campaignType={route.campaignType} csrf={snapshot.csrf} stale={stale} testMode={!!snapshot.testMode} setDirty={setDirty} campaignsHref={viewHref('campaigns')}/>}
        {view === 'models' && <ModelsEditor csrf={snapshot.csrf} stale={stale} currentRevision={snapshot.modelsRevision} setDirty={setDirty} workflowHref={viewHref('workflow')}/>}
        {view === 'workflow' && <ProcessingView key={route.runId || 'workflow'} runs={runs} initialRunId={route.runId} workbenchHref={id => viewHref('workbench', id)} modelsHref={viewHref('models')} onSelect={id => window.location.assign(viewHref('workflow', id))}/>}
        {view === 'settings' && <><Heading eyebrow="Installation" title="Settings">Installation status and runtime safety controls. Model routes are edited in Models.</Heading><section className="panel"><h2>Installed configuration</h2><dl className="settings-grid"><div><dt>Nightly automation</dt><dd>{snapshot.scanConfigured === false ? 'Scan not configured (optional)' : snapshot.automation === undefined ? 'Not reported' : snapshot.automation ? 'Enabled' : 'Disabled'}</dd></div><div><dt>Next scan</dt><dd>{nextScan(snapshot)}</dd></div><div><dt>Config location</dt><dd><code>/config/config.toml</code> <span className="muted">(default; active path not reported)</span></dd></div></dl></section><TestModeSettings snapshot={snapshot} csrf={snapshot.csrf} stale={stale}/><PreferencesEditor csrf={snapshot.csrf} stale={stale} setDirty={setDirty}/></>}
        {view === 'library' && <SourceLibrary csrf={snapshot.csrf} stale={stale} setDirty={setDirty} setNavigationBusy={setLibraryBusy}/>}
      {view === 'progress' && (() => {const run = runs.find(r => r.id === route.runId); return run ? <ProgressView key={run.id} run={run} events={snapshot.events ?? []} csrf={snapshot.csrf} stale={stale} connection={connection} testMode={!!snapshot.testMode} workbenchHref={id => viewHref('workbench', id)} workflowHref={id => viewHref('workflow', id)} onRefresh={() => void query.refetch()}/> : <><Heading eyebrow="Progress" title="Session not found"/><a className="button" href={viewHref('sessions')}>Return to sessions</a></>})()}
      {view === 'workbench' && (() => {const run = runs.find(r => r.id === route.runId); return run ? <Workbench key={run.id} run={run} csrf={snapshot.csrf} stale={stale} testMode={!!snapshot.testMode} setDirty={setDirty}/> : <><Heading eyebrow="Workbench" title="Session not found"/><a className="button" href={viewHref('sessions')}>Return to sessions</a></>})()}
    </main></div></>
}

function TestModeSettings({snapshot, csrf, stale}: {snapshot: Snapshot; csrf: string; stale: boolean}) {
  const qc = useQueryClient()
  const mutation = useMutation({
    mutationFn: (enabled: boolean) => request<{testMode: boolean; testModeBlocked?: string}>('/settings/test-mode', json('PUT', csrf, enabled)),
    onSuccess: data => {
      qc.setQueryData<Snapshot>(snapshotKey, old => old ? {...old, testMode: data.testMode, testModeBlocked: data.testModeBlocked ?? ''} : old)
      void qc.invalidateQueries({queryKey: snapshotKey})
    },
    onError: () => { void qc.invalidateQueries({queryKey: snapshotKey}) },
  })
  const known = snapshot.testMode !== undefined
  const blocked = snapshot.testModeBlocked ?? ''
  const locked = !known || stale || !!blocked || mutation.isPending
  const action = !known ? 'Test mode state unavailable' : mutation.isPending ? 'Saving Test mode…' : snapshot.testMode ? 'Disable Test mode' : 'Enable Test mode'
  return <section className="panel test-mode-settings" aria-labelledby="test-mode-heading">
    <div className="section-heading"><div><p className="eyebrow">Runtime safety</p><h2 id="test-mode-heading">Test mode</h2></div></div>
    <p>Test mode is <strong>{!known ? 'not reported' : snapshot.testMode ? 'enabled' : 'disabled'}</strong>. {!known && 'Refresh the ledger to load its saved state.'}</p>
    <p className="muted">Existing private imports stay private. Turning Test mode on or off does not change automation or publishing settings.</p>
    {blocked && <p className="notice" role="status">{blocked}</p>}
    {stale && <p className="muted" role="status">Updates are interrupted. Refresh the ledger before changing Test mode.</p>}
    {mutation.isPending && <p role="status">Saving Test mode setting…</p>}
    {mutation.isError && <p role="alert" className="notice">Test mode save failed ({mutation.error.message}). Refresh the ledger to confirm the saved state before retrying.</p>}
    {mutation.isSuccess && <p role="status" className="muted">Test mode saved.</p>}
    <button type="button" className="primary" disabled={locked} aria-busy={mutation.isPending} onClick={() => mutation.mutate(!snapshot.testMode)}>{action}</button>
  </section>
}

function ImportForm({campaignId, campaignType, csrf, stale, testMode, setDirty, campaignsHref}: {campaignId:string|null; campaignType:CampaignType|null; csrf:string; stale:boolean; testMode:boolean; setDirty:(dirty:boolean)=>void; campaignsHref:string}) {
  const qc = useQueryClient()
  const query = useCampaigns()
  const [selected, setSelected] = useState<Campaign|null>(null)
  const [nextAt, setNextAt] = useState('')
  const [linked, setLinked] = useState<Pick<Campaign,'id'|'name'>|null>(null)
  const [linkedSlot, setLinkedSlot] = useState('')
  const [privateTest, setPrivateTest] = useState(false)
  const [fileName, setFileName] = useState('')
  const [uploadProgress, setUploadProgress] = useState<UploadProgress | null>(null)
  const [detached, setDetached] = useState(campaignId === null)
  const local = query.data?.local ?? []
  const linkedCampaigns = query.data?.scheduler === 'connected' ? query.data.linked ?? [] : []
  useEffect(() => {
    if (campaignId === null || detached || selected || linked || !query.data) return
    const localCampaign = campaignType !== 'linked' ? (query.data.local ?? []).find(c => c.id === campaignId) : undefined
    const linkedCampaign = campaignType !== 'standalone' ? (query.data.scheduler === 'connected' ? query.data.linked ?? [] : []).find(c => c.id === campaignId) : undefined
    const ambiguous = campaignType === null && !!localCampaign && !!linkedCampaign
    if (ambiguous) return
    if (localCampaign) setSelected(localCampaign)
    else if (linkedCampaign) setLinked(linkedCampaign)
  }, [campaignId, campaignType, detached, selected, linked, query.data])
  const pinned = campaignId !== null && !detached
  const pinnedPending = pinned && !selected && !linked && query.isPending
  const pinnedUnavailable = pinned && !selected && !linked && !query.isPending
  const current = local.find(c=>c.id === selected?.id)
  const linkedCurrent = linkedCampaigns.find(c=>c.id === linked?.id)
  const conflict = !!selected && !!query.data && selected.revision !== current?.revision
  const slots = useQuery({queryKey:['linkedSessions',linked?.id], enabled:!!linked && !!linkedCurrent && !query.isError, queryFn:async ({signal})=>{
    const data = await request<LinkedSession[]>(`/campaigns/${encodeURIComponent(linked!.id)}/sessions`, {signal})
    if (!Array.isArray(data) || data.some(s=>!s || typeof s.id !== 'string' || !s.id || !Number.isInteger(s.number) || typeof s.date !== 'string' || typeof s.title !== 'string')) throw new Error('Session list unavailable.')
    return data
  }})
  const slot = slots.data?.find(s=>s.id === linkedSlot)
  const form = useRef<HTMLFormElement>(null)
  const linkedPrivate = !!linked && (privateTest || testMode)
  const fileError = !!linked && !!fileName && !/\.zip$/i.test(fileName)
  const blocked = stale || pinnedPending || pinnedUnavailable || (!!(selected || linked) && (query.isError || query.isFetching)) || (!!selected && (!current || conflict)) || (!!linked && (!linkedCurrent || slots.isFetching || slots.isError || !slot || fileError))
  const mutation = useMutation({mutationFn: (body:FormData) => upload<Run>('/import', csrf, body, setUploadProgress), onError:()=>{setUploadProgress(null); if(selected || linked) void query.refetch(); if(linked) void slots.refetch()}, onSuccess: async imported => {
    setUploadProgress(null)
    form.current?.reset(); setNextAt(''); setLinkedSlot(''); setFileName(''); setPrivateTest(false); setDirty(false)
    await qc.invalidateQueries({queryKey:snapshotKey})
    if (imported?.id) {
      await new Promise(resolve => requestAnimationFrame(resolve))
      window.location.assign(viewHref('progress', imported.id))
    }
  }})
  const submit = (e:FormEvent<HTMLFormElement>) => {
    e.preventDefault(); if(blocked || mutation.isPending) return
    const body = new FormData(e.currentTarget)
    if(linked) {
      const file = body.get('file')
      if (!(file instanceof File) || !/\.zip$/i.test(file.name) || !slot) return
      body.set('linkedId',linked.id); body.set('linkedSlot',slot.id); body.set('privateTest', String(privateTest || testMode))
    } else if(selected) {
      body.set('standaloneId',selected.id); body.set('standaloneRevision',String(selected.revision))
      if(selected.foundryPosting) {
        const date = new Date(nextAt)
        if (!Number.isFinite(date.getTime())) return
        body.set('nextAt',date.toISOString())
      }
    }
    setUploadProgress({loaded:0,total:0,complete:false})
    mutation.mutate(body)
  }
  const importValue = linked ? `linked:${linked.id}` : selected ? `standalone:${selected.id}` : pinnedPending ? '__pending' : pinnedUnavailable ? '__unavailable' : ''
  return <><Heading eyebrow="Manual intake" title="Import a recording">{linked ? linkedPrivate ? testMode ? 'Upload a completed Scheduler session for private review and local downloads. Test mode is enabled, so linked imports stay private and cannot publish.' : 'Upload a completed Scheduler session for private review and local downloads. Private test imports never claim the session in Scheduler or publish.' : 'Upload a completed Scheduler session to start processing. Publication follows Scheduler policy and your installation settings.' : selected ? testMode ? 'Upload a standalone session for review only. Test mode prevents publication.' : 'Upload a standalone session for manual review, approval and a separate release to its configured destinations.' : pinnedPending ? 'Checking the pinned campaign before import.' : pinnedUnavailable ? 'The pinned campaign is unavailable. No private import has been selected.' : 'Private imports never publish, even after approval. Review documents and download them locally.'}</Heading>
    <form className="panel form intake-form" ref={form} onSubmit={submit} onChange={() => {setDirty(true); if (mutation.isSuccess) mutation.reset()}}>
      <fieldset disabled={mutation.isPending}><legend>Import type</legend>
        <label>Import type<select aria-label="Import type" value={importValue} onChange={e=>{
          const value = e.target.value
          if (value.startsWith('__')) return
          const nextSelected = local.find(c=>`standalone:${c.id}`===value) ?? null
          const nextLinked = linkedCampaigns.find(c=>`linked:${c.id}`===value) ?? null
          setDetached(true)
          setSelected(nextSelected)
          setLinked(nextLinked)
          setLinkedSlot(''); setNextAt(''); setPrivateTest(false); mutation.reset()
          window.history.replaceState(null, '', viewHref('import', '', nextSelected?.id ?? nextLinked?.id ?? '', nextSelected ? 'standalone' : nextLinked ? 'linked' : ''))
        }}><option value="">Private import (never publishes)</option>{pinnedPending && <option value="__pending">Checking campaign…</option>}{pinnedUnavailable && <option value="__unavailable">Unavailable campaign</option>}{selected && !current && <option value={`standalone:${selected.id}`}>{selected.name} (unavailable)</option>}{local.map(c=><option key={`standalone:${c.id}`} value={`standalone:${c.id}`}>Standalone · {c.name}</option>)}{linked && !linkedCurrent && <option value={`linked:${linked.id}`}>{linked.name} (unavailable)</option>}{linkedCampaigns.map(c=><option key={`linked:${c.id}`} value={`linked:${c.id}`}>Linked · {c.name}</option>)}</select></label>
        <p className="muted">Import linked sessions manually or use configured scans for managed intake. Choose Private test to keep a linked import out of Scheduler claims and publication. Scheduler is optional for standalone and plain private imports. <a className="text-button" href={campaignsHref}>Manage campaigns →</a></p>
        {query.isPending && <p role="status">Looking up campaigns…</p>}
        {query.error && <p className="notice" role="alert">{query.error.message} {pinned ? 'The pinned campaign could not be verified; choose another import type to continue.' : 'Plain private import still works.'}</p>}
        {query.data?.scheduler === 'unavailable' && <p className="notice" role="alert">Scheduler unavailable. Refresh campaigns to import a linked session; other import types still work.</p>}
        {query.data?.scheduler === 'disconnected' && <p className="muted" role="status">Scheduler disconnected. Standalone and plain private imports are available.</p>}
        {query.data?.scheduler === 'connected' && !linkedCampaigns.length && <p role="status" className="muted">No linked campaigns available.</p>}
        {pinnedUnavailable && <p role="alert" className="notice">Pinned campaign is unavailable or not authorized. Your selection has not changed to a private import; refresh campaigns or explicitly choose another import type.</p>}
        {(selected || linked || pinned || query.error || query.data?.scheduler !== 'connected') && <button type="button" disabled={query.isFetching} onClick={()=>void query.refetch()}>Refresh campaigns</button>}
        {linked && !linkedCurrent && !query.isFetching && <p role="alert" className="notice">Linked campaign unavailable. Refresh campaigns or choose another import type.</p>}
        {linked && <p className="muted">This import freezes the campaign roster and history for the selected session. {linkedPrivate ? 'Private test imports never claim the session in Scheduler or publish.' : 'Processing starts after import; publication follows Scheduler policy and your installation settings.'}</p>}
        {linked && <label className="campaign-check"><input type="checkbox" checked={testMode || privateTest} disabled={testMode} onChange={e=>{setPrivateTest(e.target.checked); mutation.reset()}}/> Private test</label>}
        {linked && <p className="muted">Private test and test mode control publication, not drafting. Drafting and review still run, and model calls may cost.</p>}
        {linked && testMode && <p className="muted">Test mode is enabled on this installation. Linked imports stay private and cannot publish.</p>}
        {selected && <Targets campaign={selected} testMode={testMode}/>}
        {conflict && <div className="notice" role="alert">Campaign settings changed. Your upload details are kept. {current ? 'Review the latest targets before importing.' : 'This campaign is no longer available.'}{current && <button type="button" onClick={()=>setSelected(current)}>Review latest targets</button>}</div>}
      </fieldset>
      <fieldset disabled={mutation.isPending}><legend>Session identification</legend>
        {linked && <div className="form">
          <label>Linked session<select aria-label="Linked session" required value={slot ? linkedSlot : ''} disabled={!linkedCurrent || query.isError || query.isFetching || slots.isFetching || slots.isError || !slots.data?.length} onChange={e=>{setLinkedSlot(e.target.value); mutation.reset()}}><option value="">Choose a completed session</option>{slots.data?.map(s=><option key={s.id} value={s.id}>Session {s.number} · {s.date} · {s.title}</option>)}</select></label>
          {slot && <p className="muted">Session {slot.number} · {slot.date} · {slot.title}</p>}
          {linkedCurrent && slots.isFetching && <p role="status">Loading completed sessions…</p>}
          {slots.isError && <p role="alert" className="notice">Could not load completed sessions. {slots.error.message} Retry without reselecting your recording.</p>}
          {slots.isSuccess && !slots.isFetching && !slots.data.length && <p role="status">No completed numbered sessions available for this campaign.</p>}
          {linkedSlot && !slot && slots.isSuccess && <p role="alert" className="notice">Previously selected session is no longer available. Choose another session.</p>}
          <button type="button" disabled={!linkedCurrent || query.isError || query.isFetching || slots.isFetching} onClick={()=>void slots.refetch()}>{slots.isError ? 'Retry sessions' : 'Refresh sessions'}</button>
        </div>}
        <label>{linked ? 'Craig recording ZIP' : 'Recording ZIP or subtitles'}<input type="file" accept={linked ? '.zip,application/zip' : '.zip,.srt,.vtt,application/zip'} name="file" required aria-describedby={fileError ? 'recording-formats recording-error' : 'recording-formats'} aria-invalid={fileError || undefined} onChange={e=>setFileName(e.target.files?.[0]?.name ?? '')}/></label><p className="muted" id="recording-formats">{linked ? 'Only Craig ZIP recordings are supported for linked sessions.' : 'Craig ZIP includes recording track metadata. SRT or VTT contains subtitles only; speaker names are not verified identities.'}</p>
        {fileError && <p className="notice" role="alert" id="recording-error">Choose a Craig ZIP recording for this linked session, or switch to a different import type to use the selected file.</p>}
        <div className="form-grid" hidden={!!linked}><label hidden={!!selected}>Campaign<input name="campaign" disabled={!!(selected || linked)} required={!selected && !linked}/></label><label hidden={!!selected}>Slot reference (optional)<input name="slot" disabled={!!(selected || linked)}/></label><label>Session date<input type="date" name="date" required={!linked} disabled={!!linked}/></label><label>Session number<input type="number" name="number" min="0" step="1" required={!linked} disabled={!!linked}/></label></div>
        {selected?.foundryPosting && <label>Next session (local time)<input type="datetime-local" required value={nextAt} onChange={e=>setNextAt(e.target.value)}/></label>}
        <button className="primary" disabled={blocked} type="submit">{mutation.isPending ? (linked && !linkedPrivate ? 'Processing…' : 'Importing…') : linked && !linkedPrivate ? 'Process session' : selected ? 'Import standalone session' : 'Import privately'}</button>
        {mutation.isPending && <UploadStatus file={fileName} progress={uploadProgress}/>}
      </fieldset><ErrorNotice error={mutation.error}/></form></>
}

function UploadStatus({file, progress}: {file:string; progress:UploadProgress|null}) {
  const bytes = (value:number) => value < 1024 ? `${Math.max(0, Math.round(value))} B` : value < 1024 * 1024 ? `${(value / 1024).toFixed(1)} KB` : `${(value / (1024 * 1024)).toFixed(1)} MB`
  const complete = !!progress?.complete
  const measured = !complete && !!progress && progress.total > 0 && progress.loaded > 0
  const loaded = measured && progress ? progress.loaded : 0
  const total = measured && progress ? progress.total : 0
  const text = complete ? `Recording uploaded${file ? ` (${file})` : ''}. Checking source and starting processing…` : measured ? `Uploading ${bytes(loaded)} of ${bytes(total)}` : 'Uploading recording…'
  return <div className="upload-status" role="status" aria-live="polite">
    <p>{text}</p>
    {measured ? <div className="upload-bar" role="progressbar" aria-label="Recording upload" aria-valuemin={0} aria-valuemax={total} aria-valuenow={loaded} aria-valuetext={`${bytes(loaded)} of ${bytes(total)} uploaded`}><span style={{width:`${Math.min(100, loaded / total * 100)}%`}}/></div>
      : <div className="upload-bar indeterminate" role="progressbar" aria-label="Recording upload" aria-valuetext={complete ? 'Uploaded; checking source' : 'Uploading; exact size unavailable'}><span/></div>}
  </div>
}


function Workbench({run, csrf, stale, testMode, setDirty}: {run: Run; csrf:string; stale:boolean; testMode:boolean; setDirty:(dirty:boolean)=>void}) {
  const qc = useQueryClient()
  const docs = run.documents ?? []
  const [selected, setSelected] = useState('')
  const doc = docs.find(d => d.kind === selected) ?? docs[0]
  const [mapping, setMapping] = useState<{version:number; values:Record<string,string>}|null>(null)
  const [draft, setDraft] = useState<{version:number; doc:Document; text:string}|null>(null)
  const [reason, setReason] = useState('')
  const [reasonVersion, setReasonVersion] = useState(run.version)
  const changed = !!draft && draft.text !== draft.doc.text
  const mappingChanged = !!mapping
  const dirty = changed || mappingChanged || !!reason
  const conflict = (changed && draft.version !== run.version) || (mappingChanged && mapping.version !== run.version) || (!!reason && reasonVersion !== run.version)
  useEffect(() => {setDirty(dirty)},[dirty,setDirty])
  const mutation = useMutation({mutationFn: (action:Action) => request<Run>(`/runs/${encodeURIComponent(run.id)}/action`,json('POST',csrf,action)), onError: () => qc.invalidateQueries({queryKey:snapshotKey}), onSuccess: async (updated, action) => {
    if (updated?.id === run.id) qc.setQueryData<Snapshot>(snapshotKey, old => old ? {...old,runs:old.runs?.map(r => r.id === updated.id && r.version < updated.version ? updated : r) ?? []} : old)
    if (action.action === 'map') setMapping(null)
    if (action.action === 'edit' || action.action === 'correct shared fact') setDraft(null)
    setReason(''); await qc.invalidateQueries({queryKey:snapshotKey})
  }})
  const busy = /^(running|releasing|generating|queued)$/i.test(run.status)
  const locked = stale || busy || mutation.isPending || conflict
  const act = (action:string, extra:Partial<Action> = {}) => mutation.mutate({action,version:run.version,actionId:actionId(),...extra})
  const docAction = (action:string, extra:Partial<Action> = {}) => doc && act(action,{kind:doc.kind,revision:doc.revision,...extra})
  const selectDoc = (kind:string) => {if (kind === doc?.kind) return; if ((changed || reason) && !window.confirm('Discard unsaved document edits and reason?')) return; setDraft(null); setSelected(kind); setReason('')}
  const discard = () => {if (window.confirm('Discard unsaved changes in this workbench?')) {setDraft(null); setMapping(null); setReason('')}}
  const values = mapping?.values ?? run.mapping ?? {}
  const subtitleSource = run.source?.format === 'srt' || run.source?.format === 'vtt'
  const voices = run.source?.voices ?? []
  const tracks = run.source?.tracks ?? []
  const text = draft?.text ?? doc?.text ?? ''
  const approvedDocs = ['full','teaser'].every(k => docs.some(d => d.kind === k)) && docs.every(d => /^(accepted|accepted with warnings|omitted)$/i.test(d.state))
  const allMapped = voices.length > 0 && voices.every(v => tracks.some(t=>t.id === values[v])) && new Set(voices.map(v => values[v])).size === voices.length
  const mappingSaved = allMapped && !mappingChanged
  const standaloneTest = run.standalone && (run.private || testMode)
  const uncertainReceipts = run.receipts?.filter(r => /^(intent|uncertain)$/i.test(r.state)) ?? []
  const checkScheduler = !run.private && !run.standalone && !testMode && uncertainReceipts.length === 1 && uncertainReceipts[0].destination === 'Scheduler next content'
  const publicationBlocked = run.private || testMode || (uncertainReceipts.length > 0 && !checkScheduler)
  const editingBlocked = finished(run) || run.approved || busy || !!run.receipts?.some(r => /^(intent|uncertain|sent|delivered)$/i.test(r.state))
  const retryEvidence = run.canRetryEvidence === true && run.status === 'interrupted' && !docs.length && !run.receipts?.length && !locked && !dirty && !editingBlocked && mappingSaved
  const retryWarning = 'The previous call may already have been charged. A new call costs quota. This retries only the first unsaved evidence window (a group of transcript lines), saves a checkpoint on success, then pauses without drafting or publishing.'
  const mappingLocked = editingBlocked || docs.length > 0 || !!run.attempt || !!run.receipts?.length || run.status === 'interrupted'
  const released = finished(run)
  const previewEligible = !run.private && !run.standalone && !testMode && !run.approved && !released && approvedDocs
  const preview = useQuery({queryKey:['next-preview', run.id, run.version], enabled: previewEligible, queryFn: ({signal}) => request<NextPreview>(`/runs/${encodeURIComponent(run.id)}/next-preview`, {signal})})
  const previewData = preview.data
  const previewReady = previewEligible && !!previewData && !preview.isPending && !preview.isFetching && !preview.isError && ['Ready','Off'].includes(previewData.state) && typeof previewData.token === 'string' && previewData.token.trim().length > 0
  const previewToken = previewReady && previewData ? previewData.token : ''
  const nextDate = localTime(previewData?.startsAt)
  const uncertainDoc = !!doc && /^(drafting|revising|omitted)$/i.test(doc.state)
  const optionalDoc = !!doc && ['snarky','limerick','dramatic','campaign so far'].includes(doc.kind)
  const docLocked = editingBlocked || uncertainDoc
  const shared = doc?.kind === 'full' && docs.length > 1
  const docEditLocked = docLocked
  return <><Heading eyebrow={`${run.date} / Session ${run.number}`} title={run.campaign}>{run.slot && `${run.slot} · `}{run.standalone ? 'Standalone session' : run.private ? 'Private import' : 'Managed session'}</Heading>
    <div className="session-meta"><Status value={run.status}/><span>Run version {run.version}</span>{run.modelRevision && <span>Models <code>{run.modelRevision}</code></span>}<a className="text-button" href={viewHref('progress', run.id)}>Back to progress</a><a className="text-button" href={viewHref('workflow', run.id)}>Processing details →</a></div>
    {run.reason && <p className="notice">{run.reason}</p>}{conflict && <p className="notice" role="alert">This session changed while you were editing. Your text and mapping are preserved; copy anything you need before discarding to reload the latest version.</p>}
    {dirty && <div className="notice"><span>Unsaved changes</span><button disabled={mutation.isPending} onClick={discard}>Discard changes</button></div>}
    <ErrorNotice error={mutation.error}/>{mutation.isSuccess && <p role="status" className="muted">Action recorded. Check the updated session below.</p>}
    <ResearchTrace runId={run.id} version={run.version}/>
    <section className="panel source-panel"><div className="source-intro"><div className="section-heading"><div><p className="eyebrow">01 / Source</p><h2>Recording & speaker mapping</h2></div></div><p className="muted">{subtitleSource ? `${run.source.format?.toUpperCase()} subtitles` : run.source?.recording || 'No recording name available'}{run.source?.cueCount != null && ` · ${run.source.cueCount} cues`}</p></div><div className="source-controls">
      <p className="muted">{run.standalone ? 'Speaker mapping uses the frozen campaign context.' : run.private ? 'Private imports never publish.' : 'Validated speaker identities can be mapped automatically for linked recordings. Only unresolved identities need manual mapping.'}</p>
      {voices.length ? <><p>{mappingLocked ? 'Speaker mapping is fixed for this edition.' : mappingSaved ? 'Speaker mapping is saved. No confirmation needed. You can correct it before drafting.' : mappingChanged ? allMapped ? 'Save your corrected mapping before drafting.' : 'Choose a distinct recorded track for each voice before saving.' : subtitleSource ? 'Confirm each subtitle speaker label. These are not verified recording identities.' : 'Confirm every transcript voice against a distinct Craig recording track before drafting.'}</p><div className="mapping">{voices.map(voice => <label key={voice}>{voice}<select aria-label={voice} value={values[voice] || ''} disabled={locked || mappingLocked} onChange={e => {const next = {...values}; if(e.target.value) next[voice] = e.target.value; else delete next[voice]; setMapping(voices.every(v => (next[v] || '') === (run.mapping?.[v] || '')) ? null : {version:mapping?.version ?? run.version,values:next})}}><option value="">{subtitleSource ? 'Choose subtitle speaker' : 'Choose recorded track'}</option>{tracks.map(t => <option key={t.id} value={t.id}>{t.name} ({t.id})</option>)}</select></label>)}</div><button disabled={locked || changed || mappingLocked || !allMapped || mappingSaved} onClick={() => act('map',{mapping:values})}>Save speaker mapping</button></> : <Empty>No transcript voices available.</Empty>}
      {retryEvidence && <p id="retry-evidence-warning">{retryWarning}</p>}
      <div className="actions"><button className="primary" aria-describedby={retryEvidence ? 'retry-evidence-warning' : undefined} disabled={!retryEvidence && (locked || dirty || editingBlocked || !mappingSaved || !/^(ready|held)$/i.test(run.status))} onClick={() => {if(retryEvidence ? window.confirm(`${retryWarning}\n\nRetry evidence window?`) : window.confirm('Generate private drafts using the configured models?')) act(retryEvidence ? 'retry evidence' : 'generate')}}>{busy || (mutation.isPending && mutation.variables?.action === 'retry evidence') ? 'Processing…' : retryEvidence ? 'Retry evidence window' : docs.length ? 'Continue generation' : 'Generate drafts'}</button></div></div>
    </section>
    <section className="panel"><p className="eyebrow">02 / Documents</p><h2>Session workbench</h2>{doc ? <><div className="doc-selector" aria-label="Documents">{docs.map(d => <button key={d.kind} className={d.kind === doc.kind ? 'active' : ''} aria-pressed={d.kind === doc.kind} disabled={mutation.isPending} onClick={() => selectDoc(d.kind)}>{label(d.kind)} <span className="muted">· {label(d.state)}</span></button>)}</div>
      <div className="section-heading"><h3>{label(doc.kind)}</h3><span className="muted">Revision {doc.revision} · {doc.used} / {doc.max} rewrites used</span>{doc.text && <a className="button" href={`/api/runs/${encodeURIComponent(run.id)}/documents/${encodeURIComponent(doc.kind)}/pdf`}>Download private PDF</a>}</div>
      <div className="document-grid"><div className="document-editor">{doc.kind === 'campaign so far' && doc.continuation === true && <p id="continuation-note" className="muted continuation-note">The editor shows only the new campaign passage. The PDF includes previous campaign history.</p>}<label>Document text<textarea aria-describedby={doc.kind === 'campaign so far' && doc.continuation === true ? 'continuation-note' : undefined} rows={Math.min(18,Math.max(6,text.split('\n').length+2))} value={text} readOnly={docEditLocked} disabled={mutation.isPending} onChange={e => setDraft(e.target.value === (draft?.doc ?? doc).text ? null : {version:draft?.version ?? run.version,doc:draft?.doc ?? doc,text:e.target.value})}/></label><p className="muted" role="status">{changed ? 'Local changes are not saved' : `Saved revision ${doc.revision}`}{doc.kind === 'full' && docs.length > 1 && ' · Editing the full recap reopens all dependent documents for review.'}</p>{doc.history?.length ? <details><summary>Earlier revisions ({doc.history.length})</summary>{[...doc.history].reverse().map(h => <details key={h.revision}><summary>Revision {h.revision} · {label(h.state)}</summary><pre className="history-text">{h.text}</pre></details>)}</details> : null}
      <div className="actions"><button className="primary" disabled={locked || !changed || !text.trim() || mappingChanged || docEditLocked || (!!shared && !reason.trim())} onClick={() => {if(!shared || window.confirm(`Reopen ${docs.filter(d=>d.kind!=='full'&&d.state!=='omitted').map(d=>label(d.kind)).join(', ')} for review?`)) docAction(shared?'correct shared fact':'edit',{revision:draft!.doc.revision,text,reason})}}>{shared?'Save correction and reopen':'Save edited draft'}</button><button disabled={locked || dirty || docLocked || !doc.text.trim()} onClick={() => docAction('review')}>Run review</button></div>
      </div><section className="review-pane" aria-label="Document review"><h3>Document review</h3><DocumentReview doc={doc}/>
      <label>Reason or rewrite instructions <span className="muted">(required to rewrite, omit or accept warnings)</span><input value={reason} disabled={mutation.isPending || editingBlocked} onChange={e => {if(!reason) setReasonVersion(run.version); setReason(e.target.value)}}/></label>
      <div className="actions"><button disabled={locked || changed || mappingChanged || docLocked || !['held','reopened'].includes(doc.state) || !reason.trim()} onClick={() => docAction('rewrite',{reason})}>Rewrite draft</button><button disabled={locked || changed || mappingChanged || docLocked || !optionalDoc || !reason.trim()} onClick={() => {if(window.confirm(`Omit ${label(doc.kind)} from this session?`)) docAction('omit',{reason})}}>Omit document</button><button disabled={locked || changed || mappingChanged || docLocked || doc.state !== 'held' || doc.review?.verdict !== 'minor' || !reason.trim()} onClick={() => {if(window.confirm(`Accept revision ${doc.revision} of ${label(doc.kind)} with its warnings?`)) docAction('accept',{reason})}}>Accept warnings</button></div></section></div></> : <Empty>{run.status === 'interrupted' ? 'No drafts yet.' : 'Generate drafts above to begin document review.'}</Empty>}</section>
    <section className="panel release"><p className="eyebrow">03 / {run.private && !run.standalone ? 'Private review' : 'Publication'}</p><h2>{run.private && !run.standalone ? 'Review approval' : 'Release approval'}</h2>{(run.standalone || !run.private) && run.destination && <div className="campaign-targets"><h3>{run.private ? 'Publication disabled' : testMode ? 'Configured targets (publication disabled)' : 'Publication targets'}</h3><p>{run.destination}</p></div>}{standaloneTest && <p>Test mode: this standalone session cannot be published.</p>}<div className="release-grid"><div>{standaloneTest ? <p>Review and download documents locally. Approval is unavailable in test mode. {run.private ? 'This session was imported in test mode; create a new live session to publish.' : 'Return to live mode to approve this session.'}</p> : <><p>{run.approved ? run.private ? 'Private review approved for this session.' : 'Publication has been approved for this session.' : run.private ? 'Approval records review of this private import; it cannot enable publication.' : 'Approval is separate from accepting individual documents and does not itself publish. Approve only when all documents have been accepted or intentionally omitted.'}</p>
        {previewEligible && <section className="next-preview" aria-labelledby="next-game-preview-title">
          <div className="next-preview-head"><div><p className="eyebrow">Next game</p><h3 id="next-game-preview-title">Next game preview</h3></div><button type="button" disabled={preview.isFetching} onClick={() => void preview.refetch()}>Refresh</button></div>
          {preview.isPending || (preview.isFetching && !previewData) ? <p role="status">Loading next game preview…</p>
          : preview.isError ? <p role="alert" className="notice">Could not load next game preview. {preview.error.message}</p>
          : previewData ? <>
            {previewData.message && <p className="notice next-preview-message" role="status">{previewData.message}</p>}
            <dl className="next-preview-meta">
              <div><dt>Campaign</dt><dd>{run.campaign || 'Untitled campaign'}</dd></div>
              <div><dt>Session</dt><dd>{previewData.number != null ? `Session ${previewData.number}` : 'Session not set'}</dd></div>
              <div><dt>Local date and time</dt><dd>{nextDate ? <time dateTime={previewData.startsAt}>{nextDate}</time> : previewData.state === 'Waiting for a date' ? 'Waiting for a date' : 'Not scheduled'}</dd></div>
              <div><dt>State</dt><dd><Status value={previewData.state}/></dd></div>
            </dl>
            <div className="next-preview-content">{(['title','teaser'] as const).map(field => {const value = previewData[field]; return <div className="next-preview-field" key={field}>
              <div className="next-preview-field-head"><h4>{label(field)}</h4><span className="status">Action: {value?.action ? label(value.action) : 'None'}</span></div>
              <dl className="next-preview-values"><div><dt>Current</dt><dd>{value?.current || 'None'}</dd></div><div><dt>Proposed</dt><dd>{value?.proposed || 'None'}</dd></div></dl>
            </div>})}</div>
            {!['Ready','Off'].includes(previewData.state) && <p className="muted" role="status">Approval requires a Ready or Off next game preview.</p>}
            {['Ready','Off'].includes(previewData.state) && !previewToken && <p className="notice" role="alert">Next game preview token is missing. Refresh before approving.</p>}
          </> : <p className="muted" role="status">No next game preview available.</p>}
        </section>}
        <button disabled={locked || dirty || !approvedDocs || run.approved || released || (previewEligible && !previewToken)} onClick={() => {if(window.confirm(run.private ? 'Approve the accepted documents for private review only?' : 'Approve publication of the accepted documents for this session?')) act('approve', previewToken ? {nextToken:previewToken} : {})}}>{run.private ? 'Approve private review' : 'Approve publication'}</button></>}{run.approved && !released && !run.receipts?.some(r=>r.destination !== 'Scheduler claim' && ['verified','queued','intent','uncertain','local journal'].includes(r.state)) && <button disabled={locked || dirty} onClick={()=>act('unapprove')}>Withdraw approval</button>}
      </div><div><h3>Release to destinations</h3><p>{run.standalone && (run.private || testMode) ? 'Test mode prohibits publication.' : run.private ? 'Private imports cannot be published.' : testMode ? 'Test mode prohibits external publication.' : run.standalone ? 'Release writes approved documents to the vault and any enabled destinations shown above. Check receipts before retrying.' : 'Release can send approved documents to configured external destinations. Check receipts before retrying any interrupted release.'}</p><button className="primary" disabled={locked || dirty || !run.approved || released || !!publicationBlocked} onClick={() => {if(window.confirm(checkScheduler ? 'Check the saved title and teaser without resending them? If verified, release continues to remaining destinations.' : 'Release this approved session to its configured destinations?')) act('release')}}>{checkScheduler ? 'Check Scheduler' : run.receipts?.length ? 'Continue release' : 'Release approved session'}</button>
      </div><div><h3 className="receipt-heading">Destination receipts</h3>{run.receipts?.length ? <ul className="receipts">{run.receipts.map((r,i) => <li key={`${r.destination}-${i}`}><strong>{r.destination}</strong><Status value={r.state}/><p>{r.detail}</p></li>)}</ul> : <Empty>No release receipts yet.</Empty>}</div></div></section>
  </>
}

createRoot(document.getElementById('root')!).render(<StrictMode><QueryClientProvider client={client}><App/></QueryClientProvider></StrictMode>)
