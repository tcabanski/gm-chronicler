// SPDX-License-Identifier: GPL-3.0-or-later
import type {ReactNode} from 'react'
import {useInfiniteQuery, useQuery} from '@tanstack/react-query'
import {label, request, stamp, type ProcessingEventType, type ProcessingResponse, type Run, type WorkflowDocument, type WorkflowResponse, type WorkflowRoute, type WorkflowStage, type WorkflowStep} from './api'

function Fact({name, children}: {name: string; children: ReactNode}) {
  return <div><dt>{name}</dt><dd>{children}</dd></div>
}

function RouteFacts({route}: {route: WorkflowRoute}) {
  return <dl className="processing-facts">
    {route.endpoint && <Fact name="Connection">{route.endpoint}</Fact>}
    <Fact name="Model">{route.model || 'Unknown'}</Fact>
    <Fact name="Reasoning effort">{route.reasoningEffort || 'Not set'}</Fact>
    {route.temperature != null && <Fact name="Temperature">{route.temperature}</Fact>}
    <Fact name="Max output tokens">{route.maxTokens}</Fact>
    <Fact name="Context tokens">{route.contextTokens == null ? 'Route default' : route.contextTokens}</Fact>
    {route.promptCustomized && <Fact name="Prompt">Operator prompt customization configured; text not shown</Fact>}
  </dl>
}

function StepCard({step}: {step: WorkflowStep}) {
  return <li className="processing-card">
    <div className="section-heading">
      <h4>{step.name}</h4>
      <span className="status">{step.enabled ? (step.conditional ? 'Conditional' : 'Configured') : 'Not configured'}</span>
    </div>
    {step.condition && <p className="muted">When: {step.condition}</p>}
    {step.description && <p>{step.description}</p>}
    {step.route && <RouteFacts route={step.route}/>}
    <details>
      <summary>Prompt and role technical details</summary>
      <dl className="processing-facts">
        <Fact name="Step ID">{step.id}</Fact>
        {step.role && <Fact name="Role">{label(step.role)}</Fact>}
        <Fact name="Prompt version">{step.promptVersion || 'Unavailable'}</Fact>
        <Fact name="Enabled">{step.enabled ? 'Yes' : 'No'}</Fact>
        {step.conditional && <Fact name="Conditional">Yes</Fact>}
      </dl>
    </details>
  </li>
}

function DocumentCard({doc}: {doc: WorkflowDocument}) {
  const escalations = doc.writerEscalations ?? []
  return <li className="processing-card">
    <div className="section-heading">
      <h4>{doc.label || label(doc.kind)}</h4>
      <span className="status">{doc.required ? 'Required' : doc.conditional ? 'Conditional' : 'Optional'}</span>
    </div>
    {doc.condition && <p className="muted">When: {doc.condition}</p>}
    <dl className="processing-facts">
      <Fact name="Writer model">{doc.writer.model || 'Unknown'}</Fact>
      <Fact name="Reviewer model">{doc.reviewer.model || 'Unknown'}</Fact>
      <Fact name="Rewrite limit">{doc.rewriteLimit}</Fact>
      <Fact name="Acceptance policy">{label(doc.acceptancePolicy)}</Fact>
      <Fact name="Administrator style preference">{doc.stylePreference ? 'Configured (text not shown here)' : 'None'}</Fact>
    </dl>
    <details>
      <summary>Routes, prompt versions and escalations</summary>
      <h5>Initial writer route</h5>
      <RouteFacts route={doc.writer}/>
      <h5>Reviewer route</h5>
      <RouteFacts route={doc.reviewer}/>
      <dl className="processing-facts">
        <Fact name="Writer prompt version">{doc.writerPromptVersion}</Fact>
        <Fact name="Reviewer prompt version">{doc.reviewerPromptVersion}</Fact>
        <Fact name="Document kind">{doc.kind}</Fact>
      </dl>
      {escalations.length ? <div>
        <h5>Writer escalations</h5>
        <ul className="step-list">{escalations.map(step => <li key={`${step.fromRewrite}-${step.writerPromptVersion}`} className="processing-card">
          <p><strong>From rewrite {step.fromRewrite}</strong></p>
          <RouteFacts route={step.route}/>
          <p className="muted">Writer prompt version: {step.writerPromptVersion}</p>
        </li>)}</ul>
      </div> : <p className="muted">No writer escalation schedule configured.</p>}
    </details>
  </li>
}

function StageCard({stage}: {stage: WorkflowStage}) {
  const steps = (stage.steps ?? []).filter(step => !(stage.id === 'operator-correction' && step.id === 'correction-unconfigured'))
  const documents = stage.documents ?? []
  const noDedicatedCorrection = stage.id === 'operator-correction' && !steps.some(step => step.enabled && step.role === 'correction')
  const available = stage.enabled || noDedicatedCorrection
  const explainsWriting = `${stage.condition ?? ''} ${stage.description ?? ''}`.includes('Writing model') || steps.some(step => step.enabled && `${step.condition ?? ''} ${step.description ?? ''}`.includes('Writing model'))
  return <li className="processing-stage">
    <div className="section-heading">
      <div>
        <p className="eyebrow">Step {stage.order}</p>
        <h3>{stage.label}</h3>
      </div>
      <span className="status">{available ? (stage.conditional ? 'Conditional' : 'Enabled') : 'Not configured'}</span>
    </div>
    {stage.condition && <p className="muted">When: {stage.condition}</p>}
    {stage.description && <p>{stage.description}</p>}
    {noDedicatedCorrection && !explainsWriting && <p>GM-directed rewrites use the Writing model; no dedicated correction route is configured.</p>}
    {!!steps.length && <div>
      <h4>Model steps</h4>
      <ul className="step-list">{steps.map(step => <StepCard key={step.id} step={step}/>)}</ul>
    </div>}
    {!!documents.length && <div>
      <h4>Documents</h4>
      <ul className="step-list">{documents.map(doc => <DocumentCard key={doc.kind} doc={doc}/>)}</ul>
    </div>}
  </li>
}

function WorkflowBody({workflow}: {workflow: WorkflowResponse}) {
  const preferences = Object.entries(workflow.administratorStylePreferences ?? {})
  const omittedPreferences = workflow.omittedStylePreferences ?? []
  const overrides = workflow.fileOnlyOverrides ?? []
  const stages = workflow.stages ?? []
  const limits = workflow.limits
  return <>
    <dl className="processing-facts">
      <Fact name="Scope">{workflow.scope || 'Unavailable'}</Fact>
      <Fact name="Revision"><code>{workflow.revision || 'Unavailable'}</code></Fact>
      <Fact name="Format">{workflow.format ? label(workflow.format) : 'Unavailable'}</Fact>
      <Fact name="Default max rewrites">{limits?.defaultMaxRewrites ?? 'Unavailable'}</Fact>
      <Fact name="Chronicle context words">{limits?.chronicleContextWords ?? 'Unavailable'}</Fact>
      <Fact name="Timeout">{limits?.timeoutSeconds == null ? 'Unavailable' : `${limits.timeoutSeconds} seconds`}</Fact>
      <Fact name="Max response bytes">{limits?.maxResponseBytes ?? 'Unavailable'}</Fact>
      <Fact name="Whole input bytes">{limits?.wholeInputBytes ?? 'Unavailable'}</Fact>
    </dl>
    {workflow.usageNotice && <p className="muted">{workflow.usageNotice}</p>}
    {workflow.notice && <p className="notice">{workflow.notice}</p>}
    <details>
      <summary>File-only overrides ({overrides.length})</summary>
      {overrides.length ? <ul className="override-list">{overrides.map((override, i) => <li key={`${override.scope}-${override.tier}-${i}`}>
        <strong>{label(override.scope)}</strong> · {label(override.tier)} · {override.fields.join(', ')}
      </li>)}</ul> : <p className="muted">No file-only overrides reported.</p>}
    </details>
    <details>
      <summary>Administrator style preferences ({preferences.length})</summary>
      {preferences.length ? <dl className="processing-facts">{preferences.map(([format, value]) => <Fact key={format} name={label(format)}>{value}</Fact>)}</dl> : <p className="muted">No safe administrator style preferences reported.</p>}
      {!!omittedPreferences.length && <p className="muted">Omitted unsafe or unavailable preferences: {omittedPreferences.map(label).join(', ')}</p>}
    </details>
    <ol className="stage-list">{stages.map(stage => <StageCard key={stage.id} stage={stage}/>)}</ol>
  </>
}

const optional = (value: number | undefined) => value == null ? 'Unavailable' : String(value)
const token = (value: number | null | undefined) => value == null ? 'Unavailable' : String(value)

function EventCard({event}: {event: ProcessingEventType}) {
  const usage = event.usage
  const unavailable = event.unavailable ?? []
  const reviewFindings = event.review?.findings ?? []
  return <li className="processing-event">
    <time dateTime={event.at}>{event.at ? stamp(event.at) : 'Time unavailable'}</time>
    <div>
      <div className="event-heading">
        <strong>{event.label || label(event.stage)}</strong>
        <span className="status">{label(event.category)}</span>
      </div>
      <p>{event.outcome || 'Outcome unavailable'}</p>
      {event.detail && <p className="muted">{event.detail}</p>}
      {event.legacyReceipt && <p className="muted">Older receipt: operation or document correlation may be unavailable.</p>}
      <details>
        <summary>Technical details · event #{event.sequence}</summary>
        <dl className="processing-facts">
          <Fact name="Sequence">{event.sequence}</Fact>
          <Fact name="Stage">{event.stage}</Fact>
          <Fact name="Category">{event.category}</Fact>
          <Fact name="Operation">{event.operation || 'Unavailable'}</Fact>
          <Fact name="Document kind">{event.documentKind || 'Unavailable'}</Fact>
          <Fact name="Document revision">{optional(event.documentRevision)}</Fact>
          <Fact name="Rewrite attempt">{optional(event.rewriteAttempt)}</Fact>
          <Fact name="Prompt version">{event.promptVersion || 'Unavailable'}</Fact>
        </dl>
        {usage && <div>
          <h4>Usage receipt</h4>
          <dl className="processing-facts">
            <Fact name="Role">{usage.role || 'Unavailable'}</Fact>
            <Fact name="Operation">{usage.operation || 'Unavailable'}</Fact>
            <Fact name="Configured model">{usage.configuredModel || 'Unavailable'}</Fact>
            <Fact name="Provider-reported model">{usage.providerReportedModel || 'Unavailable'}</Fact>
            <Fact name="Reasoning effort">{usage.reasoningEffort || 'Not recorded'}</Fact>
            {usage.temperature != null && <Fact name="Temperature">{usage.temperature}</Fact>}
            <Fact name="Prompt version">{usage.promptVersion || 'Unavailable'}</Fact>
            <Fact name="Prompt tokens">{token(usage.promptTokens)}</Fact>
            <Fact name="Output tokens">{token(usage.outputTokens)}</Fact>
            <Fact name="Total tokens">{token(usage.totalTokens)}</Fact>
            <Fact name="HTTP status">{usage.httpStatus ? `HTTP ${usage.httpStatus}` : 'Unavailable'}</Fact>
            <Fact name="Duration">{usage.elapsedMs == null ? 'Unavailable' : `${usage.elapsedMs} ms`}</Fact>
            <Fact name="Document kind">{usage.documentKind || 'Unavailable'}</Fact>
            <Fact name="Document revision">{optional(usage.documentRevision)}</Fact>
            <Fact name="Rewrite attempt">{optional(usage.rewriteAttempt)}</Fact>
          </dl>
        </div>}
        {event.review && <div>
          <h4>Review · {label(event.review.kind || 'Unavailable')} · Revision {event.review.revision || 'Unavailable'}</h4>
          <p className="muted">{label(event.review.state || 'Unavailable')} · Highest: {label(event.review.highest || 'Unavailable')}</p>
          {!!reviewFindings.length && <ul>{reviewFindings.map((finding, i) => <li key={i}>
            <strong>{label(finding.severity)}</strong> · <code>{finding.code}</code>
            <p>{finding.description}</p>
          </li>)}</ul>}
        </div>}
        {!!unavailable.length && <div>
          <h4>Unavailable or not recorded</h4>
          <ul>{unavailable.map((item, i) => <li key={i}>{item}</li>)}</ul>
        </div>}
      </details>
    </div>
  </li>
}

function ProcessingDetails({selected, missingSelection, rows, workbenchHref, onSelect}: {selected: string; missingSelection: boolean; rows: Run[]; workbenchHref: (id: string) => string; onSelect: (id: string) => void}) {
  const processing = useInfiniteQuery({
    queryKey: ['processing', selected],
    enabled: !!selected,
    initialPageParam: 0,
    queryFn: ({pageParam, signal}) => request<ProcessingResponse>(`/runs/${encodeURIComponent(selected)}/processing${pageParam ? `?after=${pageParam}` : ''}`, {signal}),
    getNextPageParam: last => last?.timeline?.hasMore && last.timeline.nextAfter ? last.timeline.nextAfter : undefined,
  })
  const pages = (processing.data?.pages ?? []).filter((page): page is ProcessingResponse => !!page?.timeline && !!page?.run && !!page?.configuration)
  const first = pages[0]
  const events = pages.flatMap(page => page.timeline.events ?? [])
  const run = first?.run
  const config = first?.configuration
  const runDocuments = run?.documents ?? []
  const configWorkflow = config?.workflow
  const outlineRecorded = events.some(event => /^outline (draft|review|rewrite|ready|held)$/i.test(event.stage || ''))
  const outlineConfigured = configWorkflow?.stages?.some(stage => stage.id === 'outline' && stage.enabled)
  const limited = pages.some(page => page.timeline.hasMore)
  return <section className="panel" aria-labelledby="processing-details-title">
    <div className="section-heading">
      <div>
        <p className="eyebrow">Session diagnostics</p>
        <h2 id="processing-details-title">Processing details</h2>
      </div>
      {run && <a className="text-button" href={workbenchHref(run.id)}>Open session workbench →</a>}
    </div>
    {!rows.length ? <p className="muted empty">No sessions are available.</p> : <>
      <label htmlFor="processing-session">Session</label>
      <select id="processing-session" value={selected} onChange={event => {const id = event.target.value; if (id) onSelect(id)}}>
        {!selected && <option value="">Choose a session</option>}
        {rows.map(row => <option key={row.id} value={row.id}>{row.date || 'Undated'} · Session {row.number} · {row.campaign || 'Untitled campaign'} · {label(row.status)}</option>)}
      </select>
      {missingSelection && <p role="alert" className="notice">Session not found. Choose another session.</p>}
      {!selected && !missingSelection && <p className="muted empty">Choose a session to view processing details.</p>}
      {selected && <>
        {processing.isPending && <p role="status">Loading processing details…</p>}
        {processing.isError && <p role="alert" className="notice">Could not load processing details. {processing.error.message} <button type="button" onClick={() => void processing.refetch()}>Try again</button></p>}
        {!processing.isPending && !processing.isError && !run && <p role="alert" className="notice">Processing details response was unavailable or malformed.</p>}
      </>}
      {run && config && <>
        <div className="processing-summary">
          <div><span className="eyebrow">Status</span><p><strong>{label(run.status)}</strong>{run.approved ? ' · Approved' : ''}</p></div>
          <div><span className="eyebrow">Session</span><p>{run.date || 'Undated'} · Session {run.number}</p></div>
          <div><span className="eyebrow">Pinned revision</span><p>{run.modelRevision ? <code>{run.modelRevision}</code> : 'Unavailable'}</p></div>
        </div>
        {run.reason && <p className="notice">{run.reason}</p>}
        {runDocuments.length ? <div>
          <h3>Document holds and rewrite counts</h3>
          <ul className="step-list">{runDocuments.map(doc => <li key={doc.kind} className="processing-card">
            <div className="section-heading"><h4>{label(doc.kind)}</h4><span className="status">{label(doc.state)}</span></div>
            <p className="muted">Revision {doc.revision} · {doc.usedRewrites} / {doc.maxRewrites} rewrites used</p>
            {(doc.findings ?? []).length > 0 && <ul>{(doc.findings ?? []).map((finding, i) => <li key={i}>{finding}</li>)}</ul>}
          </li>)}</ul>
        </div> : <p className="muted">No document status recorded for this session.</p>}
        <section aria-labelledby="pinned-configuration-title">
          <h3 id="pinned-configuration-title">Run-pinned configuration</h3>
          {config.status === 'available' && configWorkflow ? <>
            <p className="muted">This is the model configuration pinned when the session ran, not the effective configuration for new work today.</p>
            {outlineConfigured && !outlineRecorded && <p className="muted">This pinned configuration includes conditional outline steps, but no outline events are recorded for this session. Configured steps are not execution evidence and are not applied retrospectively.</p>}
            {outlineRecorded && <p className="muted">Outline events recorded in this session's timeline below show whether outline work actually executed.</p>}
            <dl className="processing-facts">
              <Fact name="Pinned revision"><code>{config.revision}</code></Fact>
              <Fact name="Effective revision today">{config.currentUnavailable ? 'Unavailable' : config.currentRevision ? <code>{config.currentRevision}</code> : 'Unavailable'}</Fact>
              <Fact name="Matches today">{config.currentUnavailable ? 'Cannot compare; current effective revision unavailable' : config.matchesCurrent ? 'Yes' : 'No — differs from effective revision today'}</Fact>
            </dl>
            <details>
              <summary>Inspect run-pinned workflow</summary>
              <WorkflowBody workflow={configWorkflow}/>
            </details>
          </> : <p role="alert" className="notice">Pinned configuration unavailable. {config.unavailableReason || 'Stored pinned model revision could not be loaded.'}</p>}
        </section>
        <section aria-labelledby="processing-timeline-title">
          <h3 id="processing-timeline-title">Processing timeline</h3>
          <p className="muted" role="status">{events.length ? `Showing ${events.length} run-scoped events in order.` : 'No processing events are recorded for this session.'}{limited ? ' The result is paginated; more events are available.' : events.length ? ' All available events are loaded.' : ''}</p>
          {events.length > 0 && <ol className="activity processing-timeline">{events.map(event => <EventCard key={event.sequence} event={event}/>)}</ol>}
          {processing.hasNextPage && <div className="actions"><button type="button" disabled={processing.isFetchingNextPage} onClick={() => void processing.fetchNextPage()}>{processing.isFetchingNextPage ? 'Loading more events…' : 'Load more events'}</button></div>}
          {processing.isFetching && !processing.isPending && <p role="status" className="muted">Refreshing processing details…</p>}
        </section>
      </>}
    </>}
  </section>
}

export function ProcessingView({runs, initialRunId, workbenchHref, modelsHref, onSelect}: {runs: Run[]; initialRunId: string; workbenchHref: (id: string) => string; modelsHref: string; onSelect: (id: string) => void}) {
  const workflow = useQuery({queryKey: ['workflow'], queryFn: ({signal}) => request<WorkflowResponse>('/workflow', {signal})})
  const selected = runs.some(row => row.id === initialRunId) ? initialRunId : ''
  const missingSelection = !!initialRunId && !selected
  return <>
    <header className="heading">
      <p className="eyebrow">Configuration</p>
      <h1>Processing workflow</h1>
      <p className="muted">Read-only effective workflow for new work today and run-pinned processing details for a session. Configuration describes available steps; it does not prove what any run actually used.</p>
    </header>
    <section className="panel" aria-labelledby="effective-workflow-title">
      <div className="section-heading">
        <div>
          <p className="eyebrow">Effective today</p>
          <h2 id="effective-workflow-title">Effective workflow</h2>
        </div>
        <a className="text-button" href={modelsHref}>Back to Models →</a>
      </div>
      {workflow.isPending && <p role="status">Loading effective workflow…</p>}
      {workflow.isError && <p role="alert" className="notice">Could not load effective workflow. {workflow.error.message} <button type="button" onClick={() => void workflow.refetch()}>Try again</button></p>}
      {workflow.data && <WorkflowBody workflow={workflow.data}/>}
    </section>
    <ProcessingDetails selected={selected} missingSelection={missingSelection} rows={runs} workbenchHref={workbenchHref} onSelect={onSelect}/>
  </>
}
