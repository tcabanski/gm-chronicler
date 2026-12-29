import {useEffect, useRef, useState} from 'react'
import {useMutation, useQuery, useQueryClient} from '@tanstack/react-query'
import {json, request, type CreativeDrafting, type ModelSaveResponse, type Models, type ReasoningEffort, type RoleName, type RoleSetting, type Snapshot, type WritingPreferences} from './api'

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
const creativeReasoningOptions = reasoningOptions.map(option => option.value === '' ? {...option, label: 'Use writing default'} : option)

type CreativeDraftingDraft = {reasoningEffort: ReasoningEffort; temperature: string}
type ModelSelection = {models: Record<RoleName, RoleSetting>; creativeDrafting: CreativeDraftingDraft}
type RoleDraft = ModelSelection & {revision: string; base: ModelSelection}

function parseTemperature(value: string) {
  const trimmed = value.trim()
  if (!trimmed) return null
  if (!/^-?(?:\d+(?:\.\d*)?|\.\d+)$/.test(trimmed)) return undefined
  const parsed = Number(trimmed)
  if (!Number.isFinite(parsed) || parsed < 0 || parsed > 2) return undefined
  return parsed === 0 ? 0 : parsed
}

function sameTemperature(a: string, b: string) {
  const left = parseTemperature(a)
  const right = parseTemperature(b)
  return left !== undefined && right !== undefined ? left === right : a.trim() === b.trim()
}

function temperatureText(value?: number | null) {
  return value == null ? '' : String(value)
}

function normalizedCreativeDrafting(value: CreativeDraftingDraft): CreativeDrafting {
  const temperature = parseTemperature(value.temperature)
  return {reasoningEffort: value.reasoningEffort, temperature: temperature === undefined ? null : temperature}
}

function selectionFromModels(data: Models): ModelSelection {
  const models = {} as Record<RoleName, RoleSetting>
  for (const name of roleNames) {
    const setting = data.models?.[name]
    models[name] = {connection: setting?.connection ?? '', model: setting?.model ?? '', reasoningEffort: setting?.reasoningEffort ?? ''}
  }
  const creative = data.creativeDrafting
  return {
    models,
    creativeDrafting: {
      reasoningEffort: creative?.reasoningEffort ?? '',
      temperature: temperatureText(creative?.temperature),
    },
  }
}

function draftFromModels(data: Models): RoleDraft {
  const selection = selectionFromModels(data)
  return {revision: data.revision, ...selection, base: selection}
}

function sameSelection(a: ModelSelection, b: ModelSelection) {
  return roleNames.every(name =>
    a.models[name].connection === b.models[name].connection &&
    a.models[name].model === b.models[name].model && a.models[name].reasoningEffort === b.models[name].reasoningEffort) &&
    a.creativeDrafting.reasoningEffort === b.creativeDrafting.reasoningEffort &&
    sameTemperature(a.creativeDrafting.temperature, b.creativeDrafting.temperature)
}

function mergeLatestDraft(draft: RoleDraft, latest: RoleDraft) {
  const models = {} as Record<RoleName, RoleSetting>
  for (const name of roleNames) {
    const local = draft.models[name]
    const base = draft.base.models[name]
    const fresh = latest.models[name]
    models[name] = {
      connection: local.connection !== base.connection ? local.connection : fresh.connection,
      model: local.model !== base.model ? local.model : fresh.model,
      reasoningEffort: local.reasoningEffort !== base.reasoningEffort ? local.reasoningEffort : fresh.reasoningEffort,
    }
  }
  const localCreative = draft.creativeDrafting
  const baseCreative = draft.base.creativeDrafting
  const freshCreative = latest.creativeDrafting
  const merged: RoleDraft = {
    revision: latest.revision,
    models,
    creativeDrafting: {
      reasoningEffort: localCreative.reasoningEffort !== baseCreative.reasoningEffort ? localCreative.reasoningEffort : freshCreative.reasoningEffort,
      temperature: sameTemperature(localCreative.temperature, baseCreative.temperature) ? freshCreative.temperature : localCreative.temperature,
    },
    base: {models: latest.models, creativeDrafting: latest.creativeDrafting},
  }
  return sameSelection(merged, latest) ? null : merged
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
  if (!reasoningOptions.some(option => option.value === value.creativeDrafting.reasoningEffort)) errors.creativeThinking = 'Choose a supported draft thinking option.'
  if (parseTemperature(value.creativeDrafting.temperature) === undefined) errors.creativeTemperature = 'Draft temperature must be a number from 0 to 2, or blank for the provider default.'
  return errors
}

function ErrorNotice({error}: {error: Error | null}) {
  return error ? <p role="alert" className="notice">{error.message} Your unsaved work is unchanged; refresh and retry if needed.</p> : null
}

function displayReasoning(value?: string) {
  return value ? value : 'Provider default'
}

function displayCreativeReasoning(value?: string) {
  return value ? value : 'Use writing default'
}

function displayTemperature(value?: number | null) {
  return value == null ? 'Provider default' : String(value)
}

function hasCreativeDrafting(value?: CreativeDrafting) {
  return !!value && (!!value.reasoningEffort || value.temperature != null)
}

export function ModelsEditor({csrf, stale, currentRevision, setDirty, workflowHref}: {csrf: string; stale: boolean; currentRevision: string; setDirty: (dirty: boolean) => void; workflowHref: string}) {
  const qc = useQueryClient()
  const query = useQuery({queryKey: ['models'], queryFn: () => request<Models>('/models')})
  const [draft, setDraft] = useState<RoleDraft | null>(null)
  const [saved, setSaved] = useState('')
  const data = query.data
  const connections = data?.connections ?? []
  const canonical = data?.format === 'models'
  const server = data && canonical ? draftFromModels(data) : null
  const value = canonical ? draft ?? server : null
  const dirty = !!draft && !!server && !sameSelection(draft, server)
  const conflict = !!draft && (draft.revision !== data?.revision || (!!currentRevision && draft.revision !== currentRevision))
  const errors = value ? validateRoleDraft(value, connections) : {}
  const hasErrors = Object.keys(errors).length > 0
  const busy = query.isFetching

  useEffect(() => {setDirty(dirty)}, [dirty, setDirty])

  const refresh = () => {
    void Promise.all([qc.invalidateQueries({queryKey: ['models']}), qc.invalidateQueries({queryKey: ['snapshot']})])
  }
  const saveMutation = useMutation({
    mutationFn: (input: {draft: RoleDraft}) => request<ModelSaveResponse>('/models', json('PUT', csrf, {
      revision: input.draft.revision,
      models: input.draft.models,
      creativeDrafting: normalizedCreativeDrafting(input.draft.creativeDrafting),
    })),
    onSuccess: (result, input) => {
      setSaved('Model settings saved. Changes apply to new sessions only.')
      setDraft(null)
      const creativeDrafting = result.creativeDrafting ?? normalizedCreativeDrafting(input.draft.creativeDrafting)
      qc.setQueryData<Models>(['models'], old => old ? {...old, revision: result.revision, format: 'models', models: input.draft.models, creativeDrafting} : old)
      qc.setQueryData<Snapshot>(['snapshot'], old => old ? {...old, modelsRevision: result.revision} : old)
      refresh()
    },
    onError: refresh,
  })

  const change = (mutate: (current: RoleDraft) => RoleDraft) => {
    if (!server) return
    const current = draft ?? server
    const next = mutate({...current, models: {...current.models}, creativeDrafting: {...current.creativeDrafting}})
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
    if (latest) setDraft(previous => {
      if (!previous) return previous
      return latest.format === 'models' ? mergeLatestDraft(previous, draftFromModels(latest)) : null
    })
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
            const creativeThinkingError = errors.creativeThinking
            const creativeTemperatureError = errors.creativeTemperature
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
              {name === 'writing' && <div className="tier-row" role="group" aria-labelledby="creative-drafts-title" aria-describedby="creative-drafts-help">
                <p id="creative-drafts-title"><strong>Creative drafts</strong></p>
                <div className="tier-fields">
                  <p className="muted" id="creative-drafts-help">Applies to first drafts in new sessions. Targeted edits and reviews keep their existing settings.</p>
                  <span id="creative-temperature-hint" hidden>Optional. Leave blank for the provider default.</span>
                  <label>Draft thinking
                    <select value={value.creativeDrafting.reasoningEffort} disabled={saveMutation.isPending || busy} aria-invalid={creativeThinkingError ? true : undefined} aria-describedby={`creative-drafts-help${creativeThinkingError ? ' creative-thinking-error' : ''}`} onChange={e => change(current => ({...current, creativeDrafting: {...current.creativeDrafting, reasoningEffort: e.target.value as ReasoningEffort}}))}>
                      {creativeReasoningOptions.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
                      {!reasoningOptions.some(option => option.value === value.creativeDrafting.reasoningEffort) && <option value={value.creativeDrafting.reasoningEffort}>{value.creativeDrafting.reasoningEffort} (unsupported)</option>}
                    </select>
                  </label>
                  <label>Draft temperature
                    <input type="number" min={0} max={2} step="any" inputMode="decimal" placeholder="Provider default" value={value.creativeDrafting.temperature} disabled={saveMutation.isPending || busy} aria-invalid={creativeTemperatureError ? true : undefined} aria-describedby={`creative-drafts-help creative-temperature-hint${creativeTemperatureError ? ' creative-temperature-error' : ''}`} onChange={e => change(current => ({...current, creativeDrafting: {...current.creativeDrafting, temperature: e.target.value}}))}/>
                  </label>
                </div>
                {creativeThinkingError && <p role="alert" className="field-error" id="creative-thinking-error">{creativeThinkingError}</p>}
                {creativeTemperatureError && <p role="alert" className="field-error" id="creative-temperature-error">{creativeTemperatureError}</p>}
              </div>}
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
        <div className="notice" role="status"><div><strong>Old model settings format.</strong> Update models.toml on the server to edit these settings.</div></div>
        <dl className="tier-rows model-summary">
          {roleNames.map(name => {
            const setting = data.models?.[name]
            return <div key={name} className="tier-row">
              <dt>{roleMeta[name].label}</dt>
              <dd>
                <dl className="processing-facts">
                  <div><dt>Connection</dt><dd>{setting?.connection || 'Not set'}</dd></div>
                  <div><dt>Model</dt><dd>{setting?.model || 'Not set'}</dd></div>
                  <div><dt>Reasoning effort</dt><dd>{displayReasoning(setting?.reasoningEffort)}</dd></div>
                  {name === 'writing' && hasCreativeDrafting(data.creativeDrafting) && <>
                    <div><dt>Draft thinking</dt><dd>{displayCreativeReasoning(data.creativeDrafting?.reasoningEffort)}</dd></div>
                    <div><dt>Draft temperature</dt><dd>{displayTemperature(data.creativeDrafting?.temperature)}</dd></div>
                  </>}
                </dl>
              </dd>
            </div>
          })}
        </dl>
        <p role="status" className="muted">No unsaved changes</p>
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

function preferenceMap(value: unknown) {
  if (value == null) return {}
  if (typeof value !== 'object' || Array.isArray(value)) throw new Error('Writing preferences response is invalid.')
  const out: Record<string, string> = {}
  for (const [key, item] of Object.entries(value)) {
    if (typeof item !== 'string') throw new Error('Writing preferences response is invalid.')
    out[key] = item
  }
  return out
}

function parsePreferences(value: unknown): WritingPreferences {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('Writing preferences response is invalid.')
  const data = value as Partial<WritingPreferences>
  if (typeof data.revision !== 'string' || !data.revision) throw new Error('Writing preferences revision is unavailable.')
  if (typeof data.writable !== 'boolean') throw new Error('Writing preferences permissions are unavailable.')
  return {
    revision: data.revision,
    format: typeof data.format === 'string' ? data.format as WritingPreferences['format'] : 'legacy',
    writable: data.writable,
    preferences: preferenceMap(data.preferences),
    inherited: preferenceMap(data.inherited),
    message: typeof data.message === 'string' ? data.message : undefined,
  }
}

export function PreferencesEditor({csrf, stale, setDirty}: {csrf: string; stale: boolean; setDirty: (dirty: boolean) => void}) {
  const qc = useQueryClient()
  const preferencesKey = ['models', 'preferences']
  const query = useQuery({queryKey: preferencesKey, queryFn: async () => parsePreferences(await request<unknown>('/models/preferences'))})
  const [draft, setDraft] = useState<PreferenceDraft | null>(null)
  const [savedMessage, setSavedMessage] = useState('')
  const textArea = useRef<HTMLTextAreaElement>(null)
  const data = query.data
  const original = draft && data ? data.preferences[draft.format] ?? '' : ''
  const dirty = !!draft && draft.text !== original
  const conflict = !!draft && !!data && draft.revision !== data.revision
  const lengthError = draft && draft.text.trim().length > 4000 ? 'Writing preference must be 4000 characters or fewer.' : ''
  const readOnly = !data || !data.writable || data.format !== 'models'

  useEffect(() => {setDirty(dirty)}, [dirty, setDirty])
  useEffect(() => {
    if (draft) textArea.current?.focus()
  }, [draft?.format])

  const mutation = useMutation({
    mutationFn: async (input: {format: string; value: string | null; revision: string}) => parsePreferences(await request<unknown>('/models/preferences', json('PUT', csrf, {revision: input.revision, preferences: {[input.format]: input.value}}))),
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
      {readOnly && <div className="notice" role="alert"><div><p><strong>Writing preferences are read-only.</strong> Update models.toml on the server to edit these settings.</p></div></div>}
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
