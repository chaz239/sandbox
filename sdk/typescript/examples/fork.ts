/**
 * Live fork, end to end: create a sandbox, run Node in it, fork it while it
 * keeps running, and prove parent and child then execute independently —
 * the child inherits everything up to the fork, and nothing written
 * afterwards crosses over in either direction. Both are deleted at the end.
 *
 * Exits non-zero on the first failed check, so it doubles as a smoke test.
 *
 * The API key comes from SANDBOX_API_KEY, else from the server's token file
 * (SANDBOX_API_KEY_FILE, default /etc/sandbox/api-token — readable by root).
 *
 * Run with: npm run example:fork (targets https://skyet.dev; set
 * SANDBOX_API_URL to point it at another server)
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

import { NotFoundError } from '../src/errors.js'
import { Sandbox } from '../src/index.js'
import { runExample, step } from './shared.js'

const TTL_MS = 300_000 // safety net: both sandboxes auto-destroy in 5 min
const DEFAULT_API_URL = 'https://skyet.dev'

function apiKey(): string {
  if (process.env.SANDBOX_API_KEY) return process.env.SANDBOX_API_KEY
  const file = process.env.SANDBOX_API_KEY_FILE ?? '/etc/sandbox/api-token'
  const key = readFileSync(file, 'utf8').split('\n')[0]?.trim()
  if (!key) throw new Error(`no API key in ${file}`)
  return key
}

async function expectGone(sandboxId: string, apiKey: string): Promise<void> {
  await assert.rejects(
    () => Sandbox.connect(sandboxId, { apiKey }),
    (err: unknown) => err instanceof NotFoundError,
    `sandbox ${sandboxId} still exists after delete`
  )
}

async function main(): Promise<void> {
  process.env.SANDBOX_API_URL ||= DEFAULT_API_URL
  const key = apiKey()
  const opts = { apiKey: key, ttlMs: TTL_MS }

  step(`Creating the parent sandbox via ${process.env.SANDBOX_API_URL} ...`)
  let t0 = Date.now()
  const parent = await Sandbox.create(opts)
  console.log(`parent ${parent.sandboxId} (${parent.info.guestIp}) in ${Date.now() - t0} ms`)
  let child: Sandbox | undefined

  try {
    step('Running Node inside the parent...')
    const version = await parent.exec('node --version')
    console.log(`node ${version.stdout.trim()}`)
    assert.match(version.stdout, /^v\d+\./)
    // In-memory state too: a Node process that keeps counting across the fork.
    await parent.exec(
      `node -e "require('fs').writeFileSync('/tmp/parent.txt', 'written by node in ' + require('os').hostname())"`
    )
    await parent.exec(
      `nohup node -e "let n=0; setInterval(() => require('fs').writeFileSync('/tmp/ticks', String(++n)), 100)" >/dev/null 2>&1 &`
    )
    await new Promise((resolve) => setTimeout(resolve, 500))

    step('Forking the running parent...')
    t0 = Date.now()
    child = await parent.fork({ name: 'fork-e2e-child', ttlMs: TTL_MS })
    console.log(`child ${child.sandboxId} (${child.info.guestIp}) in ${Date.now() - t0} ms`)
    assert.notEqual(child.sandboxId, parent.sandboxId)
    assert.notEqual(child.info.guestIp, parent.info.guestIp)

    step('Child inherited the parent state at fork time...')
    const inherited = await child.exec('cat /tmp/parent.txt')
    console.log(`child /tmp/parent.txt: ${inherited.stdout.trim()}`)
    assert.match(inherited.stdout, /^written by node in /)
    const counting = await child.exec(
      `node -e "const r = () => +require('fs').readFileSync('/tmp/ticks', 'utf8'); const a = r(); setTimeout(() => console.log(a, r()), 500)"`
    )
    const [before = NaN, after = NaN] = counting.stdout.trim().split(' ').map(Number)
    console.log(`child's inherited Node counter: ${before} -> ${after}`)
    assert.ok(after > before, 'the forked Node process is not running in the child')

    step('Parent and child now diverge...')
    await child.exec(`node -e "require('fs').writeFileSync('/tmp/child.txt', 'child only')"`)
    await parent.exec(`node -e "require('fs').writeFileSync('/tmp/parent-after.txt', 'parent only')"`)
    const inParent = await parent.exec('test -e /tmp/child.txt && echo leaked || echo absent')
    const inChild = await child.exec('test -e /tmp/parent-after.txt && echo leaked || echo absent')
    console.log(`child's new file in parent: ${inParent.stdout.trim()}; parent's new file in child: ${inChild.stdout.trim()}`)
    assert.equal(inParent.stdout.trim(), 'absent')
    assert.equal(inChild.stdout.trim(), 'absent')
    const [parentIp, childIp] = await Promise.all([
      parent.exec('hostname -I'),
      child.exec('hostname -I'),
    ])
    console.log(`guest IPs: parent ${parentIp.stdout.trim()}, child ${childIp.stdout.trim()}`)
    assert.notEqual(parentIp.stdout.trim(), childIp.stdout.trim())
  } finally {
    step('Deleting both sandboxes...')
    if (child) await child.delete()
    await parent.delete()
  }
  if (child) await expectGone(child.sandboxId, key)
  await expectGone(parent.sandboxId, key)
  console.log('both deleted (404 on lookup)')
  console.log('\nPASS: create, exec (Node), fork, independent execution, delete')
}

runExample(main)
