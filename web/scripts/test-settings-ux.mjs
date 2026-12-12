import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function readRel(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function loadTs(relPath, extraImports = {}) {
  let src = readRel(relPath)
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Stub minimal browser globals for Node test execution.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)
const presetsUrl = loadTs('../src/pages/settingsPresets.ts', { '../i18n': i18nUrl })
const webhookUrl = loadTs('../src/pages/webhookSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './settingsPresets': presetsUrl,
})
const webhook = await import(webhookUrl)
const speechUrl = loadTs('../src/pages/speechSettingsLogic.ts', { '../i18n': i18nUrl })
const speech = await import(speechUrl)
const translateUrl = loadTs('../src/pages/translateSettingsLogic.ts', { '../i18n': i18nUrl })
const translate = await import(translateUrl)
const llmUrl = loadTs('../src/lib/llmProviders.ts')
const llm = await import(llmUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const adminLogicUrl = loadTs('../src/pages/adminSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './pageText': pageTextUrl,
})
const adminLogic = await import(adminLogicUrl)

const settingsSrc = readRel('../src/pages/Settings.tsx')
const customKeysSrc = readRel('../src/pages/CustomKeys.tsx')
const llmDialogSrc = readRel('../src/components/LlmConnectionDialog.tsx')
const appCss = readRel('../src/styles/app.css')

// 006: Webhook channel delete requires confirmation, danger style, separated actions, and clear secret timing wording.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('push.webhookClear'), '删除此渠道')
  assert.ok(i18n.t('push.webhookDeleteBody').includes('地址和密钥'))
  assert.ok(i18n.t('push.webhookClearSecret').includes('保存时'))
  i18n.setLang('en')
  assert.equal(i18n.t('push.webhookClear'), 'Delete channel')
  assert.ok(i18n.t('push.webhookClearSecret').toLowerCase().includes('on save'))

  assert.ok(settingsSrc.includes('className="webhook-saved-foot"'), '006: saved card separates test and delete actions')
  assert.ok(settingsSrc.includes('className="btn btn-danger" disabled={busy} onClick={() => setDeleteAsk(true)}'), '006: delete channel uses danger button and opens confirmation')
  assert.ok(settingsSrc.includes("title={t('push.webhookDeleteTitle')}"), '006: webhook delete renders Confirm dialog')
}

// 010: Unpin all requires confirmation showing count and offers Undo toast.
{
  i18n.setLang('zh-CN')
  assert.ok(i18n.t('settings.unpinAllTitle', { n: 5 }).includes('5'))
  assert.ok(i18n.t('settings.unpinAllBody', { n: 5 }).includes('5'))
  i18n.setLang('en')
  assert.ok(i18n.t('settings.unpinAllTitle', { n: 5 }).includes('5'))

  assert.ok(settingsSrc.includes("setUnpinAsk(true)"), '010: unpin all triggers confirmation')
  assert.ok(settingsSrc.includes("title={t('settings.unpinAllTitle', { n: pinnedCount })}"), '010: unpin all confirm states count')
  assert.ok(settingsSrc.includes("label: t('common.undo')"), '010: unpin all offers undo toast')
}

// 011: Clear personal speech connection requires confirmation and reports resulting active source.
{
  const orgCfg = {
    source: '',
    active_source: 'org',
    active_model: 'paraformer-v2',
    active_provider_id: 'bailian',
    active_provider_label: '百炼',
    base_url: '',
    model: '',
    has_key: false,
    language: 'auto',
    terms: '',
    max_seconds: 60,
    daily_quota_seconds: 3600,
    used_today_seconds: 0,
    org_speech: { configured: true, provider_id: 'bailian', provider_label: '百炼', model: 'paraformer-v2', allow_user: true },
  }
  const noneCfg = { ...orgCfg, active_source: 'none', active_model: '', org_speech: { ...orgCfg.org_speech, configured: false } }

  i18n.setLang('zh-CN')
  assert.ok(speech.formatClearPersonalSpeechResult(orgCfg).includes('组织连接'))
  assert.ok(speech.formatClearPersonalSpeechResult(noneCfg).includes('未配置'))
  i18n.setLang('en')
  assert.ok(speech.formatClearPersonalSpeechResult(orgCfg).toLowerCase().includes('organization connection'))
  assert.ok(speech.formatClearPersonalSpeechResult(noneCfg).toLowerCase().includes('not configured'))

  assert.ok(settingsSrc.includes("title={t('settings.speech.clearTitle')}"), '011: speech clear renders Confirm dialog')
  assert.ok(settingsSrc.includes('toast(formatClearPersonalSpeechResult(saved))'), '011: speech clear shows resulting source toast instead of Saved')
}

// 013: Unsaved inputs preserved across webhook channel switch, speech connection updates, and guarded on navigation.
{
  // 13a. Webhook per-channel draft preservation.
  const initForm = webhook.createInitialWebhookForm(null)
  const editedBark = { ...initForm, channel: 'bark', url: 'https://api.day.app/my-draft-key' }
  const toSlack = webhook.switchWebhookChannelDraft(editedBark, 'slack', {}, null)
  assert.equal(toSlack.form.channel, 'slack')
  assert.equal(toSlack.form.url, '')
  const editedSlack = { ...toSlack.form, url: 'https://hooks.slack.com/services/T1/B1/tok' }
  const backToBark = webhook.switchWebhookChannelDraft(editedSlack, 'bark', toSlack.drafts, null)
  assert.equal(backToBark.form.channel, 'bark')
  assert.equal(backToBark.form.url, 'https://api.day.app/my-draft-key', '013: Bark draft restored after switching channels')
  const backToSlack = webhook.switchWebhookChannelDraft(backToBark.form, 'slack', backToBark.drafts, null)
  assert.equal(backToSlack.form.url, 'https://hooks.slack.com/services/T1/B1/tok', '013: Slack draft restored too')

  // 13b. Speech connection updates never clobber unsaved glossary terms.
  const merged = speech.mergeSpeechConnectionUpdate(
    { terms: 'Corral, herdr, tmux', termsErr: '', language: 'zh' },
    {
      source: 'org',
      active_source: 'org',
      active_model: 'whisper-1',
      active_provider_id: 'openai',
      active_provider_label: 'OpenAI',
      base_url: '',
      model: '',
      has_key: false,
      language: 'auto',
      terms: 'old-server-terms',
      max_seconds: 60,
      daily_quota_seconds: 3600,
      used_today_seconds: 0,
      org_speech: { configured: true, provider_id: 'openai', provider_label: 'OpenAI', model: 'whisper-1', allow_user: true },
    },
  )
  assert.equal(merged.terms, 'Corral, herdr, tmux', '013: unsaved speech terms survive connection update')
  assert.equal(merged.language, 'zh', '013: speech language survives connection update')
  assert.equal(merged.draftSource, 'org')

  // 13c. Category/modal/mobile navigation guards unsaved profile/speech/webhook/translate edits.
  assert.ok(settingsSrc.includes('const hasDirty = profileDirty || translateDirty || speechDirty || webhookDirty'), '013: tracks all dirty forms')
  assert.ok(settingsSrc.includes('const guardNavigation ='), '013: workbench guards navigation on unsaved changes')
  assert.ok(settingsSrc.includes('const guardMobileNav ='), '013: mobile settings page guards navigation on unsaved changes')
  assert.ok(settingsSrc.includes('useEffect(() => () => onDirty(false), [onDirty])'), '013: ProfileSetting clears dirty flag on unmount')
}

// 022: Hide details in notifications copy (zh & en) is accurate and concise.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('push.notifyTitleOnly'), '推送里隐藏具体内容')
  assert.ok(i18n.t('push.notifyTitleOnlyHint').includes('对话名'))
  assert.ok(i18n.t('push.notifyTitleOnlyHint').includes('Claude Code'))
  i18n.setLang('en')
  assert.equal(i18n.t('push.notifyTitleOnly'), 'Hide details in notifications')
  assert.ok(i18n.t('push.notifyTitleOnlyHint').includes('Claude Code'))
}

// 036: Browser denied notification permission wording clarifies site settings and scope without colliding with admin System Settings.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('push.denied').includes('系统设置'), false, '036: zh denied message does not say 系统设置')
  assert.ok(i18n.t('push.denied').includes('网站设置'))
  assert.ok(i18n.t('push.deniedScopeWithWebhook').includes('推送渠道'))
  i18n.setLang('en')
  assert.equal(i18n.t('push.denied').toLowerCase().includes('system settings'), false, '036: en denied message does not say system settings')
  assert.ok(i18n.t('push.denied').toLowerCase().includes('site settings'))
  assert.ok(settingsSrc.includes("push.info?.webhook_configured ? 'push.deniedScopeWithWebhook' : 'push.deniedScopeNoWebhook'"))
}

// 037: Sound controls unified in Sounds section; push event hints remove contradictory sound wording.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('settings.chime'), '声音')
  assert.equal(i18n.t('settings.chimeWhen'), '页面打开时的提示音')
  assert.equal(i18n.t('push.notifyNeedsHint').includes('出声'), false, '037: notifyNeedsHint does not claim sound')
  assert.equal(i18n.t('push.notifyFailedHint').includes('出声'), false, '037: notifyFailedHint does not claim sound')
  i18n.setLang('en')
  assert.equal(i18n.t('push.notifyNeedsHint').toLowerCase().includes('sound'), false)
  assert.equal(i18n.t('push.notifyFailedHint').toLowerCase().includes('sound'), false)

  assert.ok(settingsSrc.includes('itemId="notifyDoneSound"'), '037: notifyDoneSound is a first-class item in Sounds group')
  assert.ok(settingsSrc.includes('disabled={!prefs.notifyDone}'), '037: notifyDoneSound disables cleanly when notifyDone is off')
}

// 052: Targeted test notifications report actual per-channel delivery outcomes.
{
  i18n.setLang('zh-CN')
  assert.deepEqual(
    webhook.formatPushTestOutcome({ ok: true, target: 'webpush', results: [{ channel: 'webpush', status: 'sent' }] }, 'webpush'),
    { text: '已交给推送服务，请看这台设备是否收到。', error: false },
  )
  assert.deepEqual(
    webhook.formatPushTestOutcome({ ok: true, target: 'webhook', results: [{ channel: 'dingtalk', status: 'sent' }] }, 'webhook'),
    { text: '已交给钉钉群机器人，请看目标端是否收到。', error: false },
  )
  const failRes = webhook.formatPushTestOutcome(
    { ok: true, target: 'webhook', results: [{ channel: 'feishu', status: 'failed', reason: 'timeout' }] },
    'webhook',
  )
  assert.equal(failRes.error, true)
  assert.ok(failRes.text.includes('飞书群机器人') && failRes.text.includes('请求超时'))

  const partialRes = webhook.formatPushTestOutcome(
    {
      ok: true,
      target: 'all',
      results: [
        { channel: 'webpush', status: 'sent' },
        { channel: 'bark', status: 'failed', reason: 'HTTP 400' },
      ],
    },
    'all',
  )
  assert.equal(partialRes.error, true)
  assert.ok(partialRes.text.includes('1') && partialRes.text.includes('Bark'))

  const emptyRes = webhook.formatPushTestOutcome({ ok: true, target: 'all', results: [] }, 'all')
  assert.equal(emptyRes.error, true)

  assert.ok(settingsSrc.includes("api<PushTestResponse>('POST', '/api/push/test', { target: 'webhook' })"), '052: webhook card targets webhook')
  assert.ok(settingsSrc.includes("target: 'webpush'"), '052: device test targets webpush')
  assert.ok(settingsSrc.includes("api<PushTestResponse>('POST', '/api/push/test', { target: 'all' })"), '052: deliveries tests all')
}

// 053 & 099: Real prefs.ts runtime test — rejected auto-save rolls back + reports error; lang syncs to server.
{
  const rawPrefsSrc = readRel('../src/prefs.ts')
  const withoutImports = rawPrefsSrc
    .replace(/^import .* from 'react'\r?\n/m, 'const { useSyncExternalStore } = globalThis.__uxPrefsDeps;\n')
    .replace(/^import .* from '\.\/api'\r?\n/m, 'const { api, authGen, unauthorized } = globalThis.__uxPrefsDeps;\n')
    .replace(/^import .* from '\.\/leaveGuard'\r?\n/m, 'const { reloadPage } = globalThis.__uxPrefsDeps;\n')
    .replace(/^import .* from '\.\/terminal\/themes'\r?\n/m, 'const { resolveScheme } = globalThis.__uxPrefsDeps;\n')
    .replace(/^import .* from '\.\/terminal\/macro'\r?\n/m, 'const { controlChars } = globalThis.__uxPrefsDeps;\n')
    .replace(/^import .* from '\.\/terminal\/layout'\r?\n/m, 'const { sanitizeLayout } = globalThis.__uxPrefsDeps;\n')
  const { outputText } = ts.transpileModule(withoutImports, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })

  const store = new Map()
  const fetchCalls = []
  let nextFetchRes = { ok: false, status: 422, json: async () => ({ error: { code: 'invalid_value', message: 'fontSize out of range' } }) }
  const apiCalls = []

  globalThis.__uxPrefsDeps = {
    useSyncExternalStore: () => null,
    api: async (method, path, body) => {
      apiCalls.push({ method, path, body })
      if (method === 'GET' && path === '/api/me/settings') {
        return { fontSize: 14, lang: 'en' }
      }
      return { ok: true }
    },
    authGen: () => 1,
    unauthorized: () => {},
    reloadPage: () => {},
    resolveScheme: () => ({ dark: true }),
    controlChars: /[\x00-\x1f\x7f]/,
    sanitizeLayout: () => null,
  }
  const origWindow = globalThis.window
  const origDoc = globalThis.document
  const origStorage = globalThis.localStorage
  const origFetch = globalThis.fetch
  try {
    globalThis.localStorage = {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    }
    globalThis.document = {
      documentElement: {
        classList: { add() {}, remove() {} },
        setAttribute() {},
        removeAttribute() {},
        style: { setProperty() {} },
      },
      querySelectorAll: () => [],
      addEventListener() {},
      visibilityState: 'visible',
    }
    globalThis.window = {
      matchMedia: () => ({ matches: false, addEventListener() {} }),
      addEventListener() {},
      setTimeout: globalThis.setTimeout.bind(globalThis),
      clearTimeout: globalThis.clearTimeout.bind(globalThis),
    }
    globalThis.fetch = async (url, init) => {
      fetchCalls.push({ url, body: JSON.parse(init.body) })
      return nextFetchRes
    }

    const prefsMod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
    await prefsMod.syncPrefsFromServer(42, 'zh-CN')

    // 099: syncPrefsFromServer detects server lang ('en') !== currentLang ('zh-CN') and syncs 'zh-CN'.
    assert.ok(
      apiCalls.some((c) => c.method === 'PATCH' && c.path === '/api/me/settings' && c.body?.set?.lang === 'zh-CN'),
      '099: syncPrefsFromServer syncs active UI lang to server when different',
    )
    await prefsMod.syncUserLang('en')
    assert.ok(
      apiCalls.some((c) => c.method === 'PATCH' && c.path === '/api/me/settings' && c.body?.set?.lang === 'en'),
      '099: syncUserLang persists explicit language switch to server',
    )

    // 053: Rejected PATCH (422) rolls back state + localStorage and invokes error handler.
    const errors = []
    prefsMod.setPrefsErrorHandler((e) => errors.push(e))
    assert.equal(prefsMod.getPrefs().fontSize, 14)
    await prefsMod.setPrefsNow({ fontSize: 20 })
    assert.equal(prefsMod.getPrefs().fontSize, 14, '053: rejected fontSize rolled back to 14')
    assert.equal(errors.length, 1, '053: error handler notified once')
    assert.equal(errors[0].status, 422)
    assert.equal(errors[0].code, 'invalid_value')
    assert.deepEqual(errors[0].keys, ['fontSize'])
    const cached = JSON.parse(store.get('corral.prefs.42'))
    assert.equal(cached.fontSize, 14, '053: localStorage cache rolled back to 14')

    // Also verify 400 and 403 rollback cleanly.
    for (const st of [400, 403, 409]) {
      nextFetchRes = { ok: false, status: st, json: async () => ({ error: { code: 'rejected', message: `status ${st}` } }) }
      errors.length = 0
      await prefsMod.setPrefsNow({ keybar: false })
      assert.equal(prefsMod.getPrefs().keybar, true, `053: HTTP ${st} rolls back keybar to true`)
      assert.equal(errors.length, 1)
      assert.equal(errors[0].status, st)
    }
  } finally {
    globalThis.window = origWindow
    globalThis.document = origDoc
    globalThis.localStorage = origStorage
    globalThis.fetch = origFetch
    delete globalThis.__uxPrefsDeps
  }
}

// 054: LlmConnectionDialog stale test response guard.
{
  const baseReq = { baseUrl: 'https://api.deepseek.com/v1', model: 'deepseek-chat', apiKey: 'sk-1', clearKey: false }
  assert.equal(
    llm.isTestConnectionResponseCurrent({ reqSeq: 2, latestSeq: 2, req: baseReq, current: { ...baseReq, baseUrl: 'https://api.deepseek.com/v1/' } }),
    true,
    '054: matching seq and normalized params pass',
  )
  assert.equal(
    llm.isTestConnectionResponseCurrent({ reqSeq: 1, latestSeq: 2, req: baseReq, current: baseReq }),
    false,
    '054: stale request sequence rejected',
  )
  assert.equal(
    llm.isTestConnectionResponseCurrent({ reqSeq: 2, latestSeq: 2, req: baseReq, current: { ...baseReq, model: 'gpt-4o-mini' } }),
    false,
    '054: edited model invalidates test result',
  )
  assert.equal(
    llm.isTestConnectionResponseCurrent({ reqSeq: 2, latestSeq: 2, req: baseReq, current: { ...baseReq, apiKey: 'sk-2' } }),
    false,
    '054: edited API key invalidates test result',
  )
  assert.equal(
    llm.isTestConnectionResponseCurrent({ reqSeq: 2, latestSeq: 2, req: baseReq, current: { ...baseReq, clearKey: true } }),
    false,
    '054: toggling clearKey invalidates test result',
  )
  assert.ok(llmDialogSrc.includes('isTestConnectionResponseCurrent'), '054: LlmConnectionDialog guards handleTest with isTestConnectionResponseCurrent')
  assert.ok(llmDialogSrc.includes('invalidateTest()'), '054: LlmConnectionDialog invalidates in-flight tests on edit')
}

// 055: Blocked channels disabled for save, no CORRAL_WEBHOOK_PREFIXES leaked to users, admin prefix editor validation.
{
  i18n.setLang('zh-CN')
  assert.equal(i18n.t('push.webhookNotAllowedWithPrefix', { prefix: 'https://api.day.app/' }).includes('CORRAL_WEBHOOK_PREFIXES'), false)
  assert.equal(i18n.t('push.webhookPrefixNeededHint', { prefix: 'https://api.day.app/' }).includes('CORRAL_WEBHOOK_PREFIXES'), false)
  i18n.setLang('en')
  assert.equal(i18n.t('push.webhookNotAllowedWithPrefix', { prefix: 'https://api.day.app/' }).includes('CORRAL_WEBHOOK_PREFIXES'), false)
  assert.equal(i18n.t('push.webhookPrefixNeededHint', { prefix: 'https://api.day.app/' }).includes('CORRAL_WEBHOOK_PREFIXES'), false)

  assert.equal(webhook.isWebhookChannelOfficialBlocked('bark', true, ['https://oapi.dingtalk.com'], { bark: false, dingtalk: true }), true)
  assert.equal(webhook.isWebhookChannelOfficialBlocked('dingtalk', true, ['https://oapi.dingtalk.com'], { bark: false, dingtalk: true }), false)
  assert.equal(webhook.isWebhookChannelOfficialBlocked('generic', true, ['https://oapi.dingtalk.com'], { generic: true }), false)

  // Admin webhook_prefixes draft validation & quick-add helper.
  const validList = adminLogic.validateWebhookPrefixesDraft('https://api.day.app\nhttps://oapi.dingtalk.com/robot/send\nhttps://api.day.app/')
  assert.equal(validList.ok, true)
  assert.equal(validList.value, 'https://api.day.app/\nhttps://oapi.dingtalk.com/robot/send/')
  assert.equal(adminLogic.validateWebhookPrefixesDraft('').ok, true)
  assert.equal(adminLogic.validateWebhookPrefixesDraft('ftp://evil.example/').ok, false)
  assert.equal(adminLogic.validateWebhookPrefixesDraft('https://api.day.app/?key=1').ok, false)
  assert.equal(adminLogic.validateWebhookPrefixesDraft('https://api.day.app/../secret').ok, false)
  const appended = adminLogic.appendWebhookPrefix('https://api.day.app/', 'https://oapi.dingtalk.com/robot/send/')
  assert.equal(appended, 'https://api.day.app/\nhttps://oapi.dingtalk.com/robot/send/')
  assert.equal(adminLogic.appendWebhookPrefix(appended, 'https://api.day.app/'), appended, '055: quick-add deduplicates')
}

// 056: Settings search consistency; Sign out and Version are searchable and present.
{
  i18n.setLang('zh-CN')
  const signOutZh = settingsNav.filterSettingsNav({ query: '退出', isAdmin: false, hasRecordings: false })
  assert.ok(signOutZh.items.some((it) => it.id === 'signOut' && it.cat === 'account'), '056: 退出 matches signOut item')
  assert.ok(signOutZh.cats.some((c) => c.id === 'account'))
  const versionZh = settingsNav.filterSettingsNav({ query: '版本', isAdmin: false, hasRecordings: false })
  assert.ok(versionZh.items.some((it) => it.id === 'version' && it.cat === 'general' && it.sub === 'about'), '056: 版本 matches version item in about')

  i18n.setLang('en')
  const signOutEn = settingsNav.filterSettingsNav({ query: 'sign out', isAdmin: false, hasRecordings: false })
  assert.ok(signOutEn.items.some((it) => it.id === 'signOut' && it.cat === 'account'))
  const versionEn = settingsNav.filterSettingsNav({ query: 'version', isAdmin: false, hasRecordings: false })
  assert.ok(versionEn.items.some((it) => it.id === 'version' && it.cat === 'general' && it.sub === 'about'))

  // Every matched category in sidebar must have either a matching item or appear in unmatchedCats (never empty right pane).
  for (const q of ['退出', '版本', '账户', '通知', '触控', 'subscriptions', 'appearance']) {
    const res = settingsNav.filterSettingsNav({ query: q, isAdmin: true, hasRecordings: true })
    if (res.cats.length > 0) {
      assert.ok(res.items.length > 0 || res.unmatchedCats.length > 0, `056: query "${q}" never contradicts sidebar`)
    }
  }
  assert.ok(settingsSrc.includes('itemId="signOut"'), '056: Sign out rendered as a setting item in all layouts')
  assert.ok(settingsSrc.includes('itemId="version"'), '056: Version rendered in About subpage')
  assert.ok(settingsSrc.includes('CopyButton text={versionText}'), '056: About version has CopyButton')
}

// 015: Custom key single-item deletion requires confirmation with key name and offers Undo toast.
{
  assert.ok(customKeysSrc.includes("title={t('keybar.deleteConfirmTitle', { label: keyName(deleting.key) })}"), '015: custom key delete opens Confirm with key name')
  assert.ok(customKeysSrc.includes("label: t('common.undo')"), '015: key delete/hide offers Undo toast')
}

// 066: Auto-translate thinking switch cannot be enabled when no usable connection exists.
{
  const baseCfg = {
    enabled: false,
    mode: 'translate',
    target_lang: 'zh-CN',
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-chat',
    has_key: false,
    active_source: 'user',
    org_aux: { configured: false, allow_user: true, model: '' },
  }
  assert.equal(translate.hasUsableTranslateConnection(baseCfg, 'user'), false, '066: remote personal conn without key is not usable')
  assert.equal(translate.hasUsableTranslateConnection({ ...baseCfg, has_key: true }, 'user'), true, '066: remote personal conn with key is usable')
  assert.equal(translate.hasUsableTranslateConnection({ ...baseCfg, base_url: 'http://localhost:11434/v1', has_key: false }, 'user'), true, '066: local personal conn without key is usable')
  assert.equal(translate.hasUsableTranslateConnection({ ...baseCfg, org_aux: { configured: true, allow_user: true, model: 'qwen' } }, 'org'), true, '066: configured org conn is usable')
  assert.equal(translate.hasUsableTranslateConnection({ ...baseCfg, org_aux: { configured: false, allow_user: false, model: '' } }, 'org'), false, '066: locked unconfigured org conn is not usable')
  assert.ok(settingsSrc.includes('disabled={!usableConnection && !enabled}'), '066: translate switch disabled when no usable connection')
}

// 077: Settings modal fixed height and single close button (no duplicate Back to app).
{
  assert.ok(/\.dialog\.settings-modal\s*\{[^}]*height:\s*min\(680px/.test(appCss), '077: settings modal has fixed height to avoid vertical jumping')
  assert.equal(settingsSrc.includes('settings.backToApp'), false, '077: duplicate Back to app button removed from modal sidebar')
}

// 078: Ctrl/Cmd+F only intercepted inside focused modal on first press; second press falls through to browser find.
{
  assert.equal(
    settingsNav.shouldInterceptSettingsSearchShortcut({ modal: false, key: 'f', metaKey: true, ctrlKey: false, focusInModal: true, focusInSearch: false }),
    false,
    '078: never intercept Ctrl/Cmd+F in full-page settings mode',
  )
  assert.equal(
    settingsNav.shouldInterceptSettingsSearchShortcut({ modal: true, key: 'f', metaKey: true, ctrlKey: false, focusInModal: false, focusInSearch: false }),
    false,
    '078: do not intercept when focus is outside modal',
  )
  assert.equal(
    settingsNav.shouldInterceptSettingsSearchShortcut({ modal: true, key: 'f', metaKey: true, ctrlKey: false, focusInModal: true, focusInSearch: false }),
    true,
    '078: intercept first Cmd+F inside focused modal',
  )
  assert.equal(
    settingsNav.shouldInterceptSettingsSearchShortcut({ modal: true, key: 'f', metaKey: false, ctrlKey: true, focusInModal: true, focusInSearch: true }),
    false,
    '078: second Ctrl+F when search input already focused passes through to browser find',
  )
  assert.equal(
    settingsNav.shouldInterceptSettingsSearchShortcut({ modal: true, key: 'f', metaKey: true, ctrlKey: false, shiftKey: true, focusInModal: true, focusInSearch: false }),
    false,
    '078: ignore Cmd+Shift+F',
  )
  assert.ok(settingsSrc.includes("t('settings.general.scSettingsSearch')"), '078: shortcuts subpage lists Ctrl/Cmd+F')
}

// 079: Touch & Key Bar home uses SettingNavRow -> /settings/touch/keybar subpage; add built-in uses Menu instead of select.
{
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/touch/keybar'), { cat: 'touch', sub: 'keybar' })
  assert.equal(settingsNav.buildSettingsPath('touch', 'keybar'), '/settings/touch/keybar')
  const customKeysItem = settingsNav.SETTINGS_ITEMS.find((it) => it.id === 'customKeys')
  assert.equal(customKeysItem?.sub, 'keybar', '079: customKeys item routes to touch/keybar subpage')
  assert.ok(settingsSrc.includes("onOpenSub('keybar')"), '079: touch home opens keybar subpage via SettingNavRow')
  assert.equal(customKeysSrc.includes('<select className="input" aria-label={t(\'keybar.addBuiltin\')}'), false, '079: add built-in key no longer uses select-as-button')
  assert.ok(customKeysSrc.includes("label={t('keybar.addBuiltin')}"), '079: add built-in key uses Menu component')
}

// 080: Webhook form dirty detection, correct section ordering, no duplicate channel description.
{
  const savedDT = {
    enabled: true,
    webhook_origins: ['https://oapi.dingtalk.com'],
    configured: true,
    channel: 'dingtalk',
    masked_url: 'https://oapi.dingtalk.com/••••',
    server_url: '',
    chat_id: '',
    has_url: true,
    has_topic: false,
    has_secret: true,
    legacy: false,
    version: 1,
  }
  const cleanForm = webhook.createInitialWebhookForm(savedDT)
  assert.equal(webhook.isWebhookFormDirty(cleanForm, savedDT), false, '080: untouched saved webhook form is not dirty')
  assert.equal(webhook.isWebhookFormDirty({ ...cleanForm, url: 'https://oapi.dingtalk.com/robot/send?access_token=new' }, savedDT), true)
  assert.equal(webhook.isWebhookFormDirty({ ...cleanForm, clearSecret: true }, savedDT), true)
  assert.equal(webhook.isWebhookFormDirty(webhook.createInitialWebhookForm(null), null), false, '080: blank unsaved form is not dirty')

  // Verify Saved card comes before Channel selector, which comes before Address form, and allowed origins sit inside Address form.
  const idxSaved = settingsSrc.indexOf("t('push.webhookSavedCardTitle')")
  const idxChannel = settingsSrc.indexOf("t('push.webhookChannelTitle')")
  const idxAddr = settingsSrc.indexOf("t('push.webhookAddrTitle')")
  const idxOrigins = settingsSrc.indexOf("className=\"setting setting-stack webhook-origins-inline\"")
  assert.ok(idxSaved > 0 && idxSaved < idxChannel && idxChannel < idxAddr && idxAddr < idxOrigins, '080: WebhookSubpage section order is Saved -> Channel -> Address -> Inline Origins')
  const descMatches = settingsSrc.match(/t\(ch\.descKey\)|t\(channelMeta\.descKey\)/g) ?? []
  assert.equal(descMatches.length, 1, '080: channel description appears only once in WebhookSubpage')
}

console.log('settings-ux (19 items): all tests passed')
