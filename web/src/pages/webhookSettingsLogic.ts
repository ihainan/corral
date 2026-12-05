// Pure channel presets, validation, prefix matching, and delivery-log formatters
// for Notification Channels & Delivery Log settings.
// Kept React-free so web/scripts/test-notify-channels.mjs can test directly in Node.
import { t, type I18nKey } from '../i18n'
import { matchesAnyWebhookPrefix, resolveBarkWebhookPreset } from './settingsPresets'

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
  webhook_prefixes: string[]
  configured: boolean
  channel: WebhookChannel
  masked_url: string
  server_url: string
  chat_id: string
  topic: string
  has_url: boolean
  has_secret: boolean
  legacy: boolean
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

export function isWebhookChannel(v: string | null | undefined): v is WebhookChannel {
  return WEBHOOK_CHANNELS.some((c) => c.id === v)
}

export function getWebhookChannelMeta(ch: WebhookChannel): WebhookChannelMeta {
  return WEBHOOK_CHANNELS.find((c) => c.id === ch) ?? WEBHOOK_CHANNELS[0]
}

export function createInitialWebhookForm(saved: WebhookConfigResponse | null): WebhookFormState {
  const ch: WebhookChannel = saved && isWebhookChannel(saved.channel) ? saved.channel : 'generic'
  return {
    channel: ch,
    url: '',
    signSecret: '',
    clearSecret: false,
    serverUrl:
      ch === 'telegram'
        ? saved?.server_url || DEFAULT_TELEGRAM_SERVER_URL
        : ch === 'ntfy'
          ? saved?.server_url || DEFAULT_NTFY_SERVER_URL
          : '',
    botToken: '',
    chatId: ch === 'telegram' ? saved?.chat_id || '' : '',
    topic: ch === 'ntfy' ? saved?.topic || '' : '',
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
 * Checks whether a channel's default official URL matches at least one
 * administrator-allowed prefix. Official domains are NEVER auto-exempted.
 */
export function isChannelPresetAllowed(ch: WebhookChannel, prefixes: readonly string[] | null | undefined): boolean {
  if (!prefixes || prefixes.length === 0) return false
  if (ch === 'bark') return resolveBarkWebhookPreset(prefixes).available
  const meta = getWebhookChannelMeta(ch)
  if (!meta.defaultPrefix) return true
  const probe =
    ch === 'telegram'
      ? `${DEFAULT_TELEGRAM_SERVER_URL}/bot0/sendMessage`
      : ch === 'ntfy'
        ? `${DEFAULT_NTFY_SERVER_URL}/topic`
        : meta.templateUrl + 'probe'
  return matchesAnyWebhookPrefix(probe, prefixes)
}

/**
 * Returns the recommended URL template/default to fill for a channel under
 * the administrator's allowed prefixes.
 */
export function resolveChannelFillUrl(ch: WebhookChannel, prefixes: readonly string[] | null | undefined): string {
  if (ch === 'bark') {
    const bark = resolveBarkWebhookPreset(prefixes)
    return bark.available ? bark.fillUrl : 'https://api.day.app/'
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
  if (form.channel === 'telegram') {
    const base = normalizeBaseUrl(form.serverUrl, DEFAULT_TELEGRAM_SERVER_URL)
    if (!isValidHttpUrl(base)) return null
    const tok = form.botToken.trim() || '0'
    return `${base}/bot${tok}/sendMessage`
  }
  if (form.channel === 'ntfy') {
    const base = normalizeBaseUrl(form.serverUrl, DEFAULT_NTFY_SERVER_URL)
    if (!isValidHttpUrl(base)) return null
    const topic = form.topic.trim() || 'topic'
    if (!isValidNtfyTopic(topic)) return null
    return `${base}/${encodeURIComponent(topic)}`
  }
  const raw = form.url.trim()
  if (!raw) {
    // If switching to a channel with an official default prefix and nothing saved for it yet,
    // check its official prefix so we can proactively inform the user if admin hasn't allowed it.
    const sameSaved = Boolean(saved?.configured && saved.channel === form.channel)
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
  prefixes: readonly string[] | null | undefined,
): { checked: boolean; allowed: boolean; requiredPrefix: string | null } {
  const candidate = buildCandidateCheckUrl(form, saved)
  const requiredPrefix = deriveRequiredPrefix(form)
  if (!candidate) {
    return { checked: false, allowed: true, requiredPrefix }
  }
  return {
    checked: true,
    allowed: matchesAnyWebhookPrefix(candidate, prefixes),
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
}

export type WebhookValidationResult =
  | { ok: true; payload: WebhookSavePayload }
  | { ok: false; errorCode: string; error: string; requiredPrefix?: string | null }

export function validateAndBuildWebhookPayload(
  form: WebhookFormState,
  saved: WebhookConfigResponse | null,
  prefixes: readonly string[] | null | undefined,
): WebhookValidationResult {
  const sameSaved = Boolean(saved?.configured && saved.channel === form.channel)
  const hadSecret = Boolean(sameSaved && saved?.has_secret)

  if (form.channel === 'telegram') {
    const serverUrl = normalizeBaseUrl(form.serverUrl, DEFAULT_TELEGRAM_SERVER_URL)
    if (!isValidHttpUrl(serverUrl) || serverUrl.includes('?') || serverUrl.includes('#')) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
    const chatId = form.chatId.trim()
    if (!isValidTelegramChatId(chatId)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.channel.telegramChatIdRequired') }
    }
    const botToken = form.botToken.trim()
    const savedServer = normalizeBaseUrl(saved?.server_url || '', DEFAULT_TELEGRAM_SERVER_URL)
    const serverChanged = !sameSaved || serverUrl !== savedServer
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
    const probeUrl = `${serverUrl}/bot${botToken || '0'}/sendMessage`
    if (!matchesAnyWebhookPrefix(probeUrl, prefixes)) {
      const req = deriveRequiredPrefix(form)
      return {
        ok: false,
        errorCode: 'webhook_not_allowed',
        requiredPrefix: req,
        error: req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'),
      }
    }
    const payload: WebhookSavePayload = {
      channel: 'telegram',
      server_url: serverUrl,
      chat_id: chatId,
    }
    if (botToken) payload.bot_token = botToken
    return { ok: true, payload }
  }

  if (form.channel === 'ntfy') {
    const serverUrl = normalizeBaseUrl(form.serverUrl, DEFAULT_NTFY_SERVER_URL)
    if (!isValidHttpUrl(serverUrl) || serverUrl.includes('?') || serverUrl.includes('#')) {
      return { ok: false, errorCode: 'bad_request', error: t('push.webhookInvalid') }
    }
    const topic = form.topic.trim()
    if (!isValidNtfyTopic(topic)) {
      return { ok: false, errorCode: 'bad_request', error: t('push.channel.ntfyTopicInvalid') }
    }
    const accessToken = form.accessToken.trim()
    const savedServer = normalizeBaseUrl(saved?.server_url || '', DEFAULT_NTFY_SERVER_URL)
    const endpointChanged = !sameSaved || serverUrl !== savedServer || topic !== (saved?.topic || '')
    if (sameSaved && hadSecret && endpointChanged && !accessToken && !form.clearSecret) {
      return { ok: false, errorCode: 'api_key_required', error: t('push.webhookSecretRequired') }
    }
    const finalUrl = `${serverUrl}/${encodeURIComponent(topic)}`
    if (!matchesAnyWebhookPrefix(finalUrl, prefixes)) {
      const req = deriveRequiredPrefix(form)
      return {
        ok: false,
        errorCode: 'webhook_not_allowed',
        requiredPrefix: req,
        error: req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'),
      }
    }
    const payload: WebhookSavePayload = {
      channel: 'ntfy',
      server_url: serverUrl,
      topic,
    }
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
    if (!matchesAnyWebhookPrefix(rawUrl, prefixes)) {
      const req = deriveRequiredPrefix(form)
      return {
        ok: false,
        errorCode: 'webhook_not_allowed',
        requiredPrefix: req,
        error: req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'),
      }
    }
  }

  const payload: WebhookSavePayload = { channel: form.channel }
  if (rawUrl) payload.url = rawUrl
  if (supportsSign) {
    if (signSecret) payload.sign_secret = signSecret
    else if (form.clearSecret) payload.clear_secret = true
  }
  return { ok: true, payload }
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
    case 'prefix_not_allowed':
      return t('push.delivery.reasonPrefixNotAllowed')
    case 'webhooks_disabled':
      return t('push.webhookDisabled')
    case 'credentials unreadable':
      return t('push.delivery.reasonCredentialsUnreadable')
    default:
      return status === 'sent' ? '' : r
  }
}
