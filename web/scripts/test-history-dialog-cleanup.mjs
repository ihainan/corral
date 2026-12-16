import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import * as cdpTarget from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))

assert.equal(typeof cdpTarget.stopProcessGroup, 'function', 'cdp-target.mjs must export stopProcessGroup')
assert.equal(typeof cdpTarget.closeHttpServer, 'function', 'cdp-target.mjs must export closeHttpServer')

// 1. Verify stopProcessGroup stops a parent process AND its writing child process
// before deleting the temp directory, preventing ENOTEMPTY races.
const tempDir = mkdtempSync(join(tmpdir(), 'corral-cleanup-test-'))
const cacheDir = join(tempDir, 'Default', 'Cache', 'Cache_Data', 'index-dir')
mkdirSync(cacheDir, { recursive: true })

// Parent spawns a grandchild that ignores SIGTERM and continuously writes into
// cacheDir (mirroring Chromium's network service writing Cache_Data even after
// the main process exits).
const writerCode = `
  const { spawn } = require('node:child_process');
  const dir = process.argv[1];
  const child = spawn(process.execPath, ['-e', \`
    const fs = require('node:fs');
    const path = require('node:path');
    process.on('SIGTERM', () => {});
    const dir = process.argv[1];
    let n = 0;
    setInterval(() => {
      try { fs.writeFileSync(path.join(dir, 'f-' + (n++ % 8)), String(Date.now())); } catch {}
    }, 5);
  \`, dir], { stdio: 'ignore' });
  console.log('READY:' + child.pid);
  setInterval(() => {}, 1000);
`

const proc = spawn(process.execPath, ['-e', writerCode, cacheDir], {
  stdio: ['ignore', 'pipe', 'ignore'],
  detached: true,
})

let grandchildPid = 0
await new Promise((resolveReady, rejectReady) => {
  const timer = setTimeout(() => rejectReady(new Error('writer did not become ready')), 5000)
  let buf = ''
  proc.stdout.on('data', (chunk) => {
    buf += chunk.toString()
    const m = /READY:(\d+)/.exec(buf)
    if (m) {
      grandchildPid = Number(m[1])
      clearTimeout(timer)
      resolveReady()
    }
  })
  proc.once('exit', (code) => {
    clearTimeout(timer)
    rejectReady(new Error(`writer exited early: ${code}`))
  })
})

assert.ok(grandchildPid > 0, 'grandchild writer pid must be positive')
await cdpTarget.stopProcessGroup(proc, { termTimeoutMs: 300, killTimeoutMs: 2000 })

// Both parent and grandchild must be terminated (not running; zombies have closed all fds).
let grandchildRunning = true
try {
  process.kill(grandchildPid, 0)
  if (process.platform === 'linux') {
    const st = readFileSync(`/proc/${grandchildPid}/stat`, 'utf8')
    const rp = st.lastIndexOf(') ')
    const state = rp >= 0 ? st.slice(rp + 2).split(' ')[0] : ''
    if (state === 'Z' || state === 'X') grandchildRunning = false
  }
} catch (err) {
  if (err && err.code === 'ESRCH') grandchildRunning = false
}
assert.equal(grandchildRunning, false, 'grandchild writer process must exit before temp dir removal')

// Deleting tempDir once with zero retries must succeed cleanly.
rmSync(tempDir, { recursive: true, force: true })
assert.equal(existsSync(tempDir), false, 'tempDir must be removed cleanly')

// 2. Verify closeHttpServer closes an HTTP server even with an open keep-alive socket.
const srv = http.createServer((_req, res) => {
  res.writeHead(200, { Connection: 'keep-alive' })
  res.end('ok')
})
srv.keepAliveTimeout = 60_000
await new Promise((r) => srv.listen(0, '127.0.0.1', r))
const port = srv.address().port
await fetch(`http://127.0.0.1:${port}/`)
await cdpTarget.closeHttpServer(srv)
assert.equal(srv.listening, false, 'mock HTTP server must stop listening before cleanup finishes')

// 3. Verify test-history-dialog-e2e.mjs wires detached spawn and stop-before-remove ordering.
const e2eSrc = readFileSync(resolve(here, 'test-history-dialog-e2e.mjs'), 'utf8')
assert.match(e2eSrc, /detached:\s*true/, 'history e2e must spawn Chromium in its own process group (detached: true)')
const stopServerIdx = e2eSrc.indexOf('await closeHttpServer(')
const stopBrowserIdx = e2eSrc.indexOf('await stopProcessGroup(')
const rmDirIdx = e2eSrc.indexOf('removeTempDir(chromeUserDataDir)')
assert.ok(stopServerIdx > 0, 'history e2e must await closeHttpServer')
assert.ok(stopBrowserIdx > 0, 'history e2e must await stopProcessGroup')
assert.ok(rmDirIdx > stopServerIdx && rmDirIdx > stopBrowserIdx, 'history e2e must remove temp dir strictly after stopping server and browser process group')

console.log('history dialog cleanup tests: ok')
