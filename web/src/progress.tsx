import {useEffect, useState} from 'react'
import {useMutation, useQueryClient} from '@tanstack/react-query'
import {actionId, json, label, request, stamp, type Document, type Event, type Run, type Snapshot} from './api'

export const progressStages = ['Prepare recording', 'Match speakers', 'Analyze', 'Write & review', 'Publish'] as const
const lower = (value: string) => value.trim().toLowerCase()
const isFinished = (run: Run) => /^(released|complete|completed|done)$/i.test(run.status)
const isPublishing = (run: Run) => /^(releasing|publishing)$/i.test(run.status)
const isActive = (run: Run) => /^(waiting|running|stopping|releasing|generating|queued)$/i.test(run.status)

export function stageForEvent(stage: string): number {
  const value = lower(stage)
  if (['import', 'admission', 'upload', 'source', 'intake'].includes(value)) return 0
  if (['map', 'mapping', 'speaker mapping', 'automatic generation'].includes(value)) return value === 'automatic generation' ? 2 : 1
  if (['evidence', 'analysis', 'evidence failure', 'evidence retry', 'retry evidence', 'reconciliation'].includes(value)) return 2
  if (['draft', 'rewrite', 'review', 'verdict', 'edit', 'edit rejected', 'restore', 'correct shared fact', 'accept', 'omit', 'limerick selection', 'limerick correction', 'scene compression', 'review failure', 'full draft metrics', 'outline draft', 'outline review', 'outline rewrite', 'outline ready', 'outline held'].includes(value)) return 3
  if (['approve', 'approval', 'automatic approval', 'release', 'publication', 'delivery', 'cleanup', 'released', 'publish'].includes(value)) return 4
  return -1
}

function outlineSubstepForEvent(stage: string): string | null {
  const value = lower(stage)
  if (value === 'outline draft') return 'Building outline'
  if (value === 'outline review') return 'Reviewing outline'
  if (value === 'outline rewrite') return 'Revising outline'
  return null
}

export function deriveProgress(run: Run, events: Event[]) {
  const runEvents = events
    .filter(event => event.run === run.id)
    .sort((a, b) => a.sequence - b.sequence || (a.at || '').localeCompare(b.at || ''))
  const docs = run.documents ?? []
  const receipts = (run.receipts ?? []).filter(receipt => !/^scheduler claim$/i.test(receipt.destination))
  const accepted = (doc: Document) => /^(accepted|accepted with warnings)$/i.test(doc.state) || (/^omitted$/i.test(doc.state) && ['snarky', 'limerick', 'dramatic', 'campaign so far'].includes(lower(doc.kind)))
  const terminalReview = /^review$/i.test(run.status) && docs.some(doc => lower(doc.kind) === 'full') && docs.every(accepted)
  const voices = run.source?.voices ?? []
  const tracks = run.source?.tracks ?? []
  const mapping = run.mapping ?? {}
  const allMapped = voices.length > 0 && voices.every(voice => tracks.some(track => track.id === mapping[voice])) && new Set(voices.map(voice => mapping[voice])).size === voices.length
  const mappingHold = run.status === 'held' && !run.approved && !docs.length && !run.attempt && !receipts.length && voices.length > 0 && !allMapped
  let index = -1
  for (const event of runEvents) index = Math.max(index, stageForEvent(event.stage))
  if (index < 0) index = docs.length ? 3 : run.approved || receipts.length ? 4 : voices.length ? 1 : 0
  if (runEvents.some(event => ['import', 'admission'].includes(lower(event.stage)))) index = Math.max(index, 1)
  if (mappingHold) index = 1
  if (docs.length) index = Math.max(index, 3)
  if (/^(running|stopping|stopped)$/i.test(run.status) && allMapped && !docs.length) index = Math.max(index, 2)
  if (run.approved || receipts.length || /^(approved|releasing|completed|released|complete|done)$/i.test(run.status)) index = Math.max(index, 4)
  if (/^waiting$/i.test(run.status)) index = 0
  index = Math.max(0, Math.min(progressStages.length - 1, index))

  const latest = [...runEvents].reverse().find(event => !['model usage', 'full draft metrics'].includes(lower(event.stage))) ?? runEvents.at(-1)
  const outlineSubstep = latest ? outlineSubstepForEvent(latest.stage) : null
  const latestOutline = [...runEvents].reverse().find(event => lower(event.stage).startsWith('outline '))
  const outlineHeld = lower(run.status) === 'held' && (lower(run.reason) === 'outline held' || lower(latestOutline?.stage || '') === 'outline held')
  const startEvent = runEvents.find(event => ['import', 'admission'].includes(lower(event.stage))) ?? runEvents[0]
  const start = startEvent?.at || run.updated || latest?.at || ''
  const privateSkipped = !!run.private
  const finished = isFinished(run)
  const publishing = isPublishing(run)
  const active = isActive(run)
  const verifiedPublished = !privateSkipped && finished && receipts.some(receipt => /^verified$/i.test(receipt.state))
  const releaseFinishedUnverified = !privateSkipped && finished && !verifiedPublished
  const draftReady = terminalReview && !active && !finished
  const failed = /^(failed|failure|interrupted|blocked)$/i.test(run.status)
  return {runEvents, latest, start, index, allMapped, mappingHold, outlineSubstep, outlineHeld, privateSkipped, finished, publishing, active, verifiedPublished, releaseFinishedUnverified, draftReady, failed}
}

const formatBytes = (bytes: number) => bytes < 1024 ? `${Math.max(0, Math.round(bytes))} B` : bytes < 1024 * 1024 ? `${(bytes / 1024).toFixed(1)} KB` : `${(bytes / (1024 * 1024)).toFixed(1)} MB`
const formatDuration = (ms: number) => {
  const seconds = Math.max(0, Math.floor(ms / 1000))
  const hours = Math.floor(seconds / 3600), minutes = Math.floor((seconds % 3600) / 60), rest = seconds % 60
  return hours ? `${hours}h ${minutes}m ${rest}s` : minutes ? `${minutes}m ${rest}s` : `${rest}s`
}

const parallelKinds = [['snarky', 'Snarky'], ['limerick', 'Limerick'], ['dramatic', 'Dramatic']] as const
const variantStatusLabels: Record<string, string> = {queued:'Queued', drafting:'Drafting', reviewing:'Reviewing', revising:'Revising', accepted:'Accepted', accepted_warnings:'Accepted with warnings', omitted:'Omitted', held:'Held', paused:'Paused', uncertain:'Uncertain'}
const variantActionLabels: Record<string, string> = {draft:'Draft', review:'Review', rewrite:'Rewrite', verdict:'Verdict', limerick_selection:'Limerick selection', limerick_correction:'Limerick correction', edit:'Edit'}

export function ProgressView({run, events, csrf, stale, connection, testMode, workbenchHref, workflowHref, onRefresh}: {
  run: Run; events: Event[]; csrf: string; stale: boolean; connection: 'connecting'|'live'|'stale'; testMode: boolean
  workbenchHref: (id: string) => string; workflowHref: (id: string) => string; onRefresh: () => void
}) {
  const qc = useQueryClient()
  const progress = deriveProgress(run, events)
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!progress.active) return
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [progress.active])
  const mutation = useMutation({
    mutationFn: (action: 'stop' | 'resume') => request<Run>(`/runs/${encodeURIComponent(run.id)}/action`, json('POST', csrf, {action, version: run.version, actionId: actionId()})),
    onSuccess: updated => {
      if (updated?.id === run.id) qc.setQueryData<Snapshot>(['snapshot'], old => old ? {...old, runs: old.runs?.map(item => item.id === updated.id && item.version <= updated.version ? updated : item) ?? []} : old)
      void qc.invalidateQueries({queryKey: ['snapshot']})
    },
    onError: () => { void qc.invalidateQueries({queryKey: ['snapshot']}) },
  })
  const startMs = Date.parse(progress.start)
  const endMs = progress.active ? now : Date.parse(progress.latest?.at || progress.start)
  const elapsed = Number.isFinite(startMs) && Number.isFinite(endMs) ? Math.max(0, endMs - startMs) : null
  const confirmed = connection === 'live' && !stale
  const publishing = progress.publishing
  const actionDisabled = stale || mutation.isPending || publishing
  const currentName = progress.privateSkipped && progress.index === progressStages.length - 1 ? 'Publish — skipped (private import)' : progressStages[progress.index]
  const latestTask = progress.latest ? progress.latest.detail?.trim() || label(progress.latest.stage) : ''
  const visibleSlot = run.slot && !/^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})$/i.test(run.slot.trim()) ? run.slot : ''
  const parallelEntries = parallelKinds.flatMap(([kind, name]) => {
    const entry = run.variantProgress?.find(item => lower(item.kind ?? '') === kind)
    return entry ? [{...entry, name}] : []
  })
  const control = (action: 'stop' | 'resume') => {
    const pending = mutation.isPending && mutation.variables === action
    return <button className="primary" disabled={actionDisabled} aria-busy={pending} onClick={() => mutation.mutate(action)}>
      {pending ? action === 'stop' ? 'Stopping…' : 'Resuming…' : action === 'stop' ? 'Stop processing' : 'Resume'}
    </button>
  }
  return <>
    <header className="heading"><p className="eyebrow">{run.date || 'Undated'} / Session {run.number}</p><h1>{run.campaign || 'Untitled campaign'}</h1>
      <p className="muted">{visibleSlot && `${visibleSlot} · `}{run.standalone ? 'Standalone session' : run.private ? 'Private import' : 'Managed session'}{testMode && !run.private ? ' · Test mode' : ''}</p></header>
    <div className="session-meta"><Status value={run.status}/>{!progress.finished && (run.canStop || run.canResume) && control(run.canStop ? 'stop' : 'resume')}<a className="text-button" href={workbenchHref(run.id)}>Open session workbench →</a><a className="text-button" href={workflowHref(run.id)}>Processing details →</a></div>
    {stale && <div className="notice" role="alert"><div><strong>{connection === 'stale' ? 'Connection lost.' : 'Updates are interrupted.'}</strong> Showing the last verified update{progress.latest?.at ? ` from ${stamp(progress.latest.at)}` : ''}. Progress may be out of date until the ledger reconnects.</div><button onClick={onRefresh}>Refresh progress</button></div>}
    {progress.mappingHold && <div className="notice" role="alert"><div><strong>Speaker matching needs attention.</strong> {run.reason || 'Confirm each transcript voice against a recorded track before processing can continue.'}</div><a className="button" href={workbenchHref(run.id)}>Open session workbench to match speakers →</a></div>}
    {progress.outlineHeld && <div className="notice" role="alert"><div><strong>Outline held.</strong> {run.reason && lower(run.reason) !== 'outline held' ? run.reason : 'Review the outline findings in the session workbench before continuing.'}</div><a className="button" href={workbenchHref(run.id)}>Open session workbench to review outline →</a></div>}
    {progress.publishing && <p className="notice" role="status">Publishing has started; stopping is no longer available.</p>}
    {run.status === 'stopping' && <p className="notice" role="status">Stop requested. No new operations will start; any already running may finish before pausing.</p>}
    {run.status === 'stopped' && <p className="notice" role="status">{run.resumeBlocked ? 'Stopped. This run cannot resume automatically; review and reconcile saved work before continuing.' : 'Stopped. Saved work is retained. Resume continues the same run.'}</p>}
    {run.reason && run.status !== 'running' && <p className="muted">{run.reason}</p>}
    {stale && !progress.finished && (run.canStop || run.canResume) && <p className="muted" role="status">Reconnect before changing processing.</p>}
    {mutation.isSuccess && <p role="status" className="muted">Request recorded. Waiting for the verified run update.</p>}
    {mutation.error && <p role="alert" className="notice">{mutation.error.message}</p>}
    {!progress.finished && (run.canStop || run.canResume) && <p className="muted">Stop prevents new operations from starting and lets any already running finish. Saved work and recorded model charges are retained. Stop is not an undo. Resume continues the same run.</p>}
    {!progress.finished && run.status === 'stopped' && run.resumeBlocked && <p className="muted">Inspect saved documents, analysis and receipts in the session workbench before continuing.</p>}
    <section className="panel progress-panel" aria-labelledby="progress-stage-heading">
      <p className="eyebrow">Processing progress</p>
      <h2 id="progress-stage-heading">Current stage: {currentName}</h2>
      {latestTask && <p className="progress-task">{latestTask.slice(0, 240)}</p>}
      {progress.outlineSubstep && <p className="muted progress-outline-substep" role="status">Outline: <strong>{progress.outlineSubstep}</strong></p>}
      <div className="progress-facts">
        <div><span className="eyebrow">Elapsed</span><strong>{elapsed == null ? 'Not recorded' : formatDuration(elapsed)}</strong></div>
        <div><span className="eyebrow">Last verified update</span>{progress.latest ? <p><time dateTime={progress.latest.at}>{stamp(progress.latest.at)}</time> · <strong>{label(progress.latest.stage)}</strong></p> : <p>{run.updated ? stamp(run.updated) : 'No verified update recorded yet.'}</p>}</div>
      </div>
      {parallelEntries.length > 0 && <section className="progress-parallels" aria-labelledby="progress-parallels-heading">
        <h3 id="progress-parallels-heading">Parallel summaries</h3>
        <p className="muted">Each summary has a separate review and can finish in any order. Queued summaries may start later.</p>
        <ul className="progress-parallel-list">
          {parallelEntries.map(entry => {
            const state = lower(String(entry.state ?? ''))
            const statusLabel = variantStatusLabels[state] ?? 'Status unavailable'
            const actionLabel = variantActionLabels[lower(String(entry.action ?? ''))]
            const attempt = state === 'revising' && Number.isFinite(entry.attempt) && Number.isFinite(entry.limit) && entry.attempt > 0 && entry.limit > 0
              ? `Attempt ${Math.min(Math.trunc(entry.attempt), Math.trunc(entry.limit))} of ${Math.trunc(entry.limit)}`
              : ''
            const held = state === 'held' || state === 'uncertain'
            return <li key={entry.kind} className="progress-parallel-item">
              <h4>{entry.name}</h4>
              <p><span className="status">{statusLabel}</span></p>
              {actionLabel && <p className="muted">Action: {actionLabel}</p>}
              {attempt && <p className="muted">{attempt}</p>}
              {state === 'held' && <p className="muted">Needs attention. Review this summary in the session workbench before continuing.</p>}
              {state === 'uncertain' && <p className="muted">Status uncertain after an interrupted operation. Reconcile this summary in the session workbench before continuing.</p>}
              {held && <a className="text-button" href={workbenchHref(run.id)}>Open session workbench to {state === 'held' ? 'review' : 'reconcile'} {entry.name} →</a>}
            </li>
          })}
        </ul>
      </section>}
      <ol className="progress-stages" aria-label="Processing stages">
        {progressStages.map((name, index) => {
          const skipped = name === 'Publish' && progress.privateSkipped
          const state = skipped ? 'skipped' : !confirmed ? (index <= progress.index ? 'pending' : 'upcoming') : index < progress.index ? 'complete' : index === progress.index ? 'current' : 'upcoming'
          const stateLabel = skipped ? 'Skipped — private import' : state === 'pending' ? 'Last verified' : state === 'complete' ? 'Complete' : state === 'current' ? 'Current' : 'Not reached'
          return <li key={name} className={`progress-stage ${state}`} aria-current={state === 'current' ? 'step' : undefined}>
            <span className="progress-stage-index" aria-hidden="true">{index + 1}</span>
            <div><strong>{name}</strong><span className="muted">{stateLabel}</span></div>
          </li>
        })}
      </ol>
      <div className="progress-outcome" role="status">
        {!confirmed ? <p><strong>Waiting for live updates.</strong> Outcome will be confirmed when the ledger reconnects.</p> : <>
          {progress.privateSkipped && <p><strong>Private import — publication skipped.</strong> {progress.draftReady ? 'The draft is ready for private review and local download; nothing will publish.' : progress.finished ? 'Private review is finished; nothing was published.' : 'Drafting and review can still run, but this run cannot publish.'}</p>}
          {!progress.privateSkipped && progress.verifiedPublished && <p><strong>Published — verified.</strong> A destination receipt is verified.</p>}
          {!progress.privateSkipped && progress.releaseFinishedUnverified && <p><strong>Release finished without a verified destination receipt.</strong> Check destination receipts in the session workbench before treating this as published.</p>}
          {!progress.privateSkipped && !progress.verifiedPublished && !progress.releaseFinishedUnverified && run.approved && !publishing && <p><strong>Approved — not yet published.</strong> Release is a separate step from approval.</p>}
          {!progress.privateSkipped && progress.draftReady && !run.approved && <p><strong>Draft ready for review — not yet published.</strong> Review, approve and release from the session workbench.</p>}
          {progress.failed && <p><strong>{run.status === 'interrupted' ? 'Processing interrupted.' : 'Processing failed.'}</strong> {run.reason || 'Review the session workbench for details.'} <a className="button" href={workbenchHref(run.id)}>Open session workbench →</a></p>}
        </>}
      </div>
    </section>
  </>
}

function Status({value}: {value: string}) {return <span className="status">{label(value || 'Unknown')}</span>}
