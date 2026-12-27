// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Synthetic guarded API; same loopback-only fixture pattern as ui.test.mjs.
test('GM library and research: safe writes, recovery, responsive keyboard flow', async () => {
  const long = 'North'.repeat(70)
  const book = {id:'book&1',name:'Fixture atlas '+long+'.pdf',revision:1,role:'setting',scope:'current',description:'GM map',number:0,relation:'',target:'',parts:8,path:'fixture/'+long+'.pdf',restricted:'Secret chapter'}
  const history = {...book,id:'history',name:'Private history',role:'history',number:2,description:'Private session',restricted:''}
  const clean = {...book,id:'clean',name:'Unrestricted guide.pdf',role:'guide',restricted:'',shareable:true}
  const unshareable = [{role:'adaptation'},{role:'map'},{role:'method'},{scope:'future'},{scope:'disabled'},{relation:'references',target:history.id},{superseded:true},{immutable:true,role:'transcript',number:4},{}].map((fields,i)=>({...clean,...fields,shareable:false,id:`unshareable-${i}`,name:`Unshareable ${i}`}))
  const aggregate = Array.from({length:60},(_,i)=>({...history,id:`session-${i+1}`,name:'Aggregate history.md',number:i+1,path:'history/all.md'}))
  const retired = {...history,id:'retired-history',name:'Retired history.pdf',number:3,revision:2,retired:true}
  let sources = [book,history,clean,retired,...unshareable,...aggregate], denied = false, failWrite = true, researchDenied = true, searchDenied = false, stale = false
  const campaign = {id:'campaign & one',name:'Fixture North',revision:1}
  const destination = {id:'campaign-2',name:'Fixture South',revision:1}
  // Discovery is metadata-only; six large PDFs share one selection, without allocating their bytes.
  const books = [{path:'future.pdf',name:'Future volume.pdf',description:'Later adventure',role:'adventure',number:0},...Array.from({length:5},(_,i)=>({path:`volume-${i+2}.PDF`,name:`Volume ${i+2}.PDF`,description:'Later adventure',role:'adventure',number:0}))].map(item=>({...item,size:512*1024*1024}))
  const items = [{path:'history/all.md',name:'Aggregate history',description:'Numbered sessions',role:'history',number:0},...books]
  const run = {id:'fixture',campaign:'Fixture North',slot:'Friday',date:'2026-12-18',number:2,status:'held',reason:'',version:1,source:{recording:'fixture.zip',voices:[],tracks:[]},mapping:{},documents:[],receipts:[],modelRevision:'fixture',approved:false,private:true}
  const snapshot = {runs:[run],events:[],sequence:1,nextScan:'',csrf:'fixture-token',modelsRevision:'fixture',testMode:true}
  const connection = 'https://example.invalid/v1/chat/completions'
  let models = {revision:'fixture',format:'tiers',connection,connections:[connection],tiers:{premium:{connection,model:'fixture',reasoningEffort:'high'},standard:{connection,model:'standard-fixture',reasoningEffort:'high'},economy:{connection,model:'economy-fixture',reasoningEffort:'high'}}}
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jR1sAAAAASUVORK5CYII=','base64')
  const writes = [], reads = [], streams = new Set()
  let releaseUpload
  const pendingUpload = new Promise(r=>{releaseUpload=r})
  const server = createServer(async (req,res)=>{
    const u = new URL(req.url,'http://localhost')
    const send = (data,status=200)=>{res.writeHead(status,{'Content-Type':'application/json','Cache-Control':'no-store'});res.end(JSON.stringify(data))}
    if(u.pathname==='/api/events') {res.writeHead(200,{'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': fixture\n\n');streams.add(res);req.on('close',()=>streams.delete(res));return}
    if(u.pathname.startsWith('/api/')) {
      reads.push(u.href)
      if(req.method==='GET') {
        if(u.pathname==='/api/snapshot') return send(snapshot,stale?503:200)
        if(u.pathname==='/api/campaigns') return send({local:[campaign,destination],linked:null,scheduler:'disconnected'})
        if(u.pathname==='/api/models') return send(models)
        if(u.pathname==='/api/runs/fixture/research') return researchDenied?send({error:'GM permission required'},403):send({notes:['Secret fixture note'],memory:['Secret fixture memory']})
        if(denied) return send({error:'Library permission denied'},403)
        if(u.pathname==='/api/library') {
          assert.ok([campaign.id,destination.id].includes(u.searchParams.get('campaign')))
          const q=u.searchParams.get('q')
          if(q && searchDenied) return send({error:'Search temporarily unavailable'},503)
          return send({sources:u.searchParams.get('campaign')===campaign.id?sources:null,hits:q==='atlas'?[{id:book.id,name:book.name,revision:sources[0].revision,locator:'p. 2',heading:'Gate',text:'Synthetic citation '+long,page:2}]:null,gaps:[1,3],conflicts:['Conflicting fixture editions'],duplicates:u.searchParams.get('campaign')===campaign.id?2:0})
        }
        if(u.pathname==='/api/library/import') return send({items})
        if(u.pathname==='/api/library/file') {
          assert.equal(u.searchParams.get('campaign'),campaign.id)
          assert.ok([book.id,retired.id].includes(u.searchParams.get('id')))
          if(u.searchParams.get('id')===retired.id) assert.equal(u.searchParams.get('revision'),String(retired.revision))
          if(!u.searchParams.has('page')) {res.writeHead(200,{'Content-Type':'text/plain','Content-Disposition':'attachment; filename="fixture.txt"'});return res.end('Synthetic original')}
          if(u.searchParams.get('page')==='99') return send({error:'Page unavailable'},404)
          res.writeHead(200,{'Content-Type':'image/png','Cache-Control':'no-store'});return res.end(png)
        }
        return send({error:'Unknown fixture endpoint'},404)
      }
      assert.equal(req.headers['x-csrf-token'],snapshot.csrf)
      const raw = Buffer.concat(await Array.fromAsync(req)).toString()
      const body = req.headers['content-type']?.startsWith('application/json')?JSON.parse(raw):Object.fromEntries([...raw.matchAll(/name="([^"]+)"(?:; filename="([^"]+)")?\r\n(?:Content-Type: [^\r]+\r\n)?\r\n([^\r]*)/g)].map(m=>[m[1],m[2]??m[3]]))
      writes.push({method:req.method,path:u.pathname,body})
      if(failWrite){failWrite=false;await pendingUpload;return send({error:'Fixture upload failed; try again'},503)}
      if(u.pathname==='/api/models/preview') {const update=JSON.parse(raw);return send({revision:models.revision,required:false,convertible:true,changes:[{scope:'role.premium',field:'model',from:models.tiers.premium.model,to:update.tiers.premium.model,action:'changed'}],overrides:[]})}
      if(u.pathname==='/api/models') {assert.equal(body.revision,models.revision);assert.equal(body.confirm,true);assert.equal(body.connection,undefined);const urls=['premium','standard','economy'].map(name=>body.tiers[name].connection);models={...models,revision:'fixture-2',connection:urls.every(url=>url===urls[0])?urls[0]:undefined,tiers:body.tiers};snapshot.modelsRevision=models.revision;return send({revision:models.revision,converted:false,changes:[],overrides:[]})}
      assert.equal(body.campaign,campaign.id)
      const played=role=>['history','transcript'].includes(role)
      if(req.method==='PUT') {
        const old=sources.find(s=>s.id===body.source.id)
        if(body.source.revision!==old.revision)return send({error:'Revision changed'},409)
        assert.equal(body.source.name,old.name);assert.equal(body.source.number,old.number)
        if(played(old.role)||played(body.source.role))assert.equal(body.source.role,old.role)
        assert.equal(typeof body.source.restricted,'string');assert.ok(!body.source.restricted.includes('\r'))
        sources=sources.map(s=>s.id===old.id?{...body.source,revision:old.revision+1}:s)
      }
      if(u.pathname==='/api/library' && req.method==='POST') {
        if(!played(body.role))assert.ok(!body.number)
        if(body.id){const old=sources.find(s=>s.id===body.id);assert.equal(body.revision,String(old.revision));assert.equal(Number(body.number||0),old.number);if(played(old.role)||played(body.role))assert.equal(body.role,old.role);sources=sources.map(s=>s.id===old.id?{...s,revision:s.revision+1}:s)}
      }
      if(u.pathname==='/api/library/share') {
        const s=sources.find(s=>s.id===body.id);assert.equal(s.revision,body.revision);assert.ok(['adventure','guide','setting','supplement','rules','reference'].includes(s.role));assert.ok(!s.restricted&&!s.relation&&!s.number&&['current','previous','reference'].includes(s.scope))
      }
      if(u.pathname==='/api/library/import' && body.paths.includes('future.pdf') && !sources.some(s=>s.path==='future.pdf')) sources.push({...clean,id:'future-volume',name:'Future volume.pdf',path:'future.pdf',role:'adventure',scope:'disabled'})
      return send({ok:true})
    }
    const path = resolve(process.env.UI_DIST || 'dist',`.${u.pathname==='/'?'/index.html':u.pathname}`)
    try {res.setHeader('Content-Type',path.endsWith('.js')?'text/javascript':path.endsWith('.css')?'text/css':'text/html');res.end(await readFile(path))}catch {res.writeHead(404).end()}
  })
  await new Promise(r=>server.listen(0,'127.0.0.1',r))
  let browser
  try {
    browser=await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium',headless:true,args:['--no-sandbox']})
    const page=await browser.newPage({viewport:{width:1280,height:900}})
    page.setDefaultTimeout(10000)
    const errors=[];page.on('pageerror',e=>errors.push(e.message))
    let accept=false;page.on('dialog',d=>accept?d.accept():d.dismiss())
    await page.goto(`http://127.0.0.1:${server.address().port}/`)
    await page.getByText('Live updates',{exact:true}).waitFor()
    const nav=page.getByRole('navigation')
    await nav.getByRole('link',{name:'Source library'}).focus();await page.keyboard.press('Enter')
    await page.getByRole('heading',{name:'Source library'}).waitFor()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByText(/Ranked research excerpts go only to the configured factual verifier/).waitFor()
    await page.waitForFunction(()=>document.activeElement===document.querySelector('main'))
    assert.equal(await nav.getByRole('link',{name:'Source library'}).getAttribute('aria-current'),'page')
    await page.getByLabel('Campaign',{exact:true}).selectOption(destination.id)
    await page.getByText('No sources assigned yet.',{exact:false}).waitFor()
    await page.getByLabel('Campaign',{exact:true}).selectOption(campaign.id)
    await page.getByText('Conflicting fixture editions').waitFor()
    await page.getByText('Missing history sessions: 1, 3').waitFor()
    await page.getByText('Duplicate played-session assignments: 2',{exact:true}).waitFor()
    const retiredTitle = `${retired.name} · Session 3`
    const retiredRow=page.locator('.library-list li').filter({has:page.getByRole('heading',{name:retiredTitle,exact:true})})
    await retiredRow.getByText('History · Retired · Revision 2',{exact:true}).waitFor()
    await retiredRow.getByText('Historical record only. Not eligible for citation search or generation.').waitFor()
    assert.equal(await retiredRow.getByRole('button',{name:/Edit|Replace|Share/}).count(),0)
    const supersededRow=page.locator('.library-list li').filter({has:page.getByRole('heading',{name:'Unshareable 6',exact:true})})
    await supersededRow.getByText('Guide · Superseded · Revision 1',{exact:true}).waitFor()
    const immutableRow=page.locator('.library-list li').filter({has:page.getByRole('heading',{name:'Unshareable 7 · Session 4',exact:true})})
    assert.equal(await immutableRow.getByRole('button',{name:/Replace|Share/}).count(),0)
    assert.equal(await immutableRow.getByRole('button',{name:/Edit/}).count(),1)
    const historicalDownload=page.waitForEvent('download')
    await retiredRow.getByRole('link',{name:`Download original: ${retiredTitle}`}).click()
    assert.equal((await historicalDownload).suggestedFilename(),'fixture.txt')
    assert.equal(await page.getByRole('button',{name:'Share Private history'}).count(),0)
    assert.equal(await page.getByRole('button',{name:`Share ${book.name}`,exact:true}).count(),0)
    for(const s of unshareable)assert.equal(await page.getByRole('button',{name:`Share ${s.name}`,exact:true}).count(),0)
    assert.equal(await page.getByRole('button',{name:`Share ${clean.name}`,exact:true}).count(),1)
    await page.getByText('1 excluded heading path',{exact:false}).waitFor()
    await page.getByLabel('Source title').fill('aggregate history')
    await page.getByLabel('Filter by role').selectOption('history')
    await page.getByLabel('Filter by session').fill('44')
    await page.getByText(`1 of ${sources.length} sources`,{exact:true}).waitFor()
    const aggregateEdit=page.getByRole('button',{name:'Edit Aggregate history.md · Session 44',exact:true})
    await aggregateEdit.click()
    assert.equal(await page.locator('.library-editor').getByLabel('Role').isDisabled(),true)
    assert.equal(await page.locator('.library-editor').getByLabel('Session number').count(),0)
    accept=true;await page.locator('.library-editor').getByRole('button',{name:'Cancel'}).click();accept=false
    await page.getByLabel('Filter by role').selectOption('guide');await page.getByText('No sources match these filters.').waitFor()
    await page.getByRole('button',{name:'Clear filters'}).click()
    const upload=page.getByRole('button',{name:'Upload source',exact:true}).first()
    const editor=page.locator('.library-editor')
    await upload.click()
    await page.waitForFunction(()=>document.activeElement?.id==='library-editor-title')
    await page.keyboard.press('Tab')
    assert.equal(await page.evaluate(()=>document.activeElement?.getAttribute('name')),'file')
    assert.equal(await page.evaluate(()=>getComputedStyle(document.activeElement).outlineStyle),'solid')
    async function checkSizeLimits(field,action) {
      // Override declared sizes only: every test file contains just a few synthetic bytes.
      await page.evaluate(()=>{const size=Object.getOwnPropertyDescriptor(Blob.prototype,'size');Object.defineProperty(File.prototype,'size',{configurable:true,get(){const match=/^(64|512)-(exact|over)\./.exec(this.name);return match?Number(match[1])*1024*1024+Number(match[2]==='over'):size.get.call(this)}})})
      const file=editor.getByLabel(field), submit=editor.getByRole('button',{name:action}), count=writes.length
      await editor.getByText('Maximum file size: 512 MiB for PDFs; 64 MiB for other files.').waitFor()
      for(const [limit,ext,type] of [[64,'md','Non-PDF file'],[512,'PdF','PDF']]) {
        await file.setInputFiles({name:`${limit}-over.${ext}`,mimeType:'application/octet-stream',buffer:Buffer.from('fixture')})
        await editor.getByRole('alert').filter({hasText:`${type} exceeds the ${limit} MiB limit`}).waitFor()
        assert.equal(await submit.isDisabled(),true)
        await file.setInputFiles({name:`${limit}-exact.${ext}`,mimeType:'application/octet-stream',buffer:Buffer.from('fixture')})
        assert.equal(await editor.getByRole('alert').count(),0)
        assert.equal(await submit.isEnabled(),true)
      }
      assert.equal(writes.length,count)
      await page.evaluate(()=>delete File.prototype.size)
    }
    await checkSizeLimits('Source file','Upload source')
    await editor.getByLabel('Source file').setInputFiles({name:'fixture.md',mimeType:'text/markdown',buffer:Buffer.from('# Synthetic source')})
    await editor.getByLabel('Role').selectOption('transcript');await editor.getByLabel('Session number').fill('12')
    await editor.getByLabel('Role').selectOption('guide');assert.equal(await editor.getByLabel('Session number').count(),0);await editor.getByLabel('Description').fill('Keep my draft')
    for(const width of [320,390,1280]) {
      await page.setViewportSize({width,height:900})
      await page.waitForFunction(()=>document.documentElement.scrollWidth<=document.documentElement.clientWidth)
    }
    await editor.getByRole('button',{name:'Upload source'}).click()
    await editor.getByRole('status').filter({hasText:'Saving library changes'}).waitFor()
    assert.equal(await nav.getByRole('link',{name:'Models',exact:true}).getAttribute('aria-disabled'),'true')
    assert.equal(await editor.getByLabel('Description').isDisabled(),true)
    releaseUpload()
    await editor.getByRole('alert').filter({hasText:'Fixture upload failed'}).waitFor()
    assert.equal(await editor.getByLabel('Description').inputValue(),'Keep my draft')
    assert.ok((await editor.getByLabel('Source file').inputValue()).endsWith('fixture.md'))
    await nav.getByRole('link',{name:'Models',exact:true}).click() // dismiss discard
    await editor.getByRole('heading',{name:'Upload source'}).waitFor()
    await editor.getByRole('button',{name:'Upload source'}).click()
    await page.getByRole('status').filter({hasText:'Library updated'}).waitFor()
    assert.equal(writes.at(-1).body.file,'fixture.md');assert.equal(writes.at(-1).body.role,'guide')
    await page.getByRole('button',{name:'Add GM correction'}).click()
    await editor.getByLabel('GM correction').fill('Synthetic corrected fact')
    await editor.getByRole('button',{name:'Save correction'}).click()
    await editor.waitFor({state:'hidden'})
    assert.equal(writes.at(-1).body.role,'correction');assert.equal(writes.at(-1).body.text,'Synthetic corrected fact');assert.ok(!('file' in writes.at(-1).body))
    // Aggregate assignments preserve their per-session number on replacement.
    await page.getByRole('button',{name:'Replace Aggregate history.md · Session 44',exact:true}).click()
    await editor.getByLabel('Replacement file').setInputFiles({name:'session44.md',mimeType:'text/markdown',buffer:Buffer.from('# Session 44')})
    await editor.getByRole('button',{name:'Replace file'}).click();await editor.waitFor({state:'hidden'})
    assert.equal(writes.at(-1).body.number,'44')
    const editButton=page.getByRole('button',{name:`Edit ${book.name}`,exact:true})
    await editButton.click();await editor.getByLabel('Description').fill('New description')
    assert.equal(await editor.getByLabel('Source name').count(),0)
    assert.equal(await editor.getByLabel('Role').locator('option[value=history],option[value=transcript]').count(),0)
    assert.equal(await editor.getByLabel('Excluded heading paths').inputValue(),'Secret chapter')
    await editor.getByLabel('Relation',{exact:true}).selectOption('references');await editor.getByLabel('Related assignment').selectOption(history.id)
    await editor.getByLabel('Excluded heading paths').fill('Secret chapter\r\n\r\nAnother/private heading')
    await editor.getByRole('button',{name:'Save assignment'}).click();await editor.waitFor({state:'hidden'})
    assert.equal(writes.at(-1).body.source.restricted,'Secret chapter\nAnother/private heading');assert.equal(writes.at(-1).body.source.target,history.id)
    await page.getByText('2 excluded heading paths',{exact:false}).waitFor()
    await editButton.click();assert.equal(await editor.getByLabel('Excluded heading paths').inputValue(),'Secret chapter\nAnother/private heading');await editor.getByLabel('Description').fill('Unsaved draft')
    sources=[{...sources[0],revision:3},...sources.slice(1)]
    await page.getByRole('button',{name:'Refresh library'}).click()
    await editor.getByRole('alert').filter({hasText:'This assignment changed'}).waitFor()
    assert.equal(await editor.getByLabel('Description').inputValue(),'Unsaved draft');assert.equal(await editor.getByRole('button',{name:'Save assignment'}).isDisabled(),true)
    accept=true;await editor.getByRole('button',{name:'Cancel'}).click();accept=false
    await page.getByRole('button',{name:`Replace ${book.name}`,exact:true}).click()
    await checkSizeLimits('Replacement file','Replace file')
    await editor.getByLabel('Replacement file').setInputFiles({name:'replacement.pdf',mimeType:'application/pdf',buffer:Buffer.from('synthetic PDF')})
    await editor.getByRole('button',{name:'Replace file'}).click();await editor.waitFor({state:'hidden'})
    assert.equal(writes.at(-1).body.revision,'3');assert.equal(writes.at(-1).body.id,book.id)
    await page.getByRole('button',{name:`Share ${clean.name}`,exact:true}).click()
    await editor.getByLabel('Destination campaign').selectOption(destination.id);await editor.getByRole('button',{name:'Share book'}).click();await editor.waitFor({state:'hidden'})
    assert.deepEqual(writes.at(-1).body,{campaign:campaign.id,id:clean.id,revision:1,destination:destination.id})
    await page.getByRole('button',{name:'Discover vault sources'}).click();await editor.getByRole('checkbox',{name:/Aggregate history/}).waitFor()
    const importSelected=editor.getByRole('button',{name:'Import selected'});assert.equal(await importSelected.isDisabled(),true)
    await editor.getByRole('button',{name:'Select all'}).click();await editor.getByText('7 selected').waitFor()
    await editor.getByRole('checkbox',{name:/Aggregate history/}).uncheck();await editor.getByText('6 selected').waitFor()
    await editor.getByText(/New nonhistorical sources are imported disabled/).waitFor()
    await importSelected.click();await editor.waitFor({state:'hidden'});assert.deepEqual(writes.at(-1).body.paths,books.map(i=>i.path))
    await page.getByRole('button',{name:'Discover vault sources'}).click();await editor.getByRole('checkbox',{name:/Aggregate history/}).waitFor()
    await editor.getByRole('button',{name:'Select all'}).click();await editor.getByText('7 selected').waitFor()
    await importSelected.click();await editor.waitFor({state:'hidden'});assert.deepEqual(writes.at(-1).body.paths,items.map(i=>i.path))
    const future=page.locator('.library-list li').filter({has:page.getByRole('heading',{name:'Future volume.pdf',exact:true})})
    await future.getByText('Adventure · Disabled · Revision 1').waitFor()
    await future.getByRole('button',{name:'Edit Future volume.pdf'}).click();await editor.getByLabel('Scope').selectOption('current')
    await editor.getByRole('button',{name:'Save assignment'}).click();await future.getByText('Adventure · Current · Revision 2').waitFor()
    await page.getByRole('button',{name:'Discover vault sources'}).click()
    await editor.getByRole('checkbox',{name:/Future volume.pdf.*Re-import/}).check()
    await editor.getByRole('button',{name:'Import selected'}).click();await editor.waitFor({state:'hidden'})
    await future.getByText('Adventure · Current · Revision 2').waitFor()
    await page.getByLabel('Search words').fill('atlas');searchDenied=true;await page.getByRole('button',{name:'Search',exact:true}).click()
    await page.getByRole('alert').filter({hasText:'Search temporarily unavailable'}).waitFor();searchDenied=false
    await page.getByRole('button',{name:'Search',exact:true}).click();await page.getByText('1 citation for “atlas”').waitFor()
    await page.getByRole('button',{name:`Preview page 2: ${book.name}`,exact:true}).click();await page.locator('.library-preview').waitFor({state:'visible'})
    const pageNumber=page.getByLabel('Page number'), showPage=page.getByRole('button',{name:'Show page'})
    await pageNumber.fill('2000');await showPage.click();await page.locator('.library-preview[src$="&page=2000"]').waitFor({state:'visible'})
    for(const invalid of ['2001','0']) {
      await pageNumber.fill(invalid);await showPage.click()
      assert.equal(await pageNumber.evaluate(e=>e.validity.valid),false)
      assert.ok((await page.locator('.library-preview').getAttribute('src')).endsWith('&page=2000'))
      assert.ok(!reads.some(u=>new URL(u).searchParams.get('page')===invalid))
    }
    await page.getByLabel('Page number').fill('99');await page.getByRole('button',{name:'Show page'}).click();await page.getByRole('alert').filter({hasText:'Page preview unavailable'}).waitFor()
    await page.getByLabel('Page number').fill('1');await page.getByRole('button',{name:'Show page'}).click();await page.locator('.library-preview').waitFor({state:'visible'})
    assert.equal(await page.locator('.library-preview').getAttribute('src'),'/api/library/file?campaign=campaign+%26+one&id=book%261&revision=4&page=1')
    const downloaded=page.waitForEvent('download')
    await page.getByRole('region',{name:'Page preview'}).getByRole('link',{name:'Download original'}).click()
    assert.equal((await downloaded).suggestedFilename(),'fixture.txt')
    for(const width of [1280,390,320]) {
      await page.setViewportSize({width,height:900})
      const measurements=await page.evaluate(()=>({width:document.documentElement.clientWidth,scroll:document.documentElement.scrollWidth,controls:[...document.querySelectorAll('.library button,.library input,.library select')].filter(e=>e.getClientRects().length).map(e=>e.getBoundingClientRect().height)}))
      assert.ok(measurements.scroll<=measurements.width,JSON.stringify(measurements));assert.ok(measurements.controls.every(h=>h>=44))
    }
    await page.getByRole('button',{name:'Close preview'}).click()
    denied=true;await page.getByRole('button',{name:'Refresh library'}).click();await page.getByRole('alert').filter({hasText:'Library permission denied'}).waitFor();assert.equal(await upload.isDisabled(),true);assert.equal(await page.getByRole('button',{name:`Edit ${book.name}`}).count(),0)
    denied=false;await page.getByRole('button',{name:'Refresh library'}).click();await editButton.waitFor()
    stale=true;for(const stream of streams)stream.write('data: {}\n\n');await page.getByText('Updates interrupted',{exact:true}).waitFor();assert.equal(await upload.isDisabled(),true)
    stale=false;for(const stream of streams)stream.write('data: {}\n\n');await page.getByText('Live updates',{exact:true}).waitFor()
    await nav.getByRole('link',{name:'Models',exact:true}).click();await page.getByRole('heading',{name:'Model settings',exact:true}).waitFor();await page.getByText('Live updates',{exact:true}).waitFor()
    const connectionSelect=page.getByRole('combobox',{name:'Premium connection',exact:true}), model=page.getByLabel('Premium model')
    assert.equal(await page.getByRole('combobox',{name:'Approved connection',exact:true}).count(),0)
    assert.deepEqual(await Promise.all(['Premium','Standard','Economy'].map(name=>page.getByRole('combobox',{name:`${name} connection`,exact:true}).inputValue())),[connection,connection,connection])
    await model.fill('')
    await page.getByText('Premium model is required.',{exact:true}).waitFor()
    assert.equal(await model.getAttribute('aria-invalid'),'true')
    const compare=page.getByRole('button',{name:'Compare changes'})
    assert.equal(await compare.isDisabled(),true)
    for(const width of [320,390,1440]) {
      await page.setViewportSize({width,height:900})
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=document.documentElement.clientWidth),`Models overflow at ${width}px`)
      for(const control of [connectionSelect,model]) {
        const {x,width:controlWidth,height}=await control.boundingBox()
        assert.ok(x>=0 && x+controlWidth<=width && height>=44,`Model control clips or is too short at ${width}px`)
      }
      await model.focus();await page.keyboard.press('Tab')
      assert.equal(await page.getByLabel('Premium reasoning effort').evaluate(e=>document.activeElement===e && e.matches(':focus-visible') && getComputedStyle(e).outlineStyle==='solid'),true)
    }
    await page.keyboard.press('Shift+Tab');assert.equal(await model.evaluate(e=>document.activeElement===e),true)
    await model.fill('verify-fixture');assert.equal(await model.getAttribute('aria-invalid'),null)
    assert.equal(await connectionSelect.inputValue(),connection)
    await compare.click()
    await page.getByRole('region',{name:'Review changes'}).getByText('verify-fixture',{exact:true}).waitFor()
    accept=true;await page.getByRole('button',{name:'Confirm and save revision'}).click();accept=false
    await page.getByText('Model configuration saved.',{exact:true}).waitFor()
    assert.equal(models.tiers.premium.model,'verify-fixture')
    assert.equal(models.connection,connection)
    assert.ok(!reads.some(u=>u.includes('/research')))
    await nav.getByRole('link',{name:'Sessions',exact:true}).click();await page.getByRole('heading',{name:'Sessions',exact:true}).waitFor();await page.getByText('Live updates',{exact:true}).waitFor();await page.getByRole('link',{name:'Open Fixture North session 2'}).click();await page.getByRole('heading',{name:'Session workbench'}).waitFor();await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByText('GM only · Research trace',{exact:true}).click();await page.getByRole('alert').filter({hasText:'GM permission required'}).waitFor();researchDenied=false
    await page.getByRole('button',{name:'Retry research'}).click();await page.getByText('Secret fixture note',{exact:true}).waitFor();await page.getByText('Secret fixture memory',{exact:true}).waitFor()
    await nav.getByRole('link',{name:'Activity',exact:true}).click();await page.getByRole('heading',{name:'Activity',exact:true}).waitFor();assert.equal(await page.getByText('Secret fixture note',{exact:true}).count(),0)
    assert.deepEqual(errors,[])
  } finally {releaseUpload();await browser?.close();for(const stream of streams)stream.end();await new Promise(r=>server.close(r))}
})
