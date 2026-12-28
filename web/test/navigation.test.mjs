// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Isolated fixture only. CHROME_BIN can point to a locally installed Chromium.
test('query routes, history, unsaved navigation and auth controls', async () => {
  const baseRun = {campaign:'Alpha Expedition',slot:'Friday table',date:'2026-12-01',number:11,status:'held',reason:'Review the local draft',version:1,source:{recording:'fixture.zip',voices:['GM','Player'],tracks:[{id:'1',name:'GM'},{id:'2',name:'Player'}]},mapping:{GM:'1',Player:'2'},documents:[{kind:'full',text:'Original one.',revision:1,state:'held',used:0,max:3,findings:[]}],receipts:[],modelRevision:'a'.repeat(64),approved:false,private:true}
  const runs = [
    {id:'run-1',...baseRun},
    {id:'run-2',...baseRun,campaign:'Beta Expedition',number:12,date:'2026-12-08',documents:[{...baseRun.documents[0],text:'Original two.'}]},
    {id:'run-3',...baseRun,campaign:'Gamma Expedition',number:13,date:'2026-12-15',documents:[{...baseRun.documents[0],text:'Original three.'}]},
  ]
  const snapshot = {runs,automation:false,testMode:true,events:[],sequence:1,nextScan:'2026-12-22T01:00:00Z',csrf:'fixture-token',modelsRevision:'a'.repeat(64)}
  const campaigns = {local:[{id:'standalone-fixture',name:'Fixture Local',obsidianFolder:'RPG/Campaigns/Local',roster:'GM',guildId:'',notesChannelId:'',notesDelivery:false,foundryWorld:'',foundryPosting:false,revision:1}],linked:[{id:'linked-fixture',name:'Linked Expo'}],scheduler:'connected'}
  const endpoint = 'https://example.invalid/v1/chat/completions'
  const route = {endpoint,model:'fixture-model',reasoningEffort:'medium',maxTokens:1000,contextTokens:8000}
  const workflow = {scope:'effective',revision:snapshot.modelsRevision,format:'models',notice:'Fixture workflow',usageNotice:'Fixture usage',limits:{timeoutSeconds:60,maxResponseBytes:1024,wholeInputBytes:4096,defaultMaxRewrites:2,chronicleContextWords:100},fileOnlyOverrides:[],administratorStylePreferences:{},omittedStylePreferences:[],stages:[{id:'full-writing',label:'Full writing',order:1,enabled:true,documents:[{kind:'full',label:'Full',required:true,writer:route,reviewer:route,writerPromptVersion:'writer-v1',reviewerPromptVersion:'reviewer-v1',rewriteLimit:2,acceptancePolicy:'accept_with_warnings'}]}]}
  const processingFor = id => {
    const run = runs.find(r => r.id === id)
    return {run:{id,campaign:run.campaign,number:run.number,date:run.date,status:run.status,reason:run.reason,approved:run.approved,modelRevision:run.modelRevision,documents:[{kind:'full',state:'held',revision:1,usedRewrites:0,maxRewrites:3}]},configuration:{scope:'run-pinned',revision:run.modelRevision,currentRevision:snapshot.modelsRevision,matchesCurrent:true,status:'available',workflow:{...workflow,scope:'run-pinned',notice:'Fixture pinned workflow'}},timeline:{events:[],after:0,limit:100,hasMore:false,truncated:false}}
  }
  let signedIn = true, processingRequests = []
  const streams = new Set()
  const server = createServer(async (req,res) => {
    const url = new URL(req.url,'http://localhost')
    if (url.pathname === '/api/events') {
      if (!signedIn) {res.writeHead(401,{'Content-Type':'application/json'});return res.end(JSON.stringify({error:'Sign in required'}))}
      res.writeHead(200,{'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': contact\n\n');streams.add(res);req.on('close',()=>streams.delete(res));return
    }
    if (url.pathname === '/api/logout') {signedIn = false;res.writeHead(204);return res.end()}
    if (url.pathname.startsWith('/api/')) {
      res.setHeader('Content-Type','application/json');res.setHeader('Cache-Control','no-store')
      if (!signedIn) {res.statusCode = 401;return res.end(JSON.stringify({error:'Sign in required'}))}
      if (req.method === 'GET') {
        const processingMatch = /^\/api\/runs\/([^/]+)\/processing$/.exec(url.pathname)
        if (processingMatch) {const id = decodeURIComponent(processingMatch[1]);processingRequests.push(id);return runs.some(r => r.id === id) ? res.end(JSON.stringify(processingFor(id))) : (res.statusCode = 404,res.end(JSON.stringify({error:'Session not found'})))}
        if (url.pathname === '/api/campaigns') return res.end(JSON.stringify(campaigns))
        if (url.pathname === '/api/workflow') return res.end(JSON.stringify(workflow))
        if (url.pathname === '/api/campaigns/linked-fixture/sessions') return res.end('[]')
        return res.end(JSON.stringify(snapshot))
      }
      return res.end('{}')
    }
    const path = resolve(process.env.UI_DIST || 'dist',`.${url.pathname === '/' ? '/index.html' : url.pathname}`)
    try {res.setHeader('Content-Type',path.endsWith('.js') ? 'text/javascript' : path.endsWith('.css') ? 'text/css' : 'text/html');res.setHeader('Cache-Control','no-store');res.end(await readFile(path))} catch {res.writeHead(404).end()}
  })
  await new Promise(r => server.listen(0,'127.0.0.1',r))
  let browser
  try {
    browser = await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium',headless:true,args:['--no-sandbox']})
    const page = await browser.newPage()
    page.setDefaultTimeout(10000)
    const errors = [];page.on('pageerror',e => errors.push(e.message))
    let beforeUnloadAction = 'accept', dialogs = []
    page.on('dialog', dialog => {
      dialogs.push(dialog.type())
      return dialog.type() === 'beforeunload' && beforeUnloadAction === 'dismiss' ? dialog.dismiss() : dialog.accept()
    })
    const base = `http://127.0.0.1:${server.address().port}`
    const routeOf = () => {const url = new URL(page.url());return {path:url.pathname,view:url.searchParams.get('view') ?? 'morning',run:url.searchParams.get('run'),campaign:url.searchParams.get('campaign')}}
    const ready = async heading => {await page.getByRole('heading',{name:heading,exact:true}).waitFor()}

    await page.goto(`${base}/`)
    await ready('Morning report')
    assert.equal(await page.getByRole('button',{name:'Sign out',exact:true}).count(),1)
    const nav = page.getByRole('navigation')
    assert.equal(await nav.getByRole('link',{name:'Sessions',exact:true}).getAttribute('href'),'/?view=sessions')
    await nav.getByRole('link',{name:'Sessions',exact:true}).click()
    await ready('Sessions')
    assert.equal(routeOf().view,'sessions')
    assert.equal(await nav.getByRole('link',{name:'Sessions',exact:true}).getAttribute('aria-current'),'page')
    assert.equal(await page.getByRole('link',{name:/Open .* session/}).count(),3)
    const sessionLink = page.getByRole('link',{name:'Open Alpha Expedition session 11',exact:true})
    assert.equal(await sessionLink.getAttribute('href'),'/?view=workbench&run=run-1')
    assert.ok((await page.getByRole('link',{name:'View progress',exact:true}).evaluateAll(links => links.map(link => link.getAttribute('href')))).includes('/?view=progress&run=run-1'))
    await sessionLink.click()
    await ready('Alpha Expedition')
    assert.deepEqual(routeOf(),{path:'/',view:'workbench',run:'run-1',campaign:null})
    await page.getByText('Alpha Expedition',{exact:false}).first().waitFor()
    await page.getByRole('link',{name:/Processing details/}).click()
    await ready('Processing workflow')
    assert.deepEqual(routeOf(),{path:'/',view:'workflow',run:'run-1',campaign:null})
    await page.getByRole('heading',{name:'Run-pinned configuration'}).waitFor()
    assert.equal(await page.getByLabel('Session',{exact:true}).inputValue(),'run-1')

    await page.goBack();await ready('Alpha Expedition')
    assert.equal(routeOf().view,'workbench')
    await page.goForward();await ready('Processing workflow')
    assert.equal(routeOf().view,'workflow')
    await page.reload();await ready('Processing workflow')
    assert.equal(await page.getByLabel('Session',{exact:true}).inputValue(),'run-1')
    await page.getByRole('heading',{name:'Run-pinned configuration'}).waitFor()

    await page.goto(`${base}/?view=workbench&run=run-3`)
    await ready('Gamma Expedition')
    await page.getByText('Gamma Expedition',{exact:false}).first().waitFor()
    await page.goto(`${base}/?view=workflow&run=run-1`)
    await ready('Processing workflow')
    await page.getByRole('heading',{name:'Run-pinned configuration'}).waitFor()
    await Promise.all([page.waitForURL(url => url.searchParams.get('run') === 'run-2'),page.getByLabel('Session',{exact:true}).selectOption('run-2').catch(()=>{})])
    await ready('Processing workflow')
    assert.equal(await page.getByLabel('Session',{exact:true}).inputValue(),'run-2')
    await page.goBack();await ready('Processing workflow')
    assert.equal(routeOf().run,'run-1')
    assert.equal(await page.getByLabel('Session',{exact:true}).inputValue(),'run-1')

    await page.goto(`${base}/?view=workbench&run=missing`)
    await ready('Session not found')
    assert.equal(await page.getByRole('link',{name:'Return to sessions'}).getAttribute('href'),'/?view=sessions')
    await page.getByRole('link',{name:'Return to sessions'}).click()
    await ready('Sessions')
    assert.equal(await page.getByRole('link',{name:/Open .* session/}).count(),3)
    await page.goto(`${base}/?view=workflow&run=missing`)
    await ready('Processing workflow')
    await page.getByRole('alert').filter({hasText:'Session not found'}).waitFor()
    assert.equal(await page.getByLabel('Session',{exact:true}).inputValue(),'')
    assert.ok(!processingRequests.includes('missing'))
    await page.goto(`${base}/?view=import&campaign=missing-campaign`)
    await ready('Import a recording')
    await page.getByRole('alert').filter({hasText:'Pinned campaign is unavailable'}).waitFor()
    assert.equal(await page.getByLabel('Import type',{exact:true}).inputValue(),'__unavailable')
    assert.equal(await page.getByRole('button',{name:'Import privately'}).isDisabled(),true)
    await page.goto(`${base}/?view=import&campaign=standalone-fixture`)
    await ready('Import a recording')
    await page.getByRole('button',{name:'Import standalone session'}).waitFor()
    assert.equal(await page.getByLabel('Import type',{exact:true}).inputValue(),'standalone:standalone-fixture')
    await page.goto(`${base}/?view=import&campaign=linked-fixture`)
    await ready('Import a recording')
    await page.getByLabel('Linked session',{exact:true}).waitFor()
    assert.equal(await page.getByLabel('Import type',{exact:true}).inputValue(),'linked:linked-fixture')

    campaigns.local.push({...campaigns.local[0],id:'linked-fixture',name:'Colliding Local'})
    try {
      await page.goto(`${base}/?view=campaigns`)
      await ready('Campaigns')
      assert.equal(await page.getByRole('link',{name:'Import recording for Colliding Local'}).getAttribute('href'),'/?view=import&campaign=linked-fixture&type=standalone')
      await page.goto(`${base}/?view=import&campaign=linked-fixture&type=standalone`)
      await ready('Import a recording')
      await page.waitForFunction(() => document.querySelector('select[aria-label="Import type"]')?.value === 'standalone:linked-fixture')
      assert.equal(await page.getByLabel('Import type',{exact:true}).inputValue(),'standalone:linked-fixture')
      await page.goto(`${base}/?view=import&campaign=linked-fixture&type=linked`)
      await ready('Import a recording')
      await page.waitForFunction(() => document.querySelector('select[aria-label="Import type"]')?.value === 'linked:linked-fixture')
      assert.equal(await page.getByLabel('Import type',{exact:true}).inputValue(),'linked:linked-fixture')
      await page.goto(`${base}/?view=import&campaign=linked-fixture`)
      await ready('Import a recording')
      await page.waitForFunction(() => document.querySelector('select[aria-label="Import type"]')?.value === '__unavailable')
      assert.equal(await page.getByLabel('Import type',{exact:true}).inputValue(),'__unavailable')
    } finally {campaigns.local.pop()}

    await page.goto(`${base}/?view=sessions`)
    await ready('Sessions')
    await page.getByRole('link',{name:'Open Alpha Expedition session 11',exact:true}).click()
    await ready('Alpha Expedition')
    await page.getByRole('link',{name:/Processing details/}).click()
    await ready('Processing workflow')
    await page.getByRole('heading',{name:'Run-pinned configuration'}).waitFor()
    await page.goBack();await ready('Alpha Expedition')
    await page.getByRole('button',{name:'Full · Held'}).click()
    const draft = page.getByRole('textbox',{name:'Document text'})
    await draft.click()
    await draft.fill('Unsaved local draft')
    await page.getByText('Unsaved changes',{exact:true}).waitFor()
    const sessionsLink = nav.getByRole('link',{name:'Sessions',exact:true})
    const beforeStay = dialogs.length
    beforeUnloadAction = 'dismiss'
    await sessionsLink.click()
    assert.equal(dialogs.length,beforeStay + 1)
    assert.equal(dialogs.at(-1),'beforeunload')
    assert.deepEqual(routeOf(),{path:'/',view:'workbench',run:'run-1',campaign:null})
    assert.equal(await draft.inputValue(),'Unsaved local draft')
    const beforeLeave = dialogs.length
    beforeUnloadAction = 'accept'
    await sessionsLink.click()
    await ready('Sessions')
    assert.equal(dialogs.length,beforeLeave + 1)
    assert.equal(dialogs.at(-1),'beforeunload')
    assert.equal(routeOf().view,'sessions')
    assert.equal(await page.getByRole('link',{name:/Open .* session/}).count(),3)
    assert.equal(await page.getByRole('link',{name:'Open Alpha Expedition session 11',exact:true}).count(),1)
    await page.getByRole('link',{name:'Open Alpha Expedition session 11',exact:true}).click()
    await ready('Alpha Expedition')
    await page.getByRole('button',{name:'Full · Held'}).click()
    assert.equal(await page.getByRole('textbox',{name:'Document text'}).inputValue(),'Original one.')
    assert.equal(await page.getByText('Unsaved changes',{exact:true}).count(),0)

    await page.getByRole('button',{name:'Sign out',exact:true}).click()
    await ready('GM Chronicler')
    assert.deepEqual(routeOf(),{path:'/',view:'morning',run:null,campaign:null})
    assert.equal(await page.getByRole('navigation').count(),0)
    assert.equal(await page.getByRole('button',{name:'Sign out',exact:true}).count(),0)
    assert.equal(await page.getByRole('link',{name:'Sign in with Discord',exact:true}).getAttribute('href'),'/auth/login')
    assert.ok(!(await page.locator('body').innerText()).includes('Alpha Expedition'))
    await page.goBack()
    await ready('GM Chronicler')
    assert.equal(await page.getByRole('navigation').count(),0)
    assert.equal(await page.getByRole('link',{name:'Sign in with Discord',exact:true}).count(),1)
    assert.ok(!(await page.locator('body').innerText()).includes('Linked Expo'))
    assert.ok(!(await page.locator('body').innerText()).includes('Import a recording'))
    await page.goto(`${base}/?view=workflow&run=run-1`)
    await ready('GM Chronicler')
    assert.equal(await page.getByRole('navigation').count(),0)
    assert.equal(await page.getByRole('link',{name:'Sign in with Discord',exact:true}).count(),1)
    assert.ok(!(await page.locator('body').innerText()).includes('Processing workflow'))
    assert.ok(dialogs.every(type=>type === 'beforeunload'))
    assert.deepEqual(errors,[])
  } finally {await browser?.close();for(const stream of streams)stream.end();server.closeAllConnections();await new Promise(r=>server.close(r))}
})
