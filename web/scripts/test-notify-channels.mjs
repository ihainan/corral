import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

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

// 2. Preset fill & whitelist matching (official domains are never auto-exempted).
{
  assert.equal(logic.isChannelPresetAllowed('dingtalk', []), false)
  assert.equal(logic.isChannelPresetAllowed('dingtalk', ['https://hooks.internal.example/']), false)
  assert.equal(logic.isChannelPresetAllowed('dingtalk', ['https://oapi.dingtalk.com/robot/send']), true)
  assert.equal(logic.isChannelPresetAllowed('wecom', ['https://qyapi.weixin.qq.com/cgi-bin/webhook/send']), true)
  assert.equal(logic.isChannelPresetAllowed('feishu', ['https://open.feishu.cn/open-apis/bot/v2/hook/']), true)
  assert.equal(logic.isChannelPresetAllowed('telegram', ['https://api.telegram.org/']), true)
  assert.equal(logic.isChannelPresetAllowed('ntfy', ['https://ntfy.sh/']), true)
  assert.equal(logic.isChannelPresetAllowed('slack', ['https://hooks.slack.com/services/']), true)
  assert.equal(logic.isChannelPresetAllowed('discord', ['https://discord.com/api/webhooks/']), true)
  assert.equal(logic.resolveChannelFillUrl('bark', ['https://api.day.app/my-device-key']), 'https://api.day.app/my-device-key')
  assert.equal(logic.resolveChannelFillUrl('dingtalk', ['https://oapi.dingtalk.com/robot/send']), 'https://oapi.dingtalk.com/robot/send?access_token=')
}

// 3. Form validation, key-URL binding (api_key_required), and required prefix hints.
{
  i18n.setLang('zh-CN')
  const dtPrefixes = ['https://oapi.dingtalk.com/robot/send']

  // Disallowed prefix gives exact required prefix in error.
  const disallowed = logic.validateAndBuildWebhookPayload(
    {
      ...logic.createInitialWebhookForm(null),
      channel: 'slack',
      url: 'https://hooks.slack.com/services/T1/B1/tok',
    },
    null,
    dtPrefixes,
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
    dtPrefixes,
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
    webhook_prefixes: dtPrefixes,
    configured: true,
    channel: 'dingtalk',
    masked_url: 'https://oapi.dingtalk.com/robot/send?access_token=••••3456',
    server_url: '',
    chat_id: '',
    topic: '',
    has_url: true,
    has_secret: true,
    legacy: false,
  }
  const initDT = logic.createInitialWebhookForm(savedDT)
  assert.equal(initDT.url, '', 'initial form must not prefill plaintext URL')
  assert.equal(initDT.signSecret, '', 'initial form must not prefill plaintext signing secret')

  const chgDT = logic.validateAndBuildWebhookPayload(
    { ...initDT, url: 'https://oapi.dingtalk.com/robot/send?access_token=newtoken999' },
    savedDT,
    dtPrefixes,
  )
  assert.equal(chgDT.ok, false)
  assert.equal(chgDT.errorCode, 'api_key_required')

  // Clearing secret on URL change succeeds.
  const clrDT = logic.validateAndBuildWebhookPayload(
    { ...initDT, url: 'https://oapi.dingtalk.com/robot/send?access_token=newtoken999', clearSecret: true },
    savedDT,
    dtPrefixes,
  )
  assert.equal(clrDT.ok, true)
  assert.equal(clrDT.payload.clear_secret, true)

  // Telegram: updating chatId on same serverUrl keeps saved bot_token; changing serverUrl requires token.
  const tgPrefixes = ['https://api.telegram.org/', 'https://tg-proxy.example.com/']
  const savedTG = {
    enabled: true,
    webhook_prefixes: tgPrefixes,
    configured: true,
    channel: 'telegram',
    masked_url: 'https://api.telegram.org/bot••••/sendMessage',
    server_url: 'https://api.telegram.org',
    chat_id: '-100111',
    topic: '',
    has_url: true,
    has_secret: true,
    legacy: false,
  }
  const initTG = logic.createInitialWebhookForm(savedTG)
  assert.equal(initTG.botToken, '', 'Telegram form must not prefill bot token')
  assert.equal(initTG.chatId, '-100111')

  const tgKeep = logic.validateAndBuildWebhookPayload({ ...initTG, chatId: '-100222' }, savedTG, tgPrefixes)
  assert.equal(tgKeep.ok, true)
  assert.deepEqual(tgKeep.payload, {
    channel: 'telegram',
    server_url: 'https://api.telegram.org',
    chat_id: '-100222',
  })

  const tgMove = logic.validateAndBuildWebhookPayload(
    { ...initTG, serverUrl: 'https://tg-proxy.example.com', chatId: '-100222' },
    savedTG,
    tgPrefixes,
  )
  assert.equal(tgMove.ok, false)
  assert.equal(tgMove.errorCode, 'api_key_required')

  // ntfy: invalid topic rejected; changing topic with saved token requires re-entering or clearing token.
  const ntfyPrefixes = ['https://ntfy.sh/']
  const badTopic = logic.validateAndBuildWebhookPayload(
    { ...logic.createInitialWebhookForm(null), channel: 'ntfy', serverUrl: 'https://ntfy.sh', topic: 'bad/topic' },
    null,
    ntfyPrefixes,
  )
  assert.equal(badTopic.ok, false)

  const savedNtfy = {
    enabled: true,
    webhook_prefixes: ntfyPrefixes,
    configured: true,
    channel: 'ntfy',
    masked_url: 'https://ntfy.sh/corral-a',
    server_url: 'https://ntfy.sh',
    chat_id: '',
    topic: 'corral-a',
    has_url: true,
    has_secret: true,
    legacy: false,
  }
  const ntfyMove = logic.validateAndBuildWebhookPayload(
    { ...logic.createInitialWebhookForm(savedNtfy), topic: 'corral-b' },
    savedNtfy,
    ntfyPrefixes,
  )
  assert.equal(ntfyMove.ok, false)
  assert.equal(ntfyMove.errorCode, 'api_key_required')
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
  assert.equal(logic.formatDeliveryKindLabel('needs'), '需要处理')

  i18n.setLang('en')
  assert.equal(logic.formatWebhookEntrySummary({ webhooks: true, webhook_configured: true, webhook_channel: 'feishu' }), 'Feishu Bot')
  assert.equal(logic.formatDeliveryStatusLabel('sent'), 'Sent')
  assert.equal(logic.formatDeliveryStatusLabel('suppressed'), 'Suppressed')
  assert.equal(logic.formatDeliveryStatusLabel('failed'), 'Failed')
  assert.equal(logic.formatDeliveryReason('suppressed', 'viewing'), 'Actively viewing session')
}

// 5. Settings navigation, Title-Only switch, and Deliveries subpage wiring.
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
  assert.ok(settingsSrc.includes("api('POST', '/api/push/test')"), 'Test notification button reuses POST /api/push/test')
  assert.ok(settingsSrc.includes("api<WebhookConfigResponse>('GET', '/api/push/webhook')"), 'WebhookSubpage loads encrypted masked config from /api/push/webhook')
}

console.log('notify-channels: all assertions passed')
