// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Synthetic guarded API; same loopback-only fixture pattern as ui.test.mjs.
test('progress route derives persisted stage, survives reload, and stops/resumes with versioned actions', async () => {
  const now = Date.now()
  const baseRun = {campaign:'Progress Expedition',slot:'Friday table',date:'2026-12-18',number:12,status:'held',reason:'Review the local draft',version:1,source:{recording:'fixture.zip',voices:['GM','Player'],tracks:[{id:'1',name:'GM'},{id:'2',name:'Player'}]},mapping:{GM:'1',Player:'2'},documents:[],receipts:[],modelRevision:'a'.repeat(64),approved:false,private:false}
  const active = {...baseRun,id:'active-run',status:'running',reason:'Working on evidence',version:3,canStop:true,canResume:false,updated:new Date(now - 1000).toISOString()}
  const privateRun = {...baseRun,id:'private-run',private:true,status:'review',reason:'Editorial checks complete; review release separately',version:2,documents:[{kind:'full',text:'Private draft.',revision:1,state:'accepted',used:1,max:3,findings:[]},{kind:'teaser',text:'Private teaser.',revision:1,state:'accepted',used:1,max:3,findings:[]}],canStop:false,canResume:false,variantProgress:[{kind:'limerick',state:'accepted',attempt:1,limit:2},{kind:'snarky',state:'held',attempt:1,limit:3}]}
  const published = {...baseRun,id:'published-run',status:'completed',reason:'Release finished; inspect separate delivery receipts',version:4,approved:true,documents:[{kind:'full',text:'Published draft.',revision:1,state:'accepted',used:1,max:3,findings:[]}],receipts:[{destination:'Vault',state:'verified',detail:'Canonical notes verified'}]}
  const mappingRun = {...baseRun,id:'mapping-run',status:'held',reason:'Confirm transcript voice against recording tracks',version:1,mapping:{},canStop:false,canResume:false}
  const heldRun = {...baseRun,id:'held-run',private:true,status:'held',reason:'Editorial work remains; review or continue generation',version:2,documents:[{kind:'full',text:'Held draft.',revision:1,state:'held',used:1,max:3,findings:[]}],canStop:false,canResume:false}
  const stalledRun = {...baseRun,id:'stalled-run',status:'held',reason:'Analysis held; review the session workbench',version:2,canStop:false,canResume:false}
  const blockedRun = {...baseRun,id:'blocked-run',private:true,status:'stopped',reason:'Stopped after an uncertain model operation; reconciliation required before resume',version:3,canStop:false,canResume:false,resumeBlocked:true}
  const outlineDraftRun = {...baseRun,id:'outline-draft-run',status:'running',reason:'Working on outline draft',version:2,canStop:true,canResume:false}
  const outlineReviewRun = {...baseRun,id:'outline-review-run',status:'running',reason:'Working on outline review',version:2,canStop:true,canResume:false}
  const outlineRewriteRun = {...baseRun,id:'outline-rewrite-run',status:'running',reason:'Working on outline rewrite',version:2,canStop:true,canResume:false}
  const outlineHeldRun = {...baseRun,id:'outline-held-run',status:'held',reason:'Outline held',version:2,canStop:false,canResume:false}
  const parallelRun = {...baseRun,id:'parallel-run',status:'running',reason:'Working on parallel summaries',version:5,canStop:true,canResume:false,updated:new Date(now - 1000).toISOString(),variantProgress:[{kind:'dramatic',state:'queued',attempt:0,limit:3},{kind:'snarky',state:'revising',action:'rewrite',attempt:2,limit:3},{kind:'limerick',state:'reviewing',action:'provider-secret raw text',attempt:1,limit:2}]}
  const parallelHeldRun = {...baseRun,id:'parallel-held-run',status:'held',reason:'Review parallel summaries',version:2,canStop:false,canResume:false,variantProgress:[{kind:'limerick',state:'uncertain',attempt:1,limit:2},{kind:'dramatic',state:'accepted',attempt:1,limit:3},{kind:'snarky',state:'held',attempt:1,limit:3}]}
  const parallelLegacyRun = {...baseRun,id:'parallel-legacy-run',status:'running',reason:'Working on parallel summaries',version:2,canStop:true,canResume:false,variantProgress:[{kind:'teaser',state:'held',attempt:1,limit:2},{kind:'dramatic',state:'accepted_warnings',attempt:1,limit:3},{kind:'campaign so far',state:'held',attempt:1,limit:2},{kind:'snarky',state:'paused',attempt:1,limit:3}]}
  const snapshot = {runs:[active,privateRun,published,mappingRun,heldRun,stalledRun,blockedRun,outlineDraftRun,outlineReviewRun,outlineRewriteRun,outlineHeldRun,parallelRun,parallelHeldRun,parallelLegacyRun],events:[
    {sequence:1,run:'active-run',at:new Date(now - 5000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:2,run:'active-run',at:new Date(now - 1000).toISOString(),stage:'evidence',detail:'Evidence window saved'},
    {sequence:3,run:'private-run',at:new Date(now - 9000).toISOString(),stage:'import',detail:'Private source stored'},
    {sequence:4,run:'private-run',at:new Date(now - 4000).toISOString(),stage:'review',detail:'Private draft ready'},
    {sequence:5,run:'published-run',at:new Date(now - 9000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:6,run:'published-run',at:new Date(now - 2000).toISOString(),stage:'delivery',detail:'Vault: verified'},
    {sequence:7,run:'mapping-run',at:new Date(now - 8000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:8,run:'held-run',at:new Date(now - 7000).toISOString(),stage:'review',detail:'Private draft held for review'},
    {sequence:9,run:'stalled-run',at:new Date(now - 6500).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:10,run:'stalled-run',at:new Date(now - 6000).toISOString(),stage:'evidence',detail:'Evidence window saved'},
    {sequence:11,run:'stalled-run',at:new Date(now - 5500).toISOString(),stage:'attention',detail:'Analysis stopped before drafting'},
    {sequence:12,run:'blocked-run',at:new Date(now - 5000).toISOString(),stage:'stopped',detail:'Stopped after an uncertain model operation; reconciliation required before resume'},
    {sequence:13,run:'outline-draft-run',at:new Date(now - 4000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:14,run:'outline-draft-run',at:new Date(now - 3000).toISOString(),stage:'outline draft',detail:'Outline draft reserved'},
    {sequence:15,run:'outline-review-run',at:new Date(now - 4000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:16,run:'outline-review-run',at:new Date(now - 3000).toISOString(),stage:'outline review',detail:'Outline review reserved'},
    {sequence:17,run:'outline-rewrite-run',at:new Date(now - 4000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:18,run:'outline-rewrite-run',at:new Date(now - 3000).toISOString(),stage:'outline rewrite',detail:'Outline rewrite reserved'},
    {sequence:19,run:'outline-held-run',at:new Date(now - 4000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:20,run:'outline-held-run',at:new Date(now - 3000).toISOString(),stage:'outline held',detail:'Outline held'},
    {sequence:21,run:'parallel-run',at:new Date(now - 5000).toISOString(),stage:'import',detail:'Source stored'},
    {sequence:22,run:'parallel-run',at:new Date(now - 1000).toISOString(),stage:'review',detail:'Parallel review started'},
    {sequence:23,run:'parallel-held-run',at:new Date(now - 1000).toISOString(),stage:'review',detail:'Parallel review held'},
    {sequence:24,run:'parallel-legacy-run',at:new Date(now - 1000).toISOString(),stage:'review',detail:'Parallel review started'},
  ],sequence:24,nextScan:'',csrf:'progress-token',modelsRevision:'a'.repeat(64),testMode:false,automation:false,scanConfigured:true}
  const streams = new Set(), actions = [], errors = []
  let failStop = false, blockEvents = false
  const send = (res, data, status = 200) => {if (res.writableEnded) return;res.writeHead(status, {'Content-Type':'application/json','Cache-Control':'no-store'});res.end(JSON.stringify(data))}
  const broadcast = () => {for (const stream of streams) stream.write(`data: {"sequence":${snapshot.sequence}}\n\n`)}
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    if (url.pathname === '/api/events') {
      if (blockEvents) return send(res, {error:'Events unavailable'}, 503)
      res.writeHead(200, {'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': fixture\n\n');streams.add(res);req.on('close', () => streams.delete(res));return
    }
    if (url.pathname.startsWith('/api/')) {
      if (req.method === 'GET') {
        if (url.pathname === '/api/snapshot') return send(res, snapshot)
        return send(res, snapshot)
      }
      assert.equal(req.headers['x-csrf-token'], snapshot.csrf)
      const match = /^\/api\/runs\/([^/]+)\/action$/.exec(url.pathname)
      if (!match) return send(res, {error:'Unknown fixture endpoint'}, 404)
      const body = JSON.parse(Buffer.concat(await Array.fromAsync(req)).toString('utf8'))
      actions.push(body)
      assert.ok(body.actionId && body.actionId.length >= 12)
      const run = snapshot.runs.find(item => item.id === match[1])
      if (!run) return send(res, {error:'Run not found'}, 404)
      if (failStop && body.action === 'stop') return send(res, {error:'Stop rejected: release has already started'}, 409)
      if (body.version !== run.version) return send(res, {error:'Checkpoint changed. Refresh before deciding.'}, 409)
      if (body.action === 'stop' && run.canStop) Object.assign(run, {status:'stopping', reason:'Stop requested; no new operations start', canStop:false, canResume:false, version:run.version + 1})
      else if (body.action === 'resume' && run.canResume) Object.assign(run, {status:'running', reason:'Working on resume', canStop:true, canResume:false, version:run.version + 1})
      return send(res, run)
    }
    const path = resolve(process.env.UI_DIST || 'dist', `.${url.pathname === '/' ? '/index.html' : url.pathname}`)
    try {const content = await readFile(path);res.setHeader('Content-Type', path.endsWith('.js') ? 'text/javascript' : path.endsWith('.css') ? 'text/css' : 'text/html');res.end(content)}
    catch {res.writeHead(404).end()}
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  let browser
  try {
    browser = await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium', headless:true, args:['--no-sandbox']})
    const page = await browser.newPage({viewport:{width:320,height:720}})
    page.setDefaultTimeout(10000)
    page.on('pageerror', error => errors.push(error.message))
    const base = `http://127.0.0.1:${server.address().port}`

    await page.goto(`${base}/?view=progress&run=active-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('heading', {name:'Current stage: Analyze', exact:true}).waitFor()
    for (const stage of ['Prepare recording','Match speakers','Analyze','Write & review','Publish']) await page.getByText(stage, {exact:true}).first().waitFor()
    await page.getByText('Elapsed', {exact:true}).waitFor()
    await page.getByText('Last verified update', {exact:true}).waitFor()
    assert.equal(await page.locator('.progress-panel h2 + .progress-task').innerText(), 'Evidence window saved')
    assert.equal(await page.getByText('Run version 3', {exact:false}).count(), 0)
    assert.equal(await page.getByRole('heading', {name:'Parallel summaries', exact:true}).count(), 0)
    await page.getByText('Stop prevents new operations from starting and lets any already running finish. Saved work and recorded model charges are retained.', {exact:false}).waitFor()
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true)
    const stopButton = page.getByRole('button', {name:'Stop processing', exact:true})
    assert.equal(await stopButton.count(), 1)
    assert.equal(await stopButton.isEnabled(), true)
    await stopButton.click()
    await page.getByText('Stop requested. No new operations will start; any already running may finish before pausing.', {exact:true}).waitFor()
    assert.equal(actions.at(-1).action, 'stop')
    assert.equal(actions.at(-1).version, 3)
    await page.reload()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByText('Stop requested. No new operations will start; any already running may finish before pausing.', {exact:true}).waitFor()
    Object.assign(active, {status:'stopped', reason:'Stopped by operator; resume to continue saved work', canStop:false, canResume:true, version:active.version + 1})
    broadcast()
    const resumeButton = page.getByRole('button', {name:'Resume', exact:true})
    await resumeButton.waitFor()
    await page.getByText('Stopped. Saved work is retained. Resume continues the same run.', {exact:true}).waitFor()
    await resumeButton.click()
    await page.getByRole('button', {name:'Stop processing', exact:true}).waitFor()
    assert.equal(actions.at(-1).action, 'resume')
    assert.equal(actions.at(-1).version, 5)
    failStop = true
    await page.getByRole('button', {name:'Stop processing', exact:true}).click()
    await page.getByRole('alert').filter({hasText:'Stop rejected: release has already started'}).waitFor()

    await page.goto(`${base}/?view=progress&run=parallel-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('heading', {name:'Current stage: Write & review', exact:true}).waitFor()
    const parallelSection = page.locator('.progress-parallels')
    await parallelSection.getByRole('heading', {name:'Parallel summaries', exact:true}).waitFor()
    assert.equal(await page.evaluate(() => {
      const panel = document.querySelector('.progress-panel')
      const status = panel?.querySelector('.progress-facts')
      const parallels = panel?.querySelector('.progress-parallels')
      const stages = panel?.querySelector('.progress-stages')
      return !!status && !!parallels && !!stages &&
        !!(status.compareDocumentPosition(parallels) & Node.DOCUMENT_POSITION_FOLLOWING) &&
        !!(parallels.compareDocumentPosition(stages) & Node.DOCUMENT_POSITION_FOLLOWING)
    }), true)
    await parallelSection.getByText('Each summary has a separate review and can finish in any order. Queued summaries may start later.', {exact:true}).waitFor()
    assert.equal(await parallelSection.locator('ol').count(), 0)
    assert.equal(await parallelSection.locator('ul.progress-parallel-list > li').count(), 3)
    const parallelItems = parallelSection.locator('.progress-parallel-item')
    assert.deepEqual(await parallelItems.locator('h4').allInnerTexts(), ['Snarky','Limerick','Dramatic'])
    await parallelItems.nth(0).getByText('Revising', {exact:true}).waitFor()
    await parallelItems.nth(0).getByText('Action: Rewrite', {exact:true}).waitFor()
    await parallelItems.nth(0).getByText('Attempt 2 of 3', {exact:true}).waitFor()
    await parallelItems.nth(1).getByText('Reviewing', {exact:true}).waitFor()
    await parallelItems.nth(2).getByText('Queued', {exact:true}).waitFor()
    const parallelText = await parallelSection.innerText()
    assert.ok(!parallelText.includes('provider-secret'))
    assert.ok(!parallelText.includes('Attempt 1 of 2'))
    assert.equal(await page.getByRole('button', {name:'Stop processing', exact:true}).count(), 1)
    const narrowBoxes = await parallelItems.evaluateAll(nodes => nodes.map(node => {const box = node.getBoundingClientRect(); return {x:box.x,y:box.y,width:box.width}}))
    assert.ok(narrowBoxes[1].y > narrowBoxes[0].y && narrowBoxes[2].y > narrowBoxes[1].y)
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true)
    await page.setViewportSize({width:1440,height:1000})
    const wideBoxes = await parallelItems.evaluateAll(nodes => nodes.map(node => {const box = node.getBoundingClientRect(); return {x:box.x,y:box.y,width:box.width}}))
    assert.ok(Math.abs(wideBoxes[0].y - wideBoxes[1].y) < 1 && Math.abs(wideBoxes[1].y - wideBoxes[2].y) < 1)
    assert.ok(Math.abs(wideBoxes[0].width - wideBoxes[1].width) < 1 && Math.abs(wideBoxes[1].width - wideBoxes[2].width) < 1)
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true)
    if (process.env.SCREENSHOT_DIR) await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/progress-parallel-wide.png`, fullPage:true})
    await page.setViewportSize({width:320,height:900})
    if (process.env.SCREENSHOT_DIR) await page.screenshot({path:`${process.env.SCREENSHOT_DIR}/progress-parallel-narrow.png`, fullPage:true})
    blockEvents = true
    for (const stream of streams) stream.destroy()
    await page.getByText('Connection lost.', {exact:true}).waitFor()
    await parallelSection.getByText('Revising', {exact:true}).waitFor()
    await parallelSection.getByText('Attempt 2 of 3', {exact:true}).waitFor()
    await parallelSection.getByText('Reviewing', {exact:true}).waitFor()
    Object.assign(parallelRun, {status:'review', reason:'Editorial checks complete; review release separately', canStop:false, canResume:false, version:parallelRun.version + 1, variantProgress:[{kind:'snarky',state:'accepted',attempt:1,limit:3},{kind:'dramatic',state:'queued',attempt:0,limit:3},{kind:'limerick',state:'revising',action:'limerick_correction',attempt:1,limit:2}]})
    blockEvents = false
    await page.reload()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('heading', {name:'Current stage: Write & review', exact:true}).waitFor()
    const reloadedParallel = page.locator('.progress-parallels')
    assert.equal(await reloadedParallel.locator('.progress-parallel-item').count(), 3)
    assert.deepEqual(await reloadedParallel.locator('h4').allInnerTexts(), ['Snarky','Limerick','Dramatic'])
    const reloadedItems = reloadedParallel.locator('.progress-parallel-item')
    await reloadedItems.nth(0).getByText('Accepted', {exact:true}).waitFor()
    await reloadedItems.nth(1).getByText('Revising', {exact:true}).waitFor()
    await reloadedItems.nth(1).getByText('Attempt 1 of 2', {exact:true}).waitFor()
    await reloadedItems.nth(1).getByText('Action: Limerick correction', {exact:true}).waitFor()
    await reloadedItems.nth(2).getByText('Queued', {exact:true}).waitFor()

    await page.goto(`${base}/?view=progress&run=parallel-held-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    const heldSection = page.locator('.progress-parallels')
    assert.deepEqual(await heldSection.locator('h4').allInnerTexts(), ['Snarky','Limerick','Dramatic'])
    const heldItems = heldSection.locator('.progress-parallel-item')
    const snarkyHeld = heldItems.filter({hasText:'Snarky'})
    await snarkyHeld.getByText('Held', {exact:true}).waitFor()
    await snarkyHeld.getByText('Needs attention. Review this summary in the session workbench before continuing.', {exact:true}).waitFor()
    assert.equal(await snarkyHeld.getByRole('link', {name:/Open session workbench to review Snarky/}).getAttribute('href'), '/?view=workbench&run=parallel-held-run')
    const limerickUncertain = heldItems.filter({hasText:'Limerick'})
    await limerickUncertain.getByText('Uncertain', {exact:true}).waitFor()
    await limerickUncertain.getByText('Status uncertain after an interrupted operation. Reconcile this summary in the session workbench before continuing.', {exact:true}).waitFor()
    assert.equal(await limerickUncertain.getByRole('link', {name:/Open session workbench to reconcile Limerick/}).getAttribute('href'), '/?view=workbench&run=parallel-held-run')
    await heldItems.filter({hasText:'Dramatic'}).getByText('Accepted', {exact:true}).waitFor()
    assert.ok(!(await heldSection.innerText()).includes('Attempt'))

    await page.goto(`${base}/?view=progress&run=parallel-legacy-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    const legacySection = page.locator('.progress-parallels')
    assert.deepEqual(await legacySection.locator('h4').allInnerTexts(), ['Snarky','Dramatic'])
    await legacySection.getByText('Paused', {exact:true}).waitFor()
    await legacySection.getByText('Accepted with warnings', {exact:true}).waitFor()
    const legacyText = await legacySection.innerText()
    assert.ok(!legacyText.includes('Limerick'))
    assert.ok(!legacyText.toLowerCase().includes('campaign so far'))
    assert.ok(!legacyText.toLowerCase().includes('teaser'))

    await page.goto(`${base}/?view=progress&run=private-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('heading', {name:'Current stage: Write & review', exact:true}).waitFor()
    await page.getByText('Private import — publication skipped.', {exact:true}).waitFor()
    assert.equal(await page.locator('.progress-outcome').innerText(), 'Private import — publication skipped. The draft is ready for private review and local download; nothing will publish.')
    await page.getByText('Skipped — private import', {exact:true}).waitFor()
    assert.equal(await page.getByRole('button', {name:/Stop processing|Resume/}).count(), 0)
    const privateParallel = page.locator('.progress-parallels')
    assert.deepEqual(await privateParallel.locator('h4').allInnerTexts(), ['Snarky','Limerick'])
    await privateParallel.locator('.progress-parallel-item').filter({hasText:'Snarky'}).getByText('Held', {exact:true}).waitFor()
    await privateParallel.locator('.progress-parallel-item').filter({hasText:'Limerick'}).getByText('Accepted', {exact:true}).waitFor()
    assert.equal(await privateParallel.getByRole('link', {name:/Open session workbench to review Snarky/}).getAttribute('href'), '/?view=workbench&run=private-run')

    blockEvents = true
    for (const stream of streams) stream.destroy()
    await page.getByText('Connection lost.', {exact:true}).waitFor()
    assert.equal(await page.getByText('Complete', {exact:true}).count(), 0)
    assert.equal(await page.getByText('The draft is ready for private review and local download; nothing will publish.', {exact:false}).count(), 0)
    await privateParallel.locator('.progress-parallel-item').filter({hasText:'Snarky'}).getByText('Held', {exact:true}).waitFor()
    await privateParallel.locator('.progress-parallel-item').filter({hasText:'Limerick'}).getByText('Accepted', {exact:true}).waitFor()
    blockEvents = false

    await page.goto(`${base}/?view=progress&run=held-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('heading', {name:'Current stage: Write & review', exact:true}).waitFor()
    await page.locator('.progress-stage').filter({hasText:'Write & review'}).getByText('Current', {exact:true}).waitFor()
    assert.equal(await page.getByText(/draft is ready|Draft ready/i).count(), 0)

    await page.goto(`${base}/?view=progress&run=stalled-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('heading', {name:'Current stage: Analyze', exact:true}).waitFor()
    await page.locator('.progress-stage').filter({hasText:'Analyze'}).getByText('Current', {exact:true}).waitFor()
    await page.locator('.progress-stage').filter({hasText:'Write & review'}).getByText('Not reached', {exact:true}).waitFor()

    await page.goto(`${base}/?view=progress&run=published-run`)
    await page.getByRole('heading', {name:'Current stage: Publish', exact:true}).waitFor()
    await page.getByText('Published — verified.', {exact:true}).waitFor()
    assert.equal(await page.getByText('Private import — publication skipped.', {exact:true}).count(), 0)

    await page.goto(`${base}/?view=progress&run=blocked-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByText('Stopped. This run cannot resume automatically; review and reconcile saved work before continuing.', {exact:true}).waitFor()
    await page.getByText('Inspect saved documents, analysis and receipts in the session workbench before continuing.', {exact:true}).waitFor()
    assert.equal(await page.getByRole('button', {name:/Stop processing|Resume/}).count(), 0)

    for (const [id, substep] of [['outline-draft-run','Building outline'],['outline-review-run','Reviewing outline'],['outline-rewrite-run','Revising outline']]) {
      await page.goto(`${base}/?view=progress&run=${id}`)
      await page.getByText('Live updates', {exact:true}).waitFor()
      await page.getByRole('heading', {name:'Current stage: Write & review', exact:true}).waitFor()
      assert.equal(await page.locator('.progress-outline-substep').innerText(), `Outline: ${substep}`)
    }
    await page.goto(`${base}/?view=progress&run=outline-held-run`)
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByText('Outline held.', {exact:true}).waitFor()
    const outlineLink = page.getByRole('link', {name:/Open session workbench to review outline/})
    assert.equal(await outlineLink.getAttribute('href'), '/?view=workbench&run=outline-held-run')

    await page.goto(`${base}/?view=progress&run=mapping-run`)
    await page.getByText('Speaker matching needs attention.', {exact:true}).waitFor()
    const mappingLink = page.getByRole('link', {name:/Open session workbench to match speakers/})
    assert.equal(await mappingLink.getAttribute('href'), '/?view=workbench&run=mapping-run')
    await mappingLink.click()
    await page.waitForURL(url => url.searchParams.get('view') === 'workbench' && url.searchParams.get('run') === 'mapping-run')
    assert.equal(await page.getByRole('link', {name:'Back to progress', exact:true}).getAttribute('href'), '/?view=progress&run=mapping-run')
    assert.deepEqual(errors, [])
  } finally {await browser?.close();for (const stream of streams) stream.end();server.closeAllConnections();await new Promise(resolve => server.close(resolve))}
})
