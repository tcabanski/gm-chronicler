// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Synthetic guarded API; same loopback-only fixture pattern as ui.test.mjs.
test('model tiers, legacy conversion preview and writing preferences are explicit and safe', async () => {
  const endpoint = 'https://example.invalid/v1/chat/completions'
  const longEndpoint = `https://example.invalid/${'long-provider-segment-'.repeat(8)}v1/chat/completions`
  const snapshot = {runs:[],events:[],sequence:1,nextScan:'',csrf:'fixture-token',modelsRevision:'rev-1',testMode:true,automation:false,scanConfigured:false}
  const streams = new Set(), writes = [], errors = []
  let revision = 1, failPreferenceOnce = false
  const tierConnection = (source, name) => source.tiers[name]?.connection ?? source.connection
  const sharedConnection = tiers => {
    const urls = ['premium','standard','economy'].map(name => tiers[name].connection)
    return urls.every(url => url === urls[0]) ? urls[0] : undefined
  }
  let models = {
    revision:'rev-1',format:'legacy',connection:endpoint,connections:[endpoint,longEndpoint],
    tiers:{premium:{connection:endpoint,model:'legacy-premium',reasoningEffort:'high'},standard:{connection:endpoint,model:'legacy-standard',reasoningEffort:'low'},economy:{connection:endpoint,model:'legacy-standard',reasoningEffort:'low'}},
    conversion:{revision:'rev-1',required:true,convertible:true,changes:[
      {scope:'role.reviewer',field:'model',from:'legacy-reviewer',to:'legacy-premium',action:'changed'},
      {scope:'role.reviewer',field:'reasoning_effort',from:'low',to:'high',action:'changed'},
      {scope:'documents.teaser',field:'max_rewrites',from:'1',to:'1',action:'retained'},
    ],overrides:[{scope:'documents.full.reviewer',tier:'premium',fields:['max_tokens']}]},
  }
  let preferences = {revision:'rev-1',format:'legacy',writable:false,preferences:{full:'',snarky:'',dramatic:'',limerick:'',cumulative:'',teaser:''},inherited:{snarky:'Variant house style.',cumulative:'Cumulative house style.'}}
  const nextRevision = () => `rev-${++revision}`
  const broadcast = sequence => {for (const stream of streams) stream.write(`data: {"sequence":${sequence}}\n\n`)}

  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    const send = (data, status = 200) => {res.writeHead(status, {'Content-Type':'application/json','Cache-Control':'no-store'});res.end(JSON.stringify(data))}
    if (url.pathname === '/api/events') {
      res.writeHead(200, {'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': fixture\n\n');streams.add(res);req.on('close', () => streams.delete(res));return
    }
    if (url.pathname.startsWith('/api/')) {
      if (req.method === 'GET') {
        if (url.pathname === '/api/snapshot') return send(snapshot)
        if (url.pathname === '/api/models') return send(models)
        if (url.pathname === '/api/models/preferences') return send(preferences)
        return send({error:'Unknown fixture endpoint'}, 404)
      }
      assert.equal(req.headers['x-csrf-token'], snapshot.csrf)
      const raw = Buffer.concat(await Array.fromAsync(req)).toString()
      const body = JSON.parse(raw)
      writes.push({path:url.pathname, body})
      if (url.pathname === '/api/models/test-connection') {
        assert.deepEqual(Object.keys(body).sort(), ['confirm','revision','tiers'].sort())
        assert.equal(body.confirm, false)
        for (const name of ['premium','standard','economy']) assert.ok(models.connections.includes(body.tiers[name].connection))
        const connections = [...new Set(Object.values(body.tiers).map(tier => tier.connection))]
        return send({ok:true,mode:'validation-only',inference:false,connection:sharedConnection(body.tiers),connections,message:`Validated ${connections.length} selected approved connection${connections.length === 1 ? '' : 's'} and credential availability; no inference request was sent.`})
      }
      if (url.pathname === '/api/models/preview') {
        if (body.revision !== models.revision) return send({error:'Model file changed; compare current revision'}, 409)
        const changes = []
        for (const name of ['premium','standard','economy']) {
          const before = models.tiers[name], after = body.tiers[name]
          const beforeConnection = tierConnection(models,name)
          if (beforeConnection !== after.connection) changes.push({scope:`tiers.${name}`,field:'connection',from:beforeConnection,to:after.connection,action:'changed'})
          if (before.model !== after.model) changes.push({scope:`role.${name}`,field:'model',from:before.model,to:after.model,action:'changed'})
          if (before.reasoningEffort !== after.reasoningEffort) changes.push({scope:`role.${name}`,field:'reasoning_effort',from:before.reasoningEffort,to:after.reasoningEffort,action:'changed'})
        }
        return send({revision:models.revision,required:models.format === 'legacy',convertible:models.conversion?.convertible ?? true,reason:models.conversion?.reason,changes,overrides:models.overrides ?? models.conversion?.overrides})
      }
      if (url.pathname === '/api/models') {
        assert.equal(body.confirm, true)
        assert.equal(body.connection, undefined)
        for (const name of ['premium','standard','economy']) assert.equal(typeof body.tiers[name].connection, 'string')
        if (body.revision !== models.revision) return send({error:'Model file changed; compare current revision'}, 409)
        const converted = models.format === 'legacy'
        models = {revision:nextRevision(),format:'tiers',connection:sharedConnection(body.tiers),connections:models.connections,tiers:body.tiers,overrides:models.overrides ?? models.conversion?.overrides}
        snapshot.modelsRevision = models.revision
        preferences = {...preferences,revision:models.revision,format:'tiers',writable:true}
        return send({revision:models.revision,converted,changes:[],overrides:models.overrides})
      }
      if (url.pathname === '/api/models/preferences') {
        assert.equal(body.confirm, true)
        if (failPreferenceOnce) {failPreferenceOnce = false; return send({error:'Model file changed; compare current revision'}, 409)}
        if (body.revision !== models.revision) return send({error:'Model file changed; compare current revision'}, 409)
        const next = {...preferences.preferences}
        const reset = []
        for (const [format, value] of Object.entries(body.preferences)) {
          next[format] = value === null || String(value).trim() === '' ? '' : String(value).trim()
          if (!next[format]) reset.push(format)
        }
        models = {...models, revision:nextRevision()}
        snapshot.modelsRevision = models.revision
        const message = reset.length === 1 && preferences.inherited[reset[0]] ? `${reset[0]} reset; inherited variant preference still applies.` : ''
        preferences = {...preferences,revision:models.revision,preferences:next,message}
        return send(preferences)
      }
      return send({error:'Unknown fixture endpoint'}, 404)
    }
    const path = resolve(process.env.UI_DIST || 'dist', `.${url.pathname === '/' ? '/index.html' : url.pathname}`)
    try {
      const content = await readFile(path)
      res.setHeader('Content-Type', path.endsWith('.js') ? 'text/javascript' : path.endsWith('.css') ? 'text/css' : 'text/html')
      res.end(content)
    } catch {res.writeHead(404).end()}
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  let browser
  try {
    browser = await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium', headless:true, args:['--no-sandbox']})
    const page = await browser.newPage()
    let cancelDialog = false, confirmations = [], dialogTypes = []
    page.on('dialog', dialog => {confirmations.push(dialog.message()); dialogTypes.push(dialog.type()); return cancelDialog ? dialog.dismiss() : dialog.accept()})
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(`http://127.0.0.1:${server.address().port}/`)
    await page.getByRole('heading', {name:'Morning report', exact:true}).waitFor()
    const nav = page.getByRole('navigation')

    // Legacy writing preferences are read-only and link back to Models.
    await nav.getByRole('link', {name:'Settings', exact:true}).click()
    await page.getByRole('heading', {name:'Writing preferences', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByText('Writing preferences are read-only while model settings use the legacy format.', {exact:false}).waitFor()
    for (const name of ['Full recap','Snarky','Dramatic','Limerick','Campaign So Far','Teaser']) await page.getByRole('heading', {name, exact:true}).waitFor()
    await page.getByText('Inherited from Variant (shared by Snarky, Dramatic and Limerick)', {exact:false}).first().waitFor()
    assert.equal(await page.getByRole('button', {name:/Edit .* preference/}).count(), 0)
    await page.getByRole('link', {name:/Open Models to convert/}).click()
    await page.getByRole('heading', {name:'Model settings', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()

    // Legacy first save shows a semantic preview even when unchanged.
    await page.getByText('Legacy model settings.', {exact:false}).waitFor()
    const review = page.getByRole('region', {name:'Review changes'})
    await review.getByText('First-save conversion preview.', {exact:false}).waitFor()
    await review.getByText('legacy-reviewer', {exact:true}).waitFor()
    await review.getByText('legacy-premium', {exact:true}).waitFor()
    await page.getByText('Advanced route overrides are preserved.', {exact:false}).waitFor()
    assert.equal(await page.getByRole('button', {name:'Confirm and save revision'}).isEnabled(), true)

    // Check connections is validation-only and does not write.
    await page.getByRole('button', {name:'Check connections'}).click()
    await page.getByText('Validation passed.', {exact:false}).waitFor()
    await page.getByText('not a reachability or inference test', {exact:false}).waitFor()
    const check = writes.find(write => write.path === '/api/models/test-connection')
    assert.deepEqual(Object.keys(check.body).sort(), ['confirm','revision','tiers'].sort())
    assert.deepEqual(['premium','standard','economy'].map(name => check.body.tiers[name].connection), [endpoint, endpoint, endpoint])
    assert.equal(writes.some(write => write.path === '/api/models'), false)

    // Blocked conversion is honest and keeps save disabled.
    models = {...models,revision:'rev-blocked',conversion:{revision:'rev-blocked',required:true,convertible:false,reason:'Legacy writer escalation changes endpoint or credential from its document writer; keep the file unchanged or edit it manually.',changes:[]}}
    snapshot.modelsRevision = 'rev-blocked'
    broadcast(2)
    await page.getByText('Conversion blocked.', {exact:false}).waitFor()
    await page.getByText('Legacy writer escalation changes endpoint or credential', {exact:false}).waitFor()
    assert.equal(await page.getByRole('button', {name:'Confirm and save revision'}).isDisabled(), true)
    assert.equal(writes.some(write => write.path === '/api/models'), false)

    // Restore a convertible legacy file and convert on explicit confirm, unchanged.
    models = {...models,revision:'rev-convert',conversion:{revision:'rev-convert',required:true,convertible:true,changes:[{scope:'role.reviewer',field:'model',from:'legacy-reviewer',to:'legacy-premium',action:'changed'},{scope:'documents.teaser',field:'max_rewrites',from:'1',to:'1',action:'retained'}]}}
    snapshot.modelsRevision = 'rev-convert'
    broadcast(3)
    await page.getByText('legacy-premium', {exact:true}).waitFor()
    await page.getByRole('button', {name:'Confirm and save revision'}).click()
    await page.getByText('Model configuration saved. Legacy settings were converted to tiers.', {exact:false}).waitFor()
    const savedModel = writes.find(write => write.path === '/api/models')
    assert.equal(savedModel.body.revision, 'rev-convert')
    assert.equal(savedModel.body.tiers.premium.model, 'legacy-premium')
    assert.equal(savedModel.body.tiers.standard.model, 'legacy-standard')
    assert.equal(savedModel.body.connection, undefined)
    assert.deepEqual(['premium','standard','economy'].map(name => savedModel.body.tiers[name].connection), [endpoint, endpoint, endpoint])
    assert.equal(models.connection, endpoint)

    // Writing preferences: list status, one field at a time, scope, hints, reset inheritance and conflict.
    await nav.getByRole('link', {name:'Settings', exact:true}).click()
    await page.getByRole('heading', {name:'Writing preferences', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByText('apply to all campaigns and new sessions', {exact:false}).waitFor()
    await page.getByRole('button', {name:'Edit Full recap preference'}).click()
    const fullEditor = page.getByLabel(/Full recap preference/)
    const snarkyButton = page.getByRole('button', {name:'Edit Snarky preference'})
    assert.equal(await page.locator('textarea').count(), 1)
    await page.getByText('Built-in style:', {exact:false}).waitFor()
    await fullEditor.fill('Keep the full recap concise.')
    await page.getByRole('button', {name:'Save preference'}).click()
    await page.getByText('Custom: Keep the full recap concise.', {exact:false}).waitFor()
    assert.equal(preferences.preferences.full, 'Keep the full recap concise.')

    await snarkyButton.click()
    const snarkyEditor = page.getByLabel(/Snarky preference/)
    await page.getByText('inherited Variant (shared by Snarky, Dramatic and Limerick) preference still applies', {exact:false}).waitFor()
    await snarkyEditor.fill('Temporary snarky note.')
    cancelDialog = true
    await page.getByRole('button', {name:'Edit Dramatic preference'}).click()
    assert.match(confirmations.at(-1), /Discard unsaved writing preference changes/)
    assert.equal(await snarkyEditor.inputValue(), 'Temporary snarky note.')
    await nav.getByRole('link', {name:'Models', exact:true}).click()
    assert.equal(dialogTypes.at(-1), 'beforeunload')
    assert.equal(await snarkyEditor.inputValue(), 'Temporary snarky note.')
    cancelDialog = false
    await page.getByRole('button', {name:'Reset to effective default'}).click()
    assert.match(confirmations.at(-1), /inherited Variant/)
    await page.getByText('Snarky reset; inherited variant preference still applies.', {exact:false}).waitFor()
    assert.equal(preferences.preferences.snarky, '')
    await page.getByText('Inherited from Variant (shared by Snarky, Dramatic and Limerick)', {exact:false}).first().waitFor()

    await page.getByRole('button', {name:'Edit Full recap preference'}).click()
    const conflictEditor = page.getByLabel(/Full recap preference/)
    await conflictEditor.fill('Conflict draft.')
    models = {...models,revision:'rev-external'}
    preferences = {...preferences,revision:'rev-external'}
    snapshot.modelsRevision = 'rev-external'
    broadcast(4)
    await page.getByText('Another model revision is current.', {exact:false}).waitFor()
    assert.equal(await conflictEditor.inputValue(), 'Conflict draft.')
    assert.equal(await page.getByRole('button', {name:'Save preference'}).isDisabled(), true)
    await page.getByRole('button', {name:'Load latest revision, keep my text'}).click()
    await page.waitForFunction(() => !document.body.innerText.includes('Another model revision is current.'))
    assert.equal(await conflictEditor.inputValue(), 'Conflict draft.')
    failPreferenceOnce = true
    await page.getByRole('button', {name:'Save preference'}).click()
    await page.getByText('Model file changed; compare current revision', {exact:false}).waitFor()
    assert.equal(await conflictEditor.inputValue(), 'Conflict draft.')
    await page.getByRole('button', {name:'Save preference'}).click()
    await page.getByText('Custom: Conflict draft.', {exact:false}).waitFor()
    assert.equal(preferences.preferences.full, 'Conflict draft.')

    // Responsive widths and keyboard focus in Settings and Models.
    for (const width of [320,390,768,1440,1920,2560]) {
      await page.setViewportSize({width, height:900})
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `Settings overflow at ${width}px`)
    }
    await page.getByRole('button', {name:'Edit Teaser preference'}).click()
    const teaserEditor = page.getByLabel(/Teaser preference/)
    await teaserEditor.focus()
    assert.equal(await teaserEditor.evaluate(e => document.activeElement === e), true)
    for (const control of [teaserEditor, page.getByRole('button', {name:'Save preference'})]) {
      const box = await control.boundingBox()
      assert.ok(box.height >= 44, 'Preference control is too short')
    }
    await page.getByRole('button', {name:'Cancel'}).click()
    await nav.getByRole('link', {name:'Models', exact:true}).click()
    await page.getByRole('heading', {name:'Model settings', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()
    // Preference writes advance the model file revision; wait for Models to load that revision before editing.
    await page.getByText(models.revision, {exact:true}).waitFor()

    // Existing tier file: distinct connection changes are previewed, checked, dirtied and saved.
    const premiumConnection = page.getByRole('combobox', {name:'Premium connection', exact:true})
    const standardConnection = page.getByRole('combobox', {name:'Standard connection', exact:true})
    const economyConnection = page.getByRole('combobox', {name:'Economy connection', exact:true})
    assert.equal(await page.getByRole('combobox', {name:'Approved connection', exact:true}).count(), 0)
    assert.equal(await premiumConnection.count(), 1)
    assert.equal(await standardConnection.count(), 1)
    assert.equal(await economyConnection.count(), 1)
    assert.equal(await premiumConnection.inputValue(), endpoint)
    assert.equal(await standardConnection.inputValue(), endpoint)
    assert.equal(await economyConnection.inputValue(), endpoint)
    await economyConnection.selectOption(longEndpoint)
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    await page.getByRole('button', {name:'Compare changes'}).click()
    await review.getByText(longEndpoint, {exact:true}).first().waitFor()
    assert.equal(await page.getByRole('button', {name:'Confirm and save revision'}).isEnabled(), true)
    await page.getByRole('button', {name:'Check connections'}).click()
    await page.getByText('Validation passed.', {exact:false}).waitFor()
    const mixedCheck = writes.filter(write => write.path === '/api/models/test-connection').at(-1)
    assert.deepEqual(['premium','standard','economy'].map(name => mixedCheck.body.tiers[name].connection), [endpoint, endpoint, longEndpoint])
    await standardConnection.selectOption(longEndpoint)
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    assert.equal(await page.getByRole('button', {name:'Confirm and save revision'}).count(), 0)
    await page.getByRole('button', {name:'Compare changes'}).click()
    await page.getByRole('button', {name:'Confirm and save revision'}).click()
    await page.getByText('Model configuration saved.', {exact:true}).waitFor()
    const mixedSave = writes.filter(write => write.path === '/api/models').at(-1)
    assert.equal(mixedSave.body.connection, undefined)
    assert.deepEqual(['premium','standard','economy'].map(name => mixedSave.body.tiers[name].connection), [endpoint, longEndpoint, longEndpoint])
    assert.equal(models.connection, undefined)
    assert.equal(models.tiers.premium.connection, endpoint)
    assert.equal(models.tiers.standard.connection, longEndpoint)
    assert.equal(models.tiers.economy.connection, longEndpoint)

    for (const width of [320,390,768,1440,1920,2560]) {
      await page.setViewportSize({width, height:900})
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `Models overflow at ${width}px`)
      if (width === 320) {
        const box = await standardConnection.boundingBox()
        assert.ok(box.x >= 0 && box.x + box.width <= width && box.height >= 44, 'Long connection URL overflows or clips at 320px')
        assert.equal(await standardConnection.evaluate(e => getComputedStyle(e).textOverflow), 'ellipsis')
      }
    }
    assert.deepEqual(errors, [])
  } finally {
    await browser?.close()
    server.close()
    for (const stream of streams) stream.destroy()
  }
})
