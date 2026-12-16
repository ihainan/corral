import { readdirSync, readFileSync } from 'node:fs'

// Flags every test browser starts with. Google Chrome installs its preset extension into a new profile about five
// seconds after it starts, and drops every request then in flight (ERR_ABORTED): a page that was loading stayed blank.
export const testBrowserFlags = ['--disable-extensions']

// Shared by the browser test scripts. Chromium prints "DevTools listening" before
// its first tab exists; on a slow or busy machine /json/list is still empty at that
// point, so a single read returns no page target. Poll until one appears.
export async function waitPageTarget(port, timeoutMs = 30000) {
  const deadline = Date.now() + timeoutMs
  let last = []
  for (;;) {
    try {
      last = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()
      const page = last.find((t) => t.type === 'page' && t.webSocketDebuggerUrl)
      if (page) return page
    } catch {
      // DevTools endpoint not answering yet; retry until the deadline.
    }
    if (Date.now() > deadline) {
      throw new Error(`no page target on CDP port ${port} after ${timeoutMs} ms: ${JSON.stringify(last)}`)
    }
    await new Promise((r) => setTimeout(r, 100))
  }
}

// Wait until Emulation.setDeviceMetricsOverride has taken effect in the renderer
// (window.innerWidth / window.innerHeight match the requested size) and two
// animation frames have elapsed so CSS layout, dvh units, and media queries
// finish reflowing before tests measure DOM geometry.
export async function waitViewportReady(evalJson, width, height, { mobile = false, timeoutMs = 10000 } = {}) {
  const deadline = Date.now() + timeoutMs
  let last = null
  for (;;) {
    try {
      const state = await evalJson(`(async () => {
        const blankMobile = ${mobile ? 'true' : 'false'} && location.href === 'about:blank' && !document.querySelector('meta[name="viewport"]');
        const matches = () =>
          blankMobile
            ? window.outerWidth === ${width} && window.outerHeight === ${height}
            : window.innerWidth === ${width} && window.innerHeight === ${height};
        if (!matches()) {
          return {
            ok: false,
            innerWidth: window.innerWidth,
            innerHeight: window.innerHeight,
            outerWidth: window.outerWidth,
            outerHeight: window.outerHeight,
            href: location.href,
          };
        }
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        return {
          ok: matches(),
          innerWidth: window.innerWidth,
          innerHeight: window.innerHeight,
          outerWidth: window.outerWidth,
          outerHeight: window.outerHeight,
          href: location.href,
        };
      })()`)
      last = state
      if (state && state.ok) return
    } catch (err) {
      last = { error: err?.message || String(err) }
    }
    if (Date.now() > deadline) {
      throw new Error(
        `viewport did not settle to ${width}x${height} (mobile=${mobile}) within ${timeoutMs} ms: last=${JSON.stringify(last)}`,
      )
    }
    await new Promise((r) => setTimeout(r, 25))
  }
}

// Poll a synchronous JS measurement expression on consecutive animation frames
// until two consecutive frames return identical non-null snapshots (waiting out
// CSS animations/transitions/resize reflows on dialogs and popovers).
export async function waitGeometryStable(evalJson, measureExpr, label, timeoutMs = 5000) {
  const res = await evalJson(`(async () => {
    const measure = () => (${measureExpr});
    const nextFrame = () => new Promise((r) => requestAnimationFrame(r));
    const deadline = performance.now() + ${timeoutMs};
    let prevKey = null;
    let prevVal = null;
    while (performance.now() < deadline) {
      await nextFrame();
      const cur = measure();
      if (cur == null) {
        prevKey = null;
        prevVal = null;
        continue;
      }
      const key = JSON.stringify(cur);
      if (key === prevKey) return { stable: true, value: cur };
      prevKey = key;
      prevVal = cur;
    }
    return { stable: false, value: prevVal };
  })()`)
  if (!res || !res.stable) {
    throw new Error(`geometry did not stabilize for ${label} within ${timeoutMs} ms: last=${JSON.stringify(res?.value ?? null)}`)
  }
  return res.value
}

function signalProcessGroup(proc, sig) {
  const pid = proc?.pid
  if (!pid) return
  if (process.platform !== 'win32') {
    try {
      process.kill(-pid, sig)
      return
    } catch (err) {
      if (err && err.code === 'ESRCH') return
    }
  }
  try {
    proc.kill(sig)
  } catch {}
}

function isProcessGroupAlive(pid) {
  if (!pid) return false
  try {
    process.kill(process.platform !== 'win32' ? -pid : pid, 0)
  } catch (err) {
    return !(err && err.code === 'ESRCH')
  }
  // On Linux (especially inside pid namespaces whose PID 1 does not reap orphans
  // immediately), kill(-pgid, 0) still succeeds for already-dead zombies (state Z/X).
  // Inspect /proc so we only wait for live processes that can still touch files.
  if (process.platform === 'linux') {
    try {
      const targetPgid = String(pid)
      for (const entry of readdirSync('/proc')) {
        if (!/^\d+$/.test(entry)) continue
        let stat
        try {
          stat = readFileSync(`/proc/${entry}/stat`, 'utf8')
        } catch {
          continue
        }
        const rp = stat.lastIndexOf(') ')
        if (rp < 0) continue
        const fields = stat.slice(rp + 2).split(' ')
        // fields[0]=state, fields[2]=pgrp
        if (fields[2] === targetPgid && fields[0] !== 'Z' && fields[0] !== 'X') {
          return true
        }
      }
      return false
    } catch {
      return true
    }
  }
  return true
}

export function killProcessGroupSync(proc) {
  signalProcessGroup(proc, 'SIGKILL')
}

// Terminates a detached child process and every process in its process group
// (e.g. Chromium main + network/storage/renderer children) and waits until the
// entire group is gone so deleting its --user-data-dir never races with writers.
export async function stopProcessGroup(proc, { termTimeoutMs = 2000, killTimeoutMs = 3000 } = {}) {
  if (!proc) return
  const pid = proc.pid
  const waitMainExit = (ms) => {
    if (proc.exitCode !== null || proc.signalCode !== null) return Promise.resolve(true)
    return new Promise((resolve) => {
      const done = (ok) => {
        clearTimeout(timer)
        proc.off('exit', onExit)
        proc.off('close', onExit)
        resolve(ok)
      }
      const onExit = () => done(true)
      const timer = setTimeout(() => done(false), ms)
      proc.once('exit', onExit)
      proc.once('close', onExit)
    })
  }

  signalProcessGroup(proc, 'SIGTERM')
  const exitedGracefully = await waitMainExit(termTimeoutMs)
  if (!exitedGracefully || isProcessGroupAlive(pid)) {
    signalProcessGroup(proc, 'SIGKILL')
    await waitMainExit(killTimeoutMs)
  }
  const deadline = Date.now() + killTimeoutMs
  while (isProcessGroupAlive(pid) && Date.now() < deadline) {
    signalProcessGroup(proc, 'SIGKILL')
    await new Promise((r) => setTimeout(r, 25))
  }
}

// Closes an HTTP mock server and drops any lingering keep-alive connections
// before test teardown removes temporary directories.
export async function closeHttpServer(server, timeoutMs = 3000) {
  if (!server || !server.listening) return
  await new Promise((resolve) => {
    let settled = false
    const finish = () => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      resolve()
    }
    const timer = setTimeout(finish, timeoutMs)
    server.close(finish)
    server.closeIdleConnections?.()
    server.closeAllConnections?.()
  })
}
