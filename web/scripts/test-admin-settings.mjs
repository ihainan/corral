import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Stub localStorage / window for i18n.ts in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl })
const pageText = await import(pageTextUrl)
const logicUrl = loadTs('../src/pages/adminSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './pageText': pageTextUrl,
})
const logic = await import(logicUrl)
const linkPolicyUrl = loadTs('../src/linkPolicy.ts')
const linkPolicy = await import(linkPolicyUrl)

const ALL_KEYS = [
  'aux_llm_base_url',
  'aux_llm_model',
  'aux_llm_api_key',
  'aux_llm_allow_user',
  'aux_llm_thought_default_enabled',
  'aux_llm_thought_default_mode',
  'aux_llm_thought_default_lang',
  'recording',
  'recording_days',
  'recording_max_mb',
  'upload_max_mb',
  'max_sessions_per_user',
  'ssh_max_sessions',
  'detach_timeout',
  'login_idle_timeout',
  'login_max_age',
  'default_language',
  'code_server',
  'corrald_enabled',
]

// 1. Both zh-CN and en translations exist; Chinese copy has no exclamation marks.
{
  const requiredKeys = [
    'nav.systemSettings',
    'audit.kind.settings',
    'auditAction.settings.update',
    'auditAction.settings.reset',
    'auditKey.key',
    'auditKey.old',
    'auditKey.new',
    'error.env_override',
    'error.restart_required',
    'error.invalid_value',
    'error.invalid_setting',
    'admin.sysSettings.title',
    'admin.sysSettings.hotReloadNote',
    'admin.sysSettings.resetDefault',
    'admin.sysSettings.resetDone',
    'admin.sysSettings.source.default',
    'admin.sysSettings.source.env',
    'admin.sysSettings.source.db',
    'admin.sysSettings.lockedByEnv',
    'admin.sysSettings.lockedRestart',
    'admin.sysSettings.status.title',
    'admin.sysSettings.status.version',
    'admin.sysSettings.status.uptime',
    'admin.sysSettings.status.dataDir',
    'admin.sysSettings.status.recordingsDir',
    'admin.sysSettings.status.diskUpdatedAt',
    'admin.sysSettings.status.diskCalculating',
    'admin.sysSettings.status.onlineSessions',
    'admin.sysSettings.status.corrald',
    ...ALL_KEYS.flatMap((k) => [`admin.sysSettings.item.${k}.label`, `admin.sysSettings.item.${k}.desc`]),
  ]

  i18n.setLang('zh-CN')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing zh-CN key ${k}`)
    const val = i18n.t(k)
    assert.ok(!val.includes('!') && !val.includes('！'), `zh-CN key ${k} must not contain exclamation marks: ${val}`)
  }
  assert.equal(i18n.t('nav.systemSettings'), '系统设置')
  assert.equal(pageText.auditAction('settings.update'), '修改系统设置')
  assert.equal(pageText.auditAction('settings.reset'), '恢复默认设置')
  const zhAudit = pageText.auditDetail({ key: 'upload_max_mb', old: 100, new: 200 })
  assert.ok(zhAudit.some((l) => l.includes('设置项') && l.includes('upload_max_mb')))
  assert.ok(zhAudit.some((l) => l.includes('旧值') && l.includes('100')))
  assert.ok(zhAudit.some((l) => l.includes('新值') && l.includes('200')))

  i18n.setLang('en')
  for (const k of requiredKeys) {
    assert.ok(i18n.hasKey(k), `missing en key ${k}`)
    const val = i18n.t(k)
    assert.ok(!val.includes('!'), `en key ${k} must not contain exclamation marks: ${val}`)
  }
  assert.equal(i18n.t('nav.systemSettings'), 'System settings')
  assert.equal(pageText.auditAction('settings.update'), 'Updated system setting')
  assert.equal(pageText.auditAction('settings.reset'), 'Reset system setting')
}

// 2. Locked items: controls disabled, cannot reset, skipped from submit payload.
{
  i18n.setLang('zh-CN')
  const envLocked = {
    key: 'upload_max_mb',
    env: 'CORRAL_UPLOAD_MAX_MB',
    group: 'files',
    type: 'int',
    unit: 'mb',
    value: 50,
    default_value: 100,
    min: 1,
    max: 10240,
    source: 'env',
    locked: true,
    lock_reason: 'env',
  }
  const restartLocked = {
    key: 'code_server',
    env: 'CORRAL_CODE_SERVER',
    group: 'features',
    type: 'bool',
    value: false,
    default_value: false,
    source: 'default',
    locked: true,
    lock_reason: 'restart_required',
  }
  const editableDB = {
    key: 'recording_days',
    env: 'CORRAL_RECORDING_DAYS',
    group: 'recording',
    type: 'int',
    unit: 'days',
    value: 60,
    default_value: 30,
    min: 1,
    max: 3650,
    source: 'db',
    locked: false,
  }
  const editableDefault = { ...editableDB, key: 'max_sessions_per_user', source: 'default', value: 20, default_value: 20, min: 1, max: 1000 }

  assert.equal(logic.isSettingControlDisabled(envLocked, false), true)
  assert.equal(logic.isSettingControlDisabled(restartLocked, false), true)
  assert.equal(logic.isSettingControlDisabled(editableDB, false), false)
  assert.equal(logic.isSettingControlDisabled(editableDB, true), true)

  assert.equal(logic.canResetSetting(envLocked, false), false)
  assert.equal(logic.canResetSetting(restartLocked, false), false)
  assert.equal(logic.canResetSetting(editableDefault, false), false)
  assert.equal(logic.canResetSetting(editableDB, false), true)
  assert.equal(logic.canResetSetting(editableDB, true), false)

  assert.ok(logic.settingLockText(envLocked).includes('由部署配置锁定') && !logic.settingLockText(envLocked).includes('CORRAL_UPLOAD_MAX_MB'), 'main lock copy is concise and hides raw env var name')
  assert.ok(logic.settingInfoDetails(envLocked).some((line) => line.includes('CORRAL_UPLOAD_MAX_MB')), 'env var name is placed inside InfoTip details')
  assert.ok(logic.settingInfoDetails(envLocked).some((line) => line.includes('1') && line.includes('10240')), 'range is placed inside InfoTip details')
  assert.ok(logic.settingLockText(restartLocked).includes('重启'))
  assert.ok(!logic.settingLockText(restartLocked).includes('CORRAL_FORWARD_DOMAIN'), 'restart lock main copy hides raw env var name')
  assert.ok(logic.settingInfoDetails(restartLocked).some((line) => line.includes('CORRAL_FORWARD_DOMAIN')), 'restart lock InfoTip carries env details')

  const items = [envLocked, restartLocked, editableDB]
  const draft = { upload_max_mb: '999', code_server: true, recording_days: '90' }
  const collected = logic.collectSettingsChanges(items, draft)
  assert.deepEqual(collected.errors, {})
  assert.deepEqual(collected.values, { recording_days: 90 })
  assert.deepEqual(collected.dirtyKeys, ['recording_days'])
}

// 3. Range validation for integers, durations, and enums.
{
  i18n.setLang('zh-CN')
  const uploadItem = {
    key: 'upload_max_mb',
    env: 'CORRAL_UPLOAD_MAX_MB',
    group: 'files',
    type: 'int',
    unit: 'mb',
    value: 100,
    default_value: 100,
    min: 1,
    max: 10240,
    source: 'default',
    locked: false,
  }
  assert.equal(logic.validateSettingDraft(uploadItem, '-1').ok, false)
  assert.equal(logic.validateSettingDraft(uploadItem, '0').ok, false)
  assert.equal(logic.validateSettingDraft(uploadItem, '10241').ok, false)
  assert.equal(logic.validateSettingDraft(uploadItem, '12.5').ok, false)
  assert.equal(logic.validateSettingDraft(uploadItem, 'abc').ok, false)
  assert.deepEqual(logic.validateSettingDraft(uploadItem, '1'), { ok: true, value: 1 })
  assert.deepEqual(logic.validateSettingDraft(uploadItem, '10240'), { ok: true, value: 10240 })

  const detachItem = {
    key: 'detach_timeout',
    env: 'CORRAL_DETACH_TIMEOUT',
    group: 'sessions',
    type: 'duration',
    value: 86400,
    default_value: 86400,
    min: 60,
    max: 2592000,
    source: 'default',
    locked: false,
  }
  assert.deepEqual(logic.decomposeDuration(86400), { amount: '1', unit: 'd' })
  assert.deepEqual(logic.decomposeDuration(7200), { amount: '2', unit: 'h' })
  assert.deepEqual(logic.decomposeDuration(1800), { amount: '30', unit: 'm' })
  assert.deepEqual(logic.decomposeDuration(90), { amount: '90', unit: 's' })

  assert.equal(logic.validateSettingDraft(detachItem, { amount: '0', unit: 'm' }).ok, false)
  assert.equal(logic.validateSettingDraft(detachItem, { amount: '30', unit: 's' }).ok, false)
  assert.equal(logic.validateSettingDraft(detachItem, { amount: '31', unit: 'd' }).ok, false)
  assert.deepEqual(logic.validateSettingDraft(detachItem, { amount: '12', unit: 'h' }), { ok: true, value: 43200 })

  const langItem = {
    key: 'default_language',
    env: 'CORRAL_DEFAULT_LANGUAGE',
    group: 'general',
    type: 'enum',
    options: ['', 'zh-CN', 'en'],
    value: '',
    default_value: '',
    source: 'default',
    locked: false,
  }
  assert.equal(logic.validateSettingDraft(langItem, 'ja').ok, false)
  assert.deepEqual(logic.validateSettingDraft(langItem, 'zh-CN'), { ok: true, value: 'zh-CN' })
}

// 4. Status formatting & route registration & responsive CSS checks.
{
  i18n.setLang('zh-CN')
  assert.equal(logic.formatBytes(0), '0 B')
  assert.equal(logic.formatBytes(1536), '1.5 KB')
  assert.equal(logic.formatBytes(12 * 1024 * 1024), '12 MB')
  assert.equal(logic.formatUptime(45), '45 秒')
  assert.equal(logic.formatUptime(3 * 86400 + 2 * 3600), '3 天 2 小时')

  assert.equal(linkPolicy.isAppRoutePath('/admin/settings'), true)

  const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.ok(css.includes('.admin-sys-page { min-width: 0; max-width: 100%; }'), 'prevents horizontal overflow')
  assert.ok(css.includes('.admin-sys-status-grid'), 'status grid styled')
  assert.ok(css.includes('.admin-sys-seg > button { flex: 1 1 0; min-height: 44px; min-width: 44px; }'), 'touch targets >= 44px on phone')
  assert.ok(css.includes('.admin-sys-reset { min-height: 44px; min-width: 44px;'), 'reset button >= 44px on phone')
  assert.ok(css.includes('.admin-sys-page .page-head > .btn'), 'header save button >= 44px on coarse pointer')
}

// 5. Fix 5 regression: resetting one setting preserves unsaved drafts and errors
// of all other settings.
{
  const uploadItem = {
    key: 'upload_max_mb',
    env: 'CORRAL_UPLOAD_MAX_MB',
    group: 'files',
    type: 'int',
    unit: 'mb',
    value: 100,
    default_value: 100,
    min: 1,
    max: 10240,
    source: 'default',
    locked: false,
  }
  const daysItemBefore = {
    key: 'recording_days',
    env: 'CORRAL_RECORDING_DAYS',
    group: 'recording',
    type: 'int',
    unit: 'days',
    value: 60,
    default_value: 30,
    min: 1,
    max: 3650,
    source: 'db',
    locked: false,
  }
  const daysItemAfter = { ...daysItemBefore, value: 30, source: 'default' }

  const prevDraft = { upload_max_mb: '200', recording_days: '60' }
  const nextDraft = logic.mergeResetIntoDraft(prevDraft, [uploadItem, daysItemAfter], 'recording_days')
  assert.equal(nextDraft.recording_days, '30', 'reset key updated to server default')
  assert.equal(nextDraft.upload_max_mb, '200', 'unsaved edit on other key preserved')

  const pending = logic.collectSettingsChanges([uploadItem, daysItemAfter], nextDraft)
  assert.deepEqual(pending.dirtyKeys, ['upload_max_mb'])
  assert.deepEqual(pending.values, { upload_max_mb: 200 })

  const errs = logic.clearFieldError({ upload_max_mb: 'bad', recording_days: 'old' }, 'recording_days')
  assert.deepEqual(errs, { upload_max_mb: 'bad' })
}

// 6. Fix 6 regression: changing default_language switches UI language immediately
// when the user has no personal preference, and respects personal preference when set.
{
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'en-US' }, configurable: true, writable: true })
  globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
  globalThis.document = { documentElement: { lang: 'en' } }
  const freshI18nUrl = loadTs('../src/i18n.ts')
  const freshI18n = await import(`${freshI18nUrl}#fix6`)

  assert.equal(freshI18n.getLang(), 'en')
  let notifications = 0
  const unsub = freshI18n.subscribeLang(() => {
    notifications++
  })

  // Changing default_language to zh-CN switches immediately and notifies listeners.
  assert.equal(freshI18n.applyDefaultLanguage('zh-CN'), true)
  assert.equal(freshI18n.getLang(), 'zh-CN')
  assert.equal(globalThis.document.documentElement.lang, 'zh-CN')
  assert.equal(notifications, 1)

  // Resetting default_language to "" reverts immediately to browser language (en).
  assert.equal(freshI18n.applyDefaultLanguage(''), true)
  assert.equal(freshI18n.getLang(), 'en')
  assert.equal(globalThis.document.documentElement.lang, 'en')
  assert.equal(notifications, 2)

  // Once user sets a personal preference, applyDefaultLanguage does not override it.
  freshI18n.setLang('zh-CN')
  assert.equal(freshI18n.getLang(), 'zh-CN')
  assert.equal(freshI18n.applyDefaultLanguage('en'), false)
  assert.equal(freshI18n.getLang(), 'zh-CN')
  unsub()

  // Verify app.tsx subscribes to language updates and applies default_language in patchBoot.
  const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
  assert.ok(appSrc.includes('subscribeLang'), 'app.tsx subscribes to language changes')
  assert.ok(appSrc.includes('p.default_language !== undefined') && appSrc.includes('applyDefaultLanguage(p.default_language)'), 'patchBoot applies updated default_language immediately')
}

// 7. Round-2 Fix 2 regression: status polling while disk_usage_calculating is true
// updates status only (never overwriting settings/draft) and stops when false.
{
  assert.equal(logic.DISK_POLL_INTERVAL_MS, 2000)
  assert.equal(logic.shouldPollDiskStatus(null), false)
  assert.equal(logic.shouldPollDiskStatus({ disk_usage_calculating: false }), false)
  assert.equal(logic.shouldPollDiskStatus({ disk_usage_calculating: true }), true)

  const origSettings = [
    {
      key: 'upload_max_mb',
      env: 'CORRAL_UPLOAD_MAX_MB',
      group: 'files',
      type: 'int',
      unit: 'mb',
      value: 100,
      default_value: 100,
      min: 1,
      max: 10240,
      source: 'default',
      locked: false,
    },
  ]
  const prevRes = {
    status: {
      version: '1.0.0',
      commit: 'abc',
      started_at: 1000,
      uptime_seconds: 10,
      data_dir_bytes: 0,
      recordings_dir_bytes: 0,
      disk_usage_calculating: true,
      online_sessions: 1,
      corrald_enabled: true,
      corrald_available: true,
    },
    settings: origSettings,
  }
  const doneStatus = {
    ...prevRes.status,
    data_dir_bytes: 65536,
    recordings_dir_bytes: 4096,
    disk_usage_updated_at: 1700000100,
    disk_usage_calculating: false,
  }
  const merged = logic.mergeStatusOnly(prevRes, doneStatus)
  assert.equal(merged.settings, origSettings, 'settings reference preserved untouched')
  assert.equal(merged.status.data_dir_bytes, 65536)
  assert.equal(merged.status.recordings_dir_bytes, 4096)
  assert.equal(merged.status.disk_usage_updated_at, 1700000100)
  assert.equal(logic.shouldPollDiskStatus(merged.status), false, 'polling stops once disk_usage_calculating is false')
  assert.equal(logic.mergeStatusOnly(null, doneStatus), null)

  // Verify AdminSystemSettings.tsx wires the 2s polling effect via mergeStatusOnly without touching draft.
  const pageSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  assert.ok(pageSrc.includes('shouldPollDiskStatus(data?.status)'), 'polls while disk_usage_calculating is true')
  assert.ok(pageSrc.includes('DISK_POLL_INTERVAL_MS'), 'uses 2s polling interval')
  assert.ok(pageSrc.includes('setData((prev) => mergeStatusOnly(prev, res.status))'), 'updates status only during polling')
}

// 8. Round-2 Fix 3 regression: live-check localStorage corral.lang so a personal
// language selected in another tab after module init is never overwritten by
// applyDefaultLanguage.
{
  const backing = new Map()
  globalThis.localStorage = {
    getItem: (k) => (backing.has(k) ? backing.get(k) : null),
    setItem: (k, v) => backing.set(k, String(v)),
    removeItem: (k) => backing.delete(k),
  }
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'en-US' }, configurable: true, writable: true })
  globalThis.document = { documentElement: { lang: 'en' } }

  // Tab A initializes with NO personal language in localStorage yet.
  const tabAUrl = loadTs('../src/i18n.ts')
  const tabA = await import(`${tabAUrl}#round2-fix3`)
  assert.equal(tabA.getLang(), 'en')
  assert.equal(tabA.hasPersonalLanguagePreference(), false)

  // Another tab (Tab B) picks 'en' in localStorage AFTER Tab A already loaded.
  backing.set('corral.lang', 'en')
  assert.equal(tabA.hasPersonalLanguagePreference(), true)

  // Admin changes system default_language to 'zh-CN' in Tab A -> must NOT override Tab B's personal choice.
  assert.equal(tabA.applyDefaultLanguage('zh-CN'), false)
  assert.equal(tabA.getLang(), 'en')
  assert.equal(globalThis.document.documentElement.lang, 'en')

  // If another tab picked 'zh-CN' in localStorage, applying default_language='en' must not switch to 'en'.
  backing.set('corral.lang', 'zh-CN')
  assert.equal(tabA.applyDefaultLanguage('en'), false)
  assert.equal(tabA.getLang(), 'zh-CN')
  assert.equal(globalThis.document.documentElement.lang, 'zh-CN')
}

// 9. Auxiliary model string/secret settings: formatting, validation, dirty detection, test payload, public copy.
{
  i18n.setLang('zh-CN')
  const zhUrlDesc = i18n.t('admin.sysSettings.item.aux_llm_base_url.desc')
  assert.ok(!zhUrlDesc.includes('10.0.0.10') && !zhUrlDesc.includes('内部网关'), `zh url desc must use public examples: ${zhUrlDesc}`)
  assert.ok(zhUrlDesc.includes('https://api.openai.com/v1'))
  assert.ok(i18n.hasKey('error.api_key_required'))
  assert.ok(!i18n.t('error.api_key_required').includes('!') && !i18n.t('error.api_key_required').includes('！'))
  i18n.setLang('en')
  const enUrlDesc = i18n.t('admin.sysSettings.item.aux_llm_base_url.desc')
  assert.ok(!enUrlDesc.includes('10.0.0.10') && !enUrlDesc.toLowerCase().includes('internal gateway'), `en url desc must use public examples: ${enUrlDesc}`)
  assert.ok(i18n.hasKey('error.api_key_required'))
  i18n.setLang('zh-CN')

  const auxItems = [
    {
      key: 'aux_llm_base_url',
      env: 'CORRAL_AUX_LLM_BASE_URL',
      group: 'aux_llm',
      type: 'string',
      value: 'https://api.openai.com/v1',
      default_value: '',
      source: 'db',
      locked: false,
    },
    {
      key: 'aux_llm_model',
      env: 'CORRAL_AUX_LLM_MODEL',
      group: 'aux_llm',
      type: 'string',
      value: 'gpt-4o-mini',
      default_value: '',
      source: 'env',
      locked: true,
      lock_reason: 'env',
    },
    {
      key: 'aux_llm_api_key',
      env: 'CORRAL_AUX_LLM_API_KEY',
      group: 'aux_llm',
      type: 'secret',
      value: true,
      default_value: false,
      secret_hint: '9876',
      source: 'db',
      locked: false,
    },
    {
      key: 'aux_llm_thought_default_mode',
      env: 'CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE',
      group: 'aux_llm',
      type: 'enum',
      value: 'summarize',
      default_value: 'translate',
      options: ['translate', 'summarize'],
      source: 'db',
      locked: false,
    },
    {
      key: 'aux_llm_thought_default_lang',
      env: 'CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG',
      group: 'aux_llm',
      type: 'enum',
      value: 'zh-CN',
      default_value: 'zh-CN',
      options: ['zh-CN', 'zh-TW', 'en', 'ja', 'ko', 'fr', 'de', 'es'],
      source: 'default',
      locked: false,
    },
  ]

  // Secret is never prefilled into draft and formats with hint only.
  const draft = logic.draftFromSettings(auxItems)
  assert.equal(draft.aux_llm_api_key, '')
  assert.ok(logic.formatSettingValue(auxItems[2]).includes('9876'))
  assert.equal(logic.formatSettingValue(auxItems[2], false), '未设置')
  assert.equal(logic.collectSettingsChanges(auxItems, draft).dirtyKeys.length, 0)

  // Invalid URL fails validation (non-http, embedded credentials, IPv6 zone, query, or fragment).
  const badUrl = logic.validateSettingDraft(auxItems[0], 'ftp://api.openai.com/v1')
  assert.equal(badUrl.ok, false)
  const credUrl = logic.validateSettingDraft(auxItems[0], 'https://user:pass@api.openai.com/v1')
  assert.equal(credUrl.ok, false)
  const zoneUrl = logic.validateSettingDraft(auxItems[0], 'http://[::1%25lo]:8080/v1')
  assert.equal(zoneUrl.ok, false)
  const bareQueryUrl = logic.validateSettingDraft(auxItems[0], 'https://api.openai.com/tenant-a/v1?')
  assert.equal(bareQueryUrl.ok, false)
  const queryUrl = logic.validateSettingDraft(auxItems[0], 'https://api.openai.com/tenant-a/v1?foo=bar')
  assert.equal(queryUrl.ok, false)
  const fragUrl = logic.validateSettingDraft(auxItems[0], 'https://api.openai.com/tenant-a/v1#sec')
  assert.equal(fragUrl.ok, false)
  const bareFragUrl = logic.validateSettingDraft(auxItems[0], 'https://api.openai.com/tenant-a/v1#')
  assert.equal(bareFragUrl.ok, false)

  // AdminSystemSettings marks translate config stale when aux_llm_* settings are saved or reset.
  const adminPageSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  assert.ok(adminPageSrc.includes('markTranslateConfigStale'), 'AdminSystemSettings marks translate config stale on aux_llm changes')
  // Trailing slash normalizes cleanly and does not mark dirty.
  const trailing = logic.collectSettingsChanges(auxItems, { ...draft, aux_llm_base_url: 'https://api.openai.com/v1/' })
  assert.equal(trailing.dirtyKeys.length, 0)

  // Entering a new secret marks dirty and includes it in values.
  const withSecret = logic.collectSettingsChanges(auxItems, { ...draft, aux_llm_api_key: 'sk-new-key-1234' })
  assert.deepEqual(withSecret.dirtyKeys, ['aux_llm_api_key'])
  assert.equal(withSecret.values.aux_llm_api_key, 'sk-new-key-1234')

  // Test payload omits env-locked fields (aux_llm_model) and includes editable fields.
  const testState = logic.buildAuxLLMTestState(auxItems, { ...draft, aux_llm_api_key: 'sk-draft' })
  assert.equal(testState.canTest, true)
  assert.equal(testState.payload.base_url, 'https://api.openai.com/v1')
  assert.equal(testState.payload.model, undefined)
  assert.equal(testState.payload.api_key, 'sk-draft')
  assert.equal(testState.payload.mode, 'summarize')
  assert.equal(testState.payload.target_lang, 'zh-CN')

  // Empty URL disables test button.
  const emptyTest = logic.buildAuxLLMTestState(auxItems, { ...draft, aux_llm_base_url: '' })
  assert.equal(emptyTest.canTest, false)

  // Group ordering puts aux_llm first.
  const grouped = logic.groupSettings(auxItems)
  assert.equal(grouped[0].group, 'aux_llm')
}

// 10. Auxiliary model connection dialog isolation & provider catalog tests.
{
  const providersUrl = loadTs('../src/lib/llmProviders.ts')
  const providers = await import(providersUrl)

  // Admin scope includes Ollama; user scope MUST NOT include Ollama.
  const adminList = providers.llmProvidersForScope('admin')
  const userList = providers.llmProvidersForScope('user')
  assert.ok(adminList.some((p) => p.id === 'ollama'), 'admin scope includes Ollama')
  assert.ok(!userList.some((p) => p.id === 'ollama'), 'user scope excludes Ollama')
  assert.equal(adminList.length, 11)
  assert.equal(userList.length, 10)

  // Selecting a preset supplies its canonical URL and recommended lightweight model.
  const openrouter = providers.getLlmProviderPreset('openrouter')
  assert.equal(openrouter.baseUrl, 'https://openrouter.ai/api/v1')
  assert.ok(openrouter.defaultModel.length > 0)
  assert.equal(providers.getLlmProviderPreset('custom'), undefined)

  // URL-to-preset inference handles trailing slashes, uppercase scheme/host, default ports,
  // /chat/completions suffix, and regional aliases.
  assert.equal(providers.inferLlmProviderFromUrl('https://api.openai.com/v1/', 'admin')?.id, 'openai')
  assert.equal(providers.inferLlmProviderFromUrl('HTTPS://API.OPENAI.COM:443/v1///', 'user')?.id, 'openai')
  assert.equal(providers.inferLlmProviderFromUrl('https://openrouter.ai/api/v1/chat/completions', 'user')?.id, 'openrouter')
  assert.equal(providers.inferLlmProviderFromUrl('https://generativelanguage.googleapis.com/v1beta/openai/', 'user')?.id, 'gemini')
  assert.equal(providers.inferLlmProviderFromUrl('https://api.anthropic.com/v1/', 'user')?.id, 'anthropic')
  assert.equal(providers.inferLlmProviderFromUrl('https://api.deepseek.com', 'user')?.id, 'deepseek')
  assert.equal(providers.inferLlmProviderFromUrl('https://dashscope-intl.aliyuncs.com/compatible-mode/v1/', 'user')?.id, 'bailian')
  assert.equal(providers.inferLlmProviderFromUrl('https://api.siliconflow.com/v1', 'user')?.id, 'siliconflow')
  assert.equal(providers.inferLlmProviderFromUrl('https://api.moonshot.ai/v1/', 'user')?.id, 'moonshot')
  assert.equal(providers.inferLlmProviderFromUrl('https://api.z.ai/api/paas/v4/', 'user')?.id, 'zhipu')
  assert.equal(providers.inferLlmProviderFromUrl('http://localhost:11434/v1/', 'admin')?.id, 'ollama')
  assert.equal(providers.inferLlmProviderFromUrl('http://127.0.0.1:11434/v1', 'admin')?.id, 'ollama')
  assert.equal(providers.inferLlmProviderFromUrl('http://localhost:11434/v1', 'user'), null, 'user scope treats localhost as custom')
  assert.equal(providers.inferLlmProviderFromUrl('https://gateway.corp.example/v1', 'admin'), null, 'unknown URL maps to custom')

  // Summary descriptor returns preset name or custom + hostname.
  const knownSummary = providers.describeLlmConnection({
    baseUrl: 'https://openrouter.ai/api/v1/',
    model: 'google/gemini-2.5-flash-lite',
    scope: 'admin',
    lang: 'zh-CN',
    customLabel: '自定义',
  })
  assert.equal(knownSummary.configured, true)
  assert.equal(knownSummary.providerId, 'openrouter')
  assert.equal(knownSummary.providerName, 'OpenRouter')
  assert.equal(knownSummary.host, 'openrouter.ai')

  const customSummary = providers.describeLlmConnection({
    baseUrl: 'https://llm.example.org:8443/v1',
    model: 'my-model',
    scope: 'admin',
    lang: 'zh-CN',
    customLabel: '自定义',
  })
  assert.equal(customSummary.configured, true)
  assert.equal(customSummary.providerId, 'custom')
  assert.equal(customSummary.providerName, '自定义')
  assert.equal(customSummary.host, 'llm.example.org:8443')

  // Dialog save submits ONLY the 3 aux connection keys; blank API key keeps existing key;
  // merging the response preserves all other unsaved page drafts.
  const fullItems = [
    { key: 'aux_llm_base_url', env: 'CORRAL_AUX_LLM_BASE_URL', group: 'aux_llm', type: 'string', value: 'https://api.openai.com/v1', default_value: '', source: 'db', locked: false },
    { key: 'aux_llm_model', env: 'CORRAL_AUX_LLM_MODEL', group: 'aux_llm', type: 'string', value: 'gpt-4o-mini', default_value: '', source: 'db', locked: false },
    { key: 'aux_llm_api_key', env: 'CORRAL_AUX_LLM_API_KEY', group: 'aux_llm', type: 'secret', value: true, default_value: false, secret_hint: '1234', source: 'db', locked: false },
    { key: 'aux_llm_allow_user', env: 'CORRAL_AUX_LLM_ALLOW_USER', group: 'aux_llm', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
    { key: 'upload_max_mb', env: 'CORRAL_UPLOAD_MAX_MB', group: 'files', type: 'int', unit: 'mb', value: 100, default_value: 100, min: 1, max: 10240, source: 'default', locked: false },
  ]
  const pageDraft = {
    ...logic.draftFromSettings(fullItems),
    upload_max_mb: '250', // unsaved edit on another setting!
    aux_llm_allow_user: false, // unsaved edit on another switch!
  }

  // Page save ignores the 3 aux connection keys.
  const pagePending = logic.collectPageSettingsChanges(fullItems, {
    ...pageDraft,
    aux_llm_base_url: 'https://should-not-submit.example/v1',
  })
  assert.deepEqual(Object.keys(pagePending.values).sort(), ['aux_llm_allow_user', 'upload_max_mb'])

  // Dialog save with blank API key submits ONLY changed connection keys (omits aux_llm_api_key and page drafts).
  const connSaveKeepKey = logic.buildAuxConnSavePayload(fullItems, {
    baseUrl: 'https://openrouter.ai/api/v1',
    model: 'google/gemini-2.5-flash-lite',
    apiKey: '',
  })
  assert.deepEqual(connSaveKeepKey.errors, {})
  assert.deepEqual(connSaveKeepKey.values, {
    aux_llm_base_url: 'https://openrouter.ai/api/v1',
    aux_llm_model: 'google/gemini-2.5-flash-lite',
  })
  assert.equal('aux_llm_api_key' in connSaveKeepKey.values, false, 'blank API key must keep stored key')
  assert.equal('upload_max_mb' in connSaveKeepKey.values, false, 'must not submit other unsaved settings')

  // Dialog save with new API key includes all 3 connection keys atomically.
  const connSaveWithKey = logic.buildAuxConnSavePayload(fullItems, {
    baseUrl: 'https://openrouter.ai/api/v1',
    model: 'google/gemini-2.5-flash-lite',
    apiKey: 'sk-or-new-key',
  })
  assert.deepEqual(connSaveWithKey.values, {
    aux_llm_base_url: 'https://openrouter.ai/api/v1',
    aux_llm_model: 'google/gemini-2.5-flash-lite',
    aux_llm_api_key: 'sk-or-new-key',
  })

  // Merging dialog save result into draft updates ONLY the 3 aux connection keys and preserves page edits.
  const afterServerItems = fullItems.map((it) =>
    it.key === 'aux_llm_base_url'
      ? { ...it, value: 'https://openrouter.ai/api/v1' }
      : it.key === 'aux_llm_model'
        ? { ...it, value: 'google/gemini-2.5-flash-lite' }
        : it,
  )
  const mergedDraft = logic.mergeKeysIntoDraft(pageDraft, afterServerItems, logic.AUX_CONN_KEYS)
  assert.equal(mergedDraft.aux_llm_base_url, 'https://openrouter.ai/api/v1')
  assert.equal(mergedDraft.aux_llm_model, 'google/gemini-2.5-flash-lite')
  assert.equal(mergedDraft.upload_max_mb, '250', 'unsaved upload_max_mb preserved after dialog save')
  assert.equal(mergedDraft.aux_llm_allow_user, false, 'unsaved aux_llm_allow_user preserved after dialog save')

  // Component contract checks: dialog handles test result inside dialog, cancel closes without saving,
  // and model fetch failure still allows manual typing.
  const dlgSrc = readFileSync(fileURLToPath(new URL('../src/components/LlmConnectionDialog.tsx', import.meta.url)), 'utf8')
  assert.ok(dlgSrc.includes('llm-conn-status'), 'test result rendered inside dialog')
  assert.ok(dlgSrc.includes("t('common.cancel')") && dlgSrc.includes('onClick={close}'), 'cancel closes without saving')
  assert.ok(dlgSrc.includes('llm.conn.modelsFailed') && !dlgSrc.includes('disabled={Boolean(modelsError)}'), 'model input stays editable when fetching models fails')
  const adminPageSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  assert.ok(adminPageSrc.includes('LlmConnectionDialog') && adminPageSrc.includes('scope="admin"'), 'admin page uses shared LlmConnectionDialog')
  assert.ok(!adminPageSrc.includes('admin-sys-aux-test'), 'inline page test block moved into dialog')

  // 11. Fix 1: Deferred clear-key (marked in dialog, submitted atomically with Save, zero mutation on Cancel).
  const connClearOnly = logic.buildAuxConnSavePayload(fullItems, {
    baseUrl: 'https://api.openai.com/v1',
    model: 'gpt-4o-mini',
    apiKey: '',
    clearKey: true,
  })
  assert.deepEqual(connClearOnly.errors, {})
  assert.deepEqual(connClearOnly.values, { aux_llm_api_key: '' }, 'clearKey marks aux_llm_api_key="" for atomic clear')

  const connClearAndChangeUrl = logic.buildAuxConnSavePayload(fullItems, {
    baseUrl: 'http://localhost:11434/v1',
    model: 'qwen3:8b',
    apiKey: '',
    clearKey: true,
  })
  assert.deepEqual(connClearAndChangeUrl.values, {
    aux_llm_base_url: 'http://localhost:11434/v1',
    aux_llm_model: 'qwen3:8b',
    aux_llm_api_key: '',
  }, 'clearKey submits atomically alongside changed URL and model')

  const connNewKeyOverridesClear = logic.buildAuxConnSavePayload(fullItems, {
    baseUrl: 'https://api.openai.com/v1',
    model: 'gpt-4o-mini',
    apiKey: 'sk-brand-new',
    clearKey: true,
  })
  assert.deepEqual(connNewKeyOverridesClear.values, {
    aux_llm_api_key: 'sk-brand-new',
  }, 'typing a new key overrides clearKey')

  const lockedKeyItems = fullItems.map((it) => (it.key === 'aux_llm_api_key' ? { ...it, locked: true } : it))
  const connClearLocked = logic.buildAuxConnSavePayload(lockedKeyItems, {
    baseUrl: 'https://api.openai.com/v1',
    model: 'gpt-4o-mini',
    apiKey: '',
    clearKey: true,
  })
  assert.equal('aux_llm_api_key' in connClearLocked.values, false, 'locked secret must not be cleared')

  assert.ok(!dlgSrc.includes('onClearKey'), 'dialog must not immediately invoke a server delete callback on Clear Key')
  assert.ok(dlgSrc.includes('clearKeyPending') && dlgSrc.includes("llm.conn.undoClearKey"), 'dialog supports pending clear state and undo')
  assert.ok(!adminPageSrc.includes('DELETE') || !adminPageSrc.includes('handleAuxClearKey'), 'admin dialog no longer deletes key immediately')

  // 12. Fix 3: Stale /models fetch responses are discarded on seq mismatch, abort, or URL mismatch.
  assert.equal(
    providers.isModelsFetchResponseCurrent({
      reqSeq: 2,
      latestSeq: 2,
      reqUrl: 'https://api.openai.com/v1',
      currentUrl: 'https://api.openai.com/v1/',
      aborted: false,
    }),
    true,
    'matching seq + normalized URL + non-aborted response is accepted',
  )
  assert.equal(
    providers.isModelsFetchResponseCurrent({
      reqSeq: 1,
      latestSeq: 2,
      reqUrl: 'https://api.openai.com/v1',
      currentUrl: 'https://api.openai.com/v1',
      aborted: false,
    }),
    false,
    'older sequence number is rejected even for same URL (e.g. key changed)',
  )
  assert.equal(
    providers.isModelsFetchResponseCurrent({
      reqSeq: 2,
      latestSeq: 2,
      reqUrl: 'https://api.openai.com/v1',
      currentUrl: 'https://openrouter.ai/api/v1',
      aborted: false,
    }),
    false,
    'response for previous URL is rejected after switching provider or editing URL',
  )
  assert.equal(
    providers.isModelsFetchResponseCurrent({
      reqSeq: 2,
      latestSeq: 2,
      reqUrl: 'https://api.openai.com/v1',
      currentUrl: 'https://api.openai.com/v1',
      aborted: true,
    }),
    false,
    'aborted response is rejected',
  )
  assert.ok(dlgSrc.includes('new AbortController()') && dlgSrc.includes('isModelsFetchResponseCurrent'), 'dialog aborts and guards in-flight /models fetches')
  assert.ok(dlgSrc.includes('invalidateModelsFetch()'), 'dialog invalidates in-flight /models fetches on provider/URL/key changes')
  assert.ok(adminPageSrc.includes('signal: val.signal'), 'admin /models fetch forwards AbortSignal')

  // 13. Fix 4: Live URL-to-provider reverse inference on manual URL edits inside Advanced.
  assert.equal(providers.resolveProviderForUrlInput('https://api.openai.com/v1', 'admin'), 'openai')
  assert.equal(providers.resolveProviderForUrlInput('https://api.deepseek.com/v1/', 'user'), 'deepseek')
  assert.equal(providers.resolveProviderForUrlInput('https://my-proxy.internal/v1', 'admin'), 'custom')
  assert.equal(providers.resolveProviderForUrlInput('http://localhost:11434/v1', 'admin'), 'ollama')
  assert.equal(providers.resolveProviderForUrlInput('http://localhost:11434/v1', 'user'), 'custom')
  assert.equal(providers.resolveProviderForUrlInput('', 'admin'), 'custom')
  assert.ok(dlgSrc.includes('resolveProviderForUrlInput(nextUrl, scope, presets)'), 'URL input onChange live-updates selected provider')
}

// 14. Phase 2B: 5 merged groups, new-user defaults dialog, presets + custom toggle,
//     sticky save bar + discard, security policy move, single-writer corrald, HostEdit presets, hook hints.
{
  i18n.setLang('zh-CN')

  // 14a. 6 merged groups (including speech) and unified helper-daemon terminology.
  assert.deepEqual([...logic.SETTING_GROUP_ORDER], ['aux_llm', 'speech', 'storage', 'sessions', 'security', 'features'])
  assert.equal(i18n.t('admin.sysSettings.group.aux_llm'), '辅助模型')
  assert.equal(i18n.t('admin.sysSettings.group.speech'), '语音输入')
  assert.equal(i18n.t('admin.sysSettings.group.storage'), '存储与录像')
  assert.equal(i18n.t('admin.sysSettings.group.sessions'), '会话与连接')
  assert.equal(i18n.t('admin.sysSettings.group.security'), '安全与登录')
  assert.equal(i18n.t('admin.sysSettings.group.features'), '功能与默认项')
  assert.equal(i18n.t('admin.sysSettings.item.corrald_enabled.label').includes('主机组件'), false)
  assert.equal(i18n.t('admin.sysSettings.item.corrald_enabled.desc').includes('主机组件'), false)
  assert.equal(i18n.t('admin.sysSettings.status.corrald').includes('主机组件'), false)
  assert.ok(i18n.t('admin.sysSettings.item.corrald_enabled.label').includes('辅助进程'))
  assert.ok(i18n.t('admin.sysSettings.status.corrald').includes('辅助进程'))

  const sampleAll = [
    { key: 'aux_llm_base_url', env: 'CORRAL_AUX_LLM_BASE_URL', group: 'aux_llm', type: 'string', value: '', default_value: '', source: 'default', locked: false },
    { key: 'aux_llm_allow_user', env: 'CORRAL_AUX_LLM_ALLOW_USER', group: 'aux_llm', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
    { key: 'aux_llm_thought_default_enabled', env: 'CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED', group: 'aux_llm', type: 'bool', value: false, default_value: false, source: 'default', locked: false },
    { key: 'aux_llm_thought_default_mode', env: 'CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE', group: 'aux_llm', type: 'enum', options: ['translate', 'summarize'], value: 'translate', default_value: 'translate', source: 'default', locked: false },
    { key: 'aux_llm_thought_default_lang', env: 'CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG', group: 'aux_llm', type: 'enum', options: ['zh-CN', 'en'], value: 'zh-CN', default_value: 'zh-CN', source: 'default', locked: false },
    { key: 'recording', env: 'CORRAL_RECORDING', group: 'recording', type: 'bool', value: false, default_value: false, source: 'default', locked: false },
    { key: 'recording_days', env: 'CORRAL_RECORDING_DAYS', group: 'recording', type: 'int', unit: 'days', value: 30, default_value: 30, min: 1, max: 3650, source: 'default', locked: false },
    { key: 'recording_max_mb', env: 'CORRAL_RECORDING_MAX_MB', group: 'recording', type: 'int', unit: 'mb', value: 200, default_value: 200, min: 1, max: 100000, source: 'default', locked: false },
    { key: 'upload_max_mb', env: 'CORRAL_UPLOAD_MAX_MB', group: 'files', type: 'int', unit: 'mb', value: 100, default_value: 100, min: 1, max: 10240, source: 'default', locked: false },
    { key: 'max_sessions_per_user', env: 'CORRAL_MAX_SESSIONS_PER_USER', group: 'sessions', type: 'int', unit: 'sessions', value: 20, default_value: 20, min: 1, max: 1000, source: 'default', locked: false },
    { key: 'ssh_max_sessions', env: 'CORRAL_SSH_MAX_SESSIONS', group: 'sessions', type: 'int', unit: 'sessions', value: 9, default_value: 9, min: 4, max: 1000, source: 'default', locked: false },
    { key: 'detach_timeout', env: 'CORRAL_DETACH_TIMEOUT', group: 'sessions', type: 'duration', value: 86400, default_value: 86400, min: 60, max: 2592000, source: 'default', locked: false },
    { key: 'login_idle_timeout', env: 'CORRAL_LOGIN_IDLE_TIMEOUT', group: 'auth', type: 'duration', value: 604800, default_value: 604800, min: 300, max: 31536000, source: 'default', locked: false },
    { key: 'login_max_age', env: 'CORRAL_LOGIN_MAX_AGE', group: 'auth', type: 'duration', value: 2592000, default_value: 2592000, min: 300, max: 31536000, source: 'default', locked: false },
    { key: 'default_language', env: 'CORRAL_DEFAULT_LANGUAGE', group: 'general', type: 'enum', options: ['', 'zh-CN', 'en'], value: '', default_value: '', source: 'default', locked: false },
    { key: 'code_server', env: 'CORRAL_CODE_SERVER', group: 'features', type: 'bool', value: false, default_value: false, source: 'default', locked: false },
    { key: 'corrald_enabled', env: 'CORRAL_CORRALD_DISABLED', group: 'features', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
  ]
  const mergedGroups = logic.groupSettings(sampleAll)
  assert.deepEqual(
    mergedGroups.map((g) => g.group),
    ['aux_llm', 'storage', 'sessions', 'security', 'features'],
    'backend groups merge into 5 canonical UI groups',
  )
  assert.deepEqual(
    mergedGroups.find((g) => g.group === 'storage').items.map((x) => x.key),
    ['recording', 'recording_days', 'recording_max_mb', 'upload_max_mb'],
  )
  assert.deepEqual(
    mergedGroups.find((g) => g.group === 'features').items.map((x) => x.key),
    ['code_server', 'corrald_enabled', 'default_language'],
  )

  // 14b. New-user thinking defaults dialog helpers.
  assert.equal(logic.formatAuxThoughtDefaultsSummary(sampleAll), '默认关闭 · 逐句直译 · 简体中文')
  const defaultsPatch = logic.buildAuxThoughtDefaultsSavePayload(sampleAll, {
    enabled: true,
    mode: 'summarize',
    lang: 'zh-CN',
  })
  assert.deepEqual(defaultsPatch.errors, {})
  assert.deepEqual(defaultsPatch.values, {
    aux_llm_thought_default_enabled: true,
    aux_llm_thought_default_mode: 'summarize',
  })
  const pageChangesIgnoreDefaults = logic.collectPageSettingsChanges(sampleAll, {
    ...logic.draftFromSettings(sampleAll),
    aux_llm_thought_default_enabled: true,
    upload_max_mb: '500',
  })
  assert.deepEqual(pageChangesIgnoreDefaults.dirtyKeys, ['upload_max_mb'])

  // 14c. Preset chips: exact values, within backend bounds, exact save format, and custom input toggling.
  const expectedPresets = {
    recording_days: [7, 30, 90, 180, 365],
    recording_max_mb: [50, 200, 500, 1024],
    upload_max_mb: [10, 50, 100, 500, 1024],
    max_sessions_per_user: [5, 10, 20, 50],
    ssh_max_sessions: [9, 20, 50],
    detach_timeout: [3600, 28800, 86400, 259200, 604800],
    login_idle_timeout: [86400, 604800, 1209600, 2592000],
    login_max_age: [604800, 2592000, 7776000, 15552000],
  }
  const byKeyAll = new Map(sampleAll.map((x) => [x.key, x]))
  for (const [key, expected] of Object.entries(expectedPresets)) {
    const item = byKeyAll.get(key)
    const presets = logic.getSettingPresets(key)
    assert.deepEqual([...presets], expected, `presets for ${key} match spec`)
    for (const val of presets) {
      assert.ok(val >= item.min && val <= item.max, `preset ${val} for ${key} within [${item.min}, ${item.max}]`)
      const draftVal = logic.draftValueForPreset(item, val)
      const validated = logic.validateSettingDraft(item, draftVal)
      assert.deepEqual(validated, { ok: true, value: val }, `preset ${val} for ${key} round-trips to exact save format`)
      assert.equal(logic.matchesSettingPreset(item, draftVal), val)
      assert.equal(logic.isCustomInputVisible(item, draftVal, false), false, `preset ${val} hides custom input by default`)
      assert.equal(logic.isCustomInputVisible(item, draftVal, true), true, `clicking Custom expands custom input for ${key}`)
    }
  }
  // detach_timeout=86400 matches preset whether decomposed as 1d or 24h, and displays as 24 小时.
  const detachItem = byKeyAll.get('detach_timeout')
  assert.equal(logic.matchesSettingPreset(detachItem, { amount: '1', unit: 'd' }), 86400)
  assert.equal(logic.matchesSettingPreset(detachItem, { amount: '24', unit: 'h' }), 86400)
  assert.equal(logic.formatPresetChipLabel(detachItem, 86400), '24 小时')
  assert.equal(logic.isCustomInputVisible(detachItem, { amount: '12', unit: 'h' }, false), true, 'non-preset duration immediately shows custom input')
  const daysItem = byKeyAll.get('recording_days')
  assert.equal(logic.isCustomInputVisible(daysItem, '45', false), true, 'non-preset integer immediately shows custom input')

  // 14d. Diff-from-default display rule.
  assert.equal(logic.isDifferentFromDefault(daysItem), false)
  assert.equal(logic.isDifferentFromDefault({ ...daysItem, value: 90, source: 'db' }), true)

  // 14e. Source wiring checks: Switch for bools, distinct group icons, sticky savebar + discard,
  //      security policy in System Settings with confirm dialog, single-writer corrald, HostEdit presets, hook InfoTip.
  const adminSysSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  const adminUsersSrc = readFileSync(fileURLToPath(new URL('../src/pages/Admin.tsx', import.meta.url)), 'utf8')
  const adminPhase2Src = readFileSync(fileURLToPath(new URL('../src/pages/AdminPhase2.tsx', import.meta.url)), 'utf8')
  const hostEditSrc = readFileSync(fileURLToPath(new URL('../src/pages/HostEdit.tsx', import.meta.url)), 'utf8')
  const askHookSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askHook.tsx', import.meta.url)), 'utf8')

  assert.ok(adminSysSrc.includes("from '../components/SettingsControls'") && adminSysSrc.includes('<Switch'), 'AdminSystemSettings uses shared Switch for booleans')
  assert.ok(!adminSysSrc.includes('admin.sysSettings.range.bool'), 'no redundant boolean options copy')
  assert.ok(adminSysSrc.includes('<HardDrive') && adminSysSrc.includes('<Terminal') && adminSysSrc.includes('<ShieldCheck') && adminSysSrc.includes('<Sparkles'), 'each settings group has a distinct lucide icon')
  assert.ok(adminSysSrc.includes('AuxThoughtDefaultsDialog') && adminSysSrc.includes('AuxThoughtDefaultsRow'), 'new-user defaults moved into dialog')
  assert.ok(adminSysSrc.includes('admin-sys-savebar') && adminSysSrc.includes('handleDiscard') && adminSysSrc.includes('admin.sysSettings.discard'), 'sticky savebar shows unsaved count + Discard + Save')
  assert.ok(adminSysSrc.includes('<SecurityPolicyRows') && adminSysSrc.includes('onDialog={handleSecurityDialog}'), 'security policy rows embedded in System Settings security group')
  assert.ok(adminPhase2Src.includes('ForbidPasswordConfirmDialog') && adminPhase2Src.includes('/api/admin/security-policy'), 'security policy keeps existing API and forbid-password confirm dialog')

  assert.equal(adminUsersSrc.includes('setAdminCorraldPolicy'), false, 'Users page must not write corrald policy (single writer in System Settings)')
  assert.ok(adminUsersSrc.includes('/admin/settings#features') && adminUsersSrc.includes('/admin/settings#security'), 'Users page links to System Settings for helper daemon and security policy')
  assert.equal(adminUsersSrc.includes('<SecurityPolicyPanel'), false, 'Users page no longer renders editable SecurityPolicyPanel')

  assert.ok(!hostEditSrc.includes('HOST_PORT_PRESETS') && !hostEditSrc.includes('host.portPresets'), 'HostEdit omits port preset chips and keeps default port 22')
  assert.ok(hostEditSrc.includes("useState('22')") && hostEditSrc.includes("HOST_USERNAME_PRESETS = ['root', 'ubuntu', 'ec2-user', 'debian']"), 'HostEdit defaults port to 22 and provides username quick-select presets')
  assert.ok(askHookSrc.includes('InfoTipButton') && askHookSrc.includes('askHook.rowHintInfo') && askHookSrc.includes('bellHook.rowHintInfo'), 'askHook and bellHook move long explanations into InfoTip')
  assert.ok([...i18n.t('askHook.rowHint')].length <= 45, `askHook.rowHint concise: ${i18n.t('askHook.rowHint')}`)
  assert.ok([...i18n.t('bellHook.rowHint')].length <= 45, `bellHook.rowHint concise: ${i18n.t('bellHook.rowHint')}`)

  // 15. Round-3 review fixes:
  // 15a. Custom input stays expanded while typing through a preset value (e.g. 45 -> 7 -> 70)
  //      and highlights only the matching preset chip without unmounting the input.
  {
    const nonPresetItems = sampleAll.map((x) =>
      x.key === 'recording_days' ? { ...x, value: 45, source: 'db' } : x,
    )
    const expanded = logic.initialCustomExpandedFromSettings(nonPresetItems)
    assert.equal(expanded.recording_days, true, 'non-preset saved value starts with customExpanded=true')
    assert.equal(expanded.recording_max_mb, undefined, 'preset saved value does not start expanded')

    // User edits 45 -> types '7' on the way to '70': input stays open, 7 chip highlights, Custom chip does not double-highlight.
    const typing7 = logic.presetChipStates(daysItem, '7', true)
    assert.deepEqual(typing7, {
      matchedPreset: 7,
      showCustomInput: true,
      customChipActive: false,
    })

    // User finishes typing '70': input stays open, Custom chip highlights.
    const typing70 = logic.presetChipStates(daysItem, '70', true)
    assert.deepEqual(typing70, {
      matchedPreset: null,
      showCustomInput: true,
      customChipActive: true,
    })

    // User explicitly clicks a preset chip (customExpanded becomes false): input collapses.
    const clickedPreset = logic.presetChipStates(daysItem, '30', false)
    assert.deepEqual(clickedPreset, {
      matchedPreset: 30,
      showCustomInput: false,
      customChipActive: false,
    })

    // Resetting recording_days back to preset default 30 collapses customExpanded.
    const afterResetPreset = logic.syncCustomExpandedOnReset({ recording_days: true }, sampleAll, 'recording_days')
    assert.equal(afterResetPreset.recording_days, undefined)
    // Resetting to a non-preset default keeps customExpanded=true.
    const afterResetCustom = logic.syncCustomExpandedOnReset({}, nonPresetItems, 'recording_days')
    assert.equal(afterResetCustom.recording_days, true)
  }

  // 15b. New-user defaults dialog: resetting a DB override whose stored value already equals default
  //      unconditionally resets local draft and clears dirty state.
  {
    const dbSameAsDefault = sampleAll.map((x) =>
      x.key === 'aux_llm_thought_default_mode'
        ? { ...x, value: 'translate', default_value: 'translate', source: 'db' }
        : x,
    )
    const editedDraft = { enabled: false, mode: 'summarize', lang: 'zh-CN' }
    assert.deepEqual(
      logic.buildAuxThoughtDefaultsSavePayload(dbSameAsDefault, editedDraft).values,
      { aux_llm_thought_default_mode: 'summarize' },
      'editing mode marks dialog dirty',
    )
    // Server deletes override and returns value='translate', source='default' (same value as before).
    const resetServerItem = { key: 'aux_llm_thought_default_mode', value: 'translate', default_value: 'translate', source: 'default' }
    const nextDraft = logic.applyResetToAuxDefaultsDraft(editedDraft, resetServerItem)
    assert.deepEqual(nextDraft, { enabled: false, mode: 'translate', lang: 'zh-CN' }, 'local draft unconditionally reset to server value')
    const afterServerItems = sampleAll.map((x) =>
      x.key === 'aux_llm_thought_default_mode' ? { ...x, source: 'default', value: 'translate' } : x,
    )
    assert.deepEqual(
      logic.buildAuxThoughtDefaultsSavePayload(afterServerItems, nextDraft).values,
      {},
      'dialog is no longer dirty after reset',
    )
    assert.ok(adminSysSrc.includes('applyResetToAuxDefaultsDraft'), 'AuxThoughtDefaultsDialog uses unconditional reset helper')
  }

  // 15c. Mobile equal-width chip grid & unified title-line text reset button.
  {
    const css = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
    assert.ok(adminSysSrc.includes('data-chip-count={presets.length + 1}'), 'presets group sets data-chip-count for mobile grid')
    assert.ok(css.includes('grid-template-columns: repeat(3, minmax(0, 1fr));') && css.includes("data-chip-count='4'"), 'mobile preset chips use equal-width grid with no orphan Custom chip')
    assert.ok(adminSysSrc.includes('titleAction={resetButton}') && adminSysSrc.includes('admin-sys-reset-link'), 'Reset button placed uniformly in title line as a compact text button')
    assert.equal(adminSysSrc.includes('extra={resetButton}'), false, 'Switch row no longer puts Reset button beside switch')
  }

  // 16. Speech input settings group: presets, shared connection dialog, and daily quota chips.
  {
    const providers = await import(loadTs('../src/lib/llmProviders.ts'))
    i18n.setLang('zh-CN')
    assert.deepEqual(
      providers.SPEECH_PROVIDER_PRESETS.map((p) => p.id),
      ['bailian', 'openai', 'openrouter', 'groq', 'siliconflow'],
      'speech provider presets list matches spec with Bailian default first',
    )
    assert.equal(providers.SPEECH_PROVIDER_PRESETS[0].defaultModel, 'qwen3-asr-flash')
    assert.equal(providers.SPEECH_PROVIDER_PRESETS[1].defaultModel, 'gpt-transcribe')
    assert.equal(providers.SPEECH_PROVIDER_PRESETS[2].defaultModel, 'qwen/qwen3-asr-1.7b')
    assert.equal(providers.SPEECH_PROVIDER_PRESETS[3].defaultModel, 'whisper-large-v3-turbo')
    assert.equal(providers.SPEECH_PROVIDER_PRESETS[4].defaultModel, 'FunAudioLLM/SenseVoiceSmall')

    // URL inference against speech presets (including /chat/completions and /audio/transcriptions suffixes).
    assert.equal(
      providers.inferLlmProviderFromUrl('https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions', 'admin', providers.SPEECH_PROVIDER_PRESETS)?.id,
      'bailian',
    )
    assert.equal(
      providers.inferLlmProviderFromUrl('https://api.openai.com/v1/audio/transcriptions', 'user', providers.SPEECH_PROVIDER_PRESETS)?.id,
      'openai',
    )
    assert.equal(
      providers.describeLlmConnection({
        baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
        model: 'qwen3-asr-flash',
        scope: 'admin',
        lang: 'zh-CN',
        customLabel: '自定义',
        presets: providers.SPEECH_PROVIDER_PRESETS,
      }).providerName,
      '阿里云百炼',
    )

    // Daily quota chips: 0 (unlimited) / 30 / 60 / 120 minutes + custom.
    const dailyItem = {
      key: 'speech_daily_minutes',
      env: 'CORRAL_SPEECH_DAILY_MINUTES',
      group: 'speech',
      type: 'int',
      unit: 'minutes',
      value: 60,
      default_value: 60,
      min: 0,
      max: 1440,
      source: 'default',
      locked: false,
    }
    assert.deepEqual([...logic.getSettingPresets('speech_daily_minutes')], [0, 30, 60, 120])
    assert.equal(logic.formatPresetChipLabel(dailyItem, 0), '不限')
    assert.equal(logic.formatPresetChipLabel(dailyItem, 30), '30 分钟')
    assert.equal(logic.formatPresetChipLabel(dailyItem, 60), '60 分钟')
    assert.equal(logic.formatPresetChipLabel(dailyItem, 120), '120 分钟')
    assert.equal(logic.formatSettingValue(dailyItem, 0), '不限')
    assert.equal(logic.formatSettingValue(dailyItem, 60), '60 分钟')
    assert.equal(logic.matchesSettingPreset(dailyItem, '0'), 0)
    assert.equal(logic.matchesSettingPreset(dailyItem, '45'), null)
    assert.equal(logic.isCustomInputVisible(dailyItem, '45', false), true)
    assert.equal(logic.validateSettingDraft(dailyItem, '0').ok, true)
    assert.equal(logic.validateSettingDraft(dailyItem, '1440').ok, true)
    assert.equal(logic.validateSettingDraft(dailyItem, '-1').ok, false)
    assert.equal(logic.validateSettingDraft(dailyItem, '1441').ok, false)

    i18n.setLang('en')
    assert.equal(logic.formatPresetChipLabel(dailyItem, 0), 'Unlimited')
    assert.equal(logic.formatPresetChipLabel(dailyItem, 60), '60 min')
    i18n.setLang('zh-CN')

    // Speech connection save & test payload helpers.
    const speechItems = [
      { key: 'speech_base_url', env: 'CORRAL_SPEECH_BASE_URL', group: 'speech', type: 'string', value: '', default_value: '', source: 'default', locked: false },
      { key: 'speech_model', env: 'CORRAL_SPEECH_MODEL', group: 'speech', type: 'string', value: '', default_value: '', source: 'default', locked: false },
      { key: 'speech_api_key', env: 'CORRAL_SPEECH_API_KEY', group: 'speech', type: 'secret', value: false, default_value: false, source: 'default', locked: false },
      { key: 'speech_allow_user', env: 'CORRAL_SPEECH_ALLOW_USER', group: 'speech', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
      dailyItem,
    ]
    const saveRes = logic.buildSpeechConnSavePayload(speechItems, {
      baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1/',
      model: 'qwen3-asr-flash',
      apiKey: 'sk-speech-key',
    })
    assert.deepEqual(saveRes.errors, {})
    assert.deepEqual(saveRes.values, {
      speech_base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
      speech_model: 'qwen3-asr-flash',
      speech_api_key: 'sk-speech-key',
    })

    const testRes = logic.buildSpeechConnTestPayload(speechItems, {
      baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
      model: 'qwen3-asr-flash',
      apiKey: 'sk-speech-key',
    })
    assert.equal(testRes.canTest, true)
    assert.deepEqual(testRes.payload, {
      base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
      model: 'qwen3-asr-flash',
      api_key: 'sk-speech-key',
    })

    // Shared LlmConnectionDialog is reused with presets={SPEECH_PROVIDER_PRESETS}.
    assert.ok(adminSysSrc.includes('SpeechConnectionSummaryRow'), 'AdminSystemSettings renders SpeechConnectionSummaryRow')
    assert.ok(adminSysSrc.includes('presets={SPEECH_PROVIDER_PRESETS}'), 'AdminSystemSettings passes SPEECH_PROVIDER_PRESETS to shared LlmConnectionDialog')
    assert.ok(adminSysSrc.includes("'/api/admin/settings/speech/test'"), 'AdminSystemSettings tests speech via admin speech endpoint')
    assert.ok(adminSysSrc.includes("'/api/admin/settings/speech/models'"), 'AdminSystemSettings fetches speech models via admin endpoint')
  }
}

console.log('admin system settings: all tests passed')
