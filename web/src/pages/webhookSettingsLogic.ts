// Pure channel presets, validation, prefix matching, and delivery-log formatters
// for Notification Channels & Delivery Log settings.
// Kept React-free so web/scripts/test-notify-channels.mjs can test directly in Node.
import { t, type I18nKey } from '../i18n'
import { matchesAllowedWebhookOrigin, resolveBarkWebhookPreset } from './settingsPresets'

export type WebhookChannel =
  | 'generic'
  | 'bark'
  | 'dingtalk'
  | 'wecom'
  | 'feishu'
  | 'telegram'
  | 'ntfy'
  | 'slack'
  | 'discord'

export type WebhookChannelMode = 'url' | 'url_with_sign' | 'telegram' | 'ntfy'
export type WebhookChannelIconKey = 'webhook' | 'bellRing' | 'messageSquare' | 'send' | 'radio' | 'hash'

export interface WebhookChannelMeta {
  id: WebhookChannel
  labelKey: I18nKey
  descKey: I18nKey
  urlPlaceholderKey: I18nKey
  defaultPrefix: string | null
  templateUrl: string
  mode: WebhookChannelMode
  iconKey: WebhookChannelIconKey
}

export const DEFAULT_TELEGRAM_SERVER_URL = 'https://api.telegram.org'
export const DEFAULT_NTFY_SERVER_URL = 'https://ntfy.sh'

export const WEBHOOK_CHANNELS: readonly WebhookChannelMeta[] = [
  {
    id: 'generic',
    labelKey: 'push.channel.generic',
    descKey: 'push.channel.genericDesc',
    urlPlaceholderKey: 'push.webhookPlaceholder',
    defaultPrefix: null,
    templateUrl: '',
    mode: 'url',
    iconKey: 'webhook',
  },
  {
    id: 'bark',
    labelKey: 'push.channel.bark',
    descKey: 'push.channel.barkDesc',
    urlPlaceholderKey: 'push.webhookBarkPlaceholder',
    defaultPrefix: 'https://api.day.app/',
    templateUrl: 'https://api.day.app/',
    mode: 'url',
    iconKey: 'bellRing',
  },
  {
    id: 'dingtalk',
    labelKey: 'push.channel.dingtalk',
    descKey: 'push.channel.dingtalkDesc',
    urlPlaceholderKey: 'push.channel.dingtalkPlaceholder',
    defaultPrefix: 'https://oapi.dingtalk.com/robot/send',
    templateUrl: 'https://oapi.dingtalk.com/robot/send?access_token=',
    mode: 'url_with_sign',
    iconKey: 'messageSquare',
  },
  {
    id: 'wecom',
    labelKey: 'push.channel.wecom',
    descKey: 'push.channel.wecomDesc',
    urlPlaceholderKey: 'push.channel.wecomPlaceholder',
    defaultPrefix: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send',
    templateUrl: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=',
    mode: 'url',
    iconKey: 'messageSquare',
  },
  {
    id: 'feishu',
    labelKey: 'push.channel.feishu',
    descKey: 'push.channel.feishuDesc',
    urlPlaceholderKey: 'push.channel.feishuPlaceholder',
    defaultPrefix: 'https://open.feishu.cn/open-apis/bot/v2/hook/',
    templateUrl: 'https://open.feishu.cn/open-apis/bot/v2/hook/',
    mode: 'url_with_sign',
    iconKey: 'messageSquare',
  },
  {
    id: 'telegram',
    labelKey: 'push.channel.telegram',
    descKey: 'push.channel.telegramDesc',
    urlPlaceholderKey: 'push.channel.telegramServerPlaceholder',
    defaultPrefix: 'https://api.telegram.org/',
    templateUrl: DEFAULT_TELEGRAM_SERVER_URL,
    mode: 'telegram',
    iconKey: 'send',
  },
  {
    id: 'ntfy',
    labelKey: 'push.channel.ntfy',
    descKey: 'push.channel.ntfyDesc',
    urlPlaceholderKey: 'push.channel.ntfyServerPlaceholder',
    defaultPrefix: 'https://ntfy.sh/',
    templateUrl: DEFAULT_NTFY_SERVER_URL,
    mode: 'ntfy',
    iconKey: 'radio',
  },
  {
    id: 'slack',
    labelKey: 'push.channel.slack',
    descKey: 'push.channel.slackDesc',
    urlPlaceholderKey: 'push.channel.slackPlaceholder',
    defaultPrefix: 'https://hooks.slack.com/services/',
    templateUrl: 'https://hooks.slack.com/services/',
    mode: 'url',
    iconKey: 'hash',
  },
  {
    id: 'discord',
    labelKey: 'push.channel.discord',
    descKey: 'push.channel.discordDesc',
    urlPlaceholderKey: 'push.channel.discordPlaceholder',
    defaultPrefix: 'https://discord.com/api/webhooks/',
    templateUrl: 'https://discord.com/api/webhooks/',
    mode: 'url',
    iconKey: 'hash',
  },
] as const

export interface WebhookConfigResponse {
  enabled: boolean
  webhook_origins: string[]
  channel_allowed?: Record<string, boolean>
  configured: boolean
  channel: WebhookChannel
  masked_url: string
  server_url: string
  chat_id: string
  has_url: boolean
  has_topic: boolean
  has_secret: boolean
  legacy: boolean
  version?: number
}

export interface WebhookFormState {
  channel: WebhookChannel
  url: string
  signSecret: string
  clearSecret: boolean
  serverUrl: string
  botToken: string
  chatId: string
  topic: string
  accessToken: string
}

export interface PushDeliveryItem {
  id: number
  created_at: number
  channel: string
  target: string
  kind: string
  title: string
  status: 'sent' | 'suppressed' | 'failed' | string
  reason: string
}

export interface PushTestResult {
  channel: string
  target?: string
  status: 'sent' | 'suppressed' | 'failed' | string
  reason?: string
}

export interface PushTestResponse {
  ok: boolean
  target?: 'all' | 'webpush' | 'webhook' | string
  results?: PushTestResult[]
}

export type WebhookDraftMap = Partial<Record<WebhookChannel, WebhookFormState>>

export function createBlankWebhookFormForChannel(
  ch: WebhookChannel,
  saved: WebhookConfigResponse | null,
): WebhookFormState {
  const savedSame = Boolean(saved?.configured && saved.channel === ch)
  return {
    channel: ch,
    url: '',
    signSecret: '',
    clearSecret: false,
    serverUrl:
      ch === 'telegram'
        ? savedSame
          ? saved?.server_url || ''
          : DEFAULT_TELEGRAM_SERVER_URL
        : ch === 'ntfy'
          ? savedSame
            ? saved?.server_url || ''
            : DEFAULT_NTFY_SERVER_URL
          : '',
    botToken: '',
    chatId: ch === 'telegram' && savedSame ? saved?.chat_id || '' : '',
    topic: '',
    accessToken: '',
  }
}

// Switch channels while preserving unsaved per-channel form drafts.
export function switchWebhookChannelDraft(
  currentForm: WebhookFormState,
  nextChannel: WebhookChannel,
  drafts: WebhookDraftMap,
  saved: WebhookConfigResponse | null,
): { form: WebhookFormState; drafts: WebhookDraftMap } {
  if (currentForm.channel === nextChannel) {
    return { form: currentForm, drafts }
  }
  const nextDrafts: WebhookDraftMap = { ...drafts, [currentForm.channel]: currentForm }
  const restored = nextDrafts[nextChannel]
  return {
    form: restored ? { ...restored, channel: nextChannel } : createBlankWebhookFormForChannel(nextChannel, saved),
    drafts: nextDrafts,
  }
}

// Whether the current webhook form has any unsaved edits compared to saved config.
export function isWebhookFormDirty(
  form: WebhookFormState,
  saved: WebhookConfigResponse | null,
): boolean {
  const sameSaved = Boolean(saved?.configured && saved.channel === form.channel)
  if (form.channel === 'telegram') {
    const rawSrv = form.serverUrl.trim()
    const rawChat = form.chatId.trim()
    const rawTok = form.botToken.trim()
    if (!sameSaved) {
      return Boolean(rawChat || rawTok || (rawSrv && normalizeBaseUrl(rawSrv, DEFAULT_TELEGRAM_SERVER_URL) !== DEFAULT_TELEGRAM_SERVER_URL))
    }
    const savedSrv = saved?.server_url ? normalizeBaseUrl(saved.server_url, DEFAULT_TELEGRAM_SERVER_URL) : ''
    const srvChanged = rawSrv !== '' && normalizeBaseUrl(rawSrv, DEFAULT_TELEGRAM_SERVER_URL) !== savedSrv
    return Boolean(rawTok || rawChat !== (saved?.chat_id || '') || srvChanged)
  }
  if (form.channel === 'ntfy') {
    const rawSrv = form.serverUrl.trim()
    const rawTopic = form.topic.trim()
    const rawTok = form.accessToken.trim()
    if (!sameSaved) {
      return Boolean(rawTopic || rawTok || (rawSrv && normalizeBaseUrl(rawSrv, DEFAULT_NTFY_SERVER_URL) !== DEFAULT_NTFY_SERVER_URL))
    }
    const savedSrv = saved?.server_url ? normalizeBaseUrl(saved.server_url, DEFAULT_NTFY_SERVER_URL) : ''
    const srvChanged = rawSrv !== '' && normalizeBaseUrl(rawSrv, DEFAULT_NTFY_SERVER_URL) !== savedSrv
    return Boolean(rawTopic || rawTok || form.clearSecret || srvChanged)
  }
  const rawUrl = form.url.replace(/[\r\n]+/g, '').trim()
  const rawSecret = form.signSecret.trim()
  return Boolean(rawUrl || rawSecret || (sameSaved && form.clearSecret))
}

// Whether the active form OR any other channel's draft has real unsaved edits
// relative to the saved config (empty drafts created by switching tabs do not count).
export function hasAnyWebhookEdits(
  form: WebhookFormState,
  drafts: WebhookDraftMap,
  saved: WebhookConfigResponse | null,
): boolean {
  if (isWebhookFormDirty(form, saved)) return true
  for (const [ch, draft] of Object.entries(drafts) as [WebhookChannel, WebhookFormState | undefined][]) {
    if (!draft || ch === form.channel) continue
    if (isWebhookFormDirty(draft, saved)) return true
  }
  return false
}

export function isWebhookChannelOfficialBlocked(
  ch: WebhookChannel,
  webhooksEnabled: boolean,
  origins: readonly string[] | null | undefined,
  channelAllowed?: Readonly<Record<string, boolean>> | null,
): boolean {
  if (!webhooksEnabled) return false
  const meta = getWebhookChannelMeta(ch)
  if (meta.defaultPrefix === null) return false
  return !isChannelPresetAllowed(ch, origins, channelAllowed)
}

export function isWebhookChannel(v: string | null | undefined): v is WebhookChannel {
  return WEBHOOK_CHANNELS.some((c) => c.id === v)
}

export function getWebhookChannelMeta(ch: WebhookChannel): WebhookChannelMeta {
  return WEBHOOK_CHANNELS.find((c) => c.id === ch) ?? WEBHOOK_CHANNELS[0]
}

export function createInitialWebhookForm(saved: WebhookConfigResponse | null): WebhookFormState {
  const ch: WebhookChannel = saved && isWebhookChannel(saved.channel) ? saved.channel : 'generic'
  const sameSaved = Boolean(saved?.configured && saved.channel === ch)
  return {
    channel: ch,
    url: '',
    signSecret: '',
    clearSecret: false,
    serverUrl:
      ch === 'telegram'
        ? sameSaved
          ? saved?.server_url || ''
          : DEFAULT_TELEGRAM_SERVER_URL
        : ch === 'ntfy'
          ? sameSaved
            ? saved?.server_url || ''
            : DEFAULT_NTFY_SERVER_URL
          : '',
    botToken: '',
    chatId: ch === 'telegram' ? saved?.chat_id || '' : '',
    topic: '',
    accessToken: '',
  }
}

export function isValidHttpUrl(raw: string): boolean {
  if (!raw || raw.length > 2048 || /[\s\x00-\x1f\x7f]/.test(raw)) return false
  try {
    const u = new URL(raw)
    return (u.protocol === 'https:' || u.protocol === 'http:') && !!u.hostname && !u.username && !u.password
  } catch {
    return false
  }
}

export function normalizeBaseUrl(raw: string, fallback: string): string {
  const v = raw.trim() || fallback
  return v.replace(/\/+$/, '')
}

export function isValidNtfyTopic(topic: string): boolean {
  const tStr = topic.trim()
  if (!tStr || tStr.length > 128) return false
  if (tStr === '.' || tStr === '..') return false
  return !/[\\/?#\s\x00-\x1f\x7f]/.test(tStr)
}

export function isValidTelegramToken(tok: string): boolean {
  const v = tok.trim()
  if (!v || v.length > 256) return false
  return !/[\\/?#@\s\x00-\x1f\x7f]/.test(v)
}

export function isValidTelegramChatId(chatId: string): boolean {
  const v = chatId.trim()
  if (!v || v.length > 128) return false
  return !/[\s\x00-\x1f\x7f]/.test(v)
}

/**
 * Checks whether a channel's default official destination is permitted by the
 * administrator. Prefers the server-evaluated `channelAllowed` map (computed
 * from full prefixes on the server without exposing path credentials), falling
 * back to origin-level matching when only `origins` is supplied.
 * Official domains are NEVER auto-exempted.
 */
export function isChannelPresetAllowed(
  ch: WebhookChannel,
  origins: readonly string[] | null | undefined,
  channelAllowed?: Readonly<Record<string, boolean>> | null,
): boolean {
  if (channelAllowed && typeof channelAllowed[ch] === 'boolean') {
    return channelAllowed[ch]
  }
  if (!origins || origins.length === 0) return false
  if (ch === 'bark') return resolveBarkWebhookPreset(origins).available
  const meta = getWebhookChannelMeta(ch)
  if (!meta.defaultPrefix) return true
  const probe =
    ch === 'telegram'
      ? `${DEFAULT_TELEGRAM_SERVER_URL}/bot0/sendMessage`
      : ch === 'ntfy'
        ? `${DEFAULT_NTFY_SERVER_URL}/topic`
        : meta.templateUrl + 'probe'
  return matchesAllowedWebhookOrigin(probe, origins)
}

/**
 * Returns the official URL template to fill for a channel. Never copies path
 * segments or credentials from administrator prefixes.
 */
export function resolveChannelFillUrl(ch: WebhookChannel): string {
  if (ch === 'bark') {
    return 'https://api.day.app/'
  }
  return getWebhookChannelMeta(ch).templateUrl
}

/**
 * Derives the exact CORRAL_WEBHOOK_PREFIXES entry an administrator needs to
 * allow for the current channel / entered URL.
 */
export function deriveRequiredPrefix(form: WebhookFormState): string | null {
  const meta = getWebhookChannelMeta(form.channel)
  if (form.channel === 'telegram') {
    const base = normalizeBaseUrl(form.serverUrl, DEFAULT_TELEGRAM_SERVER_URL)
    if (isValidHttpUrl(base)) return `${base}/`
    return meta.defaultPrefix
  }
  if (form.channel === 'ntfy') {
    const base = normalizeBaseUrl(form.serverUrl, DEFAULT_NTFY_SERVER_URL)
    if (isValidHttpUrl(base)) return `${base}/`
    return meta.defaultPrefix
  }
  const raw = form.url.trim()
  if (raw && isValidHttpUrl(raw)) {
    try {
      const u = new URL(raw)
      const origin = `${u.protocol}//${u.host.toLowerCase()}`
      if (form.channel === 'dingtalk' && u.pathname === '/robot/send') {
        return `${origin}/robot/send`
      }
      if (form.channel === 'wecom' && u.pathname === '/cgi-bin/webhook/send') {
        return `${origin}/cgi-bin/webhook/send`
      }
      if (form.channel === 'feishu' && u.pathname.startsWith('/open-apis/bot/v2/hook/')) {
        return `${origin}/open-apis/bot/v2/hook/`
      }
      if (form.channel === 'slack' && u.pathname.startsWith('/services/')) {
        return `${origin}/services/`
      }
      if (form.channel === 'discord' && u.pathname.startsWith('/api/webhooks/')) {
        return `${origin}/api/webhooks/`
      }
      return `${origin}/`
    } catch {
      return meta.defaultPrefix
    }
  }
  return meta.defaultPrefix
}

/**
 * Builds the candidate URL for client-side CORRAL_WEBHOOK_PREFIXES matching.
 * Returns null if the user has not entered a URL yet (or is keeping a saved URL).
 */
export function buildCandidateCheckUrl(
  form: WebhookFormState,
  saved: WebhookConfigResponse | null,
): string | null {
  const sameSaved = Boolean(saved?.configured && saved.channel === form.channel)
  if (form.channel === 'telegram') {
    const rawSrv = form.serverUrl.trim()
    if (!rawSrv && sameSaved && !saved?.server_url) return null
    const base = normalizeBaseUrl(rawSrv, DEFAULT_TELEGRAM_SERVER_URL)
    if (!isValidHttpUrl(base)) return null
    const tok = form.botToken.trim() || '0'
    return `${base}/bot${tok}/sendMessage`
  }
  if (form.channel === 'ntfy') {
    const rawSrv = form.serverUrl.trim()
    if (!rawSrv && sameSaved && !saved?.server_url) return null
    const base = normalizeBaseUrl(rawSrv, DEFAULT_NTFY_SERVER_URL)
    if (!isValidHttpUrl(base)) return null
    const topic = form.topic.trim() || 'topic'
    if (!isValidNtfyTopic(topic)) return null
    return `${base}/${encodeURIComponent(topic)}`
  }
  const raw = form.url.trim()
  if (!raw) {
    // If switching to a channel with an official default prefix and nothing saved for it yet,
    // check its official availability so we can proactively inform the user if admin hasn't allowed it.
    if (!sameSaved) {
      const meta = getWebhookChannelMeta(form.channel)
      if (meta.defaultPrefix) return meta.templateUrl + 'probe'
    }
    return null
  }
  if (!isValidHttpUrl(raw)) return null
  return raw
}

export function checkWebhookFormPrefix(
  form: WebhookFormState,
  saved: WebhookConfigResponse | null,
  origins: readonly string[] | null | undefined,
  channelAllowed?: Readonly<Record<string, boolean>> | null,
): { checked: boolean; allowed: boolean; requiredPrefix: string | null } {
  const candidate = buildCandidateCheckUrl(form, saved)
  const requiredPrefix = deriveRequiredPrefix(form)
  if (!candidate) {
    return { checked: false, allowed: true, requiredPrefix }
  }
  const meta = getWebhookChannelMeta(form.channel)
  // When using a channel's default official host (no custom URL or same official host),
  // consult the authoritative server-side channel_allowed flag if available.
  if (meta.defaultPrefix && channelAllowed && typeof channelAllowed[form.channel] === 'boolean') {
    try {
      const candU = new URL(candidate)
      const defU = new URL(meta.defaultPrefix)
      if (candU.protocol === defU.protocol && candU.host.toLowerCase() === defU.host.toLowerCase()) {
        return {
          checked: true,
          allowed: Boolean(channelAllowed[form.channel]),
          requiredPrefix,
        }
      }
    } catch {
      /* fall through to origin check */
    }
  }
  return {
    checked: true,
    allowed: matchesAllowedWebhookOrigin(candidate, origins),
    requiredPrefix,
  }
}

export interface WebhookSavePayload {
  channel: WebhookChannel
  url?: string
  sign_secret?: string
  clear_secret?: boolean
  server_url?: string
  bot_token?: string
  chat_id?: string
  topic?: string
  access_token?: string
  version?: number
}

export type WebhookValidationResult =
  | { ok: true; payload: WebhookSavePayload }
  | { ok: false; errorCode: string; error: string; requiredPrefix?: string | null }

export function validateAndBuildWebhookPayload(
  form: WebhookFormState,
  saved: WebhookConfigResponse | null,
  origins: readonly string[] | null | undefined,
  channelAllowed?: Readonly<Record<string, boolean>> | null,
): WebhookValidationResult {
  const sameSaved = Boolean(saved?.configured && saved.channel === form.channel)
  const hadSecret = Boolean(sameSaved && saved?.has_secret)
  const versionField = saved && typeof saved.version === 'number' ? { version: saved.version } : {}

  if (form.channel === 'telegram') {
    const rawSrv = form.serverUrl.trim()
    const keepHiddenServer = sameSaved && !saved?.server_url && !rawSrv
    const serverUrl = keepHiddenServer ? '' : normalizeBaseUrl(rawSrv, DEFAULT_TELEGRAM_SERVER_URL)
    if (!keepHiddenServer && (!isValidHttpUrl(serverUrl) || serverUrl.includes('?') || serverUrl.includes('#'))) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
    const chatId = form.chatId.trim()
    if (!isValidTelegramChatId(chatId)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.channel.telegramChatIdRequired') }
    }
    const botToken = form.botToken.trim()
    const savedServer = saved?.server_url ? normalizeBaseUrl(saved.server_url, DEFAULT_TELEGRAM_SERVER_URL) : ''
    const serverChanged = keepHiddenServer ? false : !sameSaved || serverUrl !== savedServer
    if (!botToken) {
      if (sameSaved && hadSecret && serverChanged) {
        return { ok: false, errorCode: 'api_key_required', error: t('push.webhookSecretRequired') }
      }
      if (!sameSaved || !hadSecret) {
        return { ok: false, errorCode: 'bad_request', error: t('push.channel.telegramTokenRequired') }
      }
    } else if (!isValidTelegramToken(botToken)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.channel.telegramTokenInvalid') }
    }
    if (!keepHiddenServer) {
      const probeUrl = `${serverUrl}/bot${botToken || '0'}/sendMessage`
      const originOk = matchesAllowedWebhookOrigin(probeUrl, origins)
      const defaultBlocked =
        serverUrl.toLowerCase() === DEFAULT_TELEGRAM_SERVER_URL &&
        channelAllowed &&
        typeof channelAllowed.telegram === 'boolean' &&
        !channelAllowed.telegram
      if (!originOk || defaultBlocked) {
        const req = deriveRequiredPrefix(form)
        return {
          ok: false,
          errorCode: 'webhook_not_allowed',
          requiredPrefix: req,
          error: req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'),
        }
      }
    }
    const payload: WebhookSavePayload = {
      channel: 'telegram',
      chat_id: chatId,
      ...versionField,
    }
    if (!keepHiddenServer) payload.server_url = serverUrl
    if (botToken) payload.bot_token = botToken
    return { ok: true, payload }
  }

  if (form.channel === 'ntfy') {
    const rawSrv = form.serverUrl.trim()
    const keepHiddenServer = sameSaved && !saved?.server_url && !rawSrv
    const serverUrl = keepHiddenServer ? '' : normalizeBaseUrl(rawSrv, DEFAULT_NTFY_SERVER_URL)
    if (!keepHiddenServer && (!isValidHttpUrl(serverUrl) || serverUrl.includes('?') || serverUrl.includes('#'))) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
    const savedServer = saved?.server_url ? normalizeBaseUrl(saved.server_url, DEFAULT_NTFY_SERVER_URL) : ''
    const serverChanged = keepHiddenServer ? false : !sameSaved || serverUrl !== savedServer
    const hadTopic = Boolean(sameSaved && saved?.has_topic)
    const topic = form.topic.trim()
    if (!topic) {
      if (sameSaved && hadTopic && serverChanged) {
        return { ok: false, errorCode: 'api_key_required', error: t('push.channel.ntfyTopicRequired') }
      }
      if (!sameSaved || !hadTopic) {
        return { ok: false, errorCode: 'bad_request', error: t('push.channel.ntfyTopicInvalid') }
      }
    } else if (!isValidNtfyTopic(topic)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.channel.ntfyTopicInvalid') }
    }
    const accessToken = form.accessToken.trim()
    const endpointChanged = serverChanged || Boolean(topic)
    if (sameSaved && hadSecret && endpointChanged && !accessToken && !form.clearSecret) {
      return { ok: false, errorCode: 'api_key_required', error: t('push.webhookSecretRequired') }
    }
    if (!keepHiddenServer) {
      const finalUrl = `${serverUrl}/${encodeURIComponent(topic || 'topic')}`
      const originOk = matchesAllowedWebhookOrigin(finalUrl, origins)
      const defaultBlocked =
        serverUrl.toLowerCase() === DEFAULT_NTFY_SERVER_URL &&
        channelAllowed &&
        typeof channelAllowed.ntfy === 'boolean' &&
        !channelAllowed.ntfy
      if (!originOk || defaultBlocked) {
        const req = deriveRequiredPrefix(form)
        return {
          ok: false,
          errorCode: 'webhook_not_allowed',
          requiredPrefix: req,
          error: req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'),
        }
      }
    }
    const payload: WebhookSavePayload = {
      channel: 'ntfy',
      ...versionField,
    }
    if (!keepHiddenServer) payload.server_url = serverUrl
    if (topic) payload.topic = topic
    if (accessToken) payload.access_token = accessToken
    else if (form.clearSecret) payload.clear_secret = true
    return { ok: true, payload }
  }

  // URL-based channels (generic, bark, dingtalk, wecom, feishu, slack, discord)
  const rawUrl = form.url.replace(/[\r\n]+/g, '').trim()
  const signSecret = form.signSecret.trim()
  const supportsSign = form.channel === 'dingtalk' || form.channel === 'feishu'

  if (!rawUrl) {
    if (!sameSaved) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
    // Editing same channel without replacing URL: only meaningful when updating/clearing signing secret.
    if (!supportsSign || (!signSecret && !form.clearSecret)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
  } else {
    if (!isValidHttpUrl(rawUrl)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
    if (supportsSign && sameSaved && hadSecret && !signSecret && !form.clearSecret) {
      return { ok: false, errorCode: 'api_key_required', error: t('push.webhookSecretRequired') }
    }
    if (!matchesAllowedWebhookOrigin(rawUrl, origins)) {
      const req = deriveRequiredPrefix(form)
      return {
        ok: false,
        errorCode: 'webhook_not_allowed',
        requiredPrefix: req,
        error: req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'),
      }
    }
  }

  const payload: WebhookSavePayload = { channel: form.channel, ...versionField }
  if (rawUrl) payload.url = rawUrl
  if (supportsSign) {
    if (signSecret) payload.sign_secret = signSecret
    else if (form.clearSecret) payload.clear_secret = true
  }
  return { ok: true, payload }
}

export function buildWebhookDeletePayload(saved: WebhookConfigResponse | null): { version: number } | undefined {
  if (saved && typeof saved.version === 'number') {
    return { version: saved.version }
  }
  return undefined
}

export function formatWebhookChannelLabel(channel: string): string {
  switch (channel) {
    case 'webpush':
      return t('push.delivery.channelWebpush')
    case 'all':
      return t('push.delivery.channelAll')
    case 'generic':
      return t('push.channel.generic')
    case 'bark':
      return t('push.channel.bark')
    case 'dingtalk':
      return t('push.channel.dingtalk')
    case 'wecom':
      return t('push.channel.wecom')
    case 'feishu':
      return t('push.channel.feishu')
    case 'telegram':
      return t('push.channel.telegram')
    case 'ntfy':
      return t('push.channel.ntfy')
    case 'slack':
      return t('push.channel.slack')
    case 'discord':
      return t('push.channel.discord')
    default:
      return channel || t('push.channel.generic')
  }
}

export function formatWebhookEntrySummary(
  info: { webhooks?: boolean; webhook_configured?: boolean; webhook_channel?: string } | null | undefined,
): string | undefined {
  if (info == null) return undefined
  if (!info.webhooks) return t('settings.status.disabledByAdmin')
  if (!info.webhook_configured) return t('settings.status.unconfigured')
  return formatWebhookChannelLabel(info.webhook_channel || 'generic')
}

export function formatDeliveryStatusLabel(status: string): string {
  switch (status) {
    case 'sent':
      return t('push.delivery.statusSent')
    case 'suppressed':
      return t('push.delivery.statusSuppressed')
    case 'failed':
      return t('push.delivery.statusFailed')
    default:
      return status
  }
}

export function formatDeliveryKindLabel(kind: string): string {
  switch (kind) {
    case 'needs':
      return t('push.delivery.kindNeeds')
    case 'failed':
      return t('push.delivery.kindFailed')
    case 'done':
      return t('push.delivery.kindDone')
    case 'test':
      return t('push.delivery.kindTest')
    case 'summary':
      return t('push.delivery.kindSummary')
    case 'diagnostic':
      return t('push.delivery.kindDiagnostic')
    default:
      return kind
  }
}

export function formatDeliveryReason(status: string, reason: string): string {
  const r = reason.trim()
  if (!r) return ''
  switch (r) {
    case 'viewing':
      return t('push.delivery.reasonViewing')
    case 'disabled_by_pref':
      return t('push.delivery.reasonDisabled')
    case 'cooldown':
      return t('push.delivery.reasonCooldown')
    case 'rate_limited':
      return t('push.delivery.reasonRateLimited')
    case 'no_channel':
      return t('push.delivery.reasonNoChannel')
    case 'not_subscribed':
      return t('push.delivery.reasonNotSubscribed')
    case 'prefix_not_allowed':
      return t('push.delivery.reasonPrefixNotAllowed')
    case 'webhooks_disabled':
      return t('push.webhookDisabled')
    case 'credentials unreadable':
      return t('push.delivery.reasonCredentialsUnreadable')
    case 'timeout':
      return t('push.delivery.reasonTimeout')
    case 'canceled':
      return t('push.delivery.reasonCanceled')
    case 'tls_error':
      return t('push.delivery.reasonTlsError')
    case 'dns_error':
      return t('push.delivery.reasonDnsError')
    case 'connection_error':
      return t('push.delivery.reasonConnectionError')
    case 'redirect_blocked':
      return t('push.delivery.reasonRedirectBlocked')
    case 'invalid_config':
      return t('push.delivery.reasonInvalidConfig')
    case 'request_failed':
      return t('push.delivery.reasonRequestFailed')
    default:
      return status === 'sent' ? '' : r
  }
}

// Formats synchronous POST /api/push/test delivery results into an accurate
// user-facing status or error message (distinguishing delivered vs failed).
export function formatPushTestOutcome(
  res: PushTestResponse | null | undefined,
  target: 'all' | 'webpush' | 'webhook' = 'all',
): { text: string; error: boolean } {
  const results = Array.isArray(res?.results) ? res.results : []
  if (results.length === 0) {
    return { text: t('push.testNoChannel'), error: true }
  }
  const sent = results.filter((r) => r.status === 'sent')
  const failed = results.filter((r) => r.status === 'failed')
  const suppressed = results.filter((r) => r.status === 'suppressed')

  if (failed.length === 0 && suppressed.length === 0 && sent.length > 0) {
    if (target === 'webpush' && sent.length === 1) {
      return { text: t('push.testDeliveredDevice'), error: false }
    }
    if (sent.length === 1) {
      return {
        text: t('push.testDeliveredOne', { channel: formatWebhookChannelLabel(sent[0].channel) }),
        error: false,
      }
    }
    return { text: t('push.testDeliveredAll', { n: sent.length }), error: false }
  }

  if (sent.length === 0) {
    const first = failed[0] ?? suppressed[0]
    const chLabel = formatWebhookChannelLabel(first.channel)
    const reason = formatDeliveryReason(first.status, first.reason || '')
    if (first.status === 'suppressed') {
      return {
        text: reason ? t('push.testSuppressedWithReason', { reason }) : t('push.testNoChannel'),
        error: true,
      }
    }
    return {
      text: reason
        ? t('push.testChannelFailed', { channel: chLabel, reason })
        : t('push.testFailed'),
      error: true,
    }
  }

  const firstErr = failed[0] ?? suppressed[0]
  const chLabel = formatWebhookChannelLabel(firstErr.channel)
  const reason = formatDeliveryReason(firstErr.status, firstErr.reason || '')
  return {
    text: t(sent.length === 1 ? 'push.testPartialOne' : 'push.testPartial', {
      sent: sent.length,
      failed: failed.length + suppressed.length,
      channel: chLabel,
      reason: reason || t('push.delivery.statusFailed'),
    }),
    error: true,
  }
}
