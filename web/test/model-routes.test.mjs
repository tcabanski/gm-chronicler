// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Synthetic guarded API; same loopback-only fixture pattern as ui.test.mjs.
test('old model settings stay read-only and canonical two-role saves with preferences are safe', async () => {
  const endpoint = 'https://example.invalid/v1/chat/completions'
  const longEndpoint = `https://example.invalid/${'long-provider-segment-'.repeat(8)}v1/chat/completions`
  const snapshot = {runs:[],events:[],sequence:1,nextScan:'',csrf:'fixture-token',modelsRevision:'rev-1',testMode:true,automation:false,scanConfigured:false}
  const streams = new Set(), writes = [], errors = []
  let revision = 1, failPreferenceOnce = false
  let models = {
    revision:'rev-1',format:'legacy',connections:[endpoint,longEndpoint],
    models:{writing:{connection:endpoint,model:'legacy-writer',reasoningEffort:'medium'},analysisReview:{connection:endpoint,model:'legacy-reviewer',reasoningEffort:'low'}},
    creativeDrafting:{reasoningEffort:'low',temperature:0.5},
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
        if (url.pathname === '/api/models/preferences') return send({...preferences,revision:models.revision})
        return send({error:'Unknown fixture endpoint'}, 404)
      }
      assert.equal(req.headers['x-csrf-token'], snapshot.csrf)
      const raw = Buffer.concat(await Array.fromAsync(req)).toString()
      const body = JSON.parse(raw)
      writes.push({path:url.pathname, body})
      if (url.pathname === '/api/models') {
        assert.equal(models.format, 'models')
        assert.deepEqual(Object.keys(body).sort(), ['creativeDrafting','models','revision'])
        assert.deepEqual(Object.keys(body.creativeDrafting).sort(), ['reasoningEffort','temperature'])
        assert.ok(['','low','medium','high'].includes(body.creativeDrafting.reasoningEffort))
        assert.ok(body.creativeDrafting.temperature === null || (typeof body.creativeDrafting.temperature === 'number' && Number.isFinite(body.creativeDrafting.temperature) && body.creativeDrafting.temperature >= 0 && body.creativeDrafting.temperature <= 2))
        if (body.revision !== models.revision) return send({error:'Model file changed; compare current revision'}, 409)
        models = {revision:nextRevision(),format:'models',connections:models.connections,models:body.models,creativeDrafting:body.creativeDrafting}
        snapshot.modelsRevision = models.revision
        preferences = {...preferences,revision:models.revision}
        return send({revision:models.revision,overrides:[],creativeDrafting:models.creativeDrafting})
      }
      if (url.pathname === '/api/models/preferences') {
        assert.equal(preferences.writable, true)
        if (failPreferenceOnce) {failPreferenceOnce = false; return send({error:'Model file changed; compare current revision'}, 409)}
        if (body.revision !== models.revision) return send({error:'Model file changed; compare current revision'}, 409)
        assert.deepEqual(Object.keys(body).sort(), ['preferences','revision'])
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
    let cancelDialog = false, confirmations = []
    page.on('dialog', dialog => {confirmations.push(dialog.message()); return cancelDialog ? dialog.dismiss() : dialog.accept()})
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(`http://127.0.0.1:${server.address().port}/`)
    await page.getByRole('heading', {name:'Morning report', exact:true}).waitFor()
    const nav = page.getByRole('navigation')

    // Old-format writing preferences are read-only with no conversion link.
    await nav.getByRole('link', {name:'Settings', exact:true}).click()
    await page.getByRole('heading', {name:'Writing preferences', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByText('Update models.toml on the server to edit these settings.', {exact:false}).waitFor()
    for (const name of ['Full recap','Snarky','Dramatic','Limerick','Campaign So Far','Teaser']) await page.getByRole('heading', {name, exact:true}).waitFor()
    await page.getByText('Inherited from Variant (shared by Snarky, Dramatic and Limerick)', {exact:false}).first().waitFor()
    assert.equal(await page.getByRole('button', {name:/Edit .* preference/}).count(), 0)
    assert.equal(await page.getByRole('link', {name:/Open Models to convert/}).count(), 0)
    await nav.getByRole('link', {name:'Models', exact:true}).click()
    await page.getByRole('heading', {name:'Model settings', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()
    assert.equal(await page.getByRole('heading', {name:'Model settings', exact:true}).count(), 1)

    // Old-format files show saved role values read-only: no conversion, preview or write controls.
    await page.getByText('Old model settings format.', {exact:false}).waitFor()
    await page.getByText('Update models.toml on the server to edit these settings.', {exact:false}).waitFor()
    await page.getByText('Writing model', {exact:true}).waitFor()
    await page.getByText('Analysis & review model', {exact:true}).waitFor()
    await page.getByText('legacy-writer', {exact:true}).waitFor()
    await page.getByText('legacy-reviewer', {exact:true}).waitFor()
    await page.getByText('medium', {exact:true}).first().waitFor()
    await page.getByText('low', {exact:true}).first().waitFor()
    await page.getByText('Draft thinking', {exact:true}).waitFor()
    await page.getByText('Draft temperature', {exact:true}).waitFor()
    await page.getByText('0.5', {exact:true}).waitFor()
    assert.equal(await page.getByRole('combobox', {name:'Draft thinking'}).count(), 0)
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature'}).count(), 0)
    assert.equal(await page.getByText('Economy', {exact:false}).count(), 0)
    await page.getByText('No unsaved changes', {exact:true}).waitFor()
    await page.getByRole('link', {name:/Technical details and effective routes in Processing/}).waitFor()
    assert.equal(await page.locator('fieldset.tier-row').count(), 0)
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    assert.equal(await page.getByRole('button', {name:/Review conversion|Convert model settings/}).count(), 0)
    assert.equal(await page.getByRole('heading', {name:'Conversion summary'}).count(), 0)
    assert.equal(writes.length, 0)

    // A server-side operator update switches the fixture to canonical two-role settings.
    revision = 2
    models = {revision:'rev-2',format:'models',connections:[endpoint,longEndpoint],
      models:{writing:{connection:endpoint,model:'legacy-writer',reasoningEffort:'high'},analysisReview:{connection:endpoint,model:'legacy-analysis',reasoningEffort:'high'}},
      creativeDrafting:{reasoningEffort:'',temperature:null},overrides:[]}
    snapshot.modelsRevision = models.revision
    preferences = {...preferences,revision:models.revision,format:'models',writable:true}
    broadcast(2)
    const writingConnection = page.getByRole('combobox', {name:'Writing model connection', exact:true})
    await writingConnection.waitFor()

    // The active editor has exactly two role rows and no duplicate headings or save controls until dirty.
    await page.getByRole('heading', {name:'Model settings', exact:true}).waitFor()
    assert.equal(await page.getByRole('heading', {name:'Model settings', exact:true}).count(), 1)
    assert.equal(await page.getByRole('heading', {name:'Model roles', exact:true}).count(), 0)
    assert.equal(await page.locator('fieldset.tier-row').count(), 2)
    assert.deepEqual(await page.locator('fieldset.tier-row > legend').allTextContents(), ['Writing model', 'Analysis & review model'])
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    assert.equal(await page.getByRole('button', {name:'Discard'}).count(), 0)
    const writingModel = page.getByRole('textbox', {name:'Writing model', exact:true})
    const writingReasoning = page.getByRole('combobox', {name:'Writing model reasoning effort', exact:true})
    const analysisConnection = page.getByRole('combobox', {name:'Analysis & review model connection', exact:true})
    const analysisModel = page.getByRole('textbox', {name:'Analysis & review model', exact:true})
    const draftThinking = page.getByRole('combobox', {name:'Draft thinking', exact:true})
    const draftTemperature = page.getByRole('spinbutton', {name:'Draft temperature', exact:true})
    await page.getByRole('group', {name:'Creative drafts', exact:true}).waitFor()
    await page.getByText('Applies to first drafts in new sessions. Targeted edits and reviews keep their existing settings.', {exact:true}).waitFor()
    assert.deepEqual(await draftThinking.locator('option').allTextContents(), ['Use writing default','Low','Medium','High'])
    assert.equal(await draftThinking.inputValue(), '')
    assert.equal(await draftTemperature.inputValue(), '')
    assert.equal(await draftTemperature.getAttribute('min'), '0')
    assert.equal(await draftTemperature.getAttribute('max'), '2')
    assert.equal(await draftTemperature.getAttribute('step'), 'any')
    assert.equal(await draftTemperature.getAttribute('placeholder'), 'Provider default')
    assert.equal(await draftThinking.getAttribute('aria-describedby'), 'creative-drafts-help')
    assert.equal(await draftTemperature.getAttribute('aria-describedby'), 'creative-drafts-help creative-temperature-hint')
    assert.equal(await writingConnection.locator('option').count(), 3)
    assert.equal(await writingConnection.inputValue(), endpoint)
    assert.equal(await writingModel.inputValue(), 'legacy-writer')
    assert.equal(await writingReasoning.inputValue(), 'high')
    assert.equal(await analysisConnection.inputValue(), endpoint)
    assert.equal(await analysisModel.inputValue(), 'legacy-analysis')

    // Validation, no-op dirty reset and Discard do not write or change the file.
    await writingModel.fill('')
    await page.getByText('Writing model is required.', {exact:true}).waitFor()
    assert.equal(await writingModel.getAttribute('aria-invalid'), 'true')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).isDisabled(), true)
    await writingModel.fill('legacy-writer')
    await page.waitForFunction(() => !document.body.innerText.includes('Unsaved changes'))
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    await draftTemperature.fill('2.1')
    await page.getByText('Draft temperature must be a number from 0 to 2, or blank for the provider default.', {exact:true}).waitFor()
    assert.equal(await draftTemperature.getAttribute('aria-invalid'), 'true')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).isDisabled(), true)
    await draftTemperature.fill('-0.01')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).isDisabled(), true)
    await draftTemperature.fill('1.25')
    assert.equal(await draftTemperature.getAttribute('aria-invalid'), null)
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    await draftTemperature.fill('')
    await page.waitForFunction(() => !document.body.innerText.includes('Unsaved changes'))
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    await draftThinking.selectOption('medium')
    await draftTemperature.fill('0')
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    await page.getByRole('button', {name:'Discard'}).click()
    assert.equal(await draftThinking.inputValue(), '')
    assert.equal(await draftTemperature.inputValue(), '')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    await writingModel.fill('discard-me')
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    await page.getByRole('button', {name:'Discard'}).click()
    assert.equal(await writingModel.inputValue(), 'legacy-writer')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    assert.equal(writes.length, 0)

    // A connection change names affected stages before one normal canonical save.
    await writingModel.fill('role-writer')
    await writingReasoning.selectOption('medium')
    await writingConnection.selectOption(longEndpoint)
    await draftThinking.selectOption('medium')
    await draftTemperature.fill('0')
    await page.getByText('Connection change before saving.', {exact:false}).waitFor()
    await page.getByText('affects verification, all drafts, ordinary and GM-directed rewrites, limerick candidates and compression', {exact:false}).waitFor()
    await page.getByRole('button', {name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.', {exact:false}).waitFor()
    const saved = writes.filter(write => write.path === '/api/models').at(-1)
    assert.deepEqual(Object.keys(saved.body).sort(), ['creativeDrafting','models','revision'])
    assert.equal(saved.body.revision, 'rev-2')
    assert.deepEqual(saved.body.models.writing, {connection:longEndpoint,model:'role-writer',reasoningEffort:'medium'})
    assert.deepEqual(saved.body.models.analysisReview, {connection:endpoint,model:'legacy-analysis',reasoningEffort:'high'})
    assert.deepEqual(saved.body.creativeDrafting, {reasoningEffort:'medium',temperature:0})
    assert.equal(models.models.writing.model, 'role-writer')
    assert.equal(models.models.writing.connection, longEndpoint)
    assert.deepEqual(models.creativeDrafting, {reasoningEffort:'medium',temperature:0})
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)

    // Saved zero and draft thinking survive reload; normalized decimals are no-ops and discard restores saved values.
    await page.reload()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('combobox', {name:'Draft thinking', exact:true}).waitFor()
    await page.waitForFunction(() => !document.querySelector('.model-settings select')?.disabled && document.querySelector('input[type=number]') !== null)
    assert.equal(await page.getByRole('combobox', {name:'Draft thinking', exact:true}).inputValue(), 'medium')
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '0')
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).fill('0.00')
    await page.waitForFunction(() => !document.body.innerText.includes('Unsaved changes'))
    assert.equal(await page.getByRole('button', {name:'Save changes'}).count(), 0)
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '0')
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).fill('1.25')
    await page.getByRole('button', {name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.', {exact:false}).waitFor()
    const decimalSave = writes.filter(write => write.path === '/api/models').at(-1)
    assert.deepEqual(decimalSave.body.creativeDrafting, {reasoningEffort:'medium',temperature:1.25})
    await page.reload()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).waitFor()
    await page.waitForFunction(() => !document.querySelector('.model-settings select')?.disabled && document.querySelector('input[type=number]') !== null)
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '1.25')
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).fill('1.250')
    await page.waitForFunction(() => !document.body.innerText.includes('Unsaved changes'))
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '1.25')
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).fill('0')
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    await page.getByRole('button', {name:'Discard'}).click()
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '1.25')
    await page.getByRole('combobox', {name:'Draft thinking', exact:true}).selectOption('')
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).fill('')
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    await page.getByRole('button', {name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.', {exact:false}).waitFor()
    const defaultSave = writes.filter(write => write.path === '/api/models').at(-1)
    assert.deepEqual(defaultSave.body.creativeDrafting, {reasoningEffort:'',temperature:null})
    await page.reload()
    await page.getByText('Live updates', {exact:true}).waitFor()
    await page.getByRole('combobox', {name:'Draft thinking', exact:true}).waitFor()
    await page.waitForFunction(() => !document.querySelector('.model-settings select')?.disabled && document.querySelector('input[type=number]') !== null)
    assert.equal(await page.getByRole('combobox', {name:'Draft thinking', exact:true}).inputValue(), '')
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '')
    const analysisModelAfterReload = page.getByRole('textbox', {name:'Analysis & review model', exact:true})

    // Stale revisions preserve local input, merge untouched remote settings and save only after loading latest.
    await analysisModelAfterReload.fill('conflict-draft')
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    models = {...models, revision:'rev-external', creativeDrafting:{reasoningEffort:'high',temperature:0.9}}
    snapshot.modelsRevision = models.revision
    broadcast(3)
    await page.getByText('Another model revision is current.', {exact:false}).waitFor()
    assert.equal(await analysisModelAfterReload.inputValue(), 'conflict-draft')
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).isDisabled(), true)
    await page.getByRole('button', {name:'Load latest revision, keep my changes'}).click()
    await page.waitForFunction(() => !document.body.innerText.includes('Another model revision is current.'))
    assert.equal(await analysisModelAfterReload.inputValue(), 'conflict-draft')
    assert.equal(await page.getByRole('combobox', {name:'Draft thinking', exact:true}).inputValue(), 'high')
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '0.9')
    await page.getByRole('button', {name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.', {exact:false}).waitFor()
    const conflictSave = writes.filter(write => write.path === '/api/models').at(-1)
    assert.equal(conflictSave.body.revision, 'rev-external')
    assert.equal(conflictSave.body.models.analysisReview.model, 'conflict-draft')
    assert.deepEqual(conflictSave.body.creativeDrafting, {reasoningEffort:'high',temperature:0.9})
    assert.equal(models.models.analysisReview.model, 'conflict-draft')

    // A stale save race returns 409 without overwriting newer settings; reload merges untouched fields.
    await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).fill('0.4')
    await page.getByText('Unsaved changes', {exact:true}).waitFor()
    models = {...models, revision:'rev-race-external', creativeDrafting:{reasoningEffort:'low',temperature:0.2}}
    snapshot.modelsRevision = models.revision
    await page.getByRole('button', {name:'Save changes'}).click()
    await page.getByText('Model file changed; compare current revision', {exact:false}).waitFor()
    await page.getByText('Another model revision is current.', {exact:false}).waitFor()
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '0.4')
    assert.equal(await page.getByRole('button', {name:'Save changes'}).isDisabled(), true)
    assert.deepEqual(models.creativeDrafting, {reasoningEffort:'low',temperature:0.2})
    await page.getByRole('button', {name:'Load latest revision, keep my changes'}).click()
    await page.waitForFunction(() => !document.body.innerText.includes('Another model revision is current.'))
    assert.equal(await page.getByRole('combobox', {name:'Draft thinking', exact:true}).inputValue(), 'low')
    assert.equal(await page.getByRole('spinbutton', {name:'Draft temperature', exact:true}).inputValue(), '0.4')
    await page.getByRole('button', {name:'Save changes'}).click()
    await page.getByText('Model settings saved. Changes apply to new sessions only.', {exact:false}).waitFor()
    const raceSave = writes.filter(write => write.path === '/api/models').at(-1)
    assert.equal(raceSave.body.revision, 'rev-race-external')
    assert.deepEqual(raceSave.body.creativeDrafting, {reasoningEffort:'low',temperature:0.4})
    assert.deepEqual(models.creativeDrafting, {reasoningEffort:'low',temperature:0.4})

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
    cancelDialog = false
    await page.getByRole('button', {name:'Reset to effective default'}).click()
    assert.match(confirmations.at(-1), /inherited Variant/)
    await page.getByText('Snarky reset; inherited variant preference still applies.', {exact:false}).waitFor()
    assert.equal(preferences.preferences.snarky, '')
    await page.getByText('Inherited from Variant (shared by Snarky, Dramatic and Limerick)', {exact:false}).first().waitFor()

    await page.getByRole('button', {name:'Edit Full recap preference'}).click()
    const conflictEditor = page.getByLabel(/Full recap preference/)
    await conflictEditor.fill('Conflict draft.')
    models = {...models,revision:'rev-pref-external'}
    snapshot.modelsRevision = models.revision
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
    await Promise.all([
      page.waitForResponse(response => new URL(response.url()).pathname === '/api/models' && response.request().method() === 'GET'),
      nav.getByRole('link', {name:'Models', exact:true}).click(),
    ])
    await page.getByRole('heading', {name:'Model settings', exact:true}).waitFor()
    await page.getByText('Live updates', {exact:true}).waitFor()
    // Preference writes advance the model file revision; wait for the refreshed Models editor before editing.
    await page.waitForFunction(() => !document.querySelector('.model-settings select')?.disabled)
    assert.equal(await writingConnection.inputValue(), longEndpoint)
    assert.equal(await analysisConnection.inputValue(), endpoint)
    for (const width of [320,390,768,1440,1920,2560]) {
      await page.setViewportSize({width, height:900})
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `Models overflow at ${width}px`)
      if (width === 320) {
        const box = await writingConnection.boundingBox()
        assert.ok(box.x >= 0 && box.x + box.width <= width && box.height >= 44, 'Long connection URL overflows or clips at 320px')
        assert.equal(await writingConnection.evaluate(e => getComputedStyle(e).textOverflow), 'ellipsis')
      }
    }
    assert.equal(await page.getByRole('button', {name:'Compare changes'}).count(), 0)
    assert.equal(await page.getByRole('button', {name:'Confirm and save revision'}).count(), 0)
    assert.equal(writes.some(write => write.path === '/api/models/preview' || write.path === '/api/models/test-connection'), false)
    assert.deepEqual(errors, [])
  } finally {
    await browser?.close()
    server.close()
    for (const stream of streams) stream.destroy()
  }
})
