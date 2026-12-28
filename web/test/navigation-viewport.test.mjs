// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {createServer} from 'node:http'
import {readFile} from 'node:fs/promises'
import {resolve} from 'node:path'
import {chromium} from 'playwright-core'

// Synthetic guarded API; same loopback-only fixture pattern as navigation.test.mjs.
test('navigation stays in the viewport on Settings, page links and history across loading and failure', async () => {
  const baseRun = {campaign:'Viewport Expedition',slot:'Friday table',date:'2026-12-01',number:11,status:'held',reason:'Review the local draft',version:1,source:{recording:'fixture.zip',voices:['GM','Player'],tracks:[{id:'1',name:'GM'},{id:'2',name:'Player'}]},mapping:{GM:'1',Player:'2'},documents:[{kind:'full',text:'Original one.',revision:1,state:'held',used:0,max:3,findings:[]}],receipts:[],modelRevision:'a'.repeat(64),approved:false,private:true}
  const snapshot = {runs:[{id:'run-1',...baseRun}],automation:false,testMode:true,events:[],sequence:1,nextScan:'',csrf:'fixture-token',modelsRevision:'rev-1'}
  const preferences = {revision:'rev-1',format:'models',writable:true,preferences:{full:'',snarky:'',dramatic:'',limerick:'',cumulative:'',teaser:''},inherited:{snarky:'Variant house style.'}}
  const streams = new Set(), held = [], errors = []
  let preferenceMode = 'normal'
  const send = (res, data, status = 200) => {if (res.writableEnded) return;res.writeHead(status, {'Content-Type':'application/json','Cache-Control':'no-store'});res.end(JSON.stringify(data))}
  const releasePreferences = () => {for (const response of held.splice(0)) send(response, preferences)}
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    if (url.pathname === '/api/events') {
      res.writeHead(200, {'Content-Type':'text/event-stream','Cache-Control':'no-cache'});res.write(': fixture\n\n');streams.add(res);req.on('close', () => streams.delete(res));return
    }
    if (url.pathname.startsWith('/api/')) {
      if (req.method === 'GET') {
        if (url.pathname === '/api/snapshot') return send(res, snapshot)
        if (url.pathname === '/api/campaigns') return send(res, {local:[],linked:[],scheduler:'disconnected'})
        if (url.pathname === '/api/models/preferences') {
          if (preferenceMode === 'hold') {held.push(res);return}
          if (preferenceMode === 'fail') return send(res, {error:'Temporary preference failure'}, 503)
          if (preferenceMode === 'missing') return send(res, {revision:'rev-1',format:'models',writable:true})
          return send(res, preferences)
        }
        return send(res, snapshot)
      }
      return send(res, {error:'Unexpected write'}, 405)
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
    const base = `http://127.0.0.1:${server.address().port}`
    const watch = page => page.on('pageerror', error => errors.push(error.message))
    const assertNavInViewport = async (page, label) => {
      const viewport = page.viewportSize()
      const box = await page.getByRole('navigation').boundingBox()
      assert.ok(box, `${label}: navigation rendered`)
      assert.ok(box.y >= -1 && box.y + box.height <= viewport.height + 1, `${label}: navigation outside vertical viewport ${JSON.stringify({box, viewport})}`)
      assert.ok(box.x >= -1 && box.x + box.width <= viewport.width + 1, `${label}: navigation outside horizontal viewport ${JSON.stringify({box, viewport})}`)
    }

    const assertVersion = async (page, label) => {
      assert.equal(await page.getByText(/^v\d+\.\d+\.\d+$/).count(), 1, `${label}: build version label rendered once`)
      assert.equal(await page.getByText(/^v\d+\.\d+\.\d+$/).isVisible(), true, `${label}: build version label visible`)
    }

    const desktop = await browser.newPage({viewport:{width:1280,height:800}})
    desktop.setDefaultTimeout(10000)
    watch(desktop)
    const nav = desktop.getByRole('navigation')
    await desktop.goto(`${base}/`)
    await desktop.getByRole('heading', {name:'Morning report', exact:true}).waitFor()
    await assertVersion(desktop, 'desktop morning')
    await assertNavInViewport(desktop, 'desktop morning')
    await nav.getByRole('link', {name:'Sessions', exact:true}).click()
    await desktop.getByRole('heading', {name:'Sessions', exact:true}).waitFor()
    await assertNavInViewport(desktop, 'desktop sessions')
    preferenceMode = 'hold'
    await nav.getByRole('link', {name:'Settings', exact:true}).click()
    await desktop.getByRole('heading', {name:'Settings', exact:true}).waitFor()
    await desktop.getByText('Loading writing preferences…', {exact:true}).waitFor()
    await assertNavInViewport(desktop, 'desktop settings loading')
    assert.equal(await desktop.evaluate(() => window.scrollY), 0)
    preferenceMode = 'normal'
    releasePreferences()
    await desktop.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await assertVersion(desktop, 'desktop settings')
    await assertNavInViewport(desktop, 'desktop settings loaded')
    await desktop.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
    await assertNavInViewport(desktop, 'desktop settings scrolled')
    await nav.getByRole('link', {name:'Sessions', exact:true}).click()
    await desktop.getByRole('heading', {name:'Sessions', exact:true}).waitFor()
    await assertNavInViewport(desktop, 'desktop sessions from settings')
    await desktop.goBack()
    await desktop.getByRole('heading', {name:'Settings', exact:true}).waitFor()
    await desktop.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await assertNavInViewport(desktop, 'desktop back to settings')
    await desktop.goForward()
    await desktop.getByRole('heading', {name:'Sessions', exact:true}).waitFor()
    await assertNavInViewport(desktop, 'desktop forward to sessions')

    preferenceMode = 'fail'
    await nav.getByRole('link', {name:'Settings', exact:true}).click()
    await desktop.getByRole('heading', {name:'Settings', exact:true}).waitFor()
    await desktop.getByText('Temporary preference failure', {exact:false}).waitFor()
    await assertNavInViewport(desktop, 'desktop settings failure')
    preferenceMode = 'normal'
    await desktop.getByRole('button', {name:'Retry', exact:true}).click()
    await desktop.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await assertNavInViewport(desktop, 'desktop settings retried')

    preferenceMode = 'missing'
    await nav.getByRole('link', {name:'Sessions', exact:true}).click()
    await desktop.getByRole('heading', {name:'Sessions', exact:true}).waitFor()
    await nav.getByRole('link', {name:'Settings', exact:true}).click()
    await desktop.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await desktop.getByText('Built-in default', {exact:true}).first().waitFor()
    await assertNavInViewport(desktop, 'desktop settings missing preference maps')
    preferenceMode = 'normal'

    const mobile = await browser.newPage({viewport:{width:390,height:844}})
    mobile.setDefaultTimeout(10000)
    watch(mobile)
    const mobileNav = mobile.getByRole('navigation')
    preferenceMode = 'hold'
    await mobile.goto(`${base}/?view=settings`)
    await mobile.getByRole('heading', {name:'Settings', exact:true}).waitFor()
    await mobile.getByText('Loading writing preferences…', {exact:true}).waitFor()
    await assertNavInViewport(mobile, 'mobile settings loading')
    assert.equal(await mobile.evaluate(() => window.scrollY), 0)
    preferenceMode = 'normal'
    releasePreferences()
    await mobile.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await assertVersion(mobile, 'mobile settings')
    await assertNavInViewport(mobile, 'mobile settings loaded')
    assert.equal(await mobile.evaluate(() => window.scrollY), 0)
    await mobileNav.getByRole('link', {name:'Sessions', exact:true}).click()
    await mobile.getByRole('heading', {name:'Sessions', exact:true}).waitFor()
    await assertNavInViewport(mobile, 'mobile sessions')
    preferenceMode = 'hold'
    await mobileNav.getByRole('link', {name:'Settings', exact:true}).click()
    await mobile.getByRole('heading', {name:'Settings', exact:true}).waitFor()
    await mobile.getByText('Loading writing preferences…', {exact:true}).waitFor()
    await assertNavInViewport(mobile, 'mobile settings from link loading')
    assert.equal(await mobile.evaluate(() => window.scrollY), 0)
    preferenceMode = 'normal'
    releasePreferences()
    await mobile.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await assertNavInViewport(mobile, 'mobile settings from link loaded')
    await mobile.goBack()
    await mobile.getByRole('heading', {name:'Sessions', exact:true}).waitFor()
    await assertNavInViewport(mobile, 'mobile back to sessions')
    await mobile.goForward()
    await mobile.getByRole('heading', {name:'Settings', exact:true}).waitFor()
    await mobile.getByRole('heading', {name:'Full recap', exact:true}).waitFor()
    await assertNavInViewport(mobile, 'mobile forward to settings')
    assert.equal(await mobile.evaluate(() => window.scrollY), 0)
    assert.deepEqual(errors, [])
  } finally {await browser?.close();for(const stream of streams)stream.end();server.closeAllConnections();await new Promise(resolve => server.close(resolve))}
})
