// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {mkdir, mkdtemp, readFile, rm, stat, writeFile} from 'node:fs/promises'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import viteConfig from '../vite.config.js'

test('web build version increments, dev reads without consuming, invalid/collision fail closed', async () => {
  const scratch = await mkdtemp(join(tmpdir(), 'chronicler-build-'))
  const counter = join(scratch, 'counter')
  const previous = process.env.GM_CHRONICLER_BUILD_COUNTER
  process.env.GM_CHRONICLER_BUILD_COUNTER = counter
  const version = async command => JSON.parse((await viteConfig({command, mode:'production'})).define.__BUILD_VERSION__)
  const missing = async path => assert.rejects(stat(path), {code:'ENOENT'})
  try {
    assert.equal(await version('serve'), 'v1.0.0')
    await missing(counter); await missing(`${counter}.lock`); await missing(`${counter}.tmp`)

    assert.equal(await version('build'), 'v1.0.0')
    assert.equal(await readFile(counter, 'utf8'), '0\n')
    assert.equal(await version('build'), 'v1.0.1')
    assert.equal(await readFile(counter, 'utf8'), '1\n')

    assert.equal(await version('serve'), 'v1.0.1')
    assert.equal(await readFile(counter, 'utf8'), '1\n')
    await missing(`${counter}.lock`); await missing(`${counter}.tmp`)

    for (const bad of ['', 'oops', '-1', '1.5', ' 1', '01', '9007199254740992']) {
      await writeFile(counter, bad)
      await assert.rejects(version('build'), /Build counter:/)
      await assert.rejects(version('serve'), /Build counter:/)
      assert.equal(await readFile(counter, 'utf8'), bad)
      await missing(`${counter}.lock`); await missing(`${counter}.tmp`)
    }
    await writeFile(counter, `${Number.MAX_SAFE_INTEGER}\n`)
    await assert.rejects(version('build'), /Build counter:/)
    assert.equal(await readFile(counter, 'utf8'), `${Number.MAX_SAFE_INTEGER}\n`)
    await missing(`${counter}.lock`)

    await writeFile(counter, '2\n')
    await mkdir(`${counter}.lock`)
    await assert.rejects(version('build'), /locked/i)
    assert.equal(await readFile(counter, 'utf8'), '2\n')
    await stat(`${counter}.lock`)
    assert.equal(await version('serve'), 'v1.0.2')
    await rm(`${counter}.lock`, {recursive:true})
    assert.equal(await version('build'), 'v1.0.3')
    assert.equal(await readFile(counter, 'utf8'), '3\n')
  } finally {
    if (previous === undefined) delete process.env.GM_CHRONICLER_BUILD_COUNTER
    else process.env.GM_CHRONICLER_BUILD_COUNTER = previous
    await rm(scratch, {recursive:true, force:true})
  }
})
