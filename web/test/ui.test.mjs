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
  let models = {text:'[writer]\nmodel = "fixture"\n',revision:snapshot.modelsRevision}
  const streams = new Set(), writes=[]
  const server = createServer(async (req,res) => {
    const url = new URL(req.url,'http://localhost')
    if (url.pathname === '/api/events') {
      res.writeHead(200,{'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': contact\n\n');streams.add(res);req.on('close',()=>streams.delete(res));return
    }
    if (url.pathname.startsWith('/api/')) {
      res.setHeader('Content-Type','application/json')
      if (req.method === 'GET') return res.end(JSON.stringify(url.pathname === '/api/models' ? models : snapshot))
      assert.equal(req.headers['x-csrf-token'],snapshot.csrf)
      const raw = await Array.fromAsync(req);const body = Buffer.concat(raw).toString();writes.push({path:url.pathname,body})
      if (url.pathname === '/api/models') {const update = JSON.parse(body);assert.equal(update.revision,models.revision);assert.equal(update.confirm,true);models={text:update.text,revision:'b'.repeat(64)};snapshot.modelsRevision=models.revision}
      else if (url.pathname.endsWith('/action')) {const action=JSON.parse(body);assert.equal(action.version,run.version);assert.ok(action.actionId.length>12);if(action.action==='accept'){run.documents[0].state='accepted with warnings'}else if(action.action==='approve'){run.approved=true;run.status='approved'};run.version++}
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
    page.on('dialog', dialog => dialog.accept())
    const errors=[];page.on('pageerror', e => errors.push(e.message))
    await page.goto(`http://127.0.0.1:${server.address().port}/`)
    await page.getByRole('status').filter({hasText:'Live updates'}).waitFor()
    await page.getByRole('heading',{name:'Morning report'}).waitFor()
    await page.getByText('Nightly disabled',{exact:true}).waitFor()
    assert.equal(await page.getByRole('button',{name:'Scan now'}).isEnabled(),true)
    await page.getByRole('button',{name:'Attention 1'}).click()
    assert.equal(await page.locator('.ledger-list > li').count(),1)
    const settings = page.getByRole('button',{name:'Settings',exact:true})
    await settings.focus(); await page.keyboard.press('Enter')
    await page.getByRole('heading',{name:'Settings',exact:true}).waitFor()
    assert.equal(await settings.getAttribute('aria-current'),'page')
    await page.getByText('Enabled — no external publication').waitFor()
    await page.getByText('/config/config.toml',{exact:true}).waitFor()
    assert.ok(!(await page.locator('main').innerText()).includes(snapshot.csrf))
    async function widths() {
      for(const width of [320,390,768,1280,1440,1920,2560]) {
        await page.setViewportSize({width,height:900})
        const result=await page.evaluate(()=>({viewport:innerWidth,scroll:document.documentElement.scrollWidth,main:document.querySelector('main').getBoundingClientRect().width,short:[...document.querySelectorAll('button,input,select,textarea,summary,a.button')].filter(e=>e.getClientRects().length && e.getBoundingClientRect().height<43).map(e=>e.textContent),editor:document.querySelector('.document-editor')?.getBoundingClientRect().toJSON(),review:document.querySelector('.review-pane')?.getBoundingClientRect().toJSON(),steps:[...document.querySelectorAll('.model-step')].map(e=>e.getBoundingClientRect().toJSON())}))
        assert.equal(result.scroll,result.viewport,`horizontal overflow at ${width}`);assert.deepEqual(result.short,[],`short target at ${width}`)
        if (width >= 1440) {
          assert.equal(result.main,width,`fluid main at ${width}`)
          if(result.editor){assert.ok(result.editor.width >= width * .55);assert.ok(result.review.x >= result.editor.right);assert.equal(result.editor.y,result.review.y)}
          if(result.steps.length){assert.ok(result.steps[0].width >= (width-180)/3);assert.equal(result.steps[0].y,result.steps[2].y)}
        } else if(width<=768 && result.editor) assert.ok(result.review.y>=result.editor.bottom)
      }
    }
    await widths()
    snapshot.automation=true; snapshot.testMode=false
    for(const stream of streams)stream.write('data: {"sequence":2}\n\n')
    await page.getByText('Disabled',{exact:true}).waitFor()
    await page.getByText('2026-12-22 · 01:00 UTC',{exact:true}).waitFor()
    await page.getByRole('button',{name:'Morning report',exact:true}).click()
    await widths()
    if(process.env.SCREENSHOT_DIR){await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-desktop.png`,fullPage:true});await page.setViewportSize({width:390,height:844});await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-mobile.png`,fullPage:true})}
    await page.getByRole('button',{name:'Open session workbench'}).click()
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
    await page.getByRole('button',{name:'Approve publication'}).click()
    await page.getByText('Publication has been approved for this session.').waitFor()
    const release = page.getByRole('button',{name:'Release approved session'})
    assert.equal(await release.isDisabled(),true)
    assert.equal(await release.evaluate(e=>getComputedStyle(e).backgroundColor),'rgb(49, 39, 58)')
    assert.equal(await release.evaluate(e=>getComputedStyle(e).color),'rgb(197, 184, 201)')
    if(process.env.SCREENSHOT_DIR)await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-workbench.png`,fullPage:true})
    await page.getByRole('button',{name:'Models',exact:true}).click()
    await page.getByText('Advanced TOML (all settings)').click()
    await page.getByRole('textbox',{name:'Model configuration (TOML)'}).fill('[writer]\nmodel = "proposed"\n')
    await page.getByRole('button',{name:'Compare changes'}).click()
    await page.getByText('+ 2: model = "proposed"',{exact:true}).waitFor()
    await widths()
    await page.getByRole('button',{name:'Confirm and save revision'}).click()
    await page.getByText('Model configuration saved.').waitFor()
    const raw = page.getByRole('textbox',{name:'Model configuration (TOML)'})
    const original = '# keep comment\nallowed_endpoints = ["https://example.invalid/v1/chat/completions"]\nmax_rewrites = 2\n[writer]\nmodel = "proposed" # keep inline comment\ncredential_env = "MODEL_API_KEY_FILE"\nunknown_option = 0xFFFF_FFFF_FFFF_FFFF\n[documents.teaser]\nmax_rewrites = 1\n'
    await raw.fill(original)
    const writer = page.getByRole('group',{name:'2 / Draft writing'})
    await writer.getByLabel('Endpoint URL').fill('https://example.invalid/v1/chat/completions')
    await page.getByLabel('Allowed endpoints (one per line)').fill('https://example.invalid/v1/chat/completions\nhttps://review.example.invalid/v1/chat/completions')
    await writer.getByLabel('Model name').fill('guided-model')
    await writer.getByLabel('Reasoning effort').fill('high')
    await writer.getByLabel('Additional prompt').fill('Keep facts.\nUse "quotes".')
    await page.getByLabel('Default max rewrites').fill('invalid')
    assert.equal(await raw.isDisabled(),true)
    assert.equal(await page.getByRole('button',{name:'Compare changes'}).isDisabled(),true)
    await page.getByLabel('Default max rewrites').fill('4')
    await page.getByRole('group',{name:'Document rewrite limits'}).getByLabel('Teaser').fill('')
    const teaser = page.getByRole('group',{name:'Teaser',exact:true})
    const policy = teaser.getByLabel('Acceptance policy')
    await policy.selectOption('accept_minor')
    assert.ok((await raw.inputValue()).includes('acceptance_policy = "accept_minor"'))
    await policy.selectOption('accept_eligible')
    assert.ok((await raw.inputValue()).includes('acceptance_policy = "accept_eligible"'))
    await policy.selectOption('hold')
    await policy.selectOption('')
    assert.ok(!(await raw.inputValue()).includes('acceptance_policy'))
    await teaser.getByLabel('Document prompt').fill('Keep the teaser concise.')
    const guided = await raw.inputValue()
    assert.ok(guided.includes('prompt = "Keep the teaser concise."'))
    assert.ok(guided.includes('model = "guided-model" # keep inline comment'))
    assert.ok(guided.includes('credential_env = "MODEL_API_KEY_FILE"'))
    assert.ok(guided.includes('unknown_option = 0xFFFF_FFFF_FFFF_FFFF'))
    assert.ok(guided.includes('reasoning_effort = "high"'))
    assert.ok(guided.includes('endpoint = "https://example.invalid/v1/chat/completions"'))
    assert.ok(guided.includes('allowed_endpoints = ["https://example.invalid/v1/chat/completions", "https://review.example.invalid/v1/chat/completions"]'))
    assert.ok(guided.includes('prompt = "Keep facts.\\nUse \\"quotes\\"."'))
    assert.ok(guided.includes('max_rewrites = 4'))
    assert.ok(!guided.includes('max_rewrites = 1'))
    assert.equal(writes.filter(w=>w.path==='/api/models').length,1)
    await raw.fill(guided.replace('guided-model','raw-model'))
    assert.equal(await writer.getByLabel('Model name').inputValue(),'raw-model')
    await page.getByText('Advanced TOML (all settings)').click()
    await widths()
    if(process.env.SCREENSHOT_DIR)await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/ledger-models.png`,fullPage:true})
    models={text:original,revision:'c'.repeat(64)};snapshot.modelsRevision=models.revision
    for(const stream of streams)stream.write('data: {"sequence":3}\n\n')
    await page.getByText('Another model revision is current.',{exact:false}).waitFor()
    assert.equal(await writer.getByLabel('Model name').inputValue(),'raw-model')
    await page.getByRole('button',{name:'Compare changes'}).click()
    assert.equal(await page.getByRole('button',{name:'Confirm and save revision'}).isDisabled(),true)
    await page.getByRole('button',{name:'Discard changes'}).click()
    assert.equal(await writer.getByLabel('Model name').inputValue(),'proposed')
    await writer.getByLabel('Model name').fill('saved-guided-model')
    await page.getByRole('button',{name:'Compare changes'}).click()
    await page.getByRole('button',{name:'Confirm and save revision'}).click()
    await page.getByText('Model configuration saved.').waitFor()
    assert.equal(models.text,original.replace('model = "proposed"','model = "saved-guided-model"'))
    await page.getByRole('button',{name:'Private import'}).click()
    await widths()
    await page.getByLabel('Recording ZIP or subtitles').setInputFiles({name:'fixture.zip',mimeType:'application/zip',buffer:Buffer.from('fixture')})
    await page.getByLabel('Campaign').fill('Fixture campaign');await page.getByLabel('Slot reference (optional)').fill('Friday');await page.getByLabel('Session date').fill('2026-12-18');await page.getByLabel('Session number').fill('12')
    await page.getByRole('button',{name:'Import privately'}).click()
    await page.getByText('Recording imported.',{exact:false}).waitFor()
    assert.ok(writes.find(w=>w.path==='/api/import').body.includes('fixture.zip'))
    await page.getByRole('button',{name:'Models',exact:true}).click()
    await page.getByText('Advanced TOML (all settings)').click()
    const modelText = page.getByRole('textbox',{name:'Model configuration (TOML)'})
    await modelText.fill('unsaved config')
    await page.context().setOffline(true)
    for(const stream of streams)stream.destroy()
    await page.getByText('Live information may be out of date.',{exact:false}).waitFor()
    assert.equal(await modelText.inputValue(),'unsaved config')
    await page.getByRole('button',{name:'Compare changes'}).click()
    assert.equal(await page.getByRole('button',{name:'Confirm and save revision'}).isDisabled(),true)
    assert.deepEqual(errors,[])
  } finally {await browser?.close();for(const stream of streams)stream.end();server.closeAllConnections();await new Promise(resolve=>server.close(resolve))}
})
