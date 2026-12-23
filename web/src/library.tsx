// SPDX-License-Identifier: GPL-3.0-or-later
import {useEffect, useRef, useState, type FormEvent} from 'react'
import {useMutation, useQuery, useQueryClient} from '@tanstack/react-query'
import {json, label, request} from './api'
import {useCampaigns} from './campaigns'

type Source = {id:string; name:string; revision:number; role:string; scope:string; description:string; number:number; relation?:string; target?:string; parts:number; path:string; restricted?:string; retired?:boolean; superseded?:boolean; shareable:boolean; immutable?:boolean}
type Hit = {id:string; name:string; revision:number; locator:string; heading:string; text:string; page:number}
type Library = {sources:Source[]|null; hits:Hit[]|null; gaps:number[]|null; conflicts:string[]|null; duplicates:number}
type Item = {path:string; name:string; description:string; role:string; number:number}
type CampaignOption = {id:string; name:string}
const roles = 'adventure guide setting supplement adaptation ruling homebrew character hooks rules handout map method planning history transcript correction reference'.split(' ')
const scopes = ['current','previous','future','reference','disabled']
const relations = ['modifies','supplements','supersedes','converts','continues','references']
const played = (role:string) => role==='history' || role==='transcript'
const sourceTitle = (s:Pick<Source,'name'|'number'>) => `${s.name}${s.number>0 ? ` · Session ${s.number}` : ''}`
const headings = (value = '') => value.split(/\r\n|\r|\n/).map(s=>s.trim()).filter(Boolean)
function fileSizeError(file?:File) {
  if(!file) return ''
  const pdf = /\.pdf$/i.test(file.name)
  const limit = pdf ? 512 : 64
  return file.size>limit*1024*1024 ? `${pdf?'PDF':'Non-PDF file'} exceeds the ${limit} MiB limit. Choose a smaller file.` : ''
}
const shareable = (s:Source) => s.shareable && !s.retired && !s.superseded && !s.immutable
const url = (campaign:string, q = '') => `/library?${new URLSearchParams({campaign,...(q ? {q} : {})})}`
const fileUrl = (campaign:string, source:Pick<Source,'id'|'revision'>, page?:number) => `/api/library/file?${new URLSearchParams({campaign,id:source.id,revision:String(source.revision),...(page ? {page:String(page)} : {})})}`
const options = (values:string[]) => values.map(v=><option key={v} value={v}>{label(v)}</option>)
function Failure({error}: {error:Error|null}) {return error && <p className="notice" role="alert">{error.message}</p>}

type Editor = {mode:'upload'|'correction'|'import'} | {mode:'edit'|'replace'|'share'; source:Source}

export function SourceLibrary({csrf, stale, setDirty, setNavigationBusy}: {csrf:string; stale:boolean; setDirty:(dirty:boolean)=>void; setNavigationBusy:(busy:boolean)=>void}) {
  const campaigns = useCampaigns()
  const available = [...new Map([...(campaigns.data?.local ?? []),...(campaigns.data?.scheduler === 'connected' ? campaigns.data.linked ?? [] : [])].map(c=>[c.id,c])).values()]
  const [campaign,setCampaign] = useState('')
  const [dirty,markDirty] = useState(false)
  const [busy,setBusy] = useState(false)
  useEffect(()=>setDirty(dirty || busy),[dirty,busy,setDirty])
  useEffect(()=>setNavigationBusy(busy),[busy,setNavigationBusy])
  const missing = !!campaign && !available.some(c=>c.id===campaign)
  return <><header className="heading"><p className="eyebrow">GM only / Campaign research</p><h1>Source library</h1><p>Manage the material used to research sessions. Ranked research excerpts go only to the configured factual verifier after analyst search. Permitted controls and bounded history may also reach editorial models. Raw sources and private research are GM-only in this app; configured providers can process their inputs. Do not use this library as a player handout share.</p></header>
    <div className="library-toolbar"><label>Campaign<select aria-label="Campaign" value={campaign} disabled={busy || campaigns.isPending || campaigns.isError} onChange={e=>{if(!dirty || window.confirm('Discard your unsaved library changes and switch campaign?')) {markDirty(false);setCampaign(e.target.value)}}}><option value="">Choose a campaign</option>{missing && <option value={campaign}>Unavailable campaign</option>}{available.map(c=><option key={c.id} value={c.id}>{c.name}</option>)}</select></label><button disabled={busy || campaigns.isFetching} onClick={()=>void campaigns.refetch()}>Refresh campaigns</button></div>
    {campaigns.isPending && <p role="status">Loading campaigns…</p>}<Failure error={campaigns.error}/>
    {missing && <p role="alert" className="notice">This campaign is no longer available. Unsaved changes are kept; refresh campaigns or choose another campaign.</p>}
    {!campaign && !campaigns.isPending && !campaigns.isError && <p className="empty muted">{available.length ? 'Choose a campaign to view its sources.' : 'No campaigns available. Create or connect a campaign in Campaigns first.'}</p>}
    {campaign && <CampaignLibrary key={campaign} campaign={campaign} campaigns={available} csrf={csrf} stale={stale || missing || campaigns.isError} inaccessible={missing || campaigns.isError} markDirty={markDirty} setBusy={setBusy}/>}
  </>
}

function CampaignLibrary({campaign,campaigns,csrf,stale,inaccessible,markDirty,setBusy}: {campaign:string;campaigns:CampaignOption[];csrf:string;stale:boolean;inaccessible:boolean;markDirty:(v:boolean)=>void;setBusy:(v:boolean)=>void}) {
  const qc = useQueryClient()
  const catalog = useQuery({queryKey:['library',campaign],queryFn:({signal})=>request<Library>(url(campaign),{signal}),enabled:!inaccessible})
  const [search,setSearch] = useState('')
  const [q,setQ] = useState('')
  const [titleFilter,setTitleFilter] = useState('')
  const [roleFilter,setRoleFilter] = useState('')
  const [sessionFilter,setSessionFilter] = useState('')
  const results = useQuery({queryKey:['library',campaign,q],queryFn:({signal})=>request<Library>(url(campaign,q),{signal}),enabled:!!q && !inaccessible && !catalog.isError})
  const [editor,setEditor] = useState<Editor|null>(null)
  const [preview,setPreview] = useState<{source:Pick<Source,'id'|'name'|'revision'>;page:number}|null>(null)
  const [saved,setSaved] = useState('')
  const editorHeading = useRef<HTMLHeadingElement>(null)
  const previewHeading = useRef<HTMLHeadingElement>(null)
  const editorReturn = useRef<HTMLElement|null>(null)
  const previewReturn = useRef<HTMLElement|null>(null)
  const restoreFocus = (element:HTMLElement|null,fallback:string) => requestAnimationFrame(()=>{
    if(element?.isConnected && !element.matches(':disabled')) element.focus()
    else document.getElementById(fallback)?.focus()
  })
  const sources = catalog.data?.sources ?? []
  const filtered = sources.filter(s=>s.name.toLowerCase().includes(titleFilter.trim().toLowerCase()) && (!roleFilter || s.role===roleFilter) && (!sessionFilter || s.number===Number(sessionFilter)))
  const citationTitle = (hit:Hit) => sourceTitle({...hit,number:sources.find(s=>s.id===hit.id)?.number ?? 0})
  const relatedTitle = (id?:string) => {const related=sources.find(s=>s.id===id);return related ? sourceTitle(related) : id ?? ''}
  const hidden = inaccessible || catalog.isError
  const blocked = stale || !catalog.isSuccess || catalog.isFetching
  const mutation = useMutation({mutationFn:async ({path,init}:{path:string;init:RequestInit})=>{const result = await request<{ok?:boolean;error?:string}>(path,init);if(!result?.ok) throw new Error(result?.error || 'The write was not confirmed. Refresh the library before retrying.')},onSuccess:async ()=>{
    setSaved('Library updated.');setEditor(null);markDirty(false);setPreview(null)
    await Promise.all([qc.invalidateQueries({queryKey:['library']}),qc.invalidateQueries({queryKey:['library-import',campaign]})])
    restoreFocus(editorReturn.current,'library-actions')
  }})
  useEffect(()=>setBusy(mutation.isPending),[mutation.isPending,setBusy])
  function open(next:Editor) {
    if(editor && !window.confirm('Discard your unsaved library changes?')) return
    editorReturn.current = document.activeElement as HTMLElement
    mutation.reset();setSaved('');setEditor(next);markDirty(true);requestAnimationFrame(()=>editorHeading.current?.focus())
  }
  function close() {if(window.confirm('Discard unsaved library changes?')) {setEditor(null);markDirty(false);mutation.reset();restoreFocus(editorReturn.current,'library-actions')}}
  function showPreview(source:Pick<Source,'id'|'name'|'revision'>,page=1) {previewReturn.current = document.activeElement as HTMLElement;setPreview({source,page});requestAnimationFrame(()=>previewHeading.current?.focus())}
  const original = editor && 'source' in editor ? editor.source : null
  const changed = !!original && JSON.stringify(sources.find(s=>s.id===original.id))!==JSON.stringify(original)
  const send = (path:string,init:RequestInit) => mutation.mutate({path,init})
  return <div className="library">
    <div className="actions" id="library-actions" tabIndex={-1}><button className="primary" disabled={blocked || mutation.isPending} onClick={()=>open({mode:'upload'})}>Upload source</button><button disabled={blocked || mutation.isPending} onClick={()=>open({mode:'correction'})}>Add GM correction</button><button disabled={blocked || mutation.isPending} onClick={()=>open({mode:'import'})}>Discover vault sources</button><button disabled={catalog.isFetching || inaccessible || mutation.isPending} onClick={()=>void qc.invalidateQueries({queryKey:['library',campaign]})}>Refresh library</button></div>
    {catalog.isPending && !inaccessible && <p role="status">Loading sources…</p>}
    <Failure error={catalog.error}/>{saved && <p role="status">{saved}</p>}
    {editor && <section className="panel library-editor" aria-labelledby="library-editor-title"><h2 tabIndex={-1} ref={editorHeading} id="library-editor-title">{editor.mode==='upload'?'Upload source':editor.mode==='correction'?'Add GM correction':editor.mode==='import'?'Import from vault':editor.mode==='edit'?'Edit classification':editor.mode==='replace'?'Replace file':'Share book'}</h2>
      {original && <p className="muted">{sourceTitle(original)} · Revision {original.revision}</p>}
      {changed && !hidden && <p role="alert" className="notice">This assignment changed or was removed. Your edits are kept. Copy any changes you need, then discard and reopen the current assignment.</p>}
      {(blocked || hidden) && <p role="status" className="muted">Saving is unavailable until current library information is available.</p>}
      <EditorForm key={JSON.stringify(editor)} editor={editor} campaign={campaign} campaigns={campaigns} sources={sources} csrf={csrf} blocked={blocked || changed || hidden} busy={mutation.isPending} send={send} close={close}/>
      {mutation.isPending && <p role="status">Saving library changes…</p>}
      <Failure error={mutation.error}/>
    </section>}
    {!hidden && catalog.data && <>
      <section className="library-health" aria-label="Library status"><h2>Library status</h2><p>{catalog.data.gaps?.length ? `Missing history sessions: ${catalog.data.gaps.join(', ')}` : 'No numbered history gaps reported.'}</p><p>Duplicate played-session assignments: {catalog.data.duplicates ?? 0}</p>{catalog.data.conflicts?.length ? <><p><strong>Source conflicts</strong></p><ul>{catalog.data.conflicts.map((c,i)=><li key={i}>{c}</li>)}</ul></> : <p className="muted">No source conflicts reported.</p>}</section>
      <section aria-labelledby="library-search-title"><h2 id="library-search-title" tabIndex={-1}>Search citations</h2><form className="library-toolbar" onSubmit={e=>{e.preventDefault();if(q===search.trim()) void results.refetch();else setQ(search.trim())}}><label>Search words<input type="search" value={search} onChange={e=>setSearch(e.target.value)}/></label><button disabled={!search.trim() || results.isFetching}>Search</button>{q && <button type="button" onClick={()=>{setSearch('');setQ('')}}>Clear search</button>}</form>
        {q && <><p role="status">{results.isFetching ? `Searching for “${q}”…` : results.isError ? 'Search unavailable.' : `${results.data?.hits?.length ?? 0} ${results.data?.hits?.length===1?'citation':'citations'} for “${q}”`}</p><Failure error={results.error}/>{!results.isError && <ul className="library-list">{(results.data?.hits ?? []).map((hit,i)=><li key={i}><h3>{citationTitle(hit)} · revision {hit.revision}</h3><p className="muted">{[hit.locator,hit.heading,hit.page ? `Page ${hit.page}`:''].filter(Boolean).join(' · ')}</p><p className="library-excerpt">{hit.text}</p><div className="actions">{hit.page>0 && <button onClick={()=>showPreview({...hit,name:citationTitle(hit)},hit.page)} aria-label={`Preview page ${hit.page}: ${citationTitle(hit)}`}>Preview page {hit.page}</button>}<a className="button" href={fileUrl(campaign,hit)} aria-label={`Download original: ${citationTitle(hit)}`} download>Download original</a></div></li>)}</ul>}</>}
      </section>
      {preview && <section className="panel" aria-labelledby="library-preview-title"><h2 id="library-preview-title" tabIndex={-1} ref={previewHeading}>Page preview</h2><p>{preview.source.name}</p><PagePreview key={`${preview.source.id}:${preview.source.revision}:${preview.page}`} campaign={campaign} source={preview.source} initialPage={preview.page}/><button onClick={()=>{setPreview(null);restoreFocus(previewReturn.current,'library-search-title')}}>Close preview</button></section>}
      <section aria-labelledby="library-sources-title"><div className="section-heading"><h2 id="library-sources-title" tabIndex={-1}>Assigned sources</h2><span className="muted" role="status">{filtered.length===sources.length ? `${sources.length} ${sources.length===1?'source':'sources'}` : `${filtered.length} of ${sources.length} sources`}</span></div>
        {!!sources.length && <div className="library-toolbar library-filters"><label>Source title<input type="search" value={titleFilter} onChange={e=>setTitleFilter(e.target.value)}/></label><label>Filter by role<select value={roleFilter} onChange={e=>setRoleFilter(e.target.value)}><option value="">All roles</option>{options(roles)}</select></label><label>Filter by session<input type="number" min="1" step="1" value={sessionFilter} onChange={e=>setSessionFilter(e.target.value)}/></label><button onClick={()=>{setTitleFilter('');setRoleFilter('');setSessionFilter('')}}>Clear filters</button></div>}
        {!!sources.length && !filtered.length && <p role="status" className="muted">No sources match these filters.</p>}
        {!sources.length && <p className="empty muted">No sources assigned yet. Upload a source or discover files in the campaign vault.</p>}
        <ul className="library-list">{filtered.map(s=><li key={s.id}><h3>{sourceTitle(s)}</h3><p className="status">{label(s.role)} · {s.retired ? 'Retired' : s.superseded ? 'Superseded' : label(s.scope)} · Revision {s.revision}</p>{s.retired ? <p className="muted">Historical record only. Not eligible for citation search or generation.</p> : s.superseded ? <p className="muted">Superseded source. Not eligible for citation search or generation.</p> : s.immutable ? <p className="muted">Frozen verified recording; original cannot be replaced. Retrieval depends on classification and session cutoff.</p> : null}<p className="muted">{s.parts} indexed {s.parts===1?'part':'parts'}{s.relation && ` · ${label(s.relation)} ${relatedTitle(s.target)}`}{!!headings(s.restricted).length && ` · ${headings(s.restricted).length} excluded heading ${headings(s.restricted).length===1?'path':'paths'}`}</p>{s.description && <p>{s.description}</p>}{s.path && <p className="muted library-path">{s.path}</p>}
          <div className="actions">{!s.retired && <><button disabled={blocked || mutation.isPending} onClick={()=>open({mode:'edit',source:s})} aria-label={`Edit ${sourceTitle(s)}`}>Edit classification</button>{!s.immutable && <button disabled={blocked || mutation.isPending} onClick={()=>open({mode:'replace',source:s})} aria-label={`Replace ${sourceTitle(s)}`}>Replace file</button>}</>}{shareable(s) && <button disabled={blocked || mutation.isPending || !campaigns.some(c=>c.id!==campaign)} onClick={()=>open({mode:'share',source:s})} aria-label={`Share ${sourceTitle(s)}`}>Share book</button>}{/\.pdf$/i.test(s.name) && <button onClick={()=>showPreview({...s,name:sourceTitle(s)})} aria-label={`Preview ${sourceTitle(s)}`}>Preview page</button>}<a className="button" href={fileUrl(campaign,s)} aria-label={`Download original: ${sourceTitle(s)}`} download>Download original</a></div></li>)}</ul>
      </section>
    </>}
  </div>
}

function EditorForm({editor,campaign,campaigns,sources,csrf,blocked,busy,send,close}: {editor:Editor;campaign:string;campaigns:CampaignOption[];sources:Source[];csrf:string;blocked:boolean;busy:boolean;send:(path:string,init:RequestInit)=>void;close:()=>void}) {
  const source = 'source' in editor ? editor.source : undefined
  const [role,setRole] = useState(source?.role ?? (editor.mode==='correction'?'correction':'reference'))
  const [fileError,setFileError] = useState('')
  const availableRoles = source ? played(source.role) ? [source.role] : roles.filter(r=>!played(r)) : roles
  const [relation,setRelation] = useState(source?.relation ?? '')
  const [target,setTarget] = useState(source?.target ?? '')
  const [destination,setDestination] = useState('')
  const [selected,setSelected] = useState<string[]>([])
  const vault = useQuery({queryKey:['library-import',campaign],queryFn:({signal})=>request<{items:Item[]|null}>(`/library/import?${new URLSearchParams({campaign})}`,{signal}),enabled:editor.mode==='import' && !blocked})
  const items = vault.data?.items ?? []
  const missingPaths = selected.some(p=>!items.some(i=>i.path===p))
  const validDestination = campaigns.some(c=>c.id===destination && c.id!==campaign)
  function submit(e:FormEvent<HTMLFormElement>) {
    e.preventDefault();if(blocked || busy) return
    const body = new FormData(e.currentTarget)
    if(editor.mode==='edit') {
      const {description,scope,restricted} = Object.fromEntries(body)
      if(relation && !sources.some(s=>s.id===target && s.id!==source?.id)) return
      send('/library',json('PUT',csrf,{campaign,source:{...source,description,scope,role,relation,target:relation?target:'',restricted:headings(String(restricted ?? '')).join('\n')}}))
    } else if(editor.mode==='share') {
      if(validDestination && source && shareable(source)) send('/library/share',json('POST',csrf,{campaign,id:source.id,revision:source.revision,destination}))
    } else if(editor.mode==='import') {
      if(selected.length && !missingPaths && !vault.isError && !vault.isFetching) send('/library/import',json('POST',csrf,{campaign,paths:selected}))
    } else {
      const file = body.get('file')
      const error = file instanceof File ? fileSizeError(file) : ''
      if(error) {setFileError(error);return}
      body.set('campaign',campaign);body.set('role',role)
      if(!played(role)) body.delete('number')
      if(editor.mode==='replace' && source) {body.set('id',source.id);body.set('revision',String(source.revision));if(played(role)) body.set('number',String(source.number))}
      send('/library',{method:'POST',headers:{'X-CSRF-Token':csrf},body})
    }
  }
  const invalid = editor.mode==='share' ? !validDestination : editor.mode==='import' ? !selected.length || missingPaths || vault.isFetching || vault.isError : editor.mode==='edit' && !!relation && !sources.some(s=>s.id===target && s.id!==source?.id)
  return <form className="form" onSubmit={submit} aria-busy={busy}><fieldset disabled={busy}>
    {editor.mode==='share' ? <><p>Assign this revision of the book to another campaign. Private sources are not eligible for sharing.</p><label>Destination campaign<select aria-label="Destination campaign" required value={destination} onChange={e=>setDestination(e.target.value)}><option value="">Choose a destination</option>{campaigns.filter(c=>c.id!==campaign).map(c=><option key={c.id} value={c.id}>{c.name}</option>)}</select></label></> : editor.mode==='import' ? <><p>Review discovered files before importing. New nonhistorical sources are imported disabled, including future volumes. After import, edit classification and select Current only when the GM wants a source used in generation. Re-imported assignments retain their prior classification. Aggregate played history is split into numbered sessions; removed sessions are retired and kept as historical records.</p><div className="actions"><button type="button" disabled={vault.isFetching || blocked} onClick={()=>void vault.refetch()}>Refresh discovery</button><button type="button" disabled={!items.length || vault.isError} onClick={()=>setSelected(items.map(i=>i.path))}>Select all</button><button type="button" disabled={!selected.length} onClick={()=>setSelected([])}>Clear selection</button></div><p role="status">{vault.isFetching?'Discovering files…':`${selected.length} selected`}</p><Failure error={vault.error}/>{missingPaths && <p role="alert" className="notice">Some selected paths are no longer available. Clear selection and choose again.</p>}{vault.isSuccess && !items.length && <p className="muted">No importable vault sources found.</p>}{!vault.isError && <ul className="library-list">{items.map(i=><li key={i.path}><label className="campaign-check"><input type="checkbox" checked={selected.includes(i.path)} onChange={e=>setSelected(current=>e.target.checked?[...current,i.path]:current.filter(p=>p!==i.path))}/><span>{i.name}<br/><span className="muted">{label(i.role)}{i.number>0 ? ` · Session ${i.number}` : i.role==='history' ? ' · Aggregate history' : ''} · {sources.some(s=>s.path===i.path && s.role===i.role && !s.retired) ? 'Re-import (existing scope kept)' : sources.some(s=>s.path===i.path && s.role===i.role && s.retired) ? 'Re-import retired history' : played(i.role) ? 'New played history' : 'New · Disabled initially'} · {i.path}</span></span></label>{i.description && <p>{i.description}</p>}</li>)}</ul>}</> : <>
      {editor.mode==='correction' ? <label>GM correction<textarea name="text" rows={5} required placeholder="Record the corrected fact or ruling."/></label> : editor.mode!=='edit' && <label>{editor.mode==='replace'?'Replacement file':'Source file'}<input type="file" name="file" required aria-describedby="library-file-limit" aria-invalid={!!fileError} onChange={e=>setFileError(fileSizeError(e.target.files?.[0]))}/><span id="library-file-limit" className="muted">Maximum file size: 512 MiB for PDFs; 64 MiB for other files.</span>{fileError && <span role="alert" className="notice">{fileError}</span>}</label>}
      {editor.mode==='replace' && <p className="muted">Replace the file for revision {source?.revision}. The assignment keeps its identity.</p>}
      <div className="form-grid"><label>Role<select aria-label="Role" value={role} disabled={editor.mode==='correction' || !!source && played(source.role)} onChange={e=>setRole(e.target.value)}>{options(availableRoles)}</select></label><label>Scope<select aria-label="Scope" name="scope" defaultValue={source?.scope ?? 'current'}>{options(scopes)}</select></label></div>
      <p className="muted">Future and disabled sources are not current-session material. Use the scope that matches when this source belongs.</p>
      <label>Description<textarea name="description" rows={2} defaultValue={source?.description}/></label>{played(role) && (source ? <p className="muted">Session {source.number} · Played session identity cannot be changed.</p> : <label>{role==='history'?'Session number (leave blank for aggregate history)':'Session number'}<input name="number" type="number" min="1" max="100000" step="1" required={role==='transcript'}/></label>)}
      {editor.mode==='edit' && <><div className="form-grid"><label>Relation<select aria-label="Relation" value={relation} onChange={e=>setRelation(e.target.value)}><option value="">None</option>{options(relations)}</select></label><label>Related assignment<select aria-label="Related assignment" name="target" value={target} onChange={e=>setTarget(e.target.value)} disabled={!relation} required={!!relation}><option value="">Choose a source</option>{target && !sources.some(s=>s.id===target && s.id!==source?.id) && <option value={target}>Unavailable assignment: {target}</option>}{sources.filter(s=>s.id!==source?.id).map(s=><option key={s.id} value={s.id}>{sourceTitle(s)}</option>)}</select></label></div><label>Excluded heading paths (one per line)<textarea name="restricted" rows={4} defaultValue={headings(source?.restricted).join('\n')}/></label><p className="muted">Exclude private sections from session research by heading path.</p></>}
    </>}
    <div className="actions"><button className="primary" disabled={blocked || invalid || busy || !!fileError}>{busy?'Saving…':editor.mode==='edit'?'Save assignment':editor.mode==='share'?'Share book':editor.mode==='import'?'Import selected':editor.mode==='replace'?'Replace file':editor.mode==='correction'?'Save correction':'Upload source'}</button><button type="button" onClick={close}>Cancel</button></div>
  </fieldset></form>
}

function PagePreview({campaign,source,initialPage}: {campaign:string;source:Pick<Source,'id'|'revision'|'name'>;initialPage:number}) {
  const [page,setPage] = useState(initialPage)
  const [input,setInput] = useState(String(initialPage))
  const [attempt,setAttempt] = useState(0)
  const [state,setState] = useState<'loading'|'ready'|'error'>('loading')
  return <><p className="muted">Revision {source.revision} · Page {page}</p><form className="library-toolbar" onSubmit={e=>{e.preventDefault();setPage(Number(input));setAttempt(a=>a+1);setState('loading')}}><label>Page number<input type="number" min="1" max="2000" step="1" required value={input} onChange={e=>setInput(e.target.value)}/></label><button>Show page</button><a className="button" href={fileUrl(campaign,source)} download>Download original</a></form>
    {state==='loading' && <p role="status">Loading page…</p>}{state==='error' && <p role="alert" className="notice">Page preview unavailable. Check the page number, try again, or download the original file.</p>}
    <img key={`${page}:${attempt}`} className="library-preview" hidden={state!=='ready'} src={fileUrl(campaign,source,page)} alt={`${source.name}, revision ${source.revision}, page ${page}`} onLoad={()=>setState('ready')} onError={()=>setState('error')}/>
  </>
}

export function ResearchTrace({runId,version}: {runId:string;version:number}) {
  const [open,setOpen] = useState(false)
  const query = useQuery({queryKey:['research',runId,version],queryFn:({signal})=>request<{notes:string[]|null;memory:string[]|null}>(`/runs/${encodeURIComponent(runId)}/research`,{signal}),enabled:open})
  return <details className="panel library-research" onToggle={e=>setOpen(e.currentTarget.open)}><summary>GM only · Research trace</summary><p className="muted">Private research consulted for this session and provisional original-dialogue lookup hints for future sessions. Not part of published documents.</p>{open && <>{query.isFetching && <p role="status">Loading research…</p>}<Failure error={query.error}/>{query.isError && <button onClick={()=>void query.refetch()}>Retry research</button>}{query.isSuccess && <>{(['notes','memory'] as const).map(key=><section key={key}><h3>{key==='notes'?'Research notes':'Memory'}</h3>{query.data[key]?.length?<ul>{query.data[key]?.map((s,i)=><li key={i}>{s}</li>)}</ul>:<p className="muted">None recorded.</p>}</section>)}</>}</>}</details>
}
