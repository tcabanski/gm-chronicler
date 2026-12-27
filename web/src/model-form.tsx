import {useEffect, useRef, useState} from 'react'
import {useMutation, useQuery, useQueryClient} from '@tanstack/react-query'
import {json, label, request, type ConnectionTestResponse, type MigrationPreview, type ModelChange, type ModelOverride, type ModelSaveResponse, type Models, type ReasoningEffort, type Snapshot, type TierName, type TierSetting, type WritingPreferences} from './api'

const tierNames: TierName[] = ['premium', 'standard', 'economy']
const tierMeta: Record<TierName, {label: string; role: string}> = {
  premium: {label: 'Premium', role: 'Evidence, research and independent document reviewers.'},
  standard: {label: 'Standard', role: 'Verification, all writers and compression, including limerick candidates.'},
  economy: {label: 'Economy', role: 'GM-directed corrections and rewrites.'},
}
const reasoningOptions: {value: ReasoningEffort; label: string}[] = [
  {value: '', label: 'Provider default'},
  {value: 'low', label: 'Low'},
  {value: 'medium', label: 'Medium'},
  {value: 'high', label: 'High'},
]

type TierDraft = {revision: string; tiers: Record<TierName, TierSetting>}

function draftFromModels(data: Models): TierDraft {
  const tiers = {} as Record<TierName, TierSetting>
  for (const name of tierNames) {
    const setting = data.tiers?.[name]
    tiers[name] = {connection: setting?.connection ?? data.connection ?? '', model: setting?.model ?? '', reasoningEffort: setting?.reasoningEffort ?? ''}
  }
  return {revision: data.revision, tiers}
}

function sameSelection(a: TierDraft, b: TierDraft) {
  return tierNames.every(name =>
    a.tiers[name].connection === b.tiers[name].connection &&
    a.tiers[name].model === b.tiers[name].model && a.tiers[name].reasoningEffort === b.tiers[name].reasoningEffort)
}

function draftKey(draft: TierDraft) {
  return JSON.stringify({revision: draft.revision, tiers: tierNames.map(name => [name, draft.tiers[name].connection, draft.tiers[name].model, draft.tiers[name].reasoningEffort])})
}

function validateTierDraft(value: TierDraft, connections: string[]) {
  const errors: Record<string, string> = {}
  for (const name of tierNames) {
    const setting = value.tiers[name]
    const title = tierMeta[name].label
    if (!setting.connection) errors[`${name}Connection`] = `Choose an approved ${title} connection.`
    else if (!connections.includes(setting.connection)) errors[`${name}Connection`] = connections.length > 0 ? `Choose an approved ${title} connection from the list.` : 'No approved connection with credentials is available.'
    if (!setting.model.trim()) errors[`${name}Model`] = `${title} model is required.`
    else if (setting.model !== setting.model.trim()) errors[`${name}Model`] = `Remove leading or trailing spaces from the ${title} model name.`
    if (!reasoningOptions.some(option => option.value === setting.reasoningEffort)) errors[`${name}Reasoning`] = `Choose a supported ${title} reasoning effort.`
  }
  return errors
}

function ErrorNotice({error}: {error: Error | null}) {
  return error ? <p role="alert" className="notice">{error.message} Your unsaved work is unchanged; refresh and retry if needed.</p> : null
}

function scopeLabel(scope: string) {
  const roles: Record<string, string> = {
    'role.evidence': 'Evidence role',
    'role.writer': 'Writer role',
    'role.reviewer': 'Reviewer role',
    'role.verifier': 'Verifier role',
    'role.correction': 'Correction role',
    'optional_stage.verifier': 'Optional stage · verifier',
    'optional_stage.correction': 'Optional stage · correction',
    'tiers.premium': 'Premium tier',
    'tiers.standard': 'Standard tier',
    'tiers.economy': 'Economy tier',
  }
  if (roles[scope]) return roles[scope]
  if (scope.startsWith('documents.')) {
    const [, kind, ...rest] = scope.split('.')
    const tail = rest.join(' ').replaceAll('[', ' [').trim()
    return tail ? `${label(kind ?? '')} · ${label(tail)}` : label(kind ?? '')
  }
  return label(scope.replaceAll('.', ' · '))
}

function fieldLabel(field: string) {
  return label(field)
}

function displayValue(field: string, value?: string) {
  if (field === 'reasoning_effort') return value ? value : 'Provider default'
  if (value === undefined || value === '') return 'Not set'
  return value
}

function ChangeList({changes}: {changes?: ModelChange[] | null}) {
  if (!changes?.length) return <p className="muted">No model setting changes.</p>
  return <ul className="model-changes">{changes.map((change, index) => {
    const retained = change.action === 'retained'
    const retainedValue = change.from || change.to
    const before = retained && !retainedValue ? 'Configured value retained' : displayValue(change.field, change.from)
    const after = retained && !retainedValue ? 'Configured value retained' : displayValue(change.field, change.to)
    return <li key={`${change.scope}-${change.field}-${index}`} className="model-change">
      <p className="eyebrow">{scopeLabel(change.scope)}</p>
      <p><strong>{fieldLabel(change.field)}</strong> <span className="muted">· {label(change.action)}</span></p>
      <dl className="change-pair">
        <div><dt>Before</dt><dd>{before}</dd></div>
        <div><dt>After</dt><dd>{after}</dd></div>
      </dl>
    </li>
  })}</ul>
}

function OverrideList({overrides}: {overrides: ModelOverride[]}) {
  return <ul className="override-list">{overrides.map((override, index) => <li key={`${override.scope}-${override.tier}-${index}`}>
    <strong>{scopeLabel(override.scope)}</strong> <span className="muted">({label(override.tier)} tier) · {override.fields.map(fieldLabel).join(', ')}</span>
  </li>)}</ul>
}

export function ModelsEditor({csrf, stale, currentRevision, setDirty, onViewWorkflow}: {csrf: string; stale: boolean; currentRevision: string; setDirty: (dirty: boolean) => void; onViewWorkflow: () => void}) {
  const qc = useQueryClient()
  const query = useQuery({queryKey: ['models'], queryFn: () => request<Models>('/models')})
  const [draft, setDraft] = useState<TierDraft | null>(null)
  const [preview, setPreview] = useState<{key: string; data: MigrationPreview} | null>(null)
  const [saved, setSaved] = useState<ModelSaveResponse | null>(null)
  const data = query.data
  const connections = data?.connections ?? []
  const format = data?.format
  const server = data ? draftFromModels(data) : null
  const value = draft ?? server
  const dirty = !!draft && !!server && !sameSelection(draft, server)
  const conflict = !!draft && (draft.revision !== data?.revision || (!!currentRevision && draft.revision !== currentRevision))
  const errors = value ? validateTierDraft(value, connections) : {}
  const hasErrors = Object.keys(errors).length > 0

  useEffect(() => {setDirty(dirty)}, [dirty, setDirty])

  const previewMutation = useMutation({
    mutationFn: (input: {draft: TierDraft; key: string}) => request<MigrationPreview>('/models/preview', json('POST', csrf, {revision: input.draft.revision, tiers: input.draft.tiers})),
    onSuccess: (data, input) => {setSaved(null); setPreview({key: input.key, data})},
  })
  const saveMutation = useMutation({
    mutationFn: (input: {draft: TierDraft}) => request<ModelSaveResponse>('/models', json('PUT', csrf, {revision: input.draft.revision, confirm: true, tiers: input.draft.tiers})),
    onSuccess: (result, input) => {
      setSaved(result); setDraft(null); setPreview(null)
      const urls = tierNames.map(name => input.draft.tiers[name].connection)
      const shared = urls.every(url => url === urls[0]) ? urls[0] : undefined
      qc.setQueryData<Models>(['models'], old => old ? {...old, revision: result.revision, format: 'tiers', connection: shared, tiers: input.draft.tiers, overrides: result.overrides ?? old.overrides, conversion: undefined} : old)
      qc.setQueryData<Snapshot>(['snapshot'], old => old ? {...old, modelsRevision: result.revision} : old)
      void Promise.all([qc.invalidateQueries({queryKey: ['models']}), qc.invalidateQueries({queryKey: ['snapshot']})])
    },
    onError: () => {void qc.invalidateQueries({queryKey: ['models']}); void qc.invalidateQueries({queryKey: ['snapshot']})},
  })
  const testMutation = useMutation({
    mutationFn: (input: {revision: string; tiers: Record<TierName, TierSetting>}) =>
      request<ConnectionTestResponse>('/models/test-connection', json('POST', csrf, {revision: input.revision, confirm: false, tiers: input.tiers})),
  })

  const change = (mutate: (current: TierDraft) => TierDraft) => {
    if (!server) return
    const current = draft ?? server
    const next = mutate({...current, tiers: {...current.tiers}})
    setPreview(null); setSaved(null)
    previewMutation.reset(); saveMutation.reset(); testMutation.reset()
    if (sameSelection(next, server) && next.revision === server.revision) setDraft(null)
    else setDraft(next)
  }

  const discard = () => {
    setDraft(null); setPreview(null); setSaved(null)
    previewMutation.reset(); saveMutation.reset(); testMutation.reset()
  }

  const reloadLatest = async () => {
    const result = await query.refetch()
    const latest = result.data
    if (latest) setDraft(previous => previous ? {...previous, revision: latest.revision} : previous)
    setPreview(null); previewMutation.reset(); saveMutation.reset(); testMutation.reset()
  }

  const activePreview = preview && value && preview.key === draftKey(value) ? preview.data : null
  const initialLegacy = format === 'legacy' && !dirty ? data?.conversion ?? null : null
  const shownPreview = activePreview ?? initialLegacy
  const overrides = shownPreview?.overrides ?? data?.overrides ?? []
  const formValid = !!value && !hasErrors
  const busy = previewMutation.isPending || saveMutation.isPending || testMutation.isPending
  const canCompare = formValid && !conflict && !stale && !query.isError && !busy && (dirty || format === 'legacy')
  const canCheck = formValid && !conflict && !stale && !query.isError && !busy
  const canSave = !!shownPreview && shownPreview.convertible && formValid && !conflict && !stale && !query.isError && !busy && (format === 'legacy' ? true : dirty && !!activePreview)
  const staleComparison = !!preview && !!value && preview.key !== draftKey(value)

  const compare = () => {
    if (!value || !canCompare) return
    previewMutation.mutate({draft: value, key: draftKey(value)})
  }
  const checkConnection = () => {
    if (!value || !canCheck) return
    testMutation.mutate({revision: value.revision, tiers: value.tiers})
  }
  const confirmSave = () => {
    if (!value || !canSave) return
    const message = format === 'legacy' ? 'Save the proposed model configuration and convert this legacy file to three tiers?' : 'Save the proposed model configuration as a new revision?'
    if (window.confirm(message)) saveMutation.mutate({draft: value})
  }

  return <><header className="heading"><p className="eyebrow">Configuration</p><h1>Model settings</h1><p className="muted">Choose an approved connection, a model, and a reasoning effort for each tier. Changes apply to new sessions only after you compare and explicitly save a new revision.</p></header>
    {!data ? <><ErrorNotice error={query.error}/>{query.isError ? <button type="button" onClick={() => void query.refetch()}>Retry</button> : <p role="status">Loading model configuration…</p>}</> : value && <>
      <div className="panel form model-settings">
        <div className="section-heading"><div><p className="eyebrow">Revision <code>{value.revision}</code></p><h2>Model tiers</h2></div><button type="button" className="text-button" onClick={onViewWorkflow}>View processing workflow →</button></div>
        {format === 'legacy' && <div className="notice" role="status"><div><strong>Legacy model settings.</strong> This file will be converted to three tiers on its first save. The preview below shows the conversion even if you leave every value unchanged.</div></div>}
        {shownPreview && !shownPreview.convertible && <div className="notice" role="alert"><div><strong>Conversion blocked.</strong> {shownPreview.reason || 'This legacy configuration cannot be converted safely.'} The legacy file stays unchanged; update it manually on the server to resolve this.</div></div>}
        {overrides.length > 0 && <div className="notice" role="status"><div><strong>Advanced route overrides are preserved.</strong> These fields are set in the model file outside the tier controls and are not edited here; edit the server model file to change them.<OverrideList overrides={overrides}/></div></div>}
        <fieldset>
          <legend>Model tiers</legend>
          <p className="muted">Each tier selects its own approved connection. Credential references stay server-side and are never shown or edited here. Reasoning effort is provider-dependent; leave it at Provider default to use the provider's own default.</p>
          <div className="tier-rows">{tierNames.map(name => {
            const meta = tierMeta[name]
            const setting = value.tiers[name]
            const connectionError = errors[`${name}Connection`]
            const modelError = errors[`${name}Model`]
            const reasoningError = errors[`${name}Reasoning`]
            return <fieldset key={name} className="tier-row">
              <legend>{meta.label}</legend>
              <p className="muted tier-role">{meta.role}</p>
              <div className="tier-fields">
                <label>{meta.label} connection
                  <select value={setting.connection} disabled={busy} aria-invalid={connectionError ? true : undefined} aria-describedby={connectionError ? `${name}-connection-error` : undefined} onChange={e => change(current => ({...current, tiers: {...current.tiers, [name]: {...current.tiers[name], connection: e.target.value}}}))}>
                    <option value="">Choose an approved connection</option>
                    {connections.map(connection => <option key={connection} value={connection}>{connection}</option>)}
                    {setting.connection && !connections.includes(setting.connection) && <option value={setting.connection}>{setting.connection} (current, not approved)</option>}
                  </select>
                </label>
                <label>{meta.label} model
                  <input value={setting.model} disabled={busy} aria-invalid={modelError ? true : undefined} aria-describedby={modelError ? `${name}-model-error` : undefined} onChange={e => change(current => ({...current, tiers: {...current.tiers, [name]: {...current.tiers[name], model: e.target.value}}}))}/>
                </label>
                <label>{meta.label} reasoning effort
                  <select value={setting.reasoningEffort} disabled={busy} aria-invalid={reasoningError ? true : undefined} aria-describedby={reasoningError ? `${name}-reasoning-error` : undefined} onChange={e => change(current => ({...current, tiers: {...current.tiers, [name]: {...current.tiers[name], reasoningEffort: e.target.value as ReasoningEffort}}}))}>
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
        </fieldset>
        <p role="status" className="muted">{dirty ? 'Unsaved changes' : format === 'legacy' ? 'Legacy settings unchanged; saving converts to tiers.' : 'No unsaved changes'}</p>
        {conflict && <div className="notice" role="alert"><div><p>Another model revision is current. Your local changes are preserved and saving is disabled until you load the latest revision.</p><button type="button" disabled={busy || query.isFetching} onClick={() => void reloadLatest()}>Load latest revision, keep my changes</button></div></div>}
        {hasErrors && <p role="alert" className="notice">Correct the highlighted model settings values before comparing, checking, or saving. Nothing has been changed.</p>}
        {staleComparison && <p role="status" className="muted">Settings changed since the last comparison. Compare again before saving.</p>}
        <div className="actions">
          <button type="button" disabled={!canCompare} onClick={compare}>{previewMutation.isPending ? 'Comparing…' : 'Compare changes'}</button>
          <button type="button" disabled={!canCheck} aria-describedby="connection-check-note" onClick={checkConnection}>{testMutation.isPending ? 'Checking…' : 'Check connections'}</button>
          <button type="button" disabled={!draft || busy} onClick={() => {if (!dirty || window.confirm('Discard the unsaved model configuration changes?')) discard()}}>Discard changes</button>
        </div>
        <p className="muted" id="connection-check-note">Validation only: Check connections verifies each selected approved connection configuration and credential availability. It does not contact the provider, test reachability, or run inference.</p>
        <ErrorNotice error={previewMutation.error ?? saveMutation.error}/>
        {testMutation.error && <p role="alert" className="notice">{testMutation.error.message} No model file was changed.</p>}
        {testMutation.data && <p role="status" className="notice">Validation passed. {testMutation.data.message} This is a configuration check, not a reachability or inference test.</p>}
        {saved && <p role="status" className="notice">Model configuration saved.{saved.converted ? ' Legacy settings were converted to tiers.' : ''}</p>}
        {shownPreview && <section className="diff model-review" aria-labelledby="model-review-title">
          <h2 id="model-review-title">Review changes</h2>
          {shownPreview.required && <p className="muted">First-save conversion preview. {shownPreview.convertible ? 'Saving will write the tier-based configuration.' : 'The file will not be written.'}</p>}
          <ChangeList changes={shownPreview.changes}/>
          {shownPreview.overrides && shownPreview.overrides.length > 0 && <div className="notice" role="status"><div><strong>Preserved advanced overrides</strong><OverrideList overrides={shownPreview.overrides}/></div></div>}
          <div className="actions"><button type="button" className="primary" disabled={!canSave} onClick={confirmSave}>{saveMutation.isPending ? 'Saving…' : 'Confirm and save revision'}</button></div>
        </section>}
      </div>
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
  return format === 'cumulative' ? 'Campaign So Far' : 'Variant (shared by Snarky, Dramatic and Limerick)'
}

type PreferenceDraft = {format: string; text: string; revision: string}

export function PreferencesEditor({csrf, stale, setDirty, onOpenModels}: {csrf: string; stale: boolean; setDirty: (dirty: boolean) => void; onOpenModels: () => void}) {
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
    mutationFn: (input: {format: string; value: string | null; revision: string}) => request<WritingPreferences>('/models/preferences', json('PUT', csrf, {revision: input.revision, confirm: true, preferences: {[input.format]: input.value}})),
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
      {readOnly && <div className="notice" role="alert"><div><p><strong>Writing preferences are read-only while model settings use the legacy format.</strong> Preview and save the model conversion in Models before editing these preferences.</p><button type="button" onClick={onOpenModels}>Open Models to convert →</button></div></div>}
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
