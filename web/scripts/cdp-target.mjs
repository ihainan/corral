// Shared by the browser test scripts. Chromium prints "DevTools listening" before
// its first tab exists; on a slow or busy machine /json/list is still empty at that
// point, so a single read returns no page target. Poll until one appears.
export async function waitPageTarget(port, timeoutMs = 15000) {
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
