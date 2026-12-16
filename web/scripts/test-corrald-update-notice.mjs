// Tests for Item C: Corrald update notice title, build date/full-version body,
// changelog entry link, and 24-hour per-host deduplication (unit + browser).

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import crypto from 'node:crypto'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = path.join(os.homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch { /* ignore */ }
  }
  return candidates.find((p) => existsSync(p)) || null
}

let distDir = '' // the app as built from these sources; set before the browser part

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function toDataUrl(tsCode) {
  const js = ts.transpileModule(tsCode, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

async function runUnitTests() {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
  globalThis.document = { documentElement: { lang: 'zh-CN' } }
  globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
  const storageStub = toDataUrl(`export const local = { get: () => null, set: () => {} }\n`)
  const logicMod = await import(toDataUrl(readSrc('../src/corraldLogic.ts')))
  const i18nMod = await import(
    toDataUrl(readSrc('../src/i18n.ts').replace(/from ['"]\.\/storage['"]/, `from '${storageStub}'`)),
  )

  // 1. i18n title must no longer include truncated "{version}" (0.2.0).
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('corrald.note.updatedTitle'), '辅助进程已更新')
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('corrald.note.updatedTitle'), 'Helper daemon updated')

  // 2. Build date extraction & body formatting (relative to current year).
  const nowYear = new Date().getFullYear()
  assert.equal(typeof logicMod.extractCorraldBuildDate, 'function', 'extractCorraldBuildDate must be exported')
  assert.equal(typeof logicMod.formatCorraldBuildLabel, 'function', 'formatCorraldBuildLabel must be exported')
  assert.equal(typeof logicMod.formatCorraldUpdatedBody, 'function', 'formatCorraldUpdatedBody must be exported')

  // 2a. Full version stamp with YYYYMMDD-HHMMSS.
  const stampVer = `v0.2.0-workbench-${nowYear}1216-053000-23113366`
  assert.deepEqual(logicMod.extractCorraldBuildDate(stampVer), { year: nowYear, month: 12, day: 16 })
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', stampVer, 0, 'zh-CN', nowYear),
    'host-a · 12 月 16 日的版本',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', stampVer, 0, 'en', nowYear),
    'host-a · Dec 16 build',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('2 台主机', stampVer, 0, 'zh-CN', nowYear),
    '2 台主机 · 12 月 16 日的版本',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('2 hosts', stampVer, 0, 'en', nowYear),
    '2 hosts · Dec 16 build',
  )

  // 2b. Different year includes year.
  const prevYear = nowYear - 1
  const prevStamp = `v0.2.0-workbench-${prevYear}0305-100000-abcdef12`
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', prevStamp, 0, 'zh-CN', nowYear),
    `host-a · ${prevYear} 年 3 月 5 日的版本`,
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', prevStamp, 0, 'en', nowYear),
    `host-a · Mar 5, ${prevYear} build`,
  )

  // 2c. No date in version string, valid Unix timestamp in new_release -> use new_release date.
  const relTs = Math.floor(new Date(nowYear, 11, 16, 12, 0, 0).getTime() / 1000)
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-dev', relTs, 'zh-CN', nowYear),
    'host-a · 12 月 16 日的版本',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-dev', relTs, 'en', nowYear),
    'host-a · Dec 16 build',
  )

  // 2d. No date anywhere (small synthetic release like 2000 or 0) -> show FULL version string, never fabricate or truncate to 0.2.0.
  assert.equal(logicMod.extractCorraldBuildDate('v0.2.0-custom-abc123', 2000), null)
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-custom-abc123', 2000, 'zh-CN', nowYear),
    'host-a · v0.2.0-custom-abc123',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-custom-abc123', 0, 'en', nowYear),
    'host-a · v0.2.0-custom-abc123',
  )
  assert.equal(logicMod.formatCorraldUpdatedBody('host-a', '', 0, 'zh-CN', nowYear), 'host-a')

  // 3. 24-hour per-host deduplication in groupCorraldUpdateNotices.
  const nowSec = Math.floor(Date.now() / 1000)
  // 3a. Same host fails twice with different target versions within 24h -> keep ONLY latest failure, include both IDs in allIds & failureIds.
  const gTwoFails = logicMod.groupCorraldUpdateNotices([
    { id: 10, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 7200 },
    { id: 11, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: false, created_at: nowSec - 600 },
  ])
  assert.equal(gTwoFails.failures.length, 1, 'two failures for same host within 24h must collapse to 1')
  assert.equal(gTwoFails.failures[0].id, 11, 'must keep latest failure')
  assert.deepEqual(gTwoFails.allIds.sort((a, b) => a - b), [10, 11])
  assert.deepEqual(gTwoFails.failureIdsByNoticeId?.[11]?.slice().sort((a, b) => a - b), [10, 11])

  // 3b. Same host fails then succeeds within 24h -> keep ONLY latest success, no stale failure toast, both IDs marked seen together.
  const gFailThenOk = logicMod.groupCorraldUpdateNotices([
    { id: 20, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 3600 },
    { id: 21, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: true, created_at: nowSec - 300 },
  ])
  assert.equal(gFailThenOk.failures.length, 0, 'older failure superseded by success within 24h must not stack')
  assert.ok(gFailThenOk.mergedSuccess)
  assert.equal(gFailThenOk.mergedSuccess.hostCount, 1)
  assert.equal(gFailThenOk.mergedSuccess.version, 'v0.2.0-c')
  assert.deepEqual(gFailThenOk.mergedSuccess.ids.slice().sort((a, b) => a - b), [20, 21])

  // 3c. Same host fails >24h apart -> both kept (outside 24h window).
  const gOver24h = logicMod.groupCorraldUpdateNotices([
    { id: 30, host_id: 3, host_name: 'host-c', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 90000 },
    { id: 31, host_id: 3, host_name: 'host-c', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: false, created_at: nowSec - 100 },
  ])
  assert.equal(gOver24h.failures.length, 2, 'updates more than 24h apart are not collapsed')

  // 3d. Different hosts within 24h both remain distinct.
  const gTwoHosts = logicMod.groupCorraldUpdateNotices([
    { id: 40, host_id: 4, host_name: 'host-d', old_version: 'v0.2.0-a', new_version: stampVer, new_release: 100, success: true, created_at: nowSec - 500 },
    { id: 41, host_id: 5, host_name: 'host-e', old_version: 'v0.2.0-a', new_version: stampVer, new_release: 100, success: true, created_at: nowSec - 400 },
  ])
  assert.equal(gTwoHosts.mergedSuccess?.hostCount, 2)
  assert.deepEqual(gTwoHosts.mergedSuccess?.ids.slice().sort((a, b) => a - b), [40, 41])

  // 4. Round 2 #12: merged multi-host body omits build date when hosts have different build dates.
  const stampVer15 = `v0.2.0-workbench-${nowYear}1215-090000-11111111`
  const stampVer16 = `v0.2.0-workbench-${nowYear}1216-053000-22222222`
  assert.equal(typeof logicMod.formatCorraldMergedUpdatedBody, 'function', '#12: formatCorraldMergedUpdatedBody must be exported')
  assert.equal(
    logicMod.formatCorraldMergedUpdatedBody(
      '2 台主机',
      [
        { id: 50, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-old', new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 200 },
        { id: 51, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-old', new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 100 },
      ],
      stampVer16,
      200,
      'zh-CN',
      nowYear,
    ),
    '2 台主机 · 12 月 16 日的版本',
    '#12: same build date across hosts should keep build date',
  )
  assert.equal(
    logicMod.formatCorraldMergedUpdatedBody(
      '2 台主机',
      [
        { id: 52, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-old', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 200 },
        { id: 53, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-old', new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 100 },
      ],
      stampVer16,
      200,
      'zh-CN',
      nowYear,
    ),
    '2 台主机',
    '#12: different build dates across hosts must omit build date in zh-CN',
  )
  assert.equal(
    logicMod.formatCorraldMergedUpdatedBody(
      '2 hosts',
      [
        { id: 52, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-old', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 200 },
        { id: 53, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-old', new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 100 },
      ],
      stampVer16,
      200,
      'en',
      nowYear,
    ),
    '2 hosts',
    '#12: different build dates across hosts must omit build date in en',
  )
  assert.equal(
    logicMod.formatCorraldMergedUpdatedBody(
      '2 台主机',
      [
        { id: 54, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-old', new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 200 },
        { id: 55, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-old', new_version: 'v0.2.0-custom', new_release: 0, success: true, created_at: nowSec - 100 },
      ],
      stampVer16,
      200,
      'zh-CN',
      nowYear,
    ),
    '2 台主机',
    '#12: mixed dated and undated hosts must omit build date',
  )

  // 5. Round 2 #13: cross-tab partial seen re-groups surviving notices by newest outcome per host.
  assert.equal(typeof logicMod.regroupSurvivingCorraldNotices, 'function', '#13: regroupSurvivingCorraldNotices must be exported')
  {
    const olderOk = { id: 60, host_id: 6, host_name: 'host-f', old_version: 'v0.2.0-a', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 3600 }
    const newerFail = { id: 61, host_id: 6, host_name: 'host-f', old_version: stampVer15, new_version: stampVer16, new_release: 200, success: false, created_at: nowSec - 600 }
    const rebuilt = logicMod.regroupSurvivingCorraldNotices([olderOk, newerFail], new Set([61]))
    assert.equal(rebuilt.failureGroups.length, 0, '#13: surviving older success must NOT become a failure toast')
    assert.deepEqual(rebuilt.successNotices.map((n) => n.id), [60], '#13: surviving older success must rebuild as success')

    const f1 = { id: 62, host_id: 7, host_name: 'host-g', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 5000 }
    const f2 = { id: 63, host_id: 7, host_name: 'host-g', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: false, created_at: nowSec - 2000 }
    const f3 = { id: 64, host_id: 7, host_name: 'host-g', old_version: 'v0.2.0-a', new_version: 'v0.2.0-d', new_release: 300, success: false, created_at: nowSec - 100 }
    const rebuiltFail = logicMod.regroupSurvivingCorraldNotices([f1, f2, f3], new Set([64]))
    assert.equal(rebuiltFail.failureGroups.length, 1)
    assert.equal(rebuiltFail.failureGroups[0].failure.id, 63, '#13: must pick newest surviving failure (63), not remaining[0] (62)')

    const olderFail = { id: 65, host_id: 8, host_name: 'host-h', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 3000 }
    const newerOk = { id: 66, host_id: 8, host_name: 'host-h', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: true, created_at: nowSec - 300 }
    const rebuiltFromOk = logicMod.regroupSurvivingCorraldNotices([olderFail, newerOk], new Set([66]))
    assert.equal(rebuiltFromOk.successNotices.length, 0)
    assert.equal(rebuiltFromOk.failureGroups.length, 1, '#13: surviving older failure after newer success seen must rebuild as failure')
    assert.equal(rebuiltFromOk.failureGroups[0].failure.id, 65)
  }

  // 6. Round 2 #14: visible merged [A, B] toast + new update on A preserves B in a single replacement toast.
  assert.equal(typeof logicMod.mergeCorraldUpdatePool, 'function', '#14: mergeCorraldUpdatePool must be exported')
  {
    const a1 = { id: 70, host_id: 10, host_name: 'host-a', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 1800 }
    const b1 = { id: 71, host_id: 11, host_name: 'host-b', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 1700 }
    const a2 = { id: 72, host_id: 10, host_name: 'host-a', old_version: stampVer15, new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 60 }
    const merged = logicMod.mergeCorraldUpdatePool([], [[a1, b1]], [a2], new Set([70, 71]))
    assert.deepEqual(merged.consumedShownIndices, [0])
    assert.ok(merged.preservedSeenIds.has(71), '#14: host-b notice ID must be preserved from dismissed visible toast')
    assert.ok(!merged.preservedSeenIds.has(70), '#14: superseded host-a notice must NOT be carried over')
    const grouped = logicMod.groupCorraldUpdateNotices(merged.mergedPool)
    assert.equal(grouped.mergedSuccess?.hostCount, 2, '#14: replacement toast must still include both host-a and host-b')
    assert.deepEqual(grouped.mergedSuccess?.ids.slice().sort((x, y) => x - y), [71, 72])
  }

  // 7. Round 3 #5a: visible merged toast where B failed then succeeded; A updates again -> B's old failure must NOT pop back up.
  {
    const bFail = { id: 80, host_id: 11, host_name: 'host-b', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: false, created_at: nowSec - 7200 }
    const bOk = { id: 81, host_id: 11, host_name: 'host-b', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 3600 }
    const aOk1 = { id: 82, host_id: 10, host_name: 'host-a', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 1800 }
    // Initial server-ascending batch produces one merged success toast holding [bFail, bOk, aOk1].
    const g1 = logicMod.groupCorraldUpdateNotices([bFail, bOk, aOk1])
    assert.equal(g1.failures.length, 0)
    assert.equal(g1.mergedSuccess?.hostCount, 2)
    // Shown & confirmed seen; then A updates again (aOk2).
    const aOk2 = { id: 83, host_id: 10, host_name: 'host-a', old_version: stampVer15, new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 60 }
    const merged = logicMod.mergeCorraldUpdatePool([], [[bFail, bOk, aOk1]], [aOk2], new Set([80, 81, 82]))
    assert.ok(!merged.mergedPool.some((n) => n.id === 80), 'R3 #5a: superseded older failure bFail must NOT be carried over from visible toast')
    assert.ok(!merged.preservedSeenIds.has(80), 'R3 #5a: superseded older failure ID must NOT enter preservedSeenIds')
    const g2 = logicMod.groupCorraldUpdateNotices(merged.mergedPool)
    assert.equal(g2.failures.length, 0, 'R3 #5a: B older failure must never resurface')
    assert.equal(g2.mergedSuccess?.hostCount, 2)
    assert.deepEqual(g2.mergedSuccess?.ids.slice().sort((x, y) => x - y), [81, 83])
  }

  // 8. Round 3 #5b: [A1, B1] shown & seen -> A2 queued (carrying B1) -> A3 arrives while A2 still queued -> B1 must NOT be dropped.
  {
    const a1 = { id: 90, host_id: 10, host_name: 'host-a', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 3600 }
    const b1 = { id: 91, host_id: 11, host_name: 'host-b', old_version: 'v0.2.0-0', new_version: stampVer15, new_release: 100, success: true, created_at: nowSec - 3500 }
    const confirmed = new Set([90, 91])

    const a2 = { id: 92, host_id: 10, host_name: 'host-a', old_version: stampVer15, new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 120 }
    const step1 = logicMod.mergeCorraldUpdatePool([], [[a1, b1]], [a2], confirmed)
    assert.ok(step1.preservedSeenIds.has(91))

    // step1's toast is STILL queued (not shown yet) when a3 arrives!
    const a3 = { id: 93, host_id: 10, host_name: 'host-a', old_version: stampVer16, new_version: stampVer16, new_release: 300, success: true, created_at: nowSec - 30 }
    const step2 = logicMod.mergeCorraldUpdatePool(
      [step1.mergedPool],
      [],
      [a3],
      confirmed,
      { queuedPreservedSeenIds: [step1.preservedSeenIds] },
    )
    assert.ok(step2.preservedSeenIds.has(91), 'R3 #5b: B1 must remain in preservedSeenIds across queued re-merge')
    const g3 = logicMod.groupCorraldUpdateNotices(step2.mergedPool)
    assert.equal(g3.mergedSuccess?.hostCount, 2, 'R3 #5b: B must NOT be lost when A updates a 3rd time while 2nd is queued')
    assert.deepEqual(g3.mergedSuccess?.ids.slice().sort((x, y) => x - y), [91, 92, 93])
  }

  // 9. Round 3 #5c: randomized sequence property test (server-ascending timestamps, random bursts, shows, user closes).
  {
    let seed = 0x20261216
    const nextRand = () => {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
      return seed / 0x100000000
    }
    const HOST_IDS = [101, 102, 103, 104]
    for (let trial = 0; trial < 50; trial++) {
      let nextId = 1
      let curTs = nowSec - 10_000
      const confirmed = new Set()
      let queued = [] // Array<{ kind, notices, preservedSeenIds }>
      let shown = []  // Array<{ kind, notices }>
      // Oracle: active unclosed hosts -> latest notice for that host
      const expectedByHost = new Map()

      const showSomeQueued = () => {
        if (queued.length === 0) return
        const entry = queued.shift()
        shown.push({ kind: entry.kind, notices: entry.notices })
        for (const n of entry.notices) confirmed.add(n.id)
      }

      const closeOneShown = () => {
        if (shown.length === 0) return
        const idx = Math.floor(nextRand() * shown.length)
        const [closed] = shown.splice(idx, 1)
        const closedHosts = new Set(closed.notices.map((n) => n.host_id))
        // Remove hosts that are no longer present in any other open toast.
        for (const h of closedHosts) {
          const stillOpen =
            queued.some((e) => e.notices.some((n) => n.host_id === h)) ||
            shown.some((e) => e.notices.some((n) => n.host_id === h))
          if (!stillOpen) expectedByHost.delete(h)
        }
      }

      for (let step = 0; step < 25; step++) {
        const action = nextRand()
        if (action < 0.25 && queued.length > 0) {
          showSomeQueued()
        } else if (action < 0.4 && shown.length > 0) {
          closeOneShown()
        } else {
          // Deliver a server-ascending burst of 1..3 notices within 24h window.
          const burstLen = 1 + Math.floor(nextRand() * 3)
          const fresh = []
          for (let k = 0; k < burstLen; k++) {
            curTs += 10 + Math.floor(nextRand() * 60)
            const hostId = HOST_IDS[Math.floor(nextRand() * HOST_IDS.length)]
            const ok = nextRand() < 0.65
            const n = {
              id: nextId++,
              host_id: hostId,
              host_name: `host-${hostId}`,
              old_version: stampVer15,
              new_version: ok ? stampVer16 : stampVer15,
              new_release: nextId,
              success: ok,
              created_at: curTs,
            }
            fresh.push(n)
            expectedByHost.set(hostId, n)
          }

          const merged = logicMod.mergeCorraldUpdatePool(
            queued.map((e) => e.notices),
            shown.map((e) => e.notices),
            fresh,
            confirmed,
            { queuedPreservedSeenIds: queued.map((e) => e.preservedSeenIds) },
          )
          const consumedQ = new Set(merged.consumedQueuedIndices)
          const consumedS = new Set(merged.consumedShownIndices)
          queued = queued.filter((_, i) => !consumedQ.has(i))
          shown = shown.filter((_, i) => !consumedS.has(i))

          const grouped = logicMod.groupCorraldUpdateNotices(merged.mergedPool)
          const byId = new Map(merged.mergedPool.map((n) => [n.id, n]))
          if (grouped.mergedSuccess && grouped.mergedSuccess.ids.length > 0) {
            const sNotices = grouped.mergedSuccess.ids.map((id) => byId.get(id)).filter(Boolean)
            queued.push({ kind: 'success', notices: sNotices, preservedSeenIds: new Set(merged.preservedSeenIds) })
          }
          for (const f of grouped.failures) {
            const cIds = grouped.failureIdsByNoticeId?.[f.id] ?? [f.id]
            const cNotices = cIds.map((id) => byId.get(id)).filter(Boolean)
            queued.push({ kind: 'failure', notices: cNotices.length ? cNotices : [f], preservedSeenIds: new Set(merged.preservedSeenIds) })
          }
        }

        // Verify invariants across all open (queued + shown) toasts!
        const actualByHost = new Map()
        for (const entry of [...shown, ...queued]) {
          const g = logicMod.groupCorraldUpdateNotices(entry.notices)
          if (entry.kind === 'success') {
            assert.equal(g.failures.length, 0, `trial=${trial} step=${step}: success toast must have 0 failures`)
            const { kept } = logicMod.dedupeCorraldUpdateNoticesByHost(entry.notices)
            for (const item of kept) {
              assert.equal(item.notice.success, true)
              actualByHost.set(item.notice.host_id, item.notice)
            }
          } else {
            assert.equal(g.failures.length, 1, `trial=${trial} step=${step}: failure toast must represent exactly 1 failure`)
            assert.equal(g.mergedSuccess, null, `trial=${trial} step=${step}: failure toast must not carry success`)
            actualByHost.set(g.failures[0].host_id, g.failures[0])
          }
        }
        assert.deepEqual(
          [...actualByHost.keys()].sort((a, b) => a - b),
          [...expectedByHost.keys()].sort((a, b) => a - b),
          `trial=${trial} step=${step}: open host set mismatch`,
        )
        for (const [hostId, want] of expectedByHost.entries()) {
          const got = actualByHost.get(hostId)
          assert.equal(got.id, want.id, `trial=${trial} step=${step} host=${hostId}: expected latest notice id=${want.id}, got ${got.id}`)
          assert.equal(got.success, want.success, `trial=${trial} step=${step} host=${hostId}: outcome mismatch`)
        }
      }
    }
  }

  // 10. Round 3 #6: single host updated twice across different days (>24h apart) MUST still show latest build date.
  {
    const stampVer14 = `v0.2.0-workbench-${nowYear}1214-080000-00000000`
    const crossDaySameHost = [
      { id: 120, host_id: 10, host_name: 'host-a', old_version: 'v0.2.0-0', new_version: stampVer14, new_release: 100, success: true, created_at: nowSec - 172800 },
      { id: 121, host_id: 10, host_name: 'host-a', old_version: stampVer14, new_version: stampVer16, new_release: 200, success: true, created_at: nowSec - 60 },
    ]
    assert.equal(
      logicMod.formatCorraldMergedUpdatedBody('host-a', crossDaySameHost, stampVer16, 200, 'zh-CN', nowYear),
      'host-a · 12 月 16 日的版本',
      'R3 #6: single host with 2 updates >24h apart must still display latest build date in zh-CN',
    )
    assert.equal(
      logicMod.formatCorraldMergedUpdatedBody('host-a', crossDaySameHost, stampVer16, 200, 'en', nowYear),
      'host-a · Dec 16 build',
      'R3 #6: single host with 2 updates >24h apart must still display latest build date in en',
    )
  }

  console.log('corrald-update-notice unit tests: passed')
}

// --- Browser test helpers ---
const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
  '.json': 'application/json',
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms))
}

async function waitFor(label, fn, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    const v = await fn()
    if (v) return v
    await sleep(30)
  }
  throw new Error(`Timed out waiting for ${label}`)
}

function openCdpSocket(wsUrl) {
  const u = new URL(wsUrl)
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64')
    const socket = net.connect(Number(u.port), u.hostname)
    let handshakeDone = false
    let buf = Buffer.alloc(0)
    const listeners = []
    let fragChunks = []

    const writeFrame = (opcode, payload) => {
      const len = payload.length
      const mask = crypto.randomBytes(4)
      let header
      if (len < 126) {
        header = Buffer.alloc(6)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | len
        mask.copy(header, 2)
      } else if (len < 65536) {
        header = Buffer.alloc(8)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | 126
        header.writeUInt16BE(len, 2)
        mask.copy(header, 4)
      } else {
        header = Buffer.alloc(14)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | 127
        header.writeBigUInt64BE(BigInt(len), 2)
        mask.copy(header, 10)
      }
      const masked = Buffer.allocUnsafe(len)
      for (let i = 0; i < len; i++) masked[i] = payload[i] ^ mask[i & 3]
      socket.write(Buffer.concat([header, masked]))
    }

    socket.on('connect', () => {
      socket.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\nHost: ${u.host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: ${key}\r\nSec-WebSocket-Version: 13\r\n\r\n`,
      )
    })
    socket.on('error', (err) => {
      if (!handshakeDone) reject(err)
    })
    socket.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!handshakeDone) {
        const end = buf.indexOf('\r\n\r\n')
        if (end < 0) return
        buf = buf.subarray(end + 4)
        handshakeDone = true
        resolve({
          send: (text) => writeFrame(0x1, Buffer.from(text, 'utf8')),
          onMessage: (fn) => listeners.push(fn),
          close: () => socket.destroy(),
        })
      }
      while (buf.length >= 2) {
        const fin = (buf[0] & 0x80) !== 0
        const opcode = buf[0] & 0x0f
        const masked = (buf[1] & 0x80) !== 0
        let len = buf[1] & 0x7f
        let offset = 2
        if (len === 126) {
          if (buf.length < 4) return
          len = buf.readUInt16BE(2)
          offset = 4
        } else if (len === 127) {
          if (buf.length < 10) return
          len = Number(buf.readBigUInt64BE(2))
          offset = 10
        }
        if (masked) offset += 4
        if (buf.length < offset + len) return
        const data = buf.subarray(offset, offset + len)
        buf = buf.subarray(offset + len)
        if (opcode === 0x9) writeFrame(0xa, data)
        else if (opcode === 0x8) socket.end()
        else if (opcode === 0x1 || opcode === 0x0) {
          fragChunks.push(data)
          if (fin) {
            const text = Buffer.concat(fragChunks).toString('utf8')
            fragChunks = []
            for (const fn of listeners) fn(text)
          }
        }
      }
    })
  })
}

async function openCdp(wsUrl) {
  const ws = await openCdpSocket(wsUrl)
  let nextId = 1
  const pending = new Map()
  ws.onMessage((raw) => {
    const msg = JSON.parse(raw)
    if (msg.id && pending.has(msg.id)) {
      const p = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) p.rej(new Error(msg.error.message || JSON.stringify(msg.error)))
      else p.res(msg.result)
    }
  })
  const send = (method, params = {}) =>
    new Promise((res, rej) => {
      const id = nextId++
      pending.set(id, { res, rej })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const evalJs = async (expression) => {
    const out = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
    if (out.exceptionDetails) {
      throw new Error(out.exceptionDetails.exception?.description || out.exceptionDetails.text)
    }
    return out.result?.value
  }
  return { send, evalJs, close: () => ws.close() }
}

async function runBrowserTests() {
  const chromePath = findChrome()
  if (!chromePath) throw new Error('Chrome not found for corrald-update-notice browser test')

  const nowYear = new Date().getFullYear()
  const nowSec = Math.floor(Date.now() / 1000)
  const ver1 = `v0.2.0-workbench-${nowYear}1215-090000-aaaa1111`
  const ver2 = `v0.2.0-workbench-${nowYear}1216-053000-bbbb2222`

  let currentNotices = []
  const seenBatches = []
  const changelogReqs = []

  distDir = await appDist()
  const appServer = http.createServer((req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = u.pathname
    if (p === '/api/bootstrap') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        instance: 'inst-c',
        setup: false,
        user: { id: 7, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true },
        oidc: { enabled: false, button: '' },
        allow_password: true,
        require_totp: false,
        version: 'v0.2.0',
      }))
      return
    }
    if (p === '/api/hosts') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify([{ id: 10, name: 'host-a', address: '10.0.0.10', port: 22, username: 'dev', auth: 'key', status: 'online' }]))
      return
    }
    if (p === '/api/sessions' || p === '/api/shared' || p === '/api/credentials') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('[]')
      return
    }
    if (p === '/api/corrald/notices') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ notices: currentNotices, scope_changes: [] }))
      return
    }
    if (p === '/api/corrald/notices/seen' && req.method === 'POST') {
      let body = ''
      req.on('data', (c) => (body += c))
      req.on('end', () => {
        const parsed = JSON.parse(body || '{}')
        const ids = Array.isArray(parsed.ids) ? parsed.ids : []
        seenBatches.push(ids)
        currentNotices = currentNotices.filter((n) => !ids.includes(n.id))
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end('{"ok":true}')
      })
      return
    }
    if (p === '/api/corrald/changelog') {
      changelogReqs.push(u.searchParams.get('version') || '')
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        current_version: u.searchParams.get('version') || ver2,
        current_release: 100,
        entries: [
          {
            version: `${nowYear}-12-16`,
            zh: ['修复了命令补全面板的等待时机。'],
            en: ['Improved slash-command palette wait handling.'],
          },
        ],
      }))
      return
    }
    if (p === '/api/corrald/changelog/seen') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('{"ok":true}')
      return
    }
    if (p.startsWith('/api/')) {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('{}')
      return
    }
    const fp = path.join(distDir, p === '/' ? 'index.html' : p.replace(/^\/+/, ''))
    try {
      const data = readFileSync(fp)
      res.writeHead(200, { 'Content-Type': MIME[path.extname(fp)] || 'application/octet-stream' })
      res.end(data)
    } catch {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(readFileSync(path.join(distDir, 'index.html')))
    }
  })

  await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
  const port = appServer.address().port
  const baseUrl = `http://127.0.0.1:${port}`
  const userDataDir = mkdtempSync(path.join(os.tmpdir(), 'corral-c-notice-'))
  let proc = null
  let cdp = null

  try {
    proc = spawn(chromePath, [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ], {
      stdio: ['ignore', 'pipe', 'pipe'],
      env: { ...process.env, XDG_CONFIG_HOME: userDataDir, XDG_CACHE_HOME: userDataDir },
    })
    const wsUrl = await new Promise((resolve, reject) => {
      let stderr = ''
      const timer = setTimeout(() => reject(new Error(`Chrome start timeout: ${stderr}`)), 15000)
      proc.stderr.on('data', (d) => {
        stderr += d.toString()
        const m = stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/)
        if (m) {
          clearTimeout(timer)
          resolve(m[1])
        }
      })
    })
    const pageTarget = await waitPageTarget(Number(new URL(wsUrl).port))
    cdp = await openCdp(pageTarget.webSocketDebuggerUrl)
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')

    // Seed origin once so localStorage is writable without racing notice polls.
    await cdp.send('Page.navigate', { url: `${baseUrl}/` })
    await waitFor('origin ready', () => cdp.evalJs(`location.origin === ${JSON.stringify(baseUrl)}`))

    for (const lang of ['zh-CN', 'en']) {
      for (const vp of [{ w: 390, h: 844 }, { w: 820, h: 1180 }, { w: 1440, h: 900 }]) {
        seenBatches.length = 0
        changelogReqs.length = 0
        currentNotices = []
        await cdp.send('Emulation.setDeviceMetricsOverride', {
          width: vp.w,
          height: vp.h,
          deviceScaleFactor: 1,
          mobile: vp.w < 700,
        })
        await cdp.evalJs(`localStorage.setItem('corral.lang', ${JSON.stringify(lang)})`)
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        currentNotices = [
          {
            id: 101,
            host_id: 10,
            host_name: 'host-a',
            old_version: 'v0.2.0-old',
            new_version: ver1,
            new_release: 100,
            success: true,
            created_at: nowSec - 1800,
          },
        ]
        await cdp.send('Page.navigate', { url: `${baseUrl}/hosts` })
        await waitViewportReady(cdp.evalJs, vp.w, vp.h, { mobile: vp.w < 700 })

        // Wait for first toast to render and be marked seen.
        const firstToast = await waitFor(`toast1 (${lang}@${vp.w})`, async () => {
          return cdp.evalJs(`(() => {
            const nodes = Array.from(document.querySelectorAll('.toast.is-notice'))
            if (nodes.length === 0) return null
            return nodes.map((el) => ({
              title: el.querySelector('.toast-title')?.textContent?.trim() || '',
              body: el.querySelector('.toast-body')?.textContent?.trim() || '',
              action: el.querySelector('.toast-action')?.textContent?.trim() || '',
              rect: el.getBoundingClientRect().toJSON(),
            }))
          })()`)
        })
        assert.equal(firstToast.length, 1, `${lang}@${vp.w}: expected 1 toast`)
        assert.equal(
          firstToast[0].title,
          lang === 'zh-CN' ? '辅助进程已更新' : 'Helper daemon updated',
          `${lang}@${vp.w}: title must not contain 0.2.0`,
        )
        assert.equal(
          firstToast[0].body,
          lang === 'zh-CN' ? 'host-a · 12 月 15 日的版本' : 'host-a · Dec 15 build',
        )
        assert.equal(
          firstToast[0].action,
          lang === 'zh-CN' ? '更新内容' : 'Release notes',
          `${lang}@${vp.w}: action button must show changelog link label`,
        )
        assert.ok(firstToast[0].rect.right <= vp.w + 1, `${lang}@${vp.w}: toast must not overflow right edge`)
        await waitFor('seen1', () => seenBatches.flat().includes(101))

        // Now deliver a SECOND update for the SAME host within 24h while toast #1 is still visible!
        currentNotices = [
          {
            id: 102,
            host_id: 10,
            host_name: 'host-a',
            old_version: ver1,
            new_version: ver2,
            new_release: 200,
            success: true,
            created_at: nowSec - 60,
          },
        ]
        await cdp.evalJs(`window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'))`)
        const secondToast = await waitFor(`toast2 replaced (${lang}@${vp.w})`, async () => {
          return cdp.evalJs(`(() => {
            const nodes = Array.from(document.querySelectorAll('.toast.is-notice'))
            const bodies = nodes.map((el) => el.querySelector('.toast-body')?.textContent?.trim() || '')
            if (!bodies.some((b) => b.includes('16'))) return null
            return nodes.map((el) => ({
              title: el.querySelector('.toast-title')?.textContent?.trim() || '',
              body: el.querySelector('.toast-body')?.textContent?.trim() || '',
            }))
          })()`)
        })
        assert.equal(
          secondToast.length,
          1,
          `${lang}@${vp.w}: second update for same host within 24h must REPLACE, not stack (got ${JSON.stringify(secondToast)})`,
        )
        assert.equal(
          secondToast[0].body,
          lang === 'zh-CN' ? 'host-a · 12 月 16 日的版本' : 'host-a · Dec 16 build',
        )
        await waitFor('seen2', () => seenBatches.flat().includes(102))

        // Click the changelog link on the toast -> opens CorraldChangelogDialog for ver2.
        const expectEntry = lang === 'zh-CN' ? '修复了命令补全面板的等待时机' : 'Improved slash-command palette wait handling'
        await cdp.evalJs(`document.querySelector('.toast.is-notice .toast-action')?.click()`)
        const dlgText = await waitFor(`changelog dialog (${lang}@${vp.w})`, async () => {
          const txt = await cdp.evalJs(`document.querySelector('.corrald-changelog-dialog')?.innerText || ''`)
          return txt.includes(expectEntry) ? txt : ''
        })
        assert.ok(changelogReqs.includes(ver2), `${lang}@${vp.w}: changelog request must pass full version ${ver2}`)
        assert.ok(dlgText.includes(expectEntry), `${lang}@${vp.w}: changelog dialog must display matching entry`)
      }
    }

    // Round 2 #12 & #14 browser verification (zh-CN + en @ 1440):
    // Visible merged toast [host-a (Dec 15), host-b (Dec 15)] -> host-a updates to Dec 16 ->
    // STILL 1 toast containing BOTH hosts with NO misleading shared date ("2 台主机" / "2 hosts"),
    // and Release notes opens latest version ver2.
    await cdp.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
    for (const lang of ['zh-CN', 'en']) {
      seenBatches.length = 0
      changelogReqs.length = 0
      currentNotices = []
      await cdp.evalJs(`localStorage.setItem('corral.lang', ${JSON.stringify(lang)})`)
      await cdp.send('Page.navigate', { url: 'about:blank' })
      await sleep(20)
      currentNotices = [
        { id: 201, host_id: 10, host_name: 'host-a', old_version: 'v0.2.0-old', new_version: ver1, new_release: 100, success: true, created_at: nowSec - 1800 },
        { id: 202, host_id: 11, host_name: 'host-b', old_version: 'v0.2.0-old', new_version: ver1, new_release: 100, success: true, created_at: nowSec - 1700 },
      ]
      await cdp.send('Page.navigate', { url: `${baseUrl}/hosts` })
      await waitViewportReady(cdp.evalJs, 1440, 900, { mobile: false })
      const abToast = await waitFor(`merged-AB (${lang})`, async () => {
        return cdp.evalJs(`(() => {
          const nodes = Array.from(document.querySelectorAll('.toast.is-notice'))
          if (nodes.length === 0) return null
          return nodes.map((el) => ({
            title: el.querySelector('.toast-title')?.textContent?.trim() || '',
            body: el.querySelector('.toast-body')?.textContent?.trim() || '',
          }))
        })()`)
      })
      assert.equal(abToast.length, 1)
      assert.equal(
        abToast[0].body,
        lang === 'zh-CN' ? '2 台主机 · 12 月 15 日的版本' : '2 hosts · Dec 15 build',
      )
      await waitFor('seen-AB', () => seenBatches.flat().includes(201) && seenBatches.flat().includes(202))

      // Host A updates again to Dec 16 while [A, B] is visible -> B must stay in the single merged toast,
      // and because A is Dec 16 while B is Dec 15, the body must omit the build date ("2 台主机" / "2 hosts").
      currentNotices = [
        { id: 203, host_id: 10, host_name: 'host-a', old_version: ver1, new_version: ver2, new_release: 200, success: true, created_at: nowSec - 30 },
      ]
      await cdp.evalJs(`window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'))`)
      const expectBody = lang === 'zh-CN' ? '2 台主机' : '2 hosts'
      const replacedAB = await waitFor(`replaced-AB (${lang})`, async () => {
        return cdp.evalJs(`(() => {
          const nodes = Array.from(document.querySelectorAll('.toast.is-notice'))
          if (nodes.length === 0) return null
          const bodies = nodes.map((el) => el.querySelector('.toast-body')?.textContent?.trim() || '')
          if (!bodies.includes(${JSON.stringify(expectBody)})) return null
          return nodes.map((el) => ({
            title: el.querySelector('.toast-title')?.textContent?.trim() || '',
            body: el.querySelector('.toast-body')?.textContent?.trim() || '',
          }))
        })()`)
      })
      assert.equal(replacedAB.length, 1, `${lang}: #14 must still render exactly 1 merged toast`)
      assert.equal(replacedAB[0].body, expectBody, `${lang}: #12+#14 body must be "${expectBody}" without misleading shared date`)
      await waitFor('seen-A2', () => seenBatches.flat().includes(203))

      await cdp.evalJs(`document.querySelector('.toast.is-notice .toast-action')?.click()`)
      await waitFor(`changelog-latest (${lang})`, () => changelogReqs.includes(ver2))
    }

    console.log('corrald-update-notice browser tests (zh-CN + en x 390/820/1440 + round2 #12/#14): passed')
  } finally {
    try { cdp?.close() } catch { /* ignore */ }
    try { proc?.kill('SIGKILL') } catch { /* ignore */ }
    try { appServer?.closeAllConnections?.() } catch { /* ignore */ }
    try { appServer?.close() } catch { /* ignore */ }
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch { /* ignore */ }
  }
}

await runUnitTests()
await runBrowserTests()
