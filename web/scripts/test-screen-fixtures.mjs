import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript-api'

registerHooks({
  resolve(specifier, context, nextResolve) {
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.startsWith('file://')) {
      const base = resolve(dirname(fileURLToPath(context.parentURL)), specifier)
      for (const ext of ['', '.ts', '.tsx']) {
        if (existsSync(base + ext)) {
          return { url: pathToFileURL(base + ext).href, shortCircuit: true }
        }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith('file://') && (url.endsWith('.ts') || url.endsWith('.tsx'))) {
      const src = readFileSync(fileURLToPath(url), 'utf8')
      const { outputText } = ts.transpileModule(src, {
        fileName: fileURLToPath(url),
        compilerOptions: {
          module: ts.ModuleKind.ESNext,
          target: ts.ScriptTarget.ES2022,
          jsx: ts.JsxEmit.ReactJSX,
        },
      })
      return { format: 'module', source: outputText, shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})

const { readAskScreen } = await import('../src/terminal/askScreen.ts')
const { choices, promptBlock } = await import('../src/terminal/menu.ts')
const { readNoticeDialog } = await import('../src/terminal/noticeDialog.ts')

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = resolve(here, '..', '..')
const fixturesRoot = join(repoRoot, 'testdata', 'screens')

const KNOWN_IMPLS = new Set([
  'ask_screen',
  'menu_ts',
  'notice_dialog',
  'menu_enter',
  'prompt_semantic',
  'convo_panel_go',
  'convo_panel_awk',
  'screen_helpers',
  'notify_text',
])

function walkJsonFiles(dir) {
  const out = []
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name)
    if (entry.isDirectory()) out.push(...walkJsonFiles(full))
    else if (entry.name.endsWith('.json')) out.push(full)
  }
  return out.sort()
}

function stripCheckboxPrefix(label) {
  return label.replace(/^\[[ ✔✓xX]\]\s+/, '').trim()
}

function normalizeMenuOptions(opts, expOptions) {
  // menu.ts may include trailing "Chat about this" option when AskUserQuestion
  // numbers it (e.g. "5. Chat about this"), whereas askScreen strips it.
  let list = opts.slice()
  const expHasChat = expOptions.some((o) => /^Chat about this$/i.test(o.label))
  if (!expHasChat && list.length > expOptions.length && /^Chat about this$/i.test(list[list.length - 1].rawLabel ?? list[list.length - 1].label)) {
    list = list.slice(0, -1)
  }
  return list.map((o) => {
    const raw = (o.rawLabel ?? o.label).split('\t')[0].replace(/\s+/g, ' ').trim()
    const isSubmit = o.key === '↵' || raw === 'Submit' || raw === 'Next'
    const cursor = Array.isArray(o.keys) ? o.keys.length === 1 && o.keys[0] === 'enter' : false
    return {
      n: isSubmit ? 0 : Number(o.key),
      label: stripCheckboxPrefix(raw),
      isSubmit,
      cursor,
    }
  })
}

function cursorFromScreenText(text, opts) {
  // For choices() with digit keys (no arrow keys array), infer cursor from ❯/›/>/❭.
  const lines = text.replace(/\r/g, '').split('\n')
  for (const o of opts) {
    if (Array.isArray(o.keys) && o.keys.length === 1 && o.keys[0] === 'enter') {
      return o.key === '↵' ? 0 : Number(o.key)
    }
  }
  for (let i = lines.length - 1; i >= 0; i--) {
    const m = /^[\s│|]*[❯›>▶→●◉]\s*([1-9])[.)]\s+/.exec(lines[i])
    if (m) return Number(m[1])
  }
  return -1
}

const dumpJson = process.argv.includes('--dump-json')
const jsonFiles = walkJsonFiles(fixturesRoot)
assert.ok(jsonFiles.length >= 40, `expected >= 40 shared fixtures, got ${jsonFiles.length}`)

const failures = []
const dump = {}

for (const jp of jsonFiles) {
  const tp = jp.replace(/\.json$/, '.txt')
  const id = relative(fixturesRoot, jp).replace(/\.json$/, '').replace(/\\/g, '/')
  const text = readFileSync(tp, 'utf8').replace(/\n$/, '')
  const exp = JSON.parse(readFileSync(jp, 'utf8'))

  // Validate skip declarations (no silent skips).
  const skipSet = new Set(exp.skip ?? [])
  for (const s of skipSet) {
    assert.ok(KNOWN_IMPLS.has(s), `${id}: unknown skip impl ${s}`)
    assert.ok(exp.skip_reasons?.[s]?.trim(), `${id}: skip ${s} missing skip_reasons`)
  }

  const askRes = readAskScreen(text)
  const menuRes = choices(text, exp.agent || undefined)
  const blockRes = exp.prompt_head || exp.prompt_body ? promptBlock(text) : null
  const noticeRes = readNoticeDialog(text.split('\n'))

  // Record normalized summary for cross-implementation Go consistency test.
  const askOpts =
    askRes.kind === 'question' || askRes.kind === 'review' || askRes.kind === 'plan'
      ? [
          ...askRes.options.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor, is_submit: false })),
          ...(askRes.kind === 'question' && askRes.submit
            ? [{ n: 0, label: askRes.submit.label ?? 'Submit', cursor: askRes.submit.cursor, is_submit: true }]
            : []),
        ]
      : []
  const askCursor =
    askRes.kind === 'question' && askRes.submit?.cursor
      ? 0
      : (askOpts.find((o) => o.cursor)?.n ?? -1)

  const normMenu = normalizeMenuOptions(menuRes, exp.options ?? [])
  const menuCursor = menuRes.length ? cursorFromScreenText(text, menuRes) : -1
  const normBlockBody = blockRes
    ? blockRes.lines
        .map((l) => l.trimEnd())
        .filter((l, i, a) => (i > 0 && i < a.length - 1) || l.trim().length > 0)
        .join('\n')
        .replace(/^\n+|\n+$/g, '')
    : ''
  const dedentedBlockBody = (() => {
    if (!normBlockBody) return ''
    const ls = normBlockBody.split('\n')
    const nonBlank = ls.filter((l) => l.trim().length > 0)
    const minLead = nonBlank.length ? Math.min(...nonBlank.map((l) => /^ */.exec(l)[0].length)) : 0
    return ls.map((l) => (l.trim() ? l.slice(minLead) : '')).join('\n')
  })()

  dump[id] = {
    ask_screen: {
      kind: askRes.kind,
      question: askRes.kind === 'question' ? askRes.question : '',
      answers: askRes.kind === 'review' ? askRes.answers : [],
      incomplete: askRes.kind === 'review' ? askRes.incomplete : false,
      options: askOpts,
      cursor: askCursor,
    },
    menu_ts: {
      ok: normMenu.length > 0,
      options: normMenu.map((o) => ({ n: o.n, label: o.label, is_submit: o.isSubmit })),
      cursor: menuCursor,
      prompt_head: blockRes?.head ?? '',
      prompt_body: dedentedBlockBody,
    },
    notice_dialog: {
      ok: noticeRes !== null,
      title: noticeRes?.title ?? '',
      actions: noticeRes?.actions ?? [],
      clipped: noticeRes?.clipped ?? false,
    },
  }

  // 1. Validate ask_screen
  if (!skipSet.has('ask_screen')) {
    try {
      const wantAskKind = exp.kind === 'menu' || exp.kind === 'notice' ? 'unknown' : exp.kind
      assert.equal(askRes.kind, wantAskKind, `ask_screen kind = ${askRes.kind}, want ${wantAskKind}`)
      if (exp.kind === 'review') {
        assert.equal(askRes.incomplete, !!exp.incomplete, 'review incomplete mismatch')
        assert.deepEqual(askRes.answers, exp.answers ?? [], 'review answers mismatch')
      }
      if (exp.kind === 'question') {
        assert.equal(askRes.question, exp.question ?? '', 'question text mismatch')
        assert.equal(!!askRes.multi, !!exp.multi, 'question multi mismatch')
        assert.equal(!!askRes.beside, !!exp.beside, 'question beside mismatch')
        assert.equal(!!askRes.partial, !!exp.partial, 'question partial mismatch')
        if (exp.tabs && exp.tabs.length > 1) {
          assert.deepEqual(askRes.tabs, exp.tabs, 'question tabs mismatch')
        }
      }
      if (exp.kind === 'review' || exp.kind === 'question' || exp.kind === 'plan') {
        assert.deepEqual(
          askOpts.map((o) => ({ n: o.n, label: o.label, cursor: o.cursor })),
          (exp.options ?? []).map((o) => ({ n: o.n, label: o.label, cursor: !!o.cursor })),
          'ask_screen options mismatch',
        )
        assert.equal(askCursor, exp.cursor, 'ask_screen cursor mismatch')
      }
    } catch (e) {
      failures.push(`[ask_screen] ${id}: ${e.message}`)
    }
  }

  // 2. Validate menu_ts
  if (!skipSet.has('menu_ts')) {
    try {
      const wantMenu = exp.kind === 'review' || exp.kind === 'question' || exp.kind === 'menu' || exp.kind === 'plan'
      if (!wantMenu) {
        assert.equal(menuRes.length, 0, `menu_ts expected no menu for kind=${exp.kind}, got ${JSON.stringify(menuRes)}`)
      } else {
        assert.equal(normMenu.length, (exp.options ?? []).length, `menu_ts option count ${normMenu.length} != ${(exp.options ?? []).length}`)
        for (let i = 0; i < normMenu.length; i++) {
          assert.equal(normMenu[i].n, exp.options[i].n, `menu_ts option[${i}].n mismatch`)
          // Codex plan options combine label + 2-space desc in menu.ts.
          const wantLabel =
            exp.kind === 'plan' && exp.agent === 'codex' && exp.options[i].desc
              ? `${exp.options[i].label} ${exp.options[i].desc}`
              : exp.options[i].label
          assert.equal(normMenu[i].label, wantLabel, `menu_ts option[${i}].label mismatch`)
        }
        assert.equal(menuCursor, exp.cursor, 'menu_ts cursor mismatch')
        if (exp.prompt_head) {
          assert.ok(blockRes, 'menu_ts promptBlock expected non-null')
          assert.equal(blockRes.head, exp.prompt_head, 'menu_ts promptBlock head mismatch')
        }
        if (exp.prompt_body) {
          assert.ok(blockRes, 'menu_ts promptBlock expected non-null')
          assert.equal(dedentedBlockBody, exp.prompt_body, 'menu_ts promptBlock body mismatch')
        }
      }
    } catch (e) {
      failures.push(`[menu_ts] ${id}: ${e.message}`)
    }
  }

  // 3. Validate notice_dialog
  if (!skipSet.has('notice_dialog')) {
    try {
      if (exp.kind === 'notice') {
        assert.ok(noticeRes, 'notice_dialog expected non-null')
        assert.equal(noticeRes.title, exp.notice.title, 'notice title mismatch')
        assert.deepEqual(noticeRes.actions, exp.notice.actions, 'notice actions mismatch')
        assert.equal(!!noticeRes.clipped, !!exp.notice.clipped, 'notice clipped mismatch')
      } else {
        assert.equal(noticeRes, null, `notice_dialog expected null for kind=${exp.kind}, got ${JSON.stringify(noticeRes)}`)
      }
    } catch (e) {
      failures.push(`[notice_dialog] ${id}: ${e.message}`)
    }
  }
}

if (dumpJson) {
  if (failures.length) {
    console.error(`screen fixtures frontend failures (${failures.length}):`)
    for (const f of failures) console.error(' -', f)
    process.exitCode = 1
  }
  await new Promise((resolveDone) => process.stdout.write(JSON.stringify(dump), resolveDone))
  process.exit(process.exitCode ?? 0)
}

if (failures.length) {
  console.error(`screen fixtures (${jsonFiles.length} total): ${failures.length} failure(s):`)
  for (const f of failures) console.error(' -', f)
  process.exit(1)
}
console.log(`screen fixtures (${jsonFiles.length} total, ask_screen + menu_ts + notice_dialog): all passed`)
