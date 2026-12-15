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

// Minimal browser globals for i18n.ts in Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const presetsUrl = loadTs('../src/pages/settingsPresets.ts', { '../i18n': i18nUrl })
const logicUrl = loadTs('../src/pages/webhookSettingsLogic.ts', {
  '../i18n': i18nUrl,
  './settingsPresets': presetsUrl,
})
const logic = await import(logicUrl)
const settingsNavUrl = loadTs('../src/pages/settingsNav.ts', { '../i18n': i18nUrl })
const settingsNav = await import(settingsNavUrl)

// 1. All 9 channel types exist with both zh-CN and en copy (no emoji).
{
  const ids = logic.WEBHOOK_CHANNELS.map((c) => c.id)
  assert.deepEqual(ids, ['generic', 'bark', 'dingtalk', 'wecom', 'feishu', 'telegram', 'ntfy', 'slack', 'discord'])
  const emojiRe = /\p{Extended_Pictographic}/u
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    for (const ch of logic.WEBHOOK_CHANNELS) {
      const label = i18n.t(ch.labelKey)
      const desc = i18n.t(ch.descKey)
      assert.ok(label.length > 0, `${ch.id} ${lang} label must be non-empty`)
      assert.ok(desc.length > 0, `${ch.id} ${lang} desc must be non-empty`)
      assert.equal(emojiRe.test(label), false, `${ch.id} ${lang} label must not contain emoji: ${label}`)
      assert.equal(emojiRe.test(desc), false, `${ch.id} ${lang} desc must not contain emoji: ${desc}`)
    }
  }
}

// 2. Preset fill & origin/channel allowlist matching (official domains never auto-exempted;
//    Bark preset never auto-fills device key from admin prefixes).
{
  assert.equal(logic.isChannelPresetAllowed('dingtalk', []), false)
  assert.equal(logic.isChannelPresetAllowed('dingtalk', ['https://hooks.internal.example']), false)
  assert.equal(logic.isChannelPresetAllowed('dingtalk', ['https://oapi.dingtalk.com']), true)
  assert.equal(logic.isChannelPresetAllowed('dingtalk', ['https://oapi.dingtalk.com'], { dingtalk: false }), false)
  assert.equal(logic.isChannelPresetAllowed('wecom', ['https://qyapi.weixin.qq.com']), true)
  assert.equal(logic.isChannelPresetAllowed('feishu', ['https://open.feishu.cn']), true)
  assert.equal(logic.isChannelPresetAllowed('telegram', ['https://api.telegram.org']), true)
  assert.equal(logic.isChannelPresetAllowed('ntfy', ['https://ntfy.sh']), true)
  assert.equal(logic.isChannelPresetAllowed('slack', ['https://hooks.slack.com']), true)
  assert.equal(logic.isChannelPresetAllowed('discord', ['https://discord.com']), true)
  assert.equal(logic.resolveChannelFillUrl('bark'), 'https://api.day.app/')
  assert.equal(logic.resolveChannelFillUrl('dingtalk'), 'https://oapi.dingtalk.com/robot/send?access_token=')
}

// 3. Form validation, key-URL binding (api_key_required), optimistic version, and required prefix hints.
{
  i18n.setLang('zh-CN')
  const dtOrigins = ['https://oapi.dingtalk.com']

  // Disallowed origin gives exact required prefix in error.
  const disallowed = logic.validateAndBuildWebhookPayload(
    {
      ...logic.createInitialWebhookForm(null),
      channel: 'slack',
      url: 'https://hooks.slack.com/services/T1/B1/tok',
    },
    null,
    dtOrigins,
  )
  assert.equal(disallowed.ok, false)
  assert.equal(disallowed.errorCode, 'webhook_not_allowed')
  assert.equal(disallowed.requiredPrefix, 'https://hooks.slack.com/services/')
  assert.ok(disallowed.error.includes('https://hooks.slack.com/services/'))

  // DingTalk valid save with signing secret.
  const okDT = logic.validateAndBuildWebhookPayload(
    {
      ...logic.createInitialWebhookForm(null),
      channel: 'dingtalk',
      url: 'https://oapi.dingtalk.com/robot/send?access_token=abc123456',
      signSecret: 'SECmysecret',
    },
    null,
    dtOrigins,
  )
  assert.equal(okDT.ok, true)
  assert.deepEqual(okDT.payload, {
    channel: 'dingtalk',
    url: 'https://oapi.dingtalk.com/robot/send?access_token=abc123456',
    sign_secret: 'SECmysecret',
  })

  // Saved DingTalk with secret: changing URL without re-entering or clearing secret -> api_key_required.
  const savedDT = {
    enabled: true,
    webhook_origins: dtOrigins,
    channel_allowed: { dingtalk: true },
    configured: true,
    channel: 'dingtalk',
    masked_url: 'https://oapi.dingtalk.com/••••',
    server_url: '',
    chat_id: '',
    has_url: true,
    has_topic: false,
    has_secret: true,
    legacy: false,
    version: 3,
  }
  const initDT = logic.createInitialWebhookForm(savedDT)
  assert.equal(initDT.url, '', 'initial form must not prefill plaintext URL')
  assert.equal(initDT.signSecret, '', 'initial form must not prefill plaintext signing secret')

  const chgDT = logic.validateAndBuildWebhookPayload(
    { ...initDT, url: 'https://oapi.dingtalk.com/robot/send?access_token=newtoken999' },
    savedDT,
    dtOrigins,
    savedDT.channel_allowed,
  )
  assert.equal(chgDT.ok, false)
  assert.equal(chgDT.errorCode, 'api_key_required')

  // Clearing secret on URL change succeeds and carries saved version for OCC.
  const clrDT = logic.validateAndBuildWebhookPayload(
    { ...initDT, url: 'https://oapi.dingtalk.com/robot/send?access_token=newtoken999', clearSecret: true },
    savedDT,
    dtOrigins,
    savedDT.channel_allowed,
  )
  assert.equal(clrDT.ok, true)
  assert.equal(clrDT.payload.clear_secret, true)
  assert.equal(clrDT.payload.version, 3)

  // Telegram: updating chatId on same serverUrl keeps saved bot_token; changing serverUrl requires token.
  const tgOrigins = ['https://api.telegram.org', 'https://tg-proxy.example.com']
  const savedTG = {
    enabled: true,
    webhook_origins: tgOrigins,
    channel_allowed: { telegram: true },
    configured: true,
    channel: 'telegram',
    masked_url: 'https://api.telegram.org/••••',
    server_url: 'https://api.telegram.org',
    chat_id: '-100111',
    has_url: true,
    has_topic: false,
    has_secret: true,
    legacy: false,
    version: 2,
  }
  const initTG = logic.createInitialWebhookForm(savedTG)
  assert.equal(initTG.botToken, '', 'Telegram form must not prefill bot token')
  assert.equal(initTG.chatId, '-100111')

  const tgKeep = logic.validateAndBuildWebhookPayload({ ...initTG, chatId: '-100222' }, savedTG, tgOrigins, savedTG.channel_allowed)
  assert.equal(tgKeep.ok, true)
  assert.deepEqual(tgKeep.payload, {
    channel: 'telegram',
    server_url: 'https://api.telegram.org',
    chat_id: '-100222',
    version: 2,
  })

  const tgMove = logic.validateAndBuildWebhookPayload(
    { ...initTG, serverUrl: 'https://tg-proxy.example.com', chatId: '-100222' },
    savedTG,
    tgOrigins,
    savedTG.channel_allowed,
  )
  assert.equal(tgMove.ok, false)
  assert.equal(tgMove.errorCode, 'api_key_required')

  // ntfy: invalid topic rejected; topic is never prefilled; changing server requires re-entering topic;
  // changing topic with saved token requires re-entering or clearing token.
  const ntfyOrigins = ['https://ntfy.sh', 'https://ntfy.internal.example']
  const badTopic = logic.validateAndBuildWebhookPayload(
    { ...logic.createInitialWebhookForm(null), channel: 'ntfy', serverUrl: 'https://ntfy.sh', topic: 'bad/topic' },
    null,
    ntfyOrigins,
  )
  assert.equal(badTopic.ok, false)

  const savedNtfy = {
    enabled: true,
    webhook_origins: ntfyOrigins,
    channel_allowed: { ntfy: true },
    configured: true,
    channel: 'ntfy',
    masked_url: 'https://ntfy.sh/••••',
    server_url: 'https://ntfy.sh',
    chat_id: '',
    has_url: true,
    has_topic: true,
    has_secret: true,
    legacy: false,
    version: 4,
  }
  const initNtfy = logic.createInitialWebhookForm(savedNtfy)
  assert.equal(initNtfy.topic, '', 'ntfy form must not prefill encrypted topic')
  assert.equal(initNtfy.accessToken, '', 'ntfy form must not prefill access token')

  // Keeping serverUrl and omitting topic allows updating/clearing access token while preserving encrypted topic.
  const ntfyClearTok = logic.validateAndBuildWebhookPayload(
    { ...initNtfy, clearSecret: true },
    savedNtfy,
    ntfyOrigins,
    savedNtfy.channel_allowed,
  )
  assert.equal(ntfyClearTok.ok, true)
  assert.deepEqual(ntfyClearTok.payload, {
    channel: 'ntfy',
    server_url: 'https://ntfy.sh',
    clear_secret: true,
    version: 4,
  })

  // Changing serverUrl without re-entering topic -> api_key_required (even when no access token is saved).
  const savedNtfyNoTok = { ...savedNtfy, has_secret: false }
  const ntfyMoveServer = logic.validateAndBuildWebhookPayload(
    { ...logic.createInitialWebhookForm(savedNtfyNoTok), serverUrl: 'https://ntfy.internal.example' },
    savedNtfyNoTok,
    ntfyOrigins,
    savedNtfyNoTok.channel_allowed,
  )
  assert.equal(ntfyMoveServer.ok, false)
  assert.equal(ntfyMoveServer.errorCode, 'api_key_required')

  // Entering a new topic with saved access token requires re-entering or clearing token.
  const ntfyMove = logic.validateAndBuildWebhookPayload(
    { ...initNtfy, topic: 'corral-b' },
    savedNtfy,
    ntfyOrigins,
    savedNtfy.channel_allowed,
  )
  assert.equal(ntfyMove.ok, false)
  assert.equal(ntfyMove.errorCode, 'api_key_required')

  // Delete payload carries saved version for OCC.
  assert.deepEqual(logic.buildWebhookDeletePayload(savedNtfy), { version: 4 })
  assert.equal(logic.buildWebhookDeletePayload(null), undefined)
}

// 4. Entry summary, delivery status/reason/kind formatting in zh-CN and en.
{
  i18n.setLang('zh-CN')
  assert.equal(logic.formatWebhookEntrySummary({ webhooks: false }), '未开放')
  assert.equal(logic.formatWebhookEntrySummary({ webhooks: true, webhook_configured: false }), '未配置')
  assert.equal(logic.formatWebhookEntrySummary({ webhooks: true, webhook_configured: true, webhook_channel: 'dingtalk' }), '钉钉群机器人')

  assert.equal(logic.formatDeliveryStatusLabel('sent'), '已送达')
  assert.equal(logic.formatDeliveryStatusLabel('suppressed'), '已抑制')
  assert.equal(logic.formatDeliveryStatusLabel('failed'), '失败')
  assert.equal(logic.formatDeliveryReason('suppressed', 'viewing'), '正在查看该会话')
  assert.equal(logic.formatDeliveryReason('suppressed', 'disabled_by_pref'), '已关闭该类通知')
  assert.equal(logic.formatDeliveryReason('suppressed', 'cooldown'), '静默期内已合并')
  assert.equal(logic.formatDeliveryReason('suppressed', 'rate_limited'), '触发频率限制')
  assert.equal(logic.formatDeliveryReason('failed', 'HTTP 502'), 'HTTP 502')
  assert.equal(logic.formatDeliveryReason('failed', 'timeout'), '请求超时')
  assert.equal(logic.formatDeliveryReason('failed', 'tls_error'), 'TLS 证书校验失败')
  assert.equal(logic.formatDeliveryKindLabel('needs'), '需要处理')
  assert.equal(logic.formatDeliveryKindLabel('diagnostic'), '诊断提醒')
  assert.equal(i18n.t('push.sendTestNotification'), '发送测试通知')

  i18n.setLang('en')
  assert.equal(logic.formatWebhookEntrySummary({ webhooks: true, webhook_configured: true, webhook_channel: 'feishu' }), 'Feishu Bot')
  assert.equal(logic.formatDeliveryStatusLabel('sent'), 'Sent')
  assert.equal(logic.formatDeliveryStatusLabel('suppressed'), 'Suppressed')
  assert.equal(logic.formatDeliveryStatusLabel('failed'), 'Failed')
  assert.equal(logic.formatDeliveryReason('suppressed', 'viewing'), 'Actively viewing session')
  assert.equal(logic.formatDeliveryReason('failed', 'timeout'), 'Request timed out')
  assert.equal(logic.formatDeliveryKindLabel('diagnostic'), 'Diagnostic')
  assert.equal(i18n.t('push.sendTestNotification'), 'Send test notification')
}

// 5. Settings navigation, Title-Only switch, compact channel list, and Deliveries subpage wiring.
{
  assert.deepEqual(settingsNav.parseSettingsPath('/settings/notifications/deliveries'), {
    cat: 'notifications',
    sub: 'deliveries',
  })
  assert.equal(settingsNav.buildSettingsPath('notifications', 'deliveries'), '/settings/notifications/deliveries')

  assert.equal(settingsNav.isSettingItemVisible('notifyTitleOnly', { pushEnabled: true }), true)
  assert.equal(settingsNav.isSettingItemVisible('notifyTitleOnly', { pushEnabled: false }), false)

  i18n.setLang('zh-CN')
  const titleOnlySearch = settingsNav.filterSettingsNav({ query: '只推标题', isAdmin: false, hasRecordings: false })
  assert.ok(titleOnlySearch.items.some((it) => it.id === 'notifyTitleOnly' && it.cat === 'notifications'))
  const deliverySearch = settingsNav.filterSettingsNav({ query: '投递记录', isAdmin: false, hasRecordings: false })
  assert.ok(deliverySearch.items.some((it) => it.id === 'deliveries' && it.cat === 'notifications' && it.sub === 'deliveries'))
  const dingSearch = settingsNav.filterSettingsNav({ query: '钉钉', isAdmin: false, hasRecordings: false })
  assert.ok(dingSearch.items.some((it) => it.id === 'webhook' && it.cat === 'notifications' && it.sub === 'webhook'))

  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  assert.ok(settingsSrc.includes('itemId="notifyTitleOnly"'), 'NotificationsHome renders notifyTitleOnly switch')
  assert.ok(settingsSrc.includes("onOpenSub('deliveries')"), 'NotificationsHome has Deliveries entry row')
  assert.ok(settingsSrc.includes('function DeliveriesSubpage('), 'Settings.tsx defines DeliveriesSubpage')
  assert.ok(settingsSrc.includes("api<PushTestResponse>('POST', '/api/push/test'"), 'Test notification button reuses POST /api/push/test with typed target response')
  assert.ok(settingsSrc.includes("api<WebhookConfigResponse>('GET', '/api/push/webhook'"), 'WebhookSubpage loads encrypted masked config from /api/push/webhook')
  assert.ok(settingsSrc.includes("api('DELETE', '/api/push/webhook', buildWebhookDeletePayload(saved))"), 'WebhookSubpage sends current version on DELETE /api/push/webhook')
  assert.equal(settingsSrc.includes('saved.topic'), false, 'WebhookSubpage never renders plaintext ntfy topic')
  assert.ok(settingsSrc.includes('saved.has_topic'), 'WebhookSubpage displays ntfy topic saved status via has_topic')
  assert.ok(settingsSrc.includes("t('push.sendTestNotification')"), 'Saved webhook card and Deliveries subpage use "Send test notification" copy')
  assert.ok(settingsSrc.includes('className="webhook-channel-list"'), 'Channel selector uses compact single-column list')
  assert.equal(settingsSrc.includes('webhook-channel-grid'), false, 'Channel selector no longer renders 9-card grid')
  assert.equal(settingsSrc.includes('webhook-channel-badge'), false, 'Channel selector no longer uses orange warning badge')

  const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  assert.ok(adminSrc.includes('isWebhookPrefixesKey'), 'AdminSystemSettings renders editable webhook_prefixes setting for admins')
}

// 6. Round 3 #2: hasAnyWebhookEdits counts non-empty drafts on other channels while ignoring blank switched drafts.
{
  assert.equal(typeof logic.hasAnyWebhookEdits, 'function', 'R3 #2: webhookSettingsLogic must export hasAnyWebhookEdits')
  const savedCfg = {
    enabled: true,
    webhook_origins: ['https://hooks.example.com'],
    channel_allowed: { generic: true, bark: true },
    configured: false,
    channel: 'generic',
    masked_url: '',
    server_url: '',
    chat_id: '',
    has_url: false,
    has_topic: false,
    has_secret: false,
    legacy: false,
    version: 0,
  }
  const blankGeneric = logic.createInitialWebhookForm(savedCfg)
  const switchedEmpty = logic.switchWebhookChannelDraft(blankGeneric, 'bark', {}, savedCfg)
  assert.equal(
    logic.hasAnyWebhookEdits(switchedEmpty.form, switchedEmpty.drafts, savedCfg),
    false,
    'R3 #2: switching away from a blank channel must NOT mark form dirty',
  )
  const typedGeneric = { ...blankGeneric, url: 'https://hooks.example.com/notify' }
  const switchedDirty = logic.switchWebhookChannelDraft(typedGeneric, 'bark', {}, savedCfg)
  assert.equal(logic.isWebhookFormDirty(switchedDirty.form, savedCfg), false, 'current bark tab itself is blank')
  assert.equal(
    logic.hasAnyWebhookEdits(switchedDirty.form, switchedDirty.drafts, savedCfg),
    true,
    'R3 #2: non-empty draft on another channel MUST count as dirty for leave guard & GET overwrite protection',
  )
}

console.log('notify-channels: all assertions passed')
