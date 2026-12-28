// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Synthetic guarded API; same loopback-only fixture pattern as ui.test.mjs.
test('linked imports submit live, private and test-forced private choices and open the returned run', async () => {
  const baseRun = {campaign:'Linked Expo',slot:'session-12',date:'2026-12-18',number:12,status:'ready',reason:'',version:1,source:{recording:'fixture.zip',voices:['GM','Player'],tracks:[{id:'1',name:'GM'},{id:'2',name:'Player'}]},mapping:{GM:'1',Player:'2'},documents:[],receipts:[],modelRevision:'a'.repeat(64),approved:false,private:false}
  const existingReplay = {...baseRun,id:'existing-replay',campaign:'Replay Expo'}
  const snapshot = {runs:[existingReplay],events:[],sequence:1,nextScan:'',csrf:'fixture-token',modelsRevision:'a'.repeat(64),testMode:false,automation:false,scanConfigured:false}
  const campaigns = {local:[],linked:[{id:'linked-fixture',name:'Linked Expo'}],scheduler:'connected'}
  const slots = [{id:'session-12',number:12,date:'2026-12-18',title:'Session 12'}]
  const streams = new Set(), uploads = [], errors = [], dialogs = []
  let privateCount = 0
  const send = (res, data, status = 200) => {res.writeHead(status, {'Content-Type':'application/json','Cache-Control':'no-store'});res.end(JSON.stringify(data))}
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    if (url.pathname === '/api/events') {
      res.writeHead(200, {'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': fixture\n\n');streams.add(res);req.on('close', () => streams.delete(res));return
    }
    if (url.pathname.startsWith('/api/')) {
      if (req.method === 'GET') {
        if (url.pathname === '/api/campaigns') return send(res, campaigns)
        if (url.pathname === '/api/campaigns/linked-fixture/sessions') return send(res, slots)
        if (url.pathname === '/api/snapshot') return send(res, snapshot)
        return send(res, snapshot)
      }
      assert.equal(req.headers['x-csrf-token'], snapshot.csrf)
      if (url.pathname === '/api/import') {
        const raw = Buffer.concat(await Array.fromAsync(req)).toString('utf8')
        const fields = Object.fromEntries([...raw.matchAll(/name="([^"]+)"\r\n\r\n([^\r\n]*)\r\n/g)].map(match => [match[1], match[2]]))
        uploads.push({fields, raw})
        const filename = /filename="([^"]+)"/.exec(raw)?.[1] ?? ''
        if (filename === 'replay.zip') return send(res, existingReplay)
        const isPrivate = fields.privateTest === 'true'
        const imported = {...baseRun,id:isPrivate ? `linked-private-${++privateCount}` : 'linked-live',private:isPrivate}
        snapshot.runs.push(imported)
        return send(res, imported)
      }
      return send(res, {error:'Unknown fixture endpoint'}, 404)
    }
    const path = resolve(process.env.UI_DIST || 'dist', `.${url.pathname === '/' ? '/index.html' : url.pathname}`)
    try {
      res.setHeader('Content-Type', path.endsWith('.js') ? 'text/javascript' : path.endsWith('.css') ? 'text/css' : 'text/html')
      res.end(await readFile(path))
    } catch {res.writeHead(404).end()}
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  let browser
  try {
    browser = await chromium.launch({executablePath:process.env.CHROME_BIN || 'chromium', headless:true, args:['--no-sandbox']})
    const page = await browser.newPage()
    page.setDefaultTimeout(10000)
    page.on('pageerror', error => errors.push(error.message))
    page.on('dialog', dialog => {dialogs.push(dialog.type());return dialog.accept()})
    const base = `http://127.0.0.1:${server.address().port}`
    const openImport = async () => {
      await page.goto(`${base}/?view=import&campaign=linked-fixture&type=linked`)
      await page.getByRole('heading', {name:'Import a recording', exact:true}).waitFor()
      await page.waitForFunction(() => document.querySelector('select[aria-label="Import type"]')?.value === 'linked:linked-fixture')
      await page.getByLabel('Linked session', {exact:true}).waitFor()
      await page.locator('select[aria-label="Linked session"]').selectOption('session-12')
      await page.getByLabel('Craig recording ZIP', {exact:true}).waitFor()
    }
    const upload = async name => page.getByLabel('Craig recording ZIP', {exact:true}).setInputFiles({name, mimeType:'application/zip', buffer:Buffer.from('PK fixture')})

    await openImport()
    const options = await page.locator('select[aria-label="Import type"] option').allTextContents()
    assert.ok(options.includes('Linked · Linked Expo'))
    assert.ok(options.every(option => !option.includes('(private)')))
    const privateTest = page.getByRole('checkbox', {name:'Private test', exact:true})
    assert.equal(await privateTest.isChecked(), false)
    assert.equal(await privateTest.isEnabled(), true)
    await page.getByText('Processing starts after import; publication follows Scheduler policy and your installation settings.', {exact:false}).waitFor()
    await upload('live.zip')
    await page.getByRole('button', {name:'Process session', exact:true}).click()
    await page.waitForURL(url => url.searchParams.get('view') === 'progress' && url.searchParams.get('run') === 'linked-live')
    await page.getByRole('heading', {name:'Linked Expo', exact:true}).waitFor()
    const live = uploads.at(-1)
    assert.equal(live.fields.linkedId, 'linked-fixture')
    assert.equal(live.fields.linkedSlot, 'session-12')
    assert.equal(live.fields.privateTest, 'false')
    assert.ok(!live.raw.includes('autoPublish'))
    assert.equal(dialogs.length, 0)

    // A returned existing run routes to that run without creating or replaying another one.
    await openImport()
    await upload('replay.zip')
    await page.getByRole('button', {name:'Process session', exact:true}).click()
    await page.waitForURL(url => url.searchParams.get('view') === 'progress' && url.searchParams.get('run') === 'existing-replay')
    await page.getByRole('heading', {name:'Replay Expo', exact:true}).waitFor()
    assert.equal(snapshot.runs.filter(run => run.id === 'existing-replay').length, 1)
    assert.equal(uploads.at(-1).fields.privateTest, 'false')

    await openImport()
    await upload('private.zip')
    await privateTest.check()
    assert.equal(await page.getByRole('button', {name:'Process session', exact:true}).count(), 0)
    await page.getByText('Private test imports never claim the session in Scheduler or publish.', {exact:false}).first().waitFor()
    await page.getByRole('button', {name:'Import privately', exact:true}).click()
    await page.waitForURL(url => url.searchParams.get('view') === 'progress' && url.searchParams.get('run') === 'linked-private-1')
    await page.getByText('Private import — publication skipped.', {exact:false}).waitFor()
    assert.equal(uploads.at(-1).fields.privateTest, 'true')
    assert.equal(dialogs.length, 0)

    snapshot.testMode = true
    await openImport()
    assert.equal(await privateTest.isChecked(), true)
    assert.equal(await privateTest.isDisabled(), true)
    await page.getByText('Test mode is enabled on this installation. Linked imports stay private and cannot publish.', {exact:true}).waitFor()
    assert.equal(await page.getByRole('button', {name:'Process session', exact:true}).count(), 0)
    await upload('test-mode.zip')
    await page.getByRole('button', {name:'Import privately', exact:true}).click()
    await page.waitForURL(url => url.searchParams.get('view') === 'progress' && url.searchParams.get('run') === 'linked-private-2')
    await page.getByText('Private import — publication skipped.', {exact:false}).waitFor()
    assert.equal(uploads.at(-1).fields.privateTest, 'true')
    assert.equal(dialogs.length, 0)
    assert.deepEqual(errors, [])
  } finally {await browser?.close();for(const stream of streams)stream.end();server.closeAllConnections();await new Promise(resolve => server.close(resolve))}
})
