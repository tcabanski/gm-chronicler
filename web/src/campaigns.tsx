import {useRef, useState, type FormEvent} from 'react'
import {useMutation, useQuery, useQueryClient} from '@tanstack/react-query'
import {json, request, type Campaign, type Campaigns} from './api'

export const campaignsKey = ['campaigns']
export const useCampaigns = () => useQuery({queryKey:campaignsKey, queryFn:async () => {
  const data = await request<Campaigns>('/campaigns')
  if (!['connected','unavailable','disconnected'].includes(data?.scheduler)) throw new Error('Campaign directory unavailable.')
  return data
}})

export function Targets({campaign, testMode}: {campaign: Omit<Campaign,'id'|'revision'>; testMode:boolean}) {
  return <div className="campaign-targets"><h3>{testMode ? 'Configured targets (publication disabled)' : 'Publication targets'}</h3>
    {testMode && <p className="notice">Test mode is enabled. Publication is disabled.</p>}
    <dl className="settings-grid"><div><dt>Obsidian vault</dt><dd>{campaign.obsidianFolder ? `RPG/Campaigns/${campaign.obsidianFolder}` : 'Choose a campaign folder'}</dd></div>
      <div><dt>Discord notes</dt><dd>{campaign.notesDelivery ? <>Server {campaign.guildId || 'not set'}<br/>Channel {campaign.notesChannelId || 'not set'}</> : 'Off'}</dd></div>
      <div><dt>Foundry</dt><dd>{campaign.foundryPosting ? campaign.foundryWorld || 'Choose a world' : 'Off'}</dd></div></dl>
    <p className="muted">{testMode ? 'Outside test mode, standalone sessions require manual approval and release.' : 'Standalone sessions require manual approval and release.'} No overnight intake.</p>
  </div>
}

type Draft = Omit<Campaign,'id'|'revision'> & Partial<Pick<Campaign,'id'|'revision'>>
const blank: Draft = {name:'',obsidianFolder:'',roster:'',guildId:'',notesChannelId:'',notesDelivery:false,foundryWorld:'',foundryPosting:false}

export function CampaignDirectory({csrf, stale, testMode, setDirty, upload, sessions}: {csrf:string; stale:boolean; testMode:boolean; setDirty:(dirty:boolean)=>void; upload:(campaign:Campaign)=>void; sessions:()=>void}) {
  const qc = useQueryClient()
  const query = useCampaigns()
  const [draft, setDraft] = useState<Draft|null>(null)
  const editor = useRef<HTMLInputElement>(null)
  const [edited, setEdited] = useState(false)
  const [saved, setSaved] = useState('')
  const local = query.data?.local ?? []
  const current = draft?.id ? local.find(c => c.id === draft.id) : undefined
  const conflict = !!draft?.id && !!query.data && draft.revision !== current?.revision
  const mutation = useMutation({mutationFn:(body:Draft) => request<Campaign>('/campaigns',json('POST',csrf,body)), onError:()=>qc.invalidateQueries({queryKey:campaignsKey}), onSuccess:async campaign => {
    qc.setQueryData<Campaigns>(campaignsKey, old => old && {...old,local:[...(old.local ?? []).filter(c=>c.id !== campaign.id),campaign]})
    setDraft(null); setEdited(false); setDirty(false); setSaved(campaign.name)
    await qc.invalidateQueries({queryKey:campaignsKey})
  }})
  const change = <K extends keyof Draft>(key:K, value:Draft[K]) => {setDraft(d=>d && {...d,[key]:value}); setEdited(true); setDirty(true)}
  const edit = (value:Draft|null) => {
    if (edited && !window.confirm('Discard unsaved campaign settings?')) return
    setDraft(value); setEdited(false); setDirty(false); setSaved(''); mutation.reset()
    if(value) requestAnimationFrame(()=>editor.current?.focus())
  }
  const submit = (e:FormEvent<HTMLFormElement>) => {e.preventDefault(); if(draft && !conflict && !stale && !query.isError) mutation.mutate(draft)}
  return <div className="campaign-layout">
    <section className="campaign-local"><div className="section-heading"><h2>Standalone campaigns</h2><button className="primary" disabled={mutation.isPending || !query.data || query.isError || stale} onClick={()=>edit({...blank})}>New standalone campaign</button></div>
      <p className="muted">Set roster and destinations once, then upload each recording manually. Complete open live sessions before editing campaign settings.</p>
      <div className="actions"><button disabled={query.isFetching || mutation.isPending} onClick={()=>void query.refetch()}>Refresh campaigns</button></div>
      {query.isPending && <p role="status">Loading campaigns…</p>}
      {query.error && <p role="alert" className="notice">{query.error.message} Refresh campaigns to try again. Private imports remain available.</p>}
      {saved && <p role="status">Saved {saved}. You can now import a recording.</p>}
      {query.data && !local.length && <p className="muted empty">No standalone campaigns yet.</p>}
      <ul className="campaign-list">{local.map(c=><li key={c.id}><div><h3>{c.name}</h3><p className="muted">{c.obsidianFolder} · Revision {c.revision}</p></div><div className="actions"><button disabled={mutation.isPending || query.isError || stale} onClick={()=>edit(c)} aria-label={`Edit ${c.name}`}>Edit</button><button disabled={mutation.isPending || query.isError || stale} onClick={()=>upload(c)} aria-label={`Import recording for ${c.name}`}>Import recording →</button></div></li>)}</ul>
      {draft && <form className="panel form campaign-editor" onSubmit={submit}>
        <h2>{draft.id ? `Edit ${current?.name ?? draft.name}` : 'New standalone campaign'}</h2>
        {conflict && <div role="alert" className="notice">Campaign settings changed since you opened them. Your edits are preserved. Copy them before loading the latest revision.<button type="button" onClick={()=>edit(current ?? null)}>{current ? 'Load latest settings' : 'Close draft'}</button></div>}
        <fieldset disabled={mutation.isPending}><legend>Campaign context</legend>
          <p className="muted">Campaign name, Obsidian folder and roster are required.</p>
          <div className="form-grid"><label>Campaign name<input ref={editor} required value={draft.name} onChange={e=>change('name',e.target.value)}/></label><label>Obsidian folder<input required value={draft.obsidianFolder} onChange={e=>change('obsidianFolder',e.target.value)} aria-describedby="folder-hint"/><span className="muted" id="folder-hint">Relative to RPG/Campaigns/. Use a separate folder from any Scheduler campaign.</span></label></div>
          <label>Roster <span className="muted">Player, character and GM details. Included in the drafting context.</span><textarea required rows={5} value={draft.roster} onChange={e=>change('roster',e.target.value)}/></label>
        </fieldset>
        <fieldset disabled={mutation.isPending}><legend>Optional destinations</legend><p className="muted">Obsidian is the required destination for live releases. Discord and Foundry are off unless enabled; their settings are required only when enabled.</p>
          <label className="campaign-check"><input type="checkbox" checked={draft.notesDelivery} onChange={e=>change('notesDelivery',e.target.checked)}/> Deliver notes to Discord</label>
          {draft.notesDelivery && <div className="form-grid"><label>Discord server ID<input required inputMode="numeric" value={draft.guildId} onChange={e=>change('guildId',e.target.value)}/></label><label>Discord notes channel ID<input required inputMode="numeric" value={draft.notesChannelId} onChange={e=>change('notesChannelId',e.target.value)}/></label></div>}
          <label className="campaign-check"><input type="checkbox" checked={draft.foundryPosting} onChange={e=>change('foundryPosting',e.target.checked)}/> Post to Foundry</label>
          {draft.foundryPosting && <label>Foundry world<input required value={draft.foundryWorld} onChange={e=>change('foundryWorld',e.target.value)}/></label>}
        </fieldset>
        <Targets campaign={draft} testMode={testMode}/>
        {mutation.error && <p className="notice" role="alert">{mutation.error.message} Your unsaved settings are kept.</p>}
        <div className="actions"><button className="primary" disabled={mutation.isPending || stale || query.isError || conflict || !draft.name.trim() || !draft.obsidianFolder.trim() || !draft.roster.trim()}>{mutation.isPending ? 'Saving…' : 'Save campaign'}</button><button type="button" disabled={mutation.isPending} onClick={()=>edit(null)}>Cancel</button></div>
      </form>}
    </section>
    <section className="campaign-linked"><h2>Scheduler campaigns</h2>
      <p className="muted">Linked campaigns are read-only here. Manage their settings in Scheduler → Configure. Use Import recording to upload a completed linked session privately, or use configured scans for managed intake. Scheduler and nightly automation are optional for standalone campaigns.</p>
      {query.data && <p role="status">{query.data.scheduler === 'connected' ? 'Scheduler connected' : query.data.scheduler === 'unavailable' ? 'Scheduler unavailable — standalone campaigns still work.' : 'Scheduler disconnected — not required for standalone campaigns.'}</p>}
      {query.data?.scheduler === 'connected' && <>{query.data.linked?.length ? <ul className="campaign-list">{query.data.linked.map(c=><li key={c.id}><h3>{c.name}</h3><span className="muted">Linked</span></li>)}</ul> : <p className="muted">No linked campaigns found.</p>}</>}
      <button onClick={sessions}>View session ledger →</button>
    </section>
  </div>
}
