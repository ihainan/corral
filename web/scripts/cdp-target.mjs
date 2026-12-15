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
