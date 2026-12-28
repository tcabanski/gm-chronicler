// SPDX-License-Identifier: GPL-3.0-or-later
import {mkdir, readFile, rename, rm, rmdir, writeFile} from 'node:fs/promises'
import {dirname, join, resolve} from 'node:path'
import {fileURLToPath} from 'node:url'

const webRoot = dirname(fileURLToPath(import.meta.url))
const defaultCounter = join(webRoot, '.build-counter')

const fail = message => {throw new Error(`Build counter: ${message}`)}

async function versionPrefix() {
  let pkg
  try {
    pkg = JSON.parse(await readFile(join(webRoot, 'package.json'), 'utf8'))
  } catch (error) {
    fail(`cannot read package.json (${error.message})`)
  }
  const match = typeof pkg?.version === 'string' && /^(0|[1-9]\d*)\.(0|[1-9]\d*)\./.exec(pkg.version)
  if (!match) fail(`package.json version ${JSON.stringify(pkg?.version)} is not major.minor.patch`)
  return `v${match[1]}.${match[2]}`
}

async function readSerial(path) {
  let text
  try {
    text = await readFile(path, 'utf8')
  } catch (error) {
    if (error.code === 'ENOENT') return undefined
    fail(`cannot read ${path} (${error.message})`)
  }
  if (!/^(0|[1-9]\d*)\n?$/.test(text)) fail(`malformed serial in ${path}`)
  const serial = Number(text.trim())
  if (!Number.isSafeInteger(serial)) fail(`unsafe serial in ${path}`)
  return serial
}

async function buildVersion(command) {
  const prefix = await versionPrefix()
  const counterPath = resolve(process.env.GM_CHRONICLER_BUILD_COUNTER || defaultCounter)
  if (command !== 'build') return `${prefix}.${(await readSerial(counterPath)) ?? 0}`

  await mkdir(dirname(counterPath), {recursive: true})
  const lockPath = `${counterPath}.lock`
  try {
    await mkdir(lockPath)
  } catch (error) {
    if (error.code === 'EEXIST') fail(`locked by existing ${lockPath}`)
    throw error
  }
  try {
    const serial = ((await readSerial(counterPath)) ?? -1) + 1
    if (!Number.isSafeInteger(serial)) fail(`unsafe serial for ${counterPath}`)
    const tempPath = `${counterPath}.tmp`
    try {
      await writeFile(tempPath, `${serial}\n`)
      await rename(tempPath, counterPath)
    } catch (error) {
      await rm(tempPath, {force: true})
      throw error
    }
    return `${prefix}.${serial}`
  } finally {
    await rmdir(lockPath)
  }
}

export default async function viteConfig({command} = {}) {
  return {
    define: {
      __BUILD_VERSION__: JSON.stringify(await buildVersion(command)),
    },
  }
}
