import {parseTOML, getStaticTOMLValue, type AST} from 'toml-eslint-parser'

type Kind = 'string' | 'integer' | 'endpoints' | 'prompt' | 'policy'
const policies = ['hold', 'accept_minor', 'accept_eligible', 'accept_with_warnings']
const steps = ['evidence', 'writer', 'reviewer']
const documents = ['full', 'variant', 'cumulative', 'teaser', 'limerick', 'snarky', 'dramatic']
const keys = (key: AST.TOMLKey) => key.keys.map(k => k.type === 'TOMLBare' ? k.name : k.value)
const same = (a: unknown[], b: unknown[]) => a.length === b.length && a.every((k,i) => k === b[i])
const quote = (s: string) => JSON.stringify(s).replaceAll('\x7f', '\\u007f')

export function modelForm(text: string) {
  try {return parseTOML(text, {tomlVersion:'1.0'})} catch {return null}
}

// Edit only the chosen source range, not a serialization of the whole configuration.
// ponytail: conventional tables are guided; unusual dotted/inline definitions stay in advanced TOML.
function field(ast: AST.TOMLProgram, text: string, path: string[], key: string, kind: Kind) {
  const root = ast.body[0]
  const table = root.body.find((n): n is AST.TOMLTable => n.type === 'TOMLTable' && n.kind === 'standard' && same(n.resolvedKey,path))
  const entries = path.length ? table?.body ?? [] : root.body
  const entry = entries.find((n): n is AST.TOMLKeyValue => n.type === 'TOMLKeyValue' && same(keys(n.key),[key]))
  const current = entry && getStaticTOMLValue(entry.value)
  const supported = !entry || (kind === 'integer' ? entry.value.type === 'TOMLValue' && entry.value.kind === 'integer' && Number.isSafeInteger(current) : kind === 'endpoints' ? Array.isArray(current) && current.every(v => typeof v === 'string' && !v.includes('\n')) : typeof current === 'string')
  const value = !entry || !supported ? '' : Array.isArray(current) ? current.join('\n') : String(current)
  function replace(raw: string) {
    const encoded = kind === 'integer' ? raw : kind === 'endpoints' ? `[${raw === '' ? '' : raw.split('\n').map(quote).join(', ')}]` : quote(raw)
    if (entry) {
      const remove = raw === '' && kind !== 'endpoints'
      const [start,end] = remove ? entry.range : entry.value.range
      return text.slice(0,start) + (remove ? '' : encoded) + text.slice(end)
    }
    if (raw === '' && kind !== 'endpoints') return text
    const line = `${key} = ${encoded}\n`
    if (path.length && !table) return `${text}${text.endsWith('\n') || !text ? '' : '\n'}\n[${path.join('.')}]\n${line}`
    const start = table ? text.indexOf('\n',table.key.range[1]) : 0
    return start < 0 ? `${text}\n${line}` : text.slice(0,table ? start+1 : 0) + line + text.slice(table ? start+1 : 0)
  }
  const available = supported && (kind !== 'policy' || value === '' || policies.includes(value)) && (!!entry || !!modelForm(replace(kind === 'integer' ? '0' : 'example')))
  return {value, available, replace}
}

export function ModelForm({ast, text, onChange, invalid, setInvalid, disabled}: {ast: AST.TOMLProgram; text: string; onChange: (text:string)=>void; invalid: Record<string,string>; setInvalid: (invalid:Record<string,string>)=>void; disabled:boolean}) {
  function input(path: string[], key: string, name: string, kind: Kind = 'string', placeholder = '') {
    const id = [...path,key].join('.')
    const f = field(ast,text,path,key,kind)
    const bad = Object.hasOwn(invalid,id)
    const change = (raw: string) => {
      const next = {...invalid}
      if (kind === 'integer' && raw !== '' && (!/^\d+$/.test(raw) || !Number.isSafeInteger(Number(raw)))) {setInvalid({...next,[id]:raw}); return}
      const proposed = f.replace(kind === 'integer' && raw !== '' ? String(Number(raw)) : raw)
      if (!modelForm(proposed)) {setInvalid({...next,[id]:raw}); return}
      delete next[id]; setInvalid(next)
      if (raw !== f.value) onChange(proposed)
    }
    const props = {value:invalid[id] ?? f.value, disabled:disabled || !f.available, placeholder, spellCheck:false, 'aria-invalid':bad || undefined, 'aria-describedby':bad ? `${id}-error` : undefined, onChange:(e:React.ChangeEvent<HTMLInputElement|HTMLTextAreaElement|HTMLSelectElement>)=>change(e.target.value)}
    return <label key={id}>{name}{kind === 'policy' ? <select {...props}><option value="">Inherit</option>{policies.map(policy => <option key={policy} value={policy}>{policy.replaceAll('_',' ')}</option>)}{!f.available && f.value && !policies.includes(f.value) && <option value={f.value}>{f.value}</option>}</select> : kind === 'prompt' || kind === 'endpoints' ? <textarea {...props} rows={kind === 'prompt' ? 6 : 3}/> : <input {...props} inputMode={kind === 'integer' ? 'numeric' : undefined}/>}{!f.available && <span className="muted">Edit this value in advanced TOML.</span>}{bad && <span id={`${id}-error`} className="field-error">{kind === 'integer' ? 'Enter a non-negative whole number or leave blank.' : 'This value cannot be represented in TOML.'}</span>}</label>
  }
  function route(path:string[], title:string) {
    return <fieldset key={path.join('.')} className="model-step"><legend>{title}</legend>
      {input(path,'endpoint','Endpoint URL','string','Exact HTTPS chat/completions URL')}
      {input(path,'model','Model name')}
      <div className="form-grid">{input(path,'max_tokens','Max output tokens','integer','Default')}{input(path,'reasoning_effort','Reasoning effort','string','Provider default')}</div>
      {input(path,'prompt','Additional prompt','prompt','Built-in prompt only')}
    </fieldset>
  }
  const wholeMode = ast.body[0].body.some(n => n.type === 'TOMLTable' ? n.resolvedKey[0] === 'verifier' : n.type === 'TOMLKeyValue' && keys(n.key)[0] === 'verifier')
  const overrides = documents.flatMap(d => steps.filter(s => ast.body[0].body.some(n => n.type === 'TOMLTable' && same(n.resolvedKey,['documents',d,s]))).map(s => route(['documents',d,s],`${d} · ${s}`)))
  return <div className="model-fields">
    <fieldset><legend>Connection & limits</legend><div className="model-connection">{input([],'allowed_endpoints','Allowed endpoints (one per line)','endpoints')}
      <div className="form-grid">{input([],'timeout_seconds','Timeout (seconds)','integer')}{input([],'max_response_bytes','Max response bytes','integer')}{input([],'max_rewrites','Default max rewrites','integer')}</div></div>
      <p className="muted">Use install-allowlisted HTTPS chat/completions URLs without query strings, credentials or redirects. Existing credential file/environment references are kept; never enter API tokens here or in TOML.</p>
    </fieldset>
    <fieldset><legend>Processing steps</legend><p className="muted">Additional prompts supplement the built-in prompts, including their safety instructions. Reasoning effort is provider-dependent; leave unset for the provider default.</p><div className="model-steps">{route(['evidence'],'1 / Evidence extraction')}{route(['writer'],'2 / Draft writing')}{route(['reviewer'],'3 / Independent review')}</div></fieldset>
    <fieldset><legend>Whole-session analysis (optional)</legend><p className="muted">{wholeMode ? 'Whole-session mode selected because a verifier route is configured. Remove the verifier table in Advanced TOML to return to legacy evidence mode.' : 'Legacy evidence mode selected. Configure a verifier to enable whole-session analysis.'} The planner route is optional.</p>
      {input([],'whole_input_bytes','Whole-session input limit (bytes)','integer','Default')}
      <p className="muted">Configure credential references for new routes in Advanced TOML. To disable an optional route, remove its entire table (or equivalent keys) there.</p><div className="model-steps">{route(['verifier'],'Evidence verifier (optional)')}{route(['planner'],'Planner (optional)')}</div>
    </fieldset>
    <fieldset><legend>Document rewrite limits</legend><p className="muted">By default, review up to 3 drafts: the initial draft plus 2 targeted edits. Explicit rewrite caps and the hold policy still apply. Accept with warnings can accept remaining review issues after the allowed edits; hard safety and format checks still apply, and session approval is separate. Leave blank to inherit the configured default. Variant types inherit variant settings unless overridden. Per-round escalation routes can be set in Advanced TOML.</p><div className="rewrite-grid">{documents.map(d=><fieldset key={d}><legend>{d[0].toUpperCase()+d.slice(1)}</legend>{input(['documents',d],'max_rewrites',`${d[0].toUpperCase()+d.slice(1)} max rewrites`,'integer','Inherit')}{input(['documents',d],'acceptance_policy','Acceptance policy','policy')}{input(['documents',d],'prompt','Document prompt','prompt','Inherit')}</fieldset>)}</div></fieldset>
    {!!overrides.length && <fieldset><legend>Existing document route overrides</legend><div className="model-steps">{overrides}</div></fieldset>}
  </div>
}
