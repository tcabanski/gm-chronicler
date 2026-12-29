import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Isolated fixture only. CHROME_BIN can point to a locally installed Chromium.
test('ledger flow, responsive sizing, conflict and private release safety', async () => {
  const run = {id:'fixture',campaign:'The Long Road Through the Mountains of the North',slot:'Friday table',date:'2026-12-18',number:12,status:'held',reason:'Review the local draft',version:2,source:{recording:'fixture.zip',voices:['GM','Player'],tracks:[{id:'1',name:'GM'},{id:'2',name:'Player'}]},mapping:{GM:'1',Player:'2'},documents:[{kind:'full',text:'The party entered the keep.',revision:1,state:'held',used:1,max:3,findings:['A name is unverified.'],review:{verdict:'minor'}},{kind:'teaser',text:'A new journey.',revision:1,state:'accepted',used:1,max:3,findings:[]}],receipts:[],modelRevision:'a'.repeat(64),approved:false,private:true}
  const snapshot = {runs:[run, ...['waiting','running','releasing','approved'].map(status=>({...run,id:status,campaign:`Fixture ${status}`,status,approved:status==='approved'}))],automation:false,testMode:true,events:[{sequence:1,run:run.id,at:'2026-12-18T14:00:00Z',stage:'review',detail:'Draft ready for editing'}],sequence:1,nextScan:'2026-12-22T01:00:00Z',csrf:'fixture-token',modelsRevision:'a'.repeat(64)}
  const endpoint = 'https://example.invalid/v1/chat/completions'
  let models = {revision:snapshot.modelsRevision,format:'models',connections:[endpoint],models:{writing:{connection:endpoint,model:'standard-fixture',reasoningEffort:'medium'},analysisReview:{connection:endpoint,model:'premium-fixture',reasoningEffort:'high'}},overrides:[{scope:'writer',tier:'writing',fields:['max_tokens']}]}
  let preferences = {revision:snapshot.modelsRevision,format:'models',writable:true,preferences:{full:'',snarky:'',dramatic:'',limerick:'',cumulative:'',teaser:''},inherited:{snarky:'Variant house style.'}}
  const route = model => ({endpoint,model,reasoningEffort:'medium',maxTokens:4000,contextTokens:128000})
  const workflow = {scope:'effective',revision:snapshot.modelsRevision,format:'models',notice:'Effective configuration for new work today. It does not describe what any existing session used.',usageNotice:'Configured workflow only. Model receipts in session processing show what a session actually requested and returned.',limits:{timeoutSeconds:240,maxResponseBytes:2097152,wholeInputBytes:400000,defaultMaxRewrites:2,chronicleContextWords:1200},fileOnlyOverrides:[{scope:'documents.teaser.writer',tier:'writing',fields:['model']}],administratorStylePreferences:{teaser:'Keep teaser short.'},stages:[{id:'input',label:'Input',order:1,enabled:true,steps:[{id:'intake',name:'Recording intake and speaker mapping',enabled:true}]},{id:'evidence-research',label:'Evidence & research',order:2,enabled:true,steps:[{id:'evidence-extraction',name:'Evidence window extraction',role:'evidence',route:route('premium-fixture'),promptVersion:'evidence-v1',enabled:true}]},{id:'verify',label:'Verification',order:3,enabled:true,conditional:true,condition:'Whole-session verifier route configured',steps:[{id:'verify-ledger',name:'Independent ledger verification',role:'verifier',route:route('premium-fixture'),promptVersion:'verifier-v1',enabled:true}]},{id:'full-writing',label:'Full writing, review & rewrites',order:4,enabled:true,documents:[{kind:'full',label:'Full',required:true,writer:route('standard-fixture'),reviewer:route('premium-fixture'),writerPromptVersion:'writer-v1',reviewerPromptVersion:'reviewer-v1',rewriteLimit:2,acceptancePolicy:'accept_with_warnings'}]},{id:'compression-comparison',label:'Compression & comparison',order:5,enabled:true,conditional:true,condition:'After an accepted full review when safe shortening is available'},{id:'derivatives',label:'Derivatives',order:6,enabled:true,steps:[{id:'limerick-candidates',name:'Limerick candidates',role:'writer',route:route('standard-fixture'),promptVersion:'limerick-candidates-v1',enabled:true},{id:'limerick-selection',name:'Limerick selection',role:'reviewer',route:route('premium-fixture'),promptVersion:'limerick-selection-v1',enabled:true}],documents:[{kind:'teaser',label:'Teaser',required:true,writer:route('teaser-fixture'),reviewer:route('premium-fixture'),writerPromptVersion:'writer-v1',reviewerPromptVersion:'reviewer-v1',rewriteLimit:1,acceptancePolicy:'hold',stylePreference:true,writerEscalations:[{fromRewrite:1,route:route('premium-fixture'),writerPromptVersion:'writer-v1-escalated'}]}]},{id:'operator-correction',label:'Operator correction',order:7,enabled:true,conditional:true,condition:'Operator correction directions are supplied and a correction route is configured'},{id:'pdfs',label:'PDFs',order:8,enabled:true,steps:[{id:'pdf-render',name:'Document PDF rendering',enabled:true}]}]}
  workflow.stages.forEach(stage=>{if(stage.order>=4)stage.order++})
  const fullWriting = workflow.stages.find(stage=>stage.id==='full-writing')
  fullWriting.steps = [{id:'full-writer',name:'Initial full recap writer',role:'writer',route:{...route('standard-fixture'),reasoningEffort:'low',temperature:0.7},promptVersion:'writer-v1',enabled:true,description:'Writes the initial full recap using the effective creative drafting route.'},{id:'full-edit-writer',name:'Standard edit and rewrite writer',role:'writer',route:route('standard-fixture'),promptVersion:'writer-v1',enabled:true,conditional:true,condition:'Targeted edits or rewrites are requested',description:'Applies standard targeted edits and rewrites without creative drafting overrides.'},{id:'full-reviewer',name:'Independent full review',role:'reviewer',route:route('premium-fixture'),promptVersion:'reviewer-v1',enabled:true}]
  workflow.stages.splice(3,0,{id:'outline',label:'Outline',order:4,enabled:true,conditional:true,condition:'Whole-session verifier route configured; applies to new whole-session runs only',description:'Builds, independently reviews and applies targeted fixes to a factual outline before full writing. Configured conditional steps are not retrospective execution evidence for older pinned runs.',steps:[{id:'outline-draft',name:'Outline draft',role:'analyst',route:route('premium-fixture'),promptVersion:'outline-v1',enabled:true,conditional:true,condition:'Whole-session verifier route configured',description:'Drafts the factual outline from verified facts.'},{id:'outline-review',name:'Outline review',role:'reviewer',route:route('premium-fixture'),promptVersion:'outline-review-v1',enabled:true,conditional:true,condition:'Outline candidate saved',description:'Independently checks the outline.'},{id:'outline-rewrite',name:'Outline targeted fix',role:'analyst',route:route('premium-fixture'),promptVersion:'outline-v1',enabled:true,conditional:true,condition:'Review findings and rewrite budget remain',description:'Applies targeted outline fixes.'}]})
  const processingFor = id => ({run:{id,campaign:id===run.id?run.campaign:'Fixture '+id,number:run.number,date:run.date,status:run.status,reason:run.reason,approved:run.approved,modelRevision:run.modelRevision,documents:[{kind:'full',state:'held',revision:1,usedRewrites:1,maxRewrites:3,findings:['A name is unverified.']},{kind:'teaser',state:'accepted',revision:1,usedRewrites:1,maxRewrites:3}]},configuration:{scope:'run-pinned',revision:run.modelRevision,currentRevision:snapshot.modelsRevision,matchesCurrent:true,status:'available',workflow:{...workflow,scope:'run-pinned',notice:'Model configuration pinned to this session. It may differ from the effective configuration for new work today.'}},timeline:{events:[{sequence:1,at:'2026-12-18T14:00:00Z',stage:'model usage',category:'usage',label:'Model call receipt',outcome:'HTTP 200 receipt recorded; later stage diagnostics determine acceptance',promptVersion:'writer-v1',legacyReceipt:true,unavailable:['Operation and document correlation not recorded (older receipt)'],usage:{role:'writer',configuredModel:'standard-fixture',providerReportedModel:'provider-fixture',reasoningEffort:'medium',temperature:0.7,promptVersion:'writer-v1',promptTokens:null,outputTokens:null,totalTokens:null,httpStatus:200,elapsedMs:120}},{sequence:2,at:'2026-12-18T14:01:00Z',stage:'attention',category:'failure',label:'Attention',outcome:'Work stopped or held; see session status and hold details',unavailable:['Free-form attention detail is not copied into the processing timeline']}],after:0,limit:100,hasMore:false,truncated:false}})
  const streams = new Set(), writes=[]
  let campaigns = null // Legacy fixture initially has no campaign directory.
  let linkedSessions = [{id:'session-12',number:12,date:'2026-12-18',title:'A long journey through the northern mountains and beyond the forgotten keep'}]
  let sessionsUnavailable = false, importUnavailable = false, testModeFailure = ''
  let preview = {state:'Ready',number:13,startsAt:'2026-12-25T19:30:00Z',title:{action:'update',current:'Old title',proposed:'New title'},teaser:{action:'keep',current:'Current teaser',proposed:'Current teaser'},token:'preview-token-ready'}
  let previewFailures = 0
  const previewRequests = []
  const server = createServer(async (req,res) => {
    const url = new URL(req.url,'http://localhost')
    if (url.pathname === '/api/events') {
      res.writeHead(200,{'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': contact\n\n');streams.add(res);req.on('close',()=>streams.delete(res));return
    }
    if (url.pathname.startsWith('/api/')) {
      res.setHeader('Content-Type','application/json')
      if (req.method === 'GET') {
        const previewMatch = /^\/api\/runs\/([^/]+)\/next-preview$/.exec(url.pathname)
        if(previewMatch) {
          previewRequests.push(decodeURIComponent(previewMatch[1]))
          if(previewFailures > 0){previewFailures--;res.statusCode=503;return res.end(JSON.stringify({error:'Scheduler preview unavailable'}))}
          return res.end(JSON.stringify(preview))
        }
        if(url.pathname === '/api/campaigns' && campaigns) return res.end(JSON.stringify(campaigns))
        if(url.pathname === '/api/campaigns/linked-fixture/sessions') {
          if(sessionsUnavailable){res.statusCode=503;return res.end(JSON.stringify({error:'Scheduler offline'}))}
          return res.end(JSON.stringify(linkedSessions))
        }
        if(url.pathname === '/api/campaigns/empty-fixture/sessions') return res.end('[]')
        const processingMatch = /^\/api\/runs\/([^/]+)\/processing$/.exec(url.pathname)
        if(processingMatch) return res.end(JSON.stringify(processingFor(decodeURIComponent(processingMatch[1]))))
        if(url.pathname === '/api/workflow') return res.end(JSON.stringify(workflow))
        if(url.pathname === '/api/models') return res.end(JSON.stringify(models))
        if(url.pathname === '/api/models/preferences') return res.end(JSON.stringify({...preferences,revision:models.revision}))
        return res.end(JSON.stringify(snapshot))
      }
      assert.equal(req.headers['x-csrf-token'],snapshot.csrf)
      const raw = await Array.fromAsync(req);const body = Buffer.concat(raw).toString();writes.push({path:url.pathname,body})
      if (url.pathname === '/api/campaigns') {
        const update = JSON.parse(body)
        const current = campaigns.local.find(c=>c.id===update.id)
        if(current && current.revision!==update.revision){res.statusCode=409;return res.end(JSON.stringify({error:'Campaign revision changed'}))}
        if(!current){assert.ok(!('id' in update));assert.ok(!('revision' in update))}
        const saved = {...update,id:current?.id ?? 'standalone-fixture',revision:(current?.revision ?? 0)+1}
        campaigns.local = [saved,...campaigns.local.filter(c=>c.id!==saved.id)];return res.end(JSON.stringify(saved))
      }
      if (url.pathname === '/api/import') {
        if (body.includes('name="linkedId"') && importUnavailable) {res.statusCode=503;return res.end(JSON.stringify({error:'Import unavailable'}))}
        if (body.includes('name="standaloneId"') && !body.includes(`name="standaloneRevision"\r\n\r\n${campaigns.local[0].revision}\r\n`)) {res.statusCode=409;return res.end(JSON.stringify({error:'Campaign revision changed'}))}
        const field = name => body.match(new RegExp(`name="${name}"\\r\\n\\r\\n([^\\r\\n]*)\\r\\n`))?.[1]
        const linkedId = field('linkedId'), standaloneId = field('standaloneId')
        const imported = linkedId
          ? {...run,id:field('privateTest')==='true'?'linked-private-run':'linked-run',campaign:'Linked Expedition',private:field('privateTest')==='true',standalone:false,approved:false,status:'ready',reason:'',documents:[],version:1}
          : standaloneId
            ? {...run,id:'standalone-run',campaign:'Synthetic Expedition',standalone:true,private:false,destination:'Vault: Expedition; Standalone Discord; Foundry: example-world',approved:false,status:'review'}
            : {...run,id:'private-run',campaign:field('campaign')||'Fixture campaign',private:true,standalone:false,approved:false,status:'held',version:1}
        snapshot.runs.push(imported)
        return res.end(JSON.stringify(imported))
      }
      if (url.pathname === '/api/models') {
        const update = JSON.parse(body)
        assert.equal(update.revision,models.revision);assert.equal(update.confirm,undefined);assert.equal(update.tiers,undefined)
        models={...models,revision:'b'.repeat(64),format:'models',connections:models.connections,models:update.models}
        snapshot.modelsRevision=models.revision
        return res.end(JSON.stringify({revision:models.revision,overrides:models.overrides}))
      }
      if (url.pathname === '/api/models/preferences') {
        const update = JSON.parse(body)
        assert.equal(update.revision,models.revision)
        const next = {...preferences.preferences}
        for(const [format,value] of Object.entries(update.preferences)) next[format]=value===null?'':String(value)
        preferences={...preferences,revision:models.revision,preferences:next}
        return res.end(JSON.stringify(preferences))
      }
      if (url.pathname === '/api/settings/test-mode') {
        if (testModeFailure) {const error = testModeFailure; testModeFailure = ''; res.statusCode = 409; return res.end(JSON.stringify({error}))}
        const enabled = JSON.parse(body)
        assert.equal(typeof enabled, 'boolean')
        snapshot.testMode = enabled; snapshot.testModeBlocked = ''
        return res.end(JSON.stringify({testMode:enabled,testModeBlocked:''}))
      }
      if (url.pathname.endsWith('/action')) {const target=snapshot.runs.find(r=>r.id===url.pathname.split('/')[3]);const action=JSON.parse(body);assert.equal(action.version,target.version);assert.ok(action.actionId.length>12);if(action.action==='edit'){const doc=target.documents.find(d=>d.kind===action.kind);assert.equal(action.revision,doc.revision);doc.text=action.text;doc.revision++}else if(action.action==='accept'){target.documents[0].state='accepted with warnings'}else if(action.action==='approve'){assert.ok(!target.standalone || (!target.private && !snapshot.testMode));target.approved=true;target.status='approved'}else if(action.action==='map'){target.mapping=action.mapping;target.status='ready'}else if(action.action==='generate'){target.status='running'}else if(action.action==='retry evidence'){assert.equal(target.canRetryEvidence,true);target.status='ready';target.canRetryEvidence=false;target.reason='Evidence checkpoint saved. Drafting paused.'};target.version++}
      return res.end('{}')
    }
    const path = resolve(process.env.UI_DIST || 'dist',`.${url.pathname === '/' ? '/index.html' : url.pathname}`)
    try {const content = await readFile(path);res.setHeader('Content-Type',path.endsWith('.js')?'text/javascript':path.endsWith('.css')?'text/css':'text/html');res.end(content)}catch {res.writeHead(404).end()}
  })
  await new Promise(resolve => server.listen(0,'127.0.0.1',resolve))
  let browser
  try {
    browser = await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium',headless:true,args:['--no-sandbox']})
    const page = await browser.newPage()
    let cancelDialog = false, confirmation = ''
    page.on('dialog', dialog => {confirmation = dialog.message(); return cancelDialog ? dialog.dismiss() : dialog.accept()})
    const errors=[];page.on('pageerror', e => errors.push(e.message))
    await page.goto(`http://127.0.0.1:${server.address().port}/`)
    await page.getByRole('status').filter({hasText:'Live updates'}).waitFor()
    await page.getByRole('heading',{name:'Morning report'}).waitFor()
    await page.getByText('Nightly disabled',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Scan now'}).isEnabled(),true)
    await page.getByRole('link',{name:'Attention 1'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    assert.equal(await page.locator('.ledger-list > li').count(),1)
    const settings = page.getByRole('link',{name:'Settings',exact:true})
    await page.waitForFunction(()=>document.activeElement === document.querySelector('main'))
    await settings.focus(); await page.keyboard.press('Enter')
    await page.getByRole('heading',{name:'Settings',exact:true}).waitFor()
    await page.getByText('Live updates',{exact:true}).waitFor()
    assert.equal(await settings.getAttribute('aria-current'),'page')
    await page.locator('.test-mode-settings').getByText('Test mode is enabled.').waitFor()
    assert.equal(await page.locator('dl').getByText('Test mode',{exact:true}).count(),0)
    await page.getByText('/config/config.toml',{exact:true}).waitFor()
    assert.ok(!(await page.locator('main').innerText()).includes(snapshot.csrf))
    async function widths() {
      for(const width of [320,390,768,1280,1440,1920,2560]) {
        await page.setViewportSize({width,height:900})
        const result=await page.evaluate(()=>({viewport:innerWidth,scroll:document.documentElement.scrollWidth,main:document.querySelector('main').getBoundingClientRect().width,short:[...document.querySelectorAll('button,input,select,textarea,summary,a.button')].filter(e=>e.getClientRects().length && e.getBoundingClientRect().height<44).map(e=>e.textContent),editor:document.querySelector('.document-editor')?.getBoundingClientRect().toJSON(),review:document.querySelector('.review-pane')?.getBoundingClientRect().toJSON(),steps:[...document.querySelectorAll('.model-step')].map(e=>e.getBoundingClientRect().toJSON()),preview:document.querySelector('.next-preview')?.getBoundingClientRect().toJSON()}))
        assert.equal(result.scroll,result.viewport,`horizontal overflow at ${width}`);assert.deepEqual(result.short,[],`short target at ${width}`)
        if(result.preview){assert.ok(result.preview.width>0,`preview width at ${width}`);assert.ok(result.preview.left>=0 && result.preview.right<=result.viewport,`preview overflow at ${width}`)}
        if (width >= 1440) {
          assert.equal(result.main,width,`fluid main at ${width}`)
          if(result.editor){assert.ok(result.editor.width >= width * .55);assert.ok(result.review.x >= result.editor.right);assert.equal(result.editor.y,result.review.y)}
          if(result.steps.length){assert.ok(result.steps[0].width >= (width-180)/3);assert.equal(result.steps[0].y,result.steps[2].y)}
        } else if(width<=768 && result.editor) assert.ok(result.review.y>=result.editor.bottom)
      }
    }
    await widths()
    const disableTestMode = page.getByRole('button',{name:'Disable Test mode',exact:true})
    assert.equal(await disableTestMode.isEnabled(),true)
    await page.getByText('Existing private imports stay private.',{exact:false}).waitFor()
    snapshot.testModeBlocked='Wait for in-progress session work or publication to finish before changing Test mode.'
    for(const stream of streams)stream.write('data: {"sequence":90}\n\n')
    await page.getByText(snapshot.testModeBlocked).waitFor()
    assert.equal(await page.getByText('Test mode was not changed.').count(),0)
    assert.equal(await disableTestMode.isDisabled(),true)
    await widths()
    // Clear busy without an SSE event: Settings refetches while snapshot reports blocked.
    snapshot.testModeBlocked=''
    await page.waitForFunction(()=>{const b=document.querySelector('.test-mode-settings button');return b && !b.disabled})
    testModeFailure='fixture save failed'
    await page.getByRole('button',{name:'Disable Test mode',exact:true}).click()
    const saveError = page.getByRole('alert').filter({hasText:'Test mode save failed'})
    await saveError.waitFor()
    assert.equal(await saveError.innerText(),'Test mode save failed (fixture save failed). Refresh the ledger to confirm the saved state before retrying.')
    assert.equal(snapshot.testMode,true)
    assert.equal(await page.getByRole('button',{name:'Disable Test mode',exact:true}).isEnabled(),true)
    await page.getByRole('button',{name:'Disable Test mode',exact:true}).click()
    await page.getByRole('button',{name:'Enable Test mode',exact:true}).waitFor()
    assert.equal(snapshot.testMode,false)
    await page.locator('.test-mode-settings').getByText(/Test mode is disabled/).waitFor()
    await page.getByRole('button',{name:'Enable Test mode',exact:true}).click()
    await page.getByRole('button',{name:'Disable Test mode',exact:true}).waitFor()
    assert.equal(snapshot.testMode,true)
    await widths()
    snapshot.automation=true; snapshot.testMode=false; snapshot.scanConfigured=true
    for(const stream of streams)stream.write('data: {"sequence":2}\n\n')
    await page.locator('.test-mode-settings').getByText('Test mode is disabled.').waitFor()
    await page.getByText('2026-12-22 · 01:00 UTC',{exact:true}).waitFor()
    await page.getByRole('link',{name:'Morning report',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await widths()
    const longCode = 'synthetic_code_'.repeat(30)
    const longDescription = 'Synthetic issue: ' + 'unbroken'.repeat(120)
    const findings = [{severity:'major',code:longCode,description:longDescription},{severity:'minor',code:'name_check',description:'Check the name.'},{severity:'minor',code:'date_check',description:'Check the date.'}]
    const suggestion = {severity:'suggestion',code:'wording',description:'Consider a shorter opening.'}
    const otherSession = snapshot.runs.find(r=>r.id==='waiting')
    Object.assign(otherSession,{campaign:run.campaign,number:13})
    snapshot.events.push(...[
      {kind:'full',revision:2,state:'accepted with warnings',highest:'major',findings:[...findings,suggestion,suggestion]},
      {kind:'teaser',revision:1,state:'held',highest:'minor',findings:[findings[1]]},
      {kind:'full',revision:1,state:'accepted',highest:'clean',findings:[]}
    ].map((review,i)=>({sequence:i+2,run:i===1?otherSession.id:run.id,at:'2026-12-18T14:00:00Z',stage:'review verdict',detail:'Duplicate verdict detail',review})))
    for(const stream of streams)stream.write('data: {"sequence":4}\n\n')
    await page.getByRole('link',{name:'Activity',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    const rows = page.locator('.activity > li')
    const majorRow = rows.filter({hasText:'Full · Revision 2'})
    const majorSummary = majorRow.locator('summary')
    await majorSummary.waitFor()
    assert.match(await majorSummary.innerText(),/Accepted with warnings · Highest: Major · 3 issues · 1 suggestion/)
    assert.match(await rows.nth(1).innerText(),/Teaser · Revision 1 · Held · Highest: Minor · 1 issue/)
    await rows.nth(1).getByRole('link',{name:`${run.campaign} · Session 13`,exact:true}).waitFor()
    await majorRow.getByRole('link',{name:`${run.campaign} · Session 12`,exact:true}).waitFor()
    assert.match(await rows.first().innerText(),/Full · Revision 1 · Accepted · Highest: Clean · 0 issues/)
    assert.equal(await rows.first().locator('details').count(),0)
    assert.equal(await rows.last().locator('details').count(),0)
    await rows.last().getByText('Draft ready for editing').waitFor()
    assert.equal(await page.getByText('Duplicate verdict detail').count(),0)
    assert.equal(await majorRow.getByText(longDescription,{exact:true}).isVisible(),false)
    await page.setViewportSize({width:320,height:900})
    await majorSummary.focus(); await page.keyboard.press('Tab'); await page.keyboard.press('Shift+Tab')
    assert.equal(await majorSummary.evaluate(e=>e===document.activeElement && getComputedStyle(e).outlineStyle==='solid'),true)
    await page.keyboard.press('Enter')
    for(const f of findings){await majorRow.getByText(f.code,{exact:true}).waitFor();await majorRow.getByText(f.description,{exact:true}).waitFor()}
    await majorRow.getByText(suggestion.description,{exact:true}).waitFor()
    assert.equal(await majorRow.locator('details li').count(),4)
    await widths()
    await majorSummary.focus(); await page.keyboard.press('Space')
    assert.equal(await majorRow.getByText(longDescription,{exact:true}).isVisible(),false)
    await widths()
    snapshot.events.push({sequence:5,run:run.id,at:'2026-12-18T14:01:00Z',stage:'review verdict',detail:'Duplicate verdict detail',review:{kind:'campaign so far',revision:1,state:'accepted',highest:'suggestion',findings:[suggestion,suggestion]}})
    for(const stream of streams)stream.write('data: {"sequence":5}\n\n')
    const advice = rows.filter({hasText:'Campaign so far · Revision 1'}).locator('summary')
    await advice.waitFor()
    assert.match(await advice.innerText(),/Accepted · Highest: Suggestion · 1 suggestion · Optional advice; no rewrite required/)
    await advice.focus(); await page.keyboard.press('Space')
    assert.equal(await advice.locator('..').locator('li').count(),1)
    await widths()
    if(process.env.SCREENSHOT_DIR){await page.setViewportSize({width:390,height:900});await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-advice-mobile.png`,fullPage:true})}
    const beforeActivity = writes.length
    await majorRow.getByRole('link',{name:run.campaign,exact:false}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Session workbench'}).waitFor()
    assert.equal(writes.length,beforeActivity)
    await page.getByRole('link',{name:/Processing details/}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Processing workflow',exact:true}).waitFor()
    await page.getByText('Run-pinned configuration',{exact:true}).waitFor()
    await page.getByText('Document holds and rewrite counts',{exact:true}).waitFor()
    const effectiveWorkflow = page.locator('section[aria-labelledby="effective-workflow-title"]')
    await effectiveWorkflow.getByRole('heading',{name:'Outline',exact:true}).waitFor()
    await effectiveWorkflow.getByText('Outline targeted fix',{exact:true}).waitFor()
    await page.getByText('No outline events are recorded for this session',{exact:false}).waitFor()
    await page.getByText('not applied retrospectively',{exact:false}).first().waitFor()
    const initialWriting = effectiveWorkflow.locator('li.processing-card').filter({hasText:'Initial full recap writer'})
    await initialWriting.getByText('0.7',{exact:true}).waitFor()
    const standardEdit = effectiveWorkflow.locator('li.processing-card').filter({hasText:'Standard edit and rewrite writer'})
    await standardEdit.waitFor()
    assert.equal(await standardEdit.getByText('Temperature',{exact:true}).count(),0)
    await page.getByText(endpoint,{exact:true}).first().waitFor()
    await page.getByText('HTTP 200 receipt recorded; later stage diagnostics determine acceptance').waitFor()
    await page.getByText('Technical details · event #1',{exact:true}).click()
    await page.getByText('Older receipt: operation or document correlation may be unavailable.').waitFor()
    assert.equal(await page.locator('.processing-event').filter({hasText:'Technical details · event #1'}).getByText('Temperature',{exact:true}).count(),1)
    await page.locator('.processing-event').filter({hasText:'Technical details · event #1'}).getByText('0.7',{exact:true}).waitFor()
    await widths()
    assert.equal(writes.length,beforeActivity)
    await page.getByRole('link',{name:/Open session workbench/}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Session workbench'}).waitFor()
    assert.equal(writes.length,beforeActivity)
    const reviewPane = page.getByRole('region',{name:'Document review'})
    await reviewPane.getByText('Highest: Minor',{exact:true}).waitFor()
    await reviewPane.locator('summary').click()
    await reviewPane.getByText('A name is unverified.').waitFor()
    const originalReview = run.documents[0].review
    const originalFindings = run.documents[0].findings
    // Go copies each structured finding into d.Findings using this exact format.
    run.documents[0].review = {verdict:'minor',findings:[{...findings[1],verified:false}]}
    run.documents[0].findings = ['minor / name_check: Check the name.']
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":5}\n\n')
    await page.getByText(`Run version ${run.version}`,{exact:true}).waitFor()
    assert.match(await reviewPane.locator('summary').innerText(),/^Highest: Minor · 1 issue$/)
    assert.equal(await reviewPane.getByText('Verdict: Minor').count(),0)
    if(!(await reviewPane.locator('details').evaluate(e=>e.open))) await reviewPane.locator('summary').click()
    await reviewPane.getByText('Check the name.',{exact:true}).waitFor()
    assert.equal(await reviewPane.locator('li').count(),1)
    const mechanicalFinding = 'Mechanical check: each stanza must contain exactly five lines'
    run.documents[0].review = {verdict:'clean',findings:[]}
    run.documents[0].findings = [mechanicalFinding]
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":6}\n\n')
    await reviewPane.getByText('Highest: Major',{exact:true}).waitFor()
    await reviewPane.getByText('Verdict: Clean',{exact:true}).waitFor()
    if(!(await reviewPane.locator('details').evaluate(e=>e.open))) await reviewPane.locator('summary').click()
    await reviewPane.getByText(mechanicalFinding).waitFor()
    run.documents[0].review = {verdict:'minor',findings:findings.map(f=>({...f,severity:'minor',verified:false}))}
    run.documents[0].findings = [mechanicalFinding,longDescription]
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":7}\n\n')
    await reviewPane.getByText('Highest: Major · 4 issues',{exact:false}).waitFor()
    await reviewPane.getByText(longDescription,{exact:true}).waitFor()
    await widths()
    run.documents[0].review = undefined
    run.documents[0].findings = ['Validation failed: invalid review response.']
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":8}\n\n')
    await reviewPane.getByText('Highest: Not recorded',{exact:true}).waitFor()
    await reviewPane.getByText('Validation failed: invalid review response.').waitFor()
    assert.equal(await reviewPane.locator('details').count(),0)
    await widths()
    run.documents[0].review = originalReview
    run.documents[0].findings = originalFindings
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":9}\n\n')
    await reviewPane.getByText('Highest: Minor',{exact:true}).waitFor()
    const continuation = {kind:'campaign so far',continuation:true,text:'The party crossed the pass.',revision:1,state:'accepted',used:0,max:3,findings:['suggestion / wording: Consider a shorter opening.','Suggestion: Add a transition.','Suggestion: Add a transition.'],review:{verdict:'suggestion',findings:[suggestion,suggestion]}}
    run.documents.push(continuation)
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":10}\n\n')
    await page.getByRole('button',{name:'Campaign so far · Accepted'}).click()
    const note = page.getByText('The editor shows only the new campaign passage. The PDF includes previous campaign history.')
    await note.waitFor()
    const passage = page.getByRole('textbox',{name:'Document text'})
    assert.equal(await passage.inputValue(),continuation.text)
    assert.equal(await passage.getAttribute('aria-describedby'),'continuation-note')
    const adviceSummary = reviewPane.locator('summary')
    assert.match(await adviceSummary.innerText(),/Highest: Suggestion · 2 suggestions · Optional advice; no rewrite required/)
    await adviceSummary.focus(); await page.keyboard.press('Enter')
    assert.equal(await reviewPane.locator('li').count(),2)
    assert.equal(await page.getByRole('button',{name:'Rewrite draft'}).isDisabled(),true)
    assert.equal(await page.getByRole('button',{name:'Accept warnings'}).isDisabled(),true)
    await widths()
    if(process.env.SCREENSHOT_DIR){for(const width of [320,1440]){await page.setViewportSize({width,height:900});await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-continuation-${width}.png`,fullPage:true})}}
    await passage.fill('The party crossed the snowy pass.')
    assert.equal(await page.getByRole('button',{name:'Save edited draft'}).isEnabled(),true)
    await page.getByRole('button',{name:'Save edited draft'}).click()
    const edit = JSON.parse(writes.at(-1).body)
    assert.equal(edit.action,'edit');assert.equal(edit.kind,'campaign so far');assert.equal(edit.text,'The party crossed the snowy pass.')
    await page.getByText('Action recorded. Check the updated session below.').waitFor()
    continuation.review = undefined
    continuation.findings = ['suggestion / wording: Consider a shorter opening.','Suggestion: wording: Consider a shorter opening.']
    run.version++
    for(const stream of streams)stream.write('data: {"sequence":11}\n\n')
    await page.getByText(`Run version ${run.version}`,{exact:true}).waitFor()
    assert.match(await adviceSummary.innerText(),/Highest: Suggestion · 1 suggestion · Optional advice/)
    continuation.review = {verdict:'minor',findings:[suggestion,findings[1]]}
    continuation.findings = ['suggestion / wording: Consider a shorter opening.',`minor / ${findings[1].code}: ${findings[1].description}`]
    continuation.state = 'held';run.version++
    for(const stream of streams)stream.write('data: {"sequence":12}\n\n')
    await reviewPane.getByText('Highest: Minor',{exact:true}).waitFor()
    assert.match(await adviceSummary.innerText(),/1 issue · 1 suggestion/)
    continuation.findings.push('major: Missing fact.');run.version++
    for(const stream of streams)stream.write('data: {"sequence":13}\n\n')
    await reviewPane.getByText('Highest: Major',{exact:true}).waitFor()
    assert.match(await adviceSummary.innerText(),/2 issues · 1 suggestion/)
    await widths()
    continuation.continuation = false;run.version++
    for(const stream of streams)stream.write('data: {"sequence":12}\n\n')
    await page.getByText(`Run version ${run.version}`,{exact:true}).waitFor()
    assert.equal(await note.count(),0)
    run.documents.pop();run.version++
    for(const stream of streams)stream.write('data: {"sequence":13}\n\n')
    await page.getByRole('link',{name:'Morning report',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    if(process.env.SCREENSHOT_DIR){await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-desktop.png`,fullPage:true});await page.setViewportSize({width:390,height:844});await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-mobile.png`,fullPage:true})}
    await page.getByRole('link',{name:'Open session workbench'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Session workbench'}).waitFor()
    await widths()
    // Check unsaved text in an independently reviewed derivative.
    await page.getByRole('button',{name:'Teaser · Accepted'}).click()
    const textarea=page.getByRole('textbox',{name:'Document text'})
    await textarea.fill('Local unsaved candidate')
    run.version++;run.documents[1].text='Remote candidate';run.documents[1].revision++
    for(const stream of streams)stream.write('data: {"sequence":2}\n\n')
    await page.getByText('This session changed while you were editing.',{exact:false}).waitFor()
    assert.equal(await textarea.inputValue(),'Local unsaved candidate');assert.equal(await page.getByRole('button',{name:'Save edited draft'}).isDisabled(),true)
    await page.getByRole('button',{name:'Discard changes'}).click()
    assert.equal(await textarea.inputValue(),'Remote candidate')
    await page.getByRole('button',{name:'Full · Held'}).click()
    await page.getByRole('textbox',{name:'Reason or rewrite instructions',exact:false}).fill('Verified harmless warning')
    await page.getByRole('button',{name:'Accept warnings'}).click()
    await page.getByRole('button',{name:'Approve private review'}).click()
    await page.getByText('Private review approved for this session.').waitFor()
    const release = page.getByRole('button',{name:'Release approved session'})
    assert.equal(await release.isDisabled(),true)
    assert.equal(await release.evaluate(e=>getComputedStyle(e).backgroundColor),'rgb(49, 39, 58)')
    assert.equal(await release.evaluate(e=>getComputedStyle(e).color),'rgb(197, 184, 201)')
    if(process.env.SCREENSHOT_DIR)await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-workbench.png`,fullPage:true})
    await page.getByRole('link',{name:'Models',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Model settings',exact:true}).waitFor()
    assert.equal(await page.getByRole('heading',{name:'Model roles',exact:true}).count(),0)
    assert.equal(await page.getByText('Advanced route overrides are preserved.',{exact:false}).count(),0)
    assert.equal(await page.getByRole('textbox',{name:'Model configuration (TOML)'}).count(),0)
    assert.equal(await page.locator('fieldset.tier-row').count(),2)
    assert.equal(await page.getByRole('button',{name:'Save changes'}).count(),0)
    const writingModel = page.getByRole('textbox',{name:'Writing model',exact:true})
    const analysisModel = page.getByRole('textbox',{name:'Analysis & review model',exact:true})
    const connections = ['Writing','Analysis & review'].map(label => page.getByRole('combobox', {name:`${label} model connection`, exact:true}))
    assert.equal(await page.getByRole('combobox', {name:'Approved connection', exact:true}).count(),0)
    for (const connection of connections) {
      assert.equal(await connection.count(),1)
      assert.equal(await connection.locator('option').count(),2)
      assert.equal(await connection.inputValue(),endpoint)
    }
    await writingModel.fill('')
    await page.getByText('Writing model is required.',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Save changes'}).isDisabled(),true)
    await writingModel.fill('standard-fixture')
    assert.equal(await page.getByRole('button',{name:'Save changes'}).count(),0)
    await analysisModel.fill('proposed-model')
    assert.equal(await page.getByRole('button',{name:'Compare changes'}).count(),0)
    assert.equal(await page.getByRole('button',{name:'Check connections'}).count(),0)
    assert.equal(await page.getByRole('region',{name:'Review changes'}).count(),0)
    assert.equal(await page.getByRole('button',{name:'Confirm and save revision'}).count(),0)
    await widths()
    await page.getByRole('button',{name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.',{exact:true}).waitFor()
    assert.equal(models.models.analysisReview.model,'proposed-model')
    assert.equal(models.models.writing.model,'standard-fixture')
    assert.deepEqual([models.models.writing.connection,models.models.analysisReview.connection],[endpoint,endpoint])
    assert.equal(writes.filter(w=>w.path==='/api/models').length,1)
    await analysisModel.fill('conflict-draft')
    models={...models,revision:'c'.repeat(64)};snapshot.modelsRevision=models.revision
    for(const stream of streams)stream.write('data: {"sequence":3}\n\n')
    await page.getByText('Another model revision is current.',{exact:false}).waitFor()
    assert.equal(await analysisModel.inputValue(),'conflict-draft')
    await page.getByRole('button',{name:'Load latest revision, keep my changes'}).click()
    await page.waitForFunction(()=>!document.body.innerText.includes('Another model revision is current.'))
    assert.equal(await analysisModel.inputValue(),'conflict-draft')
    await page.getByRole('button',{name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.',{exact:true}).waitFor()
    assert.equal(models.models.analysisReview.model,'conflict-draft')
    await widths()
    if(process.env.SCREENSHOT_DIR)await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-models.png`,fullPage:true})
    await page.getByRole('link',{name:/Technical details and effective routes in Processing/}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Processing workflow',exact:true}).waitFor()
    await page.getByText('Effective configuration for new work today. It does not describe what any existing session used.',{exact:true}).waitFor()
    await page.getByText(endpoint,{exact:true}).first().waitFor()
    await page.getByText('Limerick selection',{exact:true}).waitFor()
    await page.getByRole('link',{name:/Back to Models/}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Model settings',exact:true}).waitFor()
    await page.getByRole('navigation').getByRole('link',{name:'Import recording'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await widths()
    await page.getByText('SRT or VTT contains subtitles only',{exact:false}).waitFor()
    await page.getByLabel('Recording ZIP or subtitles').setInputFiles({name:'fixture.srt',mimeType:'text/plain',buffer:Buffer.from('1\n00:00:00,000 --> 00:00:01,000\nGM: Hello\n')})
    await page.getByLabel('Campaign').fill('Fixture campaign');await page.getByLabel('Slot reference (optional)').fill('Friday');await page.getByLabel('Session date').fill('2026-12-18');await page.getByLabel('Session number').fill('12')
    await page.getByRole('button',{name:'Import privately'}).click()
    await page.waitForURL(url=>url.searchParams.get('view')==='progress'&&url.searchParams.get('run')==='private-run')
    await page.getByText('Live updates',{exact:true}).waitFor()
    const privateUpload = writes.find(w=>w.path==='/api/import').body
    assert.ok(privateUpload.includes('fixture.srt'))
    assert.ok(!privateUpload.includes('standaloneId'))
    assert.ok(!privateUpload.includes('privateTest'))

    campaigns = {local:[],linked:[],scheduler:'disconnected'}
    const priorRuns = snapshot.runs; snapshot.runs=[]
    for(const stream of streams)stream.write('data: {"sequence":4}\n\n')
    await page.getByRole('link',{name:'Morning report',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('button',{name:'Scan for recordings'}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Scan now'}).isEnabled(),true)
    snapshot.scanConfigured=false
    for(const stream of streams)stream.write('data: {"sequence":5}\n\n')
    await page.getByRole('link',{name:'Open campaigns'}).waitFor()
    assert.equal(await page.getByRole('button',{name:/Scan now|Scan for recordings/}).count(),0)
    await page.getByText('Not configured',{exact:true}).waitFor()
    await widths()
    await page.getByRole('link',{name:'Open campaigns'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    snapshot.runs=priorRuns
    await page.getByText('Scheduler disconnected — not required for standalone campaigns.').waitFor()
    await page.waitForFunction(()=>document.activeElement === document.querySelector('main'))
    await page.getByRole('button',{name:'New standalone campaign'}).focus(); await page.keyboard.press('Enter')
    await page.waitForFunction(()=>document.activeElement === document.querySelector('.campaign-editor input'))
    await page.getByLabel('Campaign name').fill('Synthetic Expedition')
    await page.getByLabel('Obsidian folder').fill('Expedition')
    await page.getByLabel('Roster').fill('GM: Example\nPlayer: Example; character: Ranger')
    await page.getByLabel('Deliver notes to Discord').check()
    await page.getByLabel('Discord server ID').fill('123')
    await page.getByLabel('Discord notes channel ID').fill('456')
    await page.getByLabel('Post to Foundry').check()
    await page.getByLabel('Foundry world').fill('example-world')
    await page.getByText('RPG/Campaigns/Expedition',{exact:true}).waitFor()
    await widths()
    await page.getByRole('button',{name:'Save campaign'}).click()
    await page.getByText('Saved Synthetic Expedition.',{exact:false}).waitFor()
    assert.equal(campaigns.local[0].roster,'GM: Example\nPlayer: Example; character: Ranger')
    campaigns.scheduler='connected';campaigns.linked=[{id:'linked-fixture',name:'Linked Expedition'}]
    campaigns.local.push(...Array.from({length:12},(_,i)=>({...campaigns.local[0],id:`extra-${i}`,name:`Fixture campaign ${i}`,obsidianFolder:`Fixture ${i}`})))
    await page.getByRole('button',{name:'Refresh campaigns'}).click()
    await page.getByRole('heading',{name:'Linked Expedition'}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Edit Linked Expedition'}).count(),0)
    // Linked import: no stale slot or private/standalone metadata, even after outages.
    campaigns.linked.push({id:'empty-fixture',name:'Empty Expedition'})
    await page.getByRole('link',{name:'Import recording',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    const importType = page.getByLabel('Import type')
    await importType.selectOption('linked:linked-fixture')
    const sessionSelect = page.getByLabel('Linked session')
    const zip = page.getByLabel('Craig recording ZIP')
    const privateImport = page.getByRole('button',{name:'Process session'})
    const privateTest = page.getByRole('checkbox',{name:'Private test',exact:true})
    assert.equal(await privateTest.isChecked(),false)
    assert.equal(await privateTest.isEnabled(),true)
    await page.getByText('Processing starts after import; publication follows Scheduler policy and your installation settings.',{exact:false}).waitFor()
    await sessionSelect.selectOption('session-12')
    await page.getByText(`Session 12 · 2026-12-18 · ${linkedSessions[0].title}`,{exact:true}).last().waitFor()
    assert.equal(await page.getByLabel('Session date').isVisible(),false)
    assert.equal(await page.getByLabel('Session number').isVisible(),false)
    await zip.setInputFiles({name:'fixture.srt',mimeType:'text/plain',buffer:Buffer.from('synthetic')})
    await page.getByRole('alert').filter({hasText:'Choose a Craig ZIP'}).waitFor()
    assert.equal(await privateImport.isDisabled(),true)
    await zip.setInputFiles({name:'linked.zip',mimeType:'application/zip',buffer:Buffer.from('synthetic')})
    await widths()
    await sessionSelect.focus()
    assert.equal(await sessionSelect.evaluate(e=>getComputedStyle(e).outlineWidth),'3px')
    await importType.selectOption('linked:empty-fixture')
    await page.getByText('No completed numbered sessions available for this campaign.').waitFor()
    assert.equal(await privateImport.isDisabled(),true)
    sessionsUnavailable=true
    await importType.selectOption('linked:linked-fixture')
    await page.getByRole('alert').filter({hasText:'Could not load completed sessions'}).waitFor()
    assert.equal(await privateImport.isDisabled(),true)
    assert.equal(await zip.evaluate(e=>e.files[0]?.name),'linked.zip')
    await widths()
    sessionsUnavailable=false
    await page.getByRole('button',{name:'Retry sessions'}).click()
    assert.equal(await sessionSelect.inputValue(),'')
    assert.equal(await privateImport.isDisabled(),true)
    await sessionSelect.selectOption('session-12')
    const savedSessions=linkedSessions
    linkedSessions=[]
    await page.getByRole('button',{name:'Refresh sessions'}).click()
    await page.getByRole('alert').filter({hasText:'Previously selected session is no longer available'}).waitFor()
    assert.equal(await privateImport.isDisabled(),true)
    linkedSessions=savedSessions
    await page.getByRole('button',{name:'Refresh sessions'}).click()
    await sessionSelect.selectOption('session-12')
    campaigns.scheduler='unavailable'
    await page.getByRole('button',{name:'Refresh campaigns'}).click()
    await page.getByRole('alert').filter({hasText:'Linked campaign unavailable'}).waitFor()
    assert.equal(await privateImport.isDisabled(),true)
    campaigns.scheduler='connected'
    await page.getByRole('button',{name:'Refresh campaigns'}).click()
    await page.waitForFunction(()=>!document.querySelector('.intake-form button[type=submit]').disabled)
    importUnavailable=true
    await privateImport.click()
    await page.getByRole('alert').filter({hasText:'Import unavailable'}).waitFor()
    assert.equal(await zip.evaluate(e=>e.files[0]?.name),'linked.zip')
    assert.equal(await sessionSelect.inputValue(),'session-12')
    assert.deepEqual([...writes.at(-1).body.matchAll(/Content-Disposition: form-data; name="([^"]+)"/g)].map(m=>m[1]).sort(),['file','linkedId','linkedSlot','privateTest'])
    assert.ok(writes.at(-1).body.includes('name="privateTest"\r\n\r\nfalse\r\n'))
    assert.equal(await page.getByLabel('Optional dramatic recap').count(),0)
    importUnavailable=false
    await privateImport.click()
    await page.waitForURL(url=>url.searchParams.get('view')==='progress'&&url.searchParams.get('run')==='linked-run')
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('link',{name:/Open session workbench/}).click()
    await page.waitForURL(url=>url.searchParams.get('view')==='workbench'&&url.searchParams.get('run')==='linked-run')
    await page.getByText('Live updates',{exact:true}).waitFor()
    const linkedUpload=writes.filter(w=>w.path==='/api/import').at(-1).body
    assert.deepEqual([...linkedUpload.matchAll(/Content-Disposition: form-data; name="([^"]+)"/g)].map(m=>m[1]).sort(),['file','linkedId','linkedSlot','privateTest'])
    for(const [name,value] of Object.entries({linkedId:'linked-fixture',linkedSlot:'session-12',privateTest:'false'})) assert.ok(linkedUpload.includes(`name="${name}"\r\n\r\n${value}\r\n`))
    assert.ok(!linkedUpload.includes('name="autoPublish"'))
    await page.getByText('Speaker mapping is saved. No confirmation needed.',{exact:false}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Save speaker mapping'}).isDisabled(),true)
    const generate=page.getByRole('button',{name:'Generate drafts'})
    assert.equal(await generate.isEnabled(),true)
    assert.equal(await page.getByRole('button',{name:'Release approved session'}).isDisabled(),true)
    await page.getByRole('combobox',{name:'GM',exact:true}).selectOption('2')
    assert.equal(await generate.isDisabled(),true)
    assert.equal(await page.getByRole('button',{name:'Save speaker mapping'}).isDisabled(),true)
    await page.getByRole('combobox',{name:'Player',exact:true}).selectOption('1')
    assert.equal(await page.getByRole('button',{name:'Save speaker mapping'}).isEnabled(),true)
    await page.getByRole('button',{name:'Save speaker mapping'}).click()
    await page.getByText('Speaker mapping is saved. No confirmation needed.',{exact:false}).waitFor()
    assert.deepEqual(JSON.parse(writes.at(-1).body).mapping,{GM:'2',Player:'1'})
    assert.equal(await generate.isEnabled(),true)
    await widths()
    await generate.click()
    await page.getByRole('button',{name:'Processing…'}).waitFor()
    assert.equal(JSON.parse(writes.at(-1).body).action,'generate')
    const linkedRun=snapshot.runs.find(r=>r.id==='linked-run')
    snapshot.runs.push({...linkedRun,id:'unattended',campaign:'Managed running',private:false,attempt:1,status:'running'}, {...linkedRun,id:'unresolved',campaign:'Unresolved identities',private:false,status:'held',mapping:{},reason:'Unresolved speaker identities'})
    for(const stream of streams)stream.write('data: {"sequence":4}\n\n')
    await page.getByRole('link',{name:'Sessions',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('link',{name:'Open Managed running session 12'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Save speaker mapping'}).isDisabled(),true)
    assert.equal(await page.getByRole('button',{name:'Processing…'}).isDisabled(),true)
    await page.getByRole('link',{name:/^Attention/}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    assert.equal(await page.getByRole('link',{name:'Open Managed running session 12'}).count(),0)
    await page.getByRole('link',{name:'Open Unresolved identities session 12'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Generate drafts'}).isDisabled(),true)
    await page.getByRole('combobox',{name:'GM',exact:true}).selectOption('1')
    await page.getByRole('combobox',{name:'Player',exact:true}).selectOption('2')
    await page.getByRole('button',{name:'Save speaker mapping'}).click()
    await page.getByText('Speaker mapping is saved. No confirmation needed.',{exact:false}).waitFor()
    const evidenceRun = {...linkedRun,id:'evidence',campaign:'Evidence fixture',status:'interrupted',reason:'Evidence call interrupted',canRetryEvidence:true,attempt:1,documents:[],receipts:[],approved:false}
    snapshot.runs.push(evidenceRun)
    for(const stream of streams)stream.write('data: {"sequence":5}\n\n')
    await page.getByRole('link',{name:'Sessions',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('link',{name:'Open Evidence fixture session 12'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    const retry = page.getByRole('button',{name:'Retry evidence window'})
    await retry.waitFor()
    assert.equal(await retry.isEnabled(),true)
    assert.equal(await generate.count(),0)
    await page.getByText('Evidence call interrupted',{exact:true}).waitFor()
    const warning = await page.locator('#retry-evidence-warning').innerText()
    assert.match(warning,/may already have been charged.*costs quota.*first unsaved evidence window.*checkpoint.*pauses without drafting or publishing/)
    assert.equal(await retry.getAttribute('aria-describedby'),'retry-evidence-warning')
    await widths()
    await page.waitForFunction(()=>document.activeElement === document.querySelector('main'))
    await retry.focus()
    await page.keyboard.press('Shift+Tab')
    await page.keyboard.press('Tab')
    assert.equal(await retry.evaluate(e=>document.activeElement===e && getComputedStyle(e).outlineStyle==='solid'),true)
    const beforeRetry = writes.length
    cancelDialog = true
    await page.keyboard.press('Enter')
    assert.ok(confirmation.includes(warning))
    assert.equal(writes.length,beforeRetry)
    assert.equal(await retry.isEnabled(),true)
    cancelDialog = false
    const retryVersion = evidenceRun.version
    await retry.click()
    await page.getByText('Evidence checkpoint saved. Drafting paused.',{exact:true}).waitFor()
    assert.equal(writes.length,beforeRetry+1)
    assert.equal(writes.at(-1).path,'/api/runs/evidence/action')
    const retryRequest = JSON.parse(writes.at(-1).body)
    assert.deepEqual(retryRequest,{action:'retry evidence',version:retryVersion,actionId:retryRequest.actionId})
    assert.ok(!writes.slice(0,-1).some(w=>w.path.endsWith('/action') && JSON.parse(w.body).actionId===retryRequest.actionId))
    assert.equal(await retry.count(),0)
    assert.equal(await generate.isEnabled(),true)
    assert.equal(await page.getByRole('button',{name:'Release approved session'}).isDisabled(),true)
    for(const unsafe of [{canRetryEvidence:false},{canRetryEvidence:undefined},{canRetryEvidence:true,receipts:[{destination:'fixture',state:'uncertain',detail:''}]},{canRetryEvidence:true,approved:true}]) {
      Object.assign(evidenceRun,{status:'interrupted',reason:'Retry unavailable',receipts:[],approved:false,...unsafe,version:evidenceRun.version+1})
      for(const stream of streams)stream.write('data: {"sequence":6}\n\n')
      await page.getByText(`Run version ${evidenceRun.version}`,{exact:true}).waitFor()
      assert.equal(await retry.count(),0)
      assert.equal(await generate.isDisabled(),true)
    }
    await page.getByRole('link',{name:'Campaigns',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('button',{name:'Edit Synthetic Expedition'}).click()
    await page.waitForFunction(()=>{const field=document.querySelector('.campaign-editor input');const rect=field?.getBoundingClientRect();return document.activeElement===field && rect.top>=0 && rect.bottom<=innerHeight})
    await page.getByLabel('Roster').fill('Unsaved roster')
    campaigns.local[0].revision++
    campaigns.scheduler='unavailable'
    await page.getByRole('button',{name:'Refresh campaigns'}).click()
    await page.getByText('Campaign settings changed since you opened them.',{exact:false}).waitFor()
    assert.equal(await page.getByLabel('Roster').inputValue(),'Unsaved roster')
    assert.equal(await page.getByRole('button',{name:'Save campaign'}).isDisabled(),true)
    await page.getByRole('button',{name:'Load latest settings'}).click()
    await page.getByLabel('Roster').fill('Updated roster')
    await page.getByRole('button',{name:'Save campaign'}).click()
    await page.getByText('Saved Synthetic Expedition.',{exact:false}).waitFor()
    assert.equal(campaigns.local[0].revision,3)
    await page.getByRole('link',{name:'Import recording for Synthetic Expedition'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('button',{name:'Import standalone session'}).waitFor()
    await page.getByLabel('Recording ZIP or subtitles').setInputFiles({name:'standalone.zip',mimeType:'application/zip',buffer:Buffer.from('synthetic')})
    await page.getByLabel('Session date').fill('2026-12-18')
    await page.getByLabel('Session number').fill('12')
    await page.getByLabel('Next session (local time)').fill('2026-12-25T19:30')
    campaigns.local[0].revision++;campaigns.local[0].notesChannelId='789'
    // A concurrent update after the directory was read must not silently retarget the upload.
    await page.getByRole('button',{name:'Import standalone session'}).click()
    await page.getByText('Campaign revision changed Your unsaved work is unchanged; refresh and retry if needed.',{exact:false}).waitFor()
    await page.getByText('Campaign settings changed. Your upload details are kept.',{exact:false}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Import standalone session'}).isDisabled(),true)
    await page.getByRole('button',{name:'Review latest targets'}).click()
    await page.getByText('Channel 789',{exact:false}).waitFor()
    assert.equal(await page.getByLabel('Session number').inputValue(),'12')
    assert.equal(await page.getByLabel('Recording ZIP or subtitles').evaluate(e=>e.files[0]?.name),'standalone.zip')
    assert.equal(await page.getByLabel('Next session (local time)').inputValue(),'2026-12-25T19:30')
    await widths()
    await page.getByRole('button',{name:'Import standalone session'}).click()
    await page.waitForURL(url=>url.searchParams.get('view')==='progress'&&url.searchParams.get('run')==='standalone-run')
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('link',{name:/Open session workbench/}).click()
    await page.waitForURL(url=>url.searchParams.get('view')==='workbench'&&url.searchParams.get('run')==='standalone-run')
    await page.getByText('Live updates',{exact:true}).waitFor()
    const localUpload=writes.filter(w=>w.path==='/api/import').at(-1).body
    for(const [name,value] of Object.entries({standaloneId:'standalone-fixture',standaloneRevision:'4',nextAt:await page.evaluate(()=>new Date('2026-12-25T19:30').toISOString())})) assert.ok(localUpload.includes(`name="${name}"\r\n\r\n${value}\r\n`))
    assert.ok(localUpload.includes('standalone.zip'))
    assert.ok(!localUpload.includes('name="dramatic"'))
    assert.ok(!localUpload.includes('name="campaign"'))
    assert.ok(!localUpload.includes('name="notesChannelId"'))
    await page.getByText('Vault: Expedition; Standalone Discord; Foundry: example-world',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Release approved session'}).isDisabled(),true)
    await page.getByRole('button',{name:'Approve publication'}).click()
    await page.getByText('Publication has been approved for this session.').waitFor()
    assert.equal(await page.getByRole('button',{name:'Release approved session'}).isEnabled(),true)
    await widths()
    snapshot.testMode=true
    for(const stream of streams)stream.write('data: {"sequence":5}\n\n')
    await page.getByText('Test mode: this standalone session cannot be published.').waitFor()
    assert.equal(await page.getByRole('button',{name:'Release approved session'}).isDisabled(),true)
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).count(),0)
    snapshot.runs.push({...run,id:'standalone-test',campaign:'Test Expedition',standalone:true,private:true,approved:false,status:'review',source:{...run.source,format:'srt'}})
    snapshot.testMode=false // A frozen test run stays private when the installation returns to live mode.
    for(const stream of streams)stream.write('data: {"sequence":6}\n\n')
    await page.getByRole('link',{name:'Sessions',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('link',{name:'Open Test Expedition session 12'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByText('Approval is unavailable in test mode',{exact:false}).waitFor()
    await page.getByText('SRT subtitles',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).count(),0)
    assert.equal(await page.getByRole('button',{name:'Release approved session'}).isDisabled(),true)
    await widths()
    // Linked managed review: preview gates approval, failure refreshes, and an uncertain or intent next-content receipt permits Check Scheduler.
    const managed = {...run,id:'managed-preview',campaign:'Managed Preview Expedition',private:false,standalone:false,approved:false,status:'review',reason:'Editorial checks complete; review release separately',version:1,receipts:[],documents:[{kind:'full',text:'Managed full recap.',revision:1,state:'accepted',used:0,max:3,findings:[],review:{verdict:'clean'}},{kind:'teaser',text:'Managed teaser.',revision:1,state:'accepted',used:0,max:3,findings:[],review:{verdict:'clean'}}]}
    snapshot.runs.push(managed)
    preview = {state:'Ready',message:'Scheduler preview is ready to review.',number:13,startsAt:'2026-12-25T19:30:00Z',title:{action:'update',current:'Old title',proposed:'New title'},teaser:{action:'keep',current:'Current teaser',proposed:'Current teaser'},token:'preview-token-ready'}
    previewFailures = 1
    previewRequests.length = 0
    for(const stream of streams)stream.write('data: {"sequence":7}\n\n')
    await page.getByRole('link',{name:'Sessions',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('link',{name:'Open Managed Preview Expedition session 12'}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    const previewPanel = page.getByRole('region',{name:'Next game preview'})
    await previewPanel.waitFor()
    await previewPanel.getByRole('alert').filter({hasText:'Could not load next game preview.'}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).isDisabled(),true)
    assert.deepEqual(previewRequests,['managed-preview'])
    await widths()
    const previewRefresh = previewPanel.getByRole('button',{name:'Refresh',exact:true})
    await previewRefresh.focus(); await page.keyboard.press('Tab'); await page.keyboard.press('Shift+Tab')
    assert.equal(await previewRefresh.evaluate(e=>e===document.activeElement && getComputedStyle(e).outlineStyle==='solid'),true)
    await page.keyboard.press('Enter')
    await previewPanel.getByText('Session 13',{exact:true}).waitFor()
    await previewPanel.getByText('Scheduler preview is ready to review.',{exact:true}).waitFor()
    await previewPanel.getByText('Managed Preview Expedition',{exact:true}).waitFor()
    const localPreviewTime = await page.evaluate(()=>new Date('2026-12-25T19:30:00Z').toLocaleString())
    await previewPanel.getByText(localPreviewTime,{exact:true}).waitFor()
    await previewPanel.getByText('Old title',{exact:true}).waitFor()
    await previewPanel.getByText('New title',{exact:true}).waitFor()
    await previewPanel.getByText('Current teaser',{exact:true}).first().waitFor()
    await previewPanel.getByText('Action: Update',{exact:true}).waitFor()
    await previewPanel.getByText('Action: Keep',{exact:true}).waitFor()
    assert.deepEqual(previewRequests,['managed-preview','managed-preview'])
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).isEnabled(),true)
    preview = {...preview,message:'Scheduler preview refreshed.'}
    await previewRefresh.focus(); await page.keyboard.press('Enter')
    await previewPanel.getByText('Scheduler preview refreshed.',{exact:true}).waitFor()
    assert.deepEqual(previewRequests,['managed-preview','managed-preview','managed-preview'])
    await widths()
    preview = {...preview,state:'Waiting for a date',number:undefined,startsAt:undefined}
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":8}\n\n')
    await previewPanel.getByText('Approval requires a Ready or Off next game preview.',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).isDisabled(),true)
    preview = {...preview,state:'Ready',number:13,startsAt:'2026-12-25T19:30:00Z',token:''}
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":9}\n\n')
    await previewPanel.getByText('Next game preview token is missing. Refresh before approving.',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).isDisabled(),true)
    preview = {...preview,state:'Off',token:'preview-token-off'}
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":10}\n\n')
    await previewPanel.locator('dd').filter({hasText:/^Off$/}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).isEnabled(),true)
    preview = {...preview,state:'Ready',token:'preview-token-final'}
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":11}\n\n')
    await previewPanel.locator('dd').filter({hasText:/^Ready$/}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Approve publication'}).isEnabled(),true)
    const approveVersion = managed.version
    await page.getByRole('button',{name:'Approve publication'}).click()
    await page.getByText('Publication has been approved for this session.').waitFor()
    const approval = JSON.parse(writes.filter(w=>w.path==='/api/runs/managed-preview/action').at(-1).body)
    assert.equal(approval.action,'approve')
    assert.equal(approval.nextToken,'preview-token-final')
    assert.equal(approval.version,approveVersion)
    managed.receipts = [{destination:'Scheduler next content',state:'uncertain',detail:'Next-content request uncertain'}]
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":12}\n\n')
    const checkScheduler = page.getByRole('button',{name:'Check Scheduler',exact:true})
    await checkScheduler.waitFor()
    assert.equal(await page.getByRole('button',{name:'Continue release'}).count(),0)
    const releaseResponse = page.waitForResponse(r=>r.url().endsWith('/api/runs/managed-preview/action') && r.request().method()==='POST')
    await checkScheduler.click()
    await releaseResponse
    assert.equal(confirmation,'Check the saved title and teaser without resending them? If verified, release continues to remaining destinations.')
    const releaseAction = JSON.parse(writes.filter(w=>w.path==='/api/runs/managed-preview/action').at(-1).body)
    assert.equal(releaseAction.action,'release')
    managed.receipts = [...managed.receipts,{destination:'Discord',state:'uncertain',detail:'Delivery uncertain'}]
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":13}\n\n')
    await page.getByText(`Run version ${managed.version}`,{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Continue release',exact:true}).isDisabled(),true)
    managed.receipts = [{destination:'Scheduler next content',state:'intent',detail:'Next slot update reserved'}]
    managed.version++
    for(const stream of streams)stream.write('data: {"sequence":14}\n\n')
    await page.getByText(`Run version ${managed.version}`,{exact:true}).waitFor()
    const checkSchedulerIntent = page.getByRole('button',{name:'Check Scheduler',exact:true})
    await checkSchedulerIntent.waitFor()
    assert.equal(await checkSchedulerIntent.isEnabled(),true)
    assert.equal(await page.getByRole('button',{name:'Continue release',exact:true}).count(),0)
    await page.getByRole('link',{name:'Models',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Model settings',exact:true}).waitFor()
    const offlineModel = page.getByRole('textbox',{name:'Writing model',exact:true})
    await offlineModel.fill('unsaved config')
    await page.context().setOffline(true)
    for(const stream of streams)stream.destroy()
    await page.getByText('Live information may be out of date.',{exact:false}).waitFor()
    assert.equal(await offlineModel.inputValue(),'unsaved config')
    assert.equal(await page.getByRole('button',{name:'Save changes'}).isDisabled(),true)
    assert.equal(await page.getByRole('button',{name:'Confirm and save revision'}).count(),0)
    assert.deepEqual(errors,[])
  } finally {await browser?.close();for(const stream of streams)stream.end();server.closeAllConnections();await new Promise(resolve=>server.close(resolve))}
})

// Focused OAuth fixture: public signed-out shell, denied guidance, protected SSE, unsaved sign-out and session expiry.
test('Discord sign-in shell, denied guidance, protected SSE and sign out', async () => {
  const run = {id:'private',campaign:'Private Ledger Campaign',slot:'Friday',date:'2026-12-18',number:12,status:'held',reason:'Review private draft',version:1,source:{recording:'fixture.zip',voices:['GM'],tracks:[{id:'1',name:'GM'}]},mapping:{GM:'1'},documents:[{kind:'full',text:'Secret private recap.',revision:1,state:'held',used:0,max:3,findings:[],review:{verdict:'clean'}}],receipts:[],modelRevision:'a'.repeat(64),approved:false,private:true}
  const snapshot = {runs:[run],automation:false,testMode:true,scanConfigured:false,events:[],sequence:1,nextScan:'',csrf:'oauth-fixture-token',modelsRevision:'a'.repeat(64)}
  const endpoint = 'https://example.invalid/v1/chat/completions'
  let models = {revision:snapshot.modelsRevision,format:'models',connections:[endpoint],models:{writing:{connection:endpoint,model:'fixture',reasoningEffort:''},analysisReview:{connection:endpoint,model:'fixture',reasoningEffort:''}}}
  let signedIn = false
  let snapshotRequests = 0, eventConnections = 0
  const streams = new Set(), logoutRequests = [], snapshotAuth = []
  const server = createServer(async (req,res) => {
    const url = new URL(req.url,'http://localhost')
    if (url.pathname === '/api/snapshot') {
      snapshotRequests++; snapshotAuth.push(req.headers.authorization)
      res.setHeader('Content-Type','application/json')
      if (!signedIn) {res.statusCode=401;return res.end(JSON.stringify({error:'Sign in required'}))}
      return res.end(JSON.stringify(snapshot))
    }
    if (url.pathname === '/api/events') {
      eventConnections++
      if (!signedIn) {res.writeHead(401,{'Content-Type':'application/json'});return res.end(JSON.stringify({error:'Sign in required'}))}
      res.writeHead(200,{'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': contact\n\n');streams.add(res);req.on('close',()=>streams.delete(res));return
    }
    if (url.pathname === '/api/logout') {
      logoutRequests.push({method:req.method,csrf:req.headers['x-csrf-token'],authorization:req.headers.authorization,site:req.headers['sec-fetch-site']})
      signedIn=false;res.writeHead(204);return res.end()
    }
    if (url.pathname.startsWith('/api/')) {
      res.setHeader('Content-Type','application/json')
      if (!signedIn) {res.statusCode=401;return res.end(JSON.stringify({error:'Sign in required'}))}
      if (req.method === 'GET') return res.end(JSON.stringify(url.pathname === '/api/models' ? models : snapshot))
      return res.end('{}')
    }
    const path = resolve(process.env.UI_DIST || 'dist',`.${url.pathname === '/' ? '/index.html' : url.pathname}`)
    try {const content = await readFile(path);res.setHeader('Content-Type',path.endsWith('.js')?'text/javascript':path.endsWith('.css')?'text/css':'text/html');res.end(content)}catch {res.writeHead(404).end()}
  })
  await new Promise(resolve => server.listen(0,'127.0.0.1',resolve))
  let browser
  try {
    browser = await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium',headless:true,args:['--no-sandbox']})
    const page = await browser.newPage()
    let cancelDialog = false, confirmation = ''
    page.on('dialog', dialog => {confirmation = dialog.message(); return cancelDialog ? dialog.dismiss() : dialog.accept()})
    const errors=[];page.on('pageerror', e => errors.push(e.message))
    const base = `http://127.0.0.1:${server.address().port}`

    await page.goto(`${base}/`)
    await page.getByRole('heading',{name:'GM Chronicler',exact:true}).waitFor()
    assert.equal(await page.getByRole('heading',{name:'GM Chronicler',exact:true}).count(),1)
    assert.match(await page.locator('body').innerText(),/superadmin/i)
    assert.equal(await page.getByRole('navigation').count(),0)
    assert.equal(await page.getByRole('alert').count(),0)
    const signIn = page.getByRole('link',{name:'Sign in with Discord',exact:true})
    assert.equal(await signIn.getAttribute('href'),'/auth/login')
    await signIn.focus(); await page.keyboard.press('Tab'); await page.keyboard.press('Shift+Tab')
    assert.equal(await signIn.evaluate(e=>e===document.activeElement && getComputedStyle(e).outlineStyle==='solid'),true)
    assert.ok((await signIn.evaluate(e=>e.getBoundingClientRect().height)) >= 44)
    for (const width of [320,390,768,1280,1920]) {
      await page.setViewportSize({width,height:900})
      const layout = await page.evaluate(()=>({viewport:innerWidth,scroll:document.documentElement.scrollWidth}))
      assert.equal(layout.scroll,layout.viewport,`signed-out overflow at ${width}`)
    }
    await page.waitForTimeout(100)
    assert.equal(eventConnections,0)
    assert.equal(streams.size,0)
    const initialSnapshots = snapshotRequests
    await page.waitForTimeout(100)
    assert.equal(snapshotRequests,initialSnapshots,'signed-out snapshot retried')
    assert.ok(snapshotAuth.every(value=>value === undefined))

    for (const [kind,pattern] of Object.entries({denied:/not on the list.*try again/i,cancelled:/cancelled.*try again/i,failed:/failed.*try again/i})) {
      await page.goto(`${base}/?auth=${kind}`)
      const alert = page.getByRole('alert')
      await alert.waitFor()
      assert.match(await alert.innerText(),pattern)
      assert.equal(await page.getByRole('heading',{name:'GM Chronicler',exact:true}).count(),1)
      assert.equal(await page.getByRole('link',{name:'Sign in with Discord',exact:true}).getAttribute('href'),'/auth/login')
    }
    assert.equal(eventConnections,0)

    signedIn = true
    await page.setViewportSize({width:1280,height:900})
    await page.goto(`${base}/`)
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:/Private Ledger Campaign/}).first().waitFor()
    assert.ok(eventConnections > 0)
    const signOut = page.getByRole('button',{name:'Sign out',exact:true})
    assert.equal(await signOut.isVisible(),true)
    await page.setViewportSize({width:320,height:900})
    assert.equal(await signOut.isVisible(),true)
    assert.ok((await signOut.evaluate(e=>e.getBoundingClientRect().height)) >= 44)
    assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth===innerWidth),true)
    await page.setViewportSize({width:1280,height:900})

    await page.getByRole('link',{name:'Models',exact:true}).click()
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:'Model settings',exact:true}).waitFor()
    const modelText = page.getByRole('textbox',{name:'Writing model',exact:true})
    await modelText.fill('unsaved oauth config')
    cancelDialog = true
    await signOut.click()
    assert.match(confirmation,/unsaved/i)
    assert.equal(logoutRequests.length,0)
    assert.equal(await modelText.inputValue(),'unsaved oauth config')
    assert.equal(await page.getByRole('heading',{name:'GM Chronicler',exact:true}).count(),0)

    cancelDialog = false
    await signOut.click()
    await page.getByRole('heading',{name:'GM Chronicler',exact:true}).waitFor()
    assert.equal(logoutRequests.length,1)
    assert.equal(logoutRequests[0].method,'POST')
    assert.equal(logoutRequests[0].csrf,snapshot.csrf)
    assert.equal(logoutRequests[0].authorization,undefined)
    assert.equal(logoutRequests[0].site,'same-origin')
    assert.ok(!(await page.locator('body').innerText()).includes('Private Ledger Campaign'))
    assert.equal(await page.getByRole('navigation').count(),0)
    for (let i=0;i<50 && streams.size;i++) await page.waitForTimeout(20)
    assert.equal(streams.size,0)
    const afterLogoutEvents = eventConnections, afterLogoutSnapshots = snapshotRequests
    await page.waitForTimeout(150)
    assert.equal(eventConnections,afterLogoutEvents,'SSE retried after sign out')
    assert.equal(snapshotRequests,afterLogoutSnapshots,'snapshot retried after sign out')

    signedIn = true
    await page.goto(`${base}/`)
    await page.getByText('Live updates',{exact:true}).waitFor()
    await page.getByRole('heading',{name:/Private Ledger Campaign/}).first().waitFor()
    const beforeExpiry = snapshotRequests
    signedIn = false
    for (const stream of streams) stream.destroy()
    await page.getByRole('heading',{name:'GM Chronicler',exact:true}).waitFor()
    assert.ok(!(await page.locator('body').innerText()).includes('Private Ledger Campaign'))
    assert.equal(await page.getByRole('navigation').count(),0)
    assert.ok(snapshotRequests > beforeExpiry,'SSE disconnect did not refetch snapshot')
    const expirySnapshots = snapshotRequests, expiryEvents = eventConnections
    await page.waitForTimeout(200)
    assert.equal(snapshotRequests,expirySnapshots,'snapshot retried after 401')
    assert.equal(eventConnections,expiryEvents,'SSE retried after 401')
    assert.deepEqual(errors,[])
  } finally {await browser?.close();for(const stream of streams)stream.end();server.closeAllConnections();await new Promise(resolve=>server.close(resolve))}
})
