// The OAR bridge child (docs/harness/libs/botiverse-oar.md, DH-ADR-OAR-1): run by
// the operator's Node, it imports the operator's own @botiverse/oar and serves one
// delegation over JSON lines on its standard input and output. It ships no OAR code.
import { existsSync, readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { createInterface } from 'node:readline'
import { pathToFileURL } from 'node:url'

const BRIDGE = 1
const dir = resolve(process.argv[2] ?? '.')

// Standard output is the protocol's alone: whatever a library prints goes to
// standard error.
const write = process.stdout.write.bind(process.stdout)
process.stdout.write = process.stderr.write.bind(process.stderr)
const send = message => new Promise(done => write(`${JSON.stringify(message)}\n`, done))
const detail = error => String(error?.stack ?? error).slice(0, 4096)

function target(entry) {
  if (typeof entry === 'string') return entry
  if (Array.isArray(entry)) return entry.map(target).find(Boolean)
  if (entry === null || typeof entry !== 'object') return undefined
  for (const [condition, value] of Object.entries(entry)) {
    if (condition !== 'node' && condition !== 'import' && condition !== 'default') continue
    const found = target(value)
    if (found) return found
  }
  return undefined
}

// The package is named by directory, so its own exports are read here: Node would
// resolve the bare name from this script's directory, which holds no package.
function entryOf(manifest, subpath) {
  let found
  if (manifest.exports === undefined) {
    if (subpath === '.') found = manifest.main ?? 'index.js'
  } else if (typeof manifest.exports === 'object' && Object.keys(manifest.exports).some(key => key.startsWith('.'))) {
    found = target(manifest.exports[subpath])
  } else if (subpath === '.') {
    found = target(manifest.exports)
  }
  if (!found || !existsSync(join(dir, found))) throw new Error(`the package exports no ${subpath}`)
  return pathToFileURL(join(dir, found)).href
}

function idsOf(registry) {
  for (const name of ['ids', 'names', 'keys', 'list', 'all']) {
    const member = registry[name]
    const value = typeof member === 'function' ? member.call(registry) : member
    if (value === undefined || value === null || typeof value === 'string' || typeof value[Symbol.iterator] !== 'function') continue
    const ids = [...value].map(item => typeof item === 'string' ? item : item?.id ?? item?.name).filter(id => typeof id === 'string')
    if (ids.length > 0) return ids
  }
  return null
}

let oar
let session
let ended = false
const ready = { type: 'ready', bridge: BRIDGE, node: process.versions.node, oar: '', runtimes: null, failure: '' }
try {
  const manifest = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'))
  ready.oar = String(manifest.version ?? '')
  // The host refuses an old Node or an OAR outside its range by these versions.
  const library = await import(entryOf(manifest, '.'))
  const observe = await import(entryOf(manifest, './observe'))
  oar = { runtimes: library.defaultRuntimes, awaitTurnEnd: observe.awaitTurnEnd }
  if (typeof oar.runtimes?.require !== 'function' || typeof oar.awaitTurnEnd !== 'function') throw new Error('the package lacks the calls the bridge uses')
  ready.runtimes = idsOf(oar.runtimes)
} catch (error) {
  ready.failure = 'load-failed'
  ready.detail = detail(error)
}
await send(ready)

async function leave() {
  if (ended) return
  ended = true
  try { await session?.dispose() } catch (error) { process.stderr.write(`${detail(error)}\n`) }
  process.exit(0)
}

async function open(message) {
  let runtime
  let installation
  try {
    runtime = oar.runtimes.require(message.runtime)
    installation = await runtime.installation?.({ env: process.env })
  } catch (error) {
    await send({ type: 'installation', status: 'unsupported', detail: detail(error) })
    return
  }
  if (installation === undefined || installation.kind === 'unsupported' || installation.kind === 'not_found') {
    await send({ type: 'installation', status: installation?.kind ?? 'unsupported' })
    return
  }
  await send({ type: 'installation', status: 'available', version: String(installation.version ?? '') })
  try {
    session = await runtime.session(installation, {
      cwd: message.dir,
      ...message.model ? { model: message.model } : {},
      ...message.effort ? { effort: message.effort } : {},
      env: process.env,
      launchArgs: message.launchArgs ?? [],
    })
  } catch (error) {
    // OAR names an option it cannot honor in an error of its own type; the host tells
    // that refusal from a failed start by it.
    const option = error?.name === 'UnsupportedOptionError' ? String(error.option) : ''
    await send({ type: 'turn', outcome: 'failed', category: 'startup', option, detail: detail(error) })
    return
  }
  // Written before the subscription, whose replay could otherwise come first.
  void send({ type: 'opened' })
  session.events((event) => {
    if (event.sessionId !== session.id || event.agentPath.length !== 0) return
    if (event.kind === 'text_delta') void send({ type: 'text', id: event.messageId ?? '', text: event.text })
    else if (/(approval|permission|input|question)_?request/.test(event.kind)) void send({ type: 'request' })
  }, { cursor: { sessionId: session.id, afterSeq: -1 } })
}

async function prompt(message) {
  try {
    const admitted = await session.prompt(message.text, { inputId: message.id })
    if (admitted.kind === 'rejected') {
      await send({ type: 'turn', outcome: 'rejected', category: String(admitted.code) })
      return
    }
    const outcome = await oar.awaitTurnEnd(session, admitted.seq, message.id)
    await send({ type: 'turn', outcome: outcome.kind, category: String(outcome.failure ?? '') })
  } catch (error) {
    await send({ type: 'turn', outcome: 'failed', category: 'unknown', detail: detail(error) })
  }
}

const input = createInterface({ input: process.stdin })
input.on('line', (line) => {
  const message = JSON.parse(line)
  if (message.type === 'open') void open(message)
  else if (message.type === 'prompt') void prompt(message)
  else if (message.type === 'abort') Promise.resolve(session?.abort()).catch(error => process.stderr.write(`${detail(error)}\n`))
  else if (message.type === 'close') void leave()
})
input.on('close', () => { void leave() })