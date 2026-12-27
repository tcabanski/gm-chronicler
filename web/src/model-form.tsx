import {useEffect, useRef, useState} from 'react'
import {useMutation, useQuery, useQueryClient} from '@tanstack/react-query'
import {json, label, request, type MigrationPreview, type ModelChange, type ModelSaveResponse, type Models, type ReasoningEffort, type RoleName, type RoleSetting, type Snapshot, type WritingPreferences} from './api'

const roleNames: RoleName[] = ['writing', 'analysisReview']
const roleMeta: Record<RoleName, {label: string; stages: string}> = {
  writing: {label: 'Writing model', stages: 'verification, all drafts, ordinary and GM-directed rewrites, limerick candidates and compression'},
  analysisReview: {label: 'Analysis & review model', stages: 'evidence and research, independent review and comparison'},
}
const reasoningOptions: {value: ReasoningEffort; label: string}[] = [
  {value: '', label: 'Provider default'},
  {value: 'low', label: 'Low'},
  {value: 'medium', label: 'Medium'},
  {value: 'high', label: 'High'},
]

type RoleDraft = {revision: string; models: Record<RoleName, RoleSetting>}

function draftFromModels(data: Models): RoleDraft {
  const models = {} as Record<RoleName, RoleSetting>
  for (const name of roleNames) {
    const setting = data.models?.[name]
    models[name] = {connection: setting?.connection ?? '', model: setting?.model ?? '', reasoningEffort: setting?.reasoningEffort ?? ''}
  }
  return {revision: data.revision, models}
}

function sameSelection(a: RoleDraft, b: RoleDraft) {
  return roleNames.every(name =>
    a.models[name].connection === b.models[name].connection &&
    a.models[name].model === b.models[name].model && a.models[name].reasoningEffort === b.models[name].reasoningEffort)
}

function validateRoleDraft(value: RoleDraft, connections: string[]) {
  const errors: Record<string, string> = {}
  for (const name of roleNames) {
    const setting = value.models[name]
    const title = roleMeta[name].label
    if (!setting.connection) errors[`${name}Connection`] = `Choose an approved connection for ${title}.`
    else if (!connections.includes(setting.connection)) errors[`${name}Connection`] = connections.length > 0 ? `Choose an approved connection for ${title} from the list.` : 'No approved connection with credentials is available.'
    if (!setting.model.trim()) errors[`${name}Model`] = `${title} is required.`
    else if (setting.model !== setting.model.trim()) errors[`${name}Model`] = `Remove leading or trailing spaces from the ${title} name.`
    if (!reasoningOptions.some(option => option.value === setting.reasoningEffort)) errors[`${name}Reasoning`] = `Choose a supported reasoning effort for ${title}.`
  }
  return errors
}

function ErrorNotice({error}: {error: Error | null}) {
  return error ? <p role="alert" className="notice">{error.message} Your unsaved work is unchanged; refresh and retry if needed.</p> : null
}

function scopeLabel(scope: string) {
  const roles: Record<string, string> = {
    'role.evidence': 'Analysis & review role',
    'role.writer': 'Writing role',
    'role.reviewer': 'Reviewer role',
    'role.verifier': 'Whole-session verifier',
    'role.correction': 'Dedicated correction role',
  }
  if (roles[scope]) return roles[scope]
  if (scope.startsWith('documents.')) {
    const [, kind, ...rest] = scope.split('.')
    const tail = rest.join(' ').replaceAll('[', ' [').replaceAll('_', ' ').trim()
    return tail ? `${label(kind ?? '')} · ${label(tail)}` : label(kind ?? '')
  }
  return label(scope.replaceAll('.', ' · '))
}

function displayValue(field: string, value?: string) {
  if (field === 'reasoning_effort') return value ? value : 'Provider default'
  if (value === undefined || value === '') return 'Not set'
  return value
}

const changeFieldLabels: Record<string, string> = {
  model: 'model',
  reasoning_effort: 'reasoning effort',
  connection: 'connection',
  max_tokens: 'max token limit',
  context_tokens: 'context token limit',
}

function changeText(change: ModelChange) {
  const field = changeFieldLabels[change.field] ?? label(change.field)
  if (change.action === 'added') return `${field} enabled`
  if (change.action === 'removed') return `${field} removed`
  return `${field} changes from ${displayValue(change.field, change.from)} to ${displayValue(change.field, change.to)}`
}

function ConversionChanges({changes}: {changes?: ModelChange[] | null}) {
  const real = (changes ?? []).filter(change => change.action !== 'retained')
  if (!real.length) return <p className="muted">No behavior changes. Conversion only updates the configuration format and future settings layout.</p>
  const grouped = new Map<string, ModelChange[]>()
  for (const change of real) grouped.set(change.scope, [...(grouped.get(change.scope) ?? []), change])
  return <ul className="conversion-changes">{Array.from(grouped, ([scope, items]) => {
    const stage = items.find(item => item.field === 'stage' && (item.action === 'added' || item.action === 'removed'))
    let text: string
    if (stage) {
      text = stage.action === 'removed' ? 'will be removed.' : 'will be enabled.'
      if (scope === 'role.correction' && stage.action === 'removed') text += ' GM-directed rewrites will use the Writing model instead.'
    } else {
      text = `${items.map(changeText).join('; ')}.`
    }
    return <li key={scope}><strong>{scopeLabel(scope)}</strong>: {text}</li>
  })}</ul>
}

export function ModelsEditor({csrf, stale, currentRevision, setDirty, workflowHref}: {csrf: string; stale: boolean; currentRevision: string; setDirty: (dirty: boolean) => void; workflowHref: string}) {
  const qc = useQueryClient()
  const query = useQuery({queryKey: ['models'], queryFn: () => request<Models>('/models')})
  const [draft, setDraft] = useState<RoleDraft | null>(null)
  const [preview, setPreview] = useState<MigrationPreview | null>(null)
  const [saved, setSaved] = useState('')
  const data = query.data
  const connections = data?.connections ?? []
  const format = data?.format
  const canonical = format === 'models'
  const server = data && canonical ? draftFromModels(data) : null
  const value = canonical ? draft ?? server : null
  const dirty = !!draft && !!server && !sameSelection(draft, server)
  const conflict = !!draft && (draft.revision !== data?.revision || (!!currentRevision && draft.revision !== currentRevision))
  const previewStale = !!preview && (!preview.revision || preview.revision !== data?.revision || (!!currentRevision && preview.revision !== currentRevision))
  const errors = value ? validateRoleDraft(value, connections) : {}
  const hasErrors = Object.keys(errors).length > 0
  const busy = query.isFetching

  useEffect(() => {setDirty(dirty)}, [dirty, setDirty])

  const refresh = () => {
    void Promise.all([qc.invalidateQueries({queryKey: ['models']}), qc.invalidateQueries({queryKey: ['snapshot']})])
  }
  const saveMutation = useMutation({
    mutationFn: (input: {draft: RoleDraft}) => request<ModelSaveResponse>('/models', json('PUT', csrf, {revision: input.draft.revision, models: input.draft.models})),
    onSuccess: (result, input) => {
      setSaved('Model settings saved. Changes apply to new sessions only.')
      setDraft(null)
      qc.setQueryData<Models>(['models'], old => old ? {...old, revision: result.revision, format: 'models', models: input.draft.models, connection: input.draft.models.writing.connection === input.draft.models.analysisReview.connection ? input.draft.models.writing.connection : undefined} : old)
      qc.setQueryData<Snapshot>(['snapshot'], old => old ? {...old, modelsRevision: result.revision} : old)
      refresh()
    },
    onError: refresh,
  })
  const previewToken = useRef(0)
  const previewMutation = useMutation({
    mutationFn: (input: {revision: string; token: number}) => request<MigrationPreview>('/models/preview', json('POST', csrf, {revision: input.revision})),
    onSuccess: (result, input) => {
      if (input.token !== previewToken.current) return
      setSaved(''); setPreview(result)
    },
  })
  const startPreview = (revision: string) => {
    const token = ++previewToken.current
    previewMutation.reset()
    previewMutation.mutate({revision, token})
  }
  const migrateMutation = useMutation({
    mutationFn: (revision: string) => request<ModelSaveResponse>('/models', json('PUT', csrf, {revision, confirm: true})),
    onSuccess: result => {
      setSaved('Model settings converted to the two-role format.')
      setPreview(null)
      qc.setQueryData<Snapshot>(['snapshot'], old => old ? {...old, modelsRevision: result.revision} : old)
      refresh()
    },
    onError: refresh,
  })
  const cancelPreview = () => {
    previewToken.current++
    setPreview(null); previewMutation.reset(); migrateMutation.reset()
  }

  const change = (mutate: (current: RoleDraft) => RoleDraft) => {
    if (!server) return
    const current = draft ?? server
    const next = mutate({...current, models: {...current.models}})
    setSaved('')
    saveMutation.reset()
    if (sameSelection(next, server) && next.revision === server.revision) setDraft(null)
    else setDraft(next)
  }
  const discard = () => {
    setDraft(null); setSaved(''); saveMutation.reset()
  }
  const reloadLatest = async () => {
    const result = await query.refetch()
    const latest = result.data
    if (latest) setDraft(previous => previous ? {...previous, revision: latest.revision} : previous)
    saveMutation.reset()
  }
  const save = () => {
    if (!value || !dirty || conflict || stale || hasErrors || query.isError || busy) return
    saveMutation.mutate({draft: value})
  }
  const connectionChanges = value && server ? roleNames.filter(name => value.models[name].connection !== server.models[name].connection) : []

  return <><header className="heading"><p className="eyebrow">Configuration</p><h1>Model settings</h1><p className="muted">Choose an approved connection, a model, and a reasoning effort for writing and for analysis &amp; review. Changes apply to new sessions only.</p></header>
    {!data ? <><ErrorNotice error={query.error}/>{query.isError ? <button type="button" onClick={() => void query.refetch()}>Retry</button> : <p role="status">Loading model configuration…</p>}</> : <>
      {canonical && value ? <div className="panel form model-settings">
        <div className="section-heading"><a className="text-button" href={workflowHref}>Technical details and effective routes in Processing →</a></div>
        <div className="tier-rows">{roleNames.map(name => {
            const meta = roleMeta[name]
            const setting = value.models[name]
            const connectionError = errors[`${name}Connection`]
            const modelError = errors[`${name}Model`]
            const reasoningError = errors[`${name}Reasoning`]
            return <fieldset key={name} className="tier-row">
              <legend>{meta.label}</legend>
              <div className="tier-fields">
                <label>{meta.label} connection
                  <select value={setting.connection} disabled={saveMutation.isPending || busy} aria-invalid={connectionError ? true : undefined} aria-describedby={connectionError ? `${name}-connection-error` : undefined} onChange={e => change(current => ({...current, models: {...current.models, [name]: {...current.models[name], connection: e.target.value}}}))}>
                    <option value="">Choose an approved connection</option>
                    {connections.map(connection => <option key={connection} value={connection}>{connection}</option>)}
                    {setting.connection && !connections.includes(setting.connection) && <option value={setting.connection}>{setting.connection} (current, not approved)</option>}
                  </select>
                </label>
                <label>{meta.label}
                  <input value={setting.model} disabled={saveMutation.isPending || busy} aria-invalid={modelError ? true : undefined} aria-describedby={modelError ? `${name}-model-error` : undefined} onChange={e => change(current => ({...current, models: {...current.models, [name]: {...current.models[name], model: e.target.value}}}))}/>
                </label>
                <label>{meta.label} reasoning effort
                  <select value={setting.reasoningEffort} disabled={saveMutation.isPending || busy} aria-invalid={reasoningError ? true : undefined} aria-describedby={reasoningError ? `${name}-reasoning-error` : undefined} onChange={e => change(current => ({...current, models: {...current.models, [name]: {...current.models[name], reasoningEffort: e.target.value as ReasoningEffort}}}))}>
                    {reasoningOptions.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
                    {!reasoningOptions.some(option => option.value === setting.reasoningEffort) && <option value={setting.reasoningEffort}>{setting.reasoningEffort} (unsupported)</option>}
                  </select>
                </label>
              </div>
              {connectionError && <p role="alert" className="field-error" id={`${name}-connection-error`}>{connectionError}</p>}
              {modelError && <p role="alert" className="field-error" id={`${name}-model-error`}>{modelError}</p>}
              {reasoningError && <p role="alert" className="field-error" id={`${name}-reasoning-error`}>{reasoningError}</p>}
            </fieldset>
          })}</div>
        <p role="status" className="muted">{dirty ? 'Unsaved changes' : 'No unsaved changes'}</p>
        {connectionChanges.length > 0 && <div className="notice" role="status"><div><strong>Connection change before saving.</strong> {connectionChanges.map(name => `${roleMeta[name].label}: ${server!.models[name].connection} → ${value.models[name].connection} affects ${roleMeta[name].stages}.`).join(' ')}</div></div>}
        {conflict && <div className="notice" role="alert"><div><p>Another model revision is current. Your local changes are preserved and saving is disabled until you load the latest revision.</p><button type="button" disabled={busy || saveMutation.isPending} onClick={() => void reloadLatest()}>Load latest revision, keep my changes</button></div></div>}
        {hasErrors && <p role="alert" className="notice">Correct the highlighted model settings values before saving. Nothing has been changed.</p>}
        {dirty && <div className="actions">
          <button type="button" className="primary" disabled={!dirty || conflict || stale || hasErrors || query.isError || busy || saveMutation.isPending} onClick={save}>{saveMutation.isPending ? 'Saving…' : 'Save changes'}</button>
          <button type="button" disabled={saveMutation.isPending} onClick={discard}>Discard</button>
        </div>}
        <ErrorNotice error={saveMutation.error}/>
        {saved && <p role="status" className="notice">{saved}</p>}
      </div> : <div className="panel form model-settings">
        <div className="section-heading"><a className="text-button" href={workflowHref}>Technical details and effective routes in Processing →</a></div>
        <div className="notice" role="status"><div><strong>Old model settings format.</strong> {format === 'legacy' ? 'This legacy file stays unchanged until you explicitly convert it.' : 'This three-tier file stays unchanged until you explicitly convert it.'} Review the conversion summary before choosing whether to convert it to the two-role format.</div></div>
        <dl className="tier-rows model-summary">
          {([['standard', roleMeta.writing.label], ['premium', roleMeta.analysisReview.label]] as const).map(([tier, title]) => {
            const setting = data.tiers?.[tier]
            return <div key={tier} className="tier-row">
              <dt>{title}</dt>
              <dd>
                <dl className="processing-facts">
                  <div><dt>Connection</dt><dd>{setting?.connection || 'Not set'}</dd></div>
                  <div><dt>Model</dt><dd>{setting?.model || 'Not set'}</dd></div>
                  <div><dt>Reasoning effort</dt><dd>{displayValue('reasoning_effort', setting?.reasoningEffort)}</dd></div>
                </dl>
              </dd>
            </div>
          })}
        </dl>
        <p className="muted">Saved role bases only; this summary does not list every effective route. Document overrides and file-only exceptions are shown in Processing.</p>
        <p role="status" className="muted">No unsaved changes</p>
        {!preview && <div className="actions">
          <button type="button" disabled={previewMutation.isPending || stale || query.isError} onClick={() => startPreview(data.revision)}>{previewMutation.isPending ? 'Reviewing…' : 'Review conversion'}</button>
          {previewMutation.isPending && <button type="button" onClick={cancelPreview}>Cancel</button>}
        </div>}
        <ErrorNotice error={previewMutation.error}/>
        {preview && <section className="diff model-review" aria-labelledby="model-review-title">
          <h2 id="model-review-title">Conversion summary</h2>
          {previewStale && <p role="alert" className="notice"><strong>Preview is stale.</strong> The model file changed after this preview. Conversion is disabled; cancel and reopen Review conversion for the latest revision.</p>}
          {!preview.convertible ? <p role="alert" className="notice"><strong>Conversion blocked.</strong> {preview.reason || 'This configuration cannot be converted safely.'} The existing file stays unchanged; edit it manually on the server to resolve this.</p> : <>
            <p className="muted">Only real behavior changes are listed. The existing file stays unchanged unless you explicitly confirm conversion.</p>
            <ConversionChanges changes={preview.changes}/>
            {preview.overrides && preview.overrides.length > 0 && <p className="muted">Some route exceptions stay file-only and are preserved for existing compatibility; current effective routes are shown in Processing.</p>}
            <div className="actions">
              <button type="button" className="primary" disabled={migrateMutation.isPending || stale || previewStale || !preview.revision || query.isError || busy} onClick={() => {if (preview.revision && !previewStale) migrateMutation.mutate(preview.revision)}}>{migrateMutation.isPending ? 'Converting…' : 'Convert model settings'}</button>
              <button type="button" disabled={migrateMutation.isPending} onClick={cancelPreview}>Cancel</button>
            </div>
          </>}
          {!preview.convertible && <div className="actions"><button type="button" onClick={cancelPreview}>Cancel</button></div>}
          <ErrorNotice error={migrateMutation.error}/>
        </section>}
        {saved && <p role="status" className="notice">{saved}</p>}
      </div>}
    </>}</>
}

const preferenceDefinitions = [
  {key: 'full', label: 'Full recap', hint: 'Durable chronicle from the verified ledger, organized into scenes by what changes; aim for 900–1100 body words.'},
  {key: 'snarky', label: 'Snarky', hint: 'Sustain an affectionate roast throughout, with choices and consequences delivering the jokes; never mock players or genuine suffering.'},
  {key: 'dramatic', label: 'Dramatic', hint: 'Build a previously-on opener with earned stakes, varied pace, character agency and observed detail; do not invent drama.'},
  {key: 'limerick', label: 'Limerick', hint: 'Five stanzas of five lines with AABBA rhyme and 3/3/2/2/3 spoken stresses, 150–165 body words, and a funny fifth line earned by the action.'},
  {key: 'cumulative', label: 'Campaign So Far', hint: 'Carry unresolved obligations forward in a dryly affectionate dwarven historian voice; update only from the accepted full recap, usually 100–175 body words.'},
  {key: 'teaser', label: 'Teaser', hint: 'Spoiler-free subtitle and hook from the accepted full recap only, usually 50–80 body words, with no session number or campaign prefix.'},
] as const

function inheritedSource(format: string) {
  return format === 'cumulative' ? 'Campaign So Far' : 'Variant (shared by Snarky, Dramatic and Limerick)'.replace('Snarky', 'Snarky')
}

type PreferenceDraft = {format: string; text: string; revision: string}

export function PreferencesEditor({csrf, stale, setDirty, modelsHref}: {csrf: string; stale: boolean; setDirty: (dirty: boolean) => void; modelsHref: string}) {
  const qc = useQueryClient()
  const preferencesKey = ['models', 'preferences']
  const query = useQuery({queryKey: preferencesKey, queryFn: () => request<WritingPreferences>('/models/preferences')})
  const [draft, setDraft] = useState<PreferenceDraft | null>(null)
  const [savedMessage, setSavedMessage] = useState('')
  const textArea = useRef<HTMLTextAreaElement>(null)
  const data = query.data
  const original = draft && data ? data.preferences[draft.format] ?? '' : ''
  const dirty = !!draft && draft.text !== original
  const conflict = !!draft && !!data && draft.revision !== data.revision
  const lengthError = draft && draft.text.trim().length > 4000 ? 'Writing preference must be 4000 characters or fewer.' : ''
  const readOnly = !data || !data.writable || data.format === 'legacy'

  useEffect(() => {setDirty(dirty)}, [dirty, setDirty])
  useEffect(() => {
    if (draft) textArea.current?.focus()
  }, [draft?.format])

  const mutation = useMutation({
    mutationFn: (input: {format: string; value: string | null; revision: string}) => request<WritingPreferences>('/models/preferences', json('PUT', csrf, {revision: input.revision, preferences: {[input.format]: input.value}})),
    onSuccess: (response, input) => {
      const definition = preferenceDefinitions.find(item => item.key === input.format)
      qc.setQueryData(preferencesKey, response)
      qc.setQueryData<Snapshot>(['snapshot'], old => old ? {...old, modelsRevision: response.revision} : old)
      setDraft(null)
      const resetNotice = response.inherited[input.format]
        ? `${definition?.label ?? input.format} reset; inherited ${inheritedSource(input.format)} preference still applies.`
        : `${definition?.label ?? input.format} reset to the built-in default.`
      const message = response.message ? response.message.replace(/^./, character => character.toUpperCase()) : input.value === null ? resetNotice : `${definition?.label ?? input.format} preference saved.`
      setSavedMessage(message)
      void Promise.all([qc.invalidateQueries({queryKey: ['models']}), qc.invalidateQueries({queryKey: ['snapshot']})])
    },
    onError: () => {void qc.invalidateQueries({queryKey: ['models']}); void qc.invalidateQueries({queryKey: ['snapshot']})},
  })
  const busy = !!draft && (query.isFetching || mutation.isPending)
  const canSave = !!draft && dirty && !lengthError && !!draft.text.trim() && !conflict && !stale && !query.isError && !busy

  const startEdit = (format: string) => {
    if (!data || readOnly) return
    if (draft && dirty && !window.confirm('Discard unsaved writing preference changes and edit another format?')) return
    setDraft({format, text: data.preferences[format] ?? '', revision: data.revision})
    setSavedMessage('')
    mutation.reset()
  }
  const cancelEdit = () => {
    if (dirty && !window.confirm('Discard the unsaved writing preference?')) return
    setDraft(null); mutation.reset()
  }
  const reloadLatest = async () => {
    const result = await query.refetch()
    const latest = result.data
    if (latest) setDraft(previous => previous ? {...previous, revision: latest.revision} : previous)
    mutation.reset()
  }

  return <section className="panel preferences" aria-labelledby="writing-preferences-title">
    <div className="section-heading"><div><p className="eyebrow">Writing</p><h2 id="writing-preferences-title">Writing preferences</h2></div>{data && <p className="eyebrow">Revision <code>{data.revision}</code></p>}</div>
    <p className="muted">These preferences apply to all campaigns and new sessions. Existing sessions keep the model revision they started with. Each preference supplements the built-in style and safety instructions.</p>
    {!data ? <><ErrorNotice error={query.error}/>{query.isError ? <button type="button" onClick={() => void query.refetch()}>Retry</button> : <p role="status">Loading writing preferences…</p>}</> : <>
      {readOnly && <div className="notice" role="alert"><div><p><strong>Writing preferences are read-only while model settings use the legacy format.</strong> Convert the model configuration in Models before editing these preferences.</p><a className="button" href={modelsHref}>Open Models to convert →</a></div></div>}
      {readOnly && query.error && <ErrorNotice error={query.error}/>}
      {savedMessage && <p role="status" className="notice">{savedMessage}</p>}
      <ul className="preference-list">{preferenceDefinitions.map(definition => {
        const own = data.preferences[definition.key] ?? ''
        const inherited = data.inherited[definition.key] ?? ''
        const editing = draft?.format === definition.key
        const status = own ? 'Custom preference' : inherited ? `Inherited from ${inheritedSource(definition.key)}` : 'Built-in default'
        const resetDisabled = !draft || conflict || stale || query.isError || busy || (!original && !dirty)
        return <li key={definition.key} className="preference-row">
          <div className="preference-summary">
            <div>
              <h3>{definition.label}</h3>
              <p className="status">{status}</p>
              {own && !editing && <p className="muted preference-current">Custom: {own}</p>}
              {!own && inherited && <p className="muted preference-current">Inherited: {inherited}</p>}
            </div>
            {!editing && !readOnly && <button type="button" disabled={stale || busy || mutation.isPending || query.isFetching} aria-label={`Edit ${definition.label} preference`} onClick={() => startEdit(definition.key)}>Edit <span aria-hidden="true">→</span></button>}
          </div>
          {editing && draft && <div className="preference-editor">
            <label>{definition.label} preference <span className="muted">(optional custom instruction)</span>
              <textarea ref={textArea} rows={4} value={draft.text} disabled={mutation.isPending} aria-invalid={lengthError ? true : undefined} aria-describedby={`pref-hint-${definition.key}${lengthError ? ' pref-error' : ''}`} onChange={e => {setDraft({...draft, text: e.target.value}); setSavedMessage(''); mutation.reset()}}/>
            </label>
            <p className="muted preference-hint" id={`pref-hint-${definition.key}`}><strong>Built-in style:</strong> {definition.hint} Your custom preference adds guidance; it does not replace the built-in style or safety rules.</p>
            {lengthError && <p role="alert" className="field-error" id="pref-error">{lengthError}</p>}
            {inherited
              ? <p className="muted"><strong>Effective default:</strong> Resetting removes your custom {definition.label} preference. The inherited {inheritedSource(definition.key)} preference still applies: “{inherited}”</p>
              : <p className="muted"><strong>Effective default:</strong> Resetting removes your custom {definition.label} preference and falls back to the built-in {definition.label} style.</p>}
            {conflict && <div className="notice" role="alert"><div><p>Another model revision is current. Your preference text is preserved; saving is disabled until you load the latest revision.</p><button type="button" disabled={busy} onClick={() => void reloadLatest()}>Load latest revision, keep my text</button></div></div>}
            {mutation.error && <p role="alert" className="notice">{mutation.error.message} Your preference text is unchanged; refresh and retry if needed.</p>}
            <div className="actions">
              <button type="button" className="primary" disabled={!canSave} onClick={() => mutation.mutate({format: definition.key, value: draft.text.trim(), revision: draft.revision})}>{mutation.isPending ? 'Saving…' : 'Save preference'}</button>
              <button type="button" disabled={resetDisabled} onClick={() => {
                const inheritedText = inherited ? ` The inherited ${inheritedSource(definition.key)} preference will still apply.` : ` The built-in ${definition.label} style will apply.`
                if (window.confirm(`Reset ${definition.label} to its effective default?${inheritedText}`)) mutation.mutate({format: definition.key, value: null, revision: draft.revision})
              }}>Reset to effective default</button>
              <button type="button" disabled={mutation.isPending} onClick={cancelEdit}>Cancel</button>
            </div>
          </div>}
        </li>
      })}</ul>
    </>}
  </section>
}
