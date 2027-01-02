import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import {
  ArrowUpDown,
  AudioLines,
  Bell,
  BellDot,
  BellRing,
  BookOpen,
  Bot,
  CheckCircle2,
  ChevronRight,
  CircleAlert,
  CircleCheck,
  CircleHelp,
  Clipboard,
  Columns2,
  Command,
  CornerDownLeft,
  Cpu,
  Download,
  Eye,
  EyeOff,
  FileText,
  Film,
  Gauge,
  GitBranch,
  Globe,
  Hand,
  Hash,
  History,
  Image,
  Info,
  Keyboard,
  KeyRound,
  Languages,
  Layers,
  Link2,
  Lock,
  LogOut,
  MessageSquare,
  Mic,
  Minus,
  MinusCircle,
  Palette,
  PanelLeft,
  Pin,
  PinOff,
  Plug,
  Plus,
  Radio,
  RefreshCw,
  RotateCw,
  ScrollText,
  Search,
  Send,
  ServerCog,
  ShieldAlert,
  SlidersHorizontal,
  Sparkles,
  SquareTerminal,
  Terminal,
  Timer,
  Type,
  User,
  Users,
  Volume1,
  Volume2,
  Webhook,
  X,
  XCircle,
} from 'lucide-react'
import { currentPushEndpoint, disablePush, enablePush, pushState, syncPush, type PushState } from '../push'
import { setScopedLocationTitle } from '../terminal/agents'
import { api, ApiError, authGen, beginActiveUpload, errorText, hasActiveUploads, onAuthChange, type Me, type PersonalAccessToken } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { getI18nRev, getLang, hasKey, setLang, subscribeLang, t, type Lang } from '../i18n'
import { activeReloadBlocker, hasTrackedDrafts, registerDraftCheck, reloadPage } from '../leaveGuard'
import { hasActiveDownloads } from '../saveFile'
import { setPrefs, setPrefsNow, syncUserLang, usePrefs } from '../prefs'
import { triggerCorraldHintsCheck } from '../corraldApi'
import { navigate, registerNavGuard, usePath } from '../router'
import { rememberSettingsScroll, signOut, takeSettingsScroll, useSession } from '../app'
import { BackButton, Confirm, CopyButton, Dialog, Field, LoadError, useMedia, useToast } from '../components/ui'
import { CorralMascot } from '../components/CorralMascot'
import { InfoTip, Seg, Setting, SettingNavRow, Switch } from '../components/SettingsControls'
import { LlmConnectionDialog, type LlmConnectionValue } from '../components/LlmConnectionDialog'
import { ConnectionSummary } from '../components/ConnectionSummary'
import { SPEECH_PROVIDER_PRESETS, describeLlmConnection } from '../lib/llmProviders'
import { corralDocLinks } from '../lib/docLinks'
import { AppLink } from '../components/AppLink'
import { formatChangelogVersion, openAppChangelog } from '../components/ChangelogDialog'
import { isPlainPrimaryClick } from '../linkPolicy'
import {
  buildSettingsPath,
  filterSettingsNav,
  fullPageSettingsSections,
  getCatDef,
  getSubpageDef,
  isSettingItemVisible,
  isSystemSettingsSubId,
  parseSettingsPath,
  SETTINGS_CATS,
  shouldInterceptSettingsSearchShortcut,
  type SettingsCatDef,
  type SettingsCatId,
  type SettingsIconKey,
  type SettingsItemDef,
  type SettingsLinkDef,
  type SettingsSubId,
  type SettingsVisibility,
} from './settingsNav'
import { AdminSystemSettingsContent } from './AdminSystemSettings'
import { formatVersionInfo, isDisplayNameTooLong } from './pageText'
import { countActiveTokens } from './tokensLogic'
import { FONT_SIZE_PRESETS, resolveBarkWebhookPreset } from './settingsPresets'
import {
  checkWebhookFormPrefix,
  createInitialWebhookForm,
  buildWebhookDeletePayload,
  formatDeliveryKindLabel,
  formatDeliveryReason,
  formatDeliveryStatusLabel,
  formatPushTestOutcome,
  formatWebhookChannelLabel,
  formatWebhookEntrySummary,
  getWebhookChannelMeta,
  hasAnyWebhookEdits,
  isWebhookChannelOfficialBlocked,
  isWebhookFormDirty,
  resolveChannelFillUrl,
  switchWebhookChannelDraft,
  validateAndBuildWebhookPayload,
  WEBHOOK_CHANNELS,
  type PushDeliveryItem,
  type PushTestResponse,
  type WebhookChannel,
  type WebhookChannelIconKey,
  type WebhookConfigResponse,
  type WebhookDraftMap,
  type WebhookFormState,
} from './webhookSettingsLogic'
import { applyPrefsPatchWithUndo, CurrentScheme, SchemeDialog, useCurrentSchemeName } from '../terminal/SchemePicker'
import { TwoStepSetting } from './TwoStep'
import { ssoErrorText } from './Auth'
import { CustomKeysSection } from './CustomKeys'
import { playChime } from '../terminal/chime'
import { setScreenReader, useScreenReader } from '../terminal/screenReader'
import { applyTranslateConfig, beginTranslateConfigFetch, fetchUserTranslateModels, saveTranslateConfig, testTranslateConfig, TRANSLATE_LANGS, translateDisclosureHost, useTranslateConfig, type TranslateConfig, type TranslateFetchToken, type TranslateMode } from '../terminal/thoughtTranslate'
import { refreshSpeechConfig } from '../speech/api'
import {
  buildUserConnectionModelsPayload,
  buildUserConnectionSavePatch,
  buildUserConnectionTestPayload,
  createImmediatePatchQueue,
  formatTranslateEntrySummary,
  hasPersonalConnectionConfigured,
  hasUsableTranslateConnection,
  initialSelectedSource,
  needsPersonalApiKey,
  resolveTranslateUiState,
  type ImmediatePatchQueue,
} from './translateSettingsLogic'
import {
  SPEECH_TERMS_MAX_CHARS,
  buildUserSpeechConnModelsPayload,
  buildUserSpeechConnSavePayload,
  buildUserSpeechConnTestPayload,
  countSpeechTermsChars,
  formatClearPersonalSpeechResult,
  formatSpeechQuotaSummary,
  hasPersonalSpeechConnection,
  initialSpeechSelectedSource,
  mergeSpeechConnectionUpdate,
  resolveSpeechUiState,
  validateSpeechTerms,
  type SpeechLanguage,
  type UserSpeechConfig,
} from './speechSettingsLogic'
import { Avatar, AvatarTooLarge, squareAvatar } from '../components/Avatar'
import { SubscriptionsSection } from './Subscriptions'
import { AccessTokensSubpage } from './AccessTokens'
import { isBuiltin, layoutIn } from '../terminal/layout'

import {
  isDesktopSettings,
  OPEN_SETTINGS,
  openSettingsModal,
  type OpenSettingsOptions,
} from './settingsModal'

export { OPEN_SETTINGS, isDesktopSettings, openSettingsModal, type OpenSettingsOptions }

const DESKTOP_SETTINGS_MQ = '(min-width: 820px) and (min-height: 600px)'
function useDesktopSettings(): boolean {
  const [matches, setMatches] = useState(isDesktopSettings)
  useEffect(() => {
    const mq = window.matchMedia(DESKTOP_SETTINGS_MQ)
    const sync = () => setMatches(mq.matches)
    sync()
    mq.addEventListener('change', sync)
    return () => mq.removeEventListener('change', sync)
  }, [])
  return matches
}

export type { SettingsCatId, SettingsSubId } from './settingsNav'

const ROW_ICON = { size: 15, strokeWidth: 1.75, 'aria-hidden': true as const }

function renderSettingsIcon(key: SettingsIconKey, p: { size: number; strokeWidth: number; 'aria-hidden': true; className?: string }): ReactNode {
  switch (key) {
    case 'sliders':
      return <SlidersHorizontal {...p} />
    case 'bot':
      return <Bot {...p} />
    case 'bell':
      return <Bell {...p} />
    case 'terminal':
      return <SquareTerminal {...p} />
    case 'keyboard':
      return <Keyboard {...p} />
    case 'film':
      return <Film {...p} />
    case 'user':
      return <User {...p} />
    case 'gauge':
      return <Gauge {...p} />
    case 'users':
      return <Users {...p} />
    case 'scroll':
      return <ScrollText {...p} />
    case 'serverCog':
      return <ServerCog {...p} />
  }
}

// As the terminal's menu sets it (one point at a time).
const FONT_MIN = 9
const isMac = /Mac|iPhone|iPad/.test(navigator.platform)
const FONT_MAX = 28

type PushInfo = {
  enabled: boolean
  public_key?: string
  webhooks?: boolean
  webhook_origins?: string[]
  webhook_channels_allowed?: Record<string, boolean>
  webhook_configured?: boolean
  webhook_channel?: string
  webhook_masked_url?: string
  devices?: { id: number; user_agent: string; created_at: number }[]
}

// What the notification section shows: a server-side reason it cannot work,
// a browser state, or "registered" only once the server has confirmed it.
type PushView = PushState | 'loading' | 'load-failed' | 'unregistered'

function usePushInfo() {
  const [info, setInfo] = useState<PushInfo | null>(null)
  const infoRef = useRef<PushInfo | null>(null)
  const [view, setView] = useState<PushView>('loading')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const ctlRef = useRef<LoadRetryController | null>(null)

  const refresh = useCallback(() => {
    setError('')
    ctlRef.current?.retryNow()
  }, [])
  const reload = useCallback(() => {
    setError('')
    ctlRef.current?.reload()
  }, [])

  useEffect(() => {
    let alive = true
    const ctl = createLoadRetryController<PushInfo>({
      load: (signal) => api<PushInfo>('GET', '/api/push', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => infoRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (i) => {
        if (!i || typeof i !== 'object' || typeof i.enabled !== 'boolean') throw new Error('invalid push payload')
        infoRef.current = i
        setInfo(i)
        if (!i.enabled) {
          setView('off')
          return
        }
        void pushState()
          .catch((): PushState => 'unsupported')
          .then(async (st) => {
            if (!alive) return
            // A subscription that exists in the browser but not on the server for
            // this account would never deliver, so confirm it before saying "on".
            if (st === 'on' && !(await syncPush())) {
              if (alive) setView('unregistered')
              return
            }
            if (alive) setView(st)
          })
      },
      onError: ({ initial }) => {
        if (initial) setView('load-failed')
      },
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      alive = false
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [])

  const run = useCallback(async (fn: () => Promise<unknown>, failText: string) => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await fn()
    } catch (e) {
      setError(failText + (e instanceof Error && e.message ? ' ' + errorText(e) : ''))
    } finally {
      setBusy(false)
    }
  }, [busy])

  return { info, view, busy, error, refresh, reload, run }
}

function useSearchItemFocus(
  containerRef: React.RefObject<HTMLElement | null>,
  targetItemId: string | null,
  onConsumed: () => void,
  deps: unknown[],
) {
  useEffect(() => {
    if (!targetItemId) return
    const root = containerRef.current ?? document
    const find = () => root.querySelector<HTMLElement>(`[data-setting-item="${targetItemId}"]`)
    let clearTimer: number | undefined
    let stopTimer: number | undefined
    let obs: MutationObserver | null = null
    const highlight = (el: HTMLElement) => {
      const reduced = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
      el.scrollIntoView({ behavior: reduced ? 'auto' : 'smooth', block: 'center' })
      el.classList.remove('is-search-hit')
      void el.offsetWidth
      el.classList.add('is-search-hit')
      clearTimer = window.setTimeout(() => el.classList.remove('is-search-hit'), 1800)
      onConsumed()
    }
    const immediate = find()
    if (immediate) {
      highlight(immediate)
      return () => {
        if (clearTimer !== undefined) window.clearTimeout(clearTimer)
      }
    }
    if (typeof MutationObserver !== 'undefined') {
      obs = new MutationObserver(() => {
        const found = find()
        if (!found) return
        obs?.disconnect()
        obs = null
        if (stopTimer !== undefined) window.clearTimeout(stopTimer)
        highlight(found)
      })
      obs.observe(root === document ? document.body : root, { childList: true, subtree: true })
      stopTimer = window.setTimeout(() => {
        obs?.disconnect()
        obs = null
      }, 3000)
    }
    return () => {
      obs?.disconnect()
      if (clearTimer !== undefined) window.clearTimeout(clearTimer)
      if (stopTimer !== undefined) window.clearTimeout(stopTimer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [targetItemId, ...deps])
}

type ImmediateTranslatePatch = {
  enabled?: boolean
  mode?: TranslateMode
  target_lang?: string
  aux_source?: 'org' | 'user'
}

function TranslateSettingsCard({ onDirty }: { onDirty: (d: boolean) => void }) {
  const toast = useToast()
  const { config, refresh } = useTranslateConfig({ autoFetch: false })
  const [enabled, setEnabled] = useState<boolean>(() => Boolean(config?.enabled))
  const [mode, setMode] = useState<TranslateMode>(() => (config?.mode === 'summarize' ? 'summarize' : 'translate'))
  const [targetLang, setTargetLang] = useState<string>(() => config?.target_lang || 'zh-CN')
  const [auxSource, setAuxSource] = useState<'org' | 'user'>(() => initialSelectedSource(config))
  const [connOpen, setConnOpen] = useState(false)
  const [connDirty, setConnDirty] = useState(false)
  const lastConfigRef = useRef<TranslateConfig | null>(null)
  const batchAuxSourceTouchedRef = useRef(false)
  const toastRef = useRef(toast)
  toastRef.current = toast
  const refreshRef = useRef(refresh)
  refreshRef.current = refresh
  const modeId = useId()
  const langId = useId()
  const srcId = useId()
  const orgModelId = useId()
  const userConnId = useId()

  const syncFromConfig = (cfg: TranslateConfig | null, forceSource = false) => {
    if (!cfg) return
    const prev = lastConfigRef.current
    lastConfigRef.current = cfg
    setEnabled(Boolean(cfg.enabled))
    setMode(cfg.mode === 'summarize' ? 'summarize' : 'translate')
    setTargetLang(cfg.target_lang || 'zh-CN')
    if (
      forceSource ||
      !prev ||
      prev.org_aux?.configured !== cfg.org_aux?.configured ||
      prev.org_aux?.allow_user !== cfg.org_aux?.allow_user ||
      prev.active_source !== cfg.active_source
    ) {
      setAuxSource(initialSelectedSource(cfg))
    }
  }

  const queueRef = useRef<ImmediatePatchQueue<ImmediateTranslatePatch> | null>(null)
  if (!queueRef.current) {
    queueRef.current = createImmediatePatchQueue<ImmediateTranslatePatch, TranslateConfig>({
      send: (patch) => saveTranslateConfig(patch),
      onSuccess: (saved, patch, meta) => {
        if (patch.aux_source !== undefined) {
          batchAuxSourceTouchedRef.current = true
        }
        if (patch.enabled !== undefined && meta.pendingPatch?.enabled === undefined) {
          if (needsPersonalApiKey(saved)) {
            toastRef.current(t('convo.translate.needKey'))
          } else {
            toastRef.current(t(saved.enabled ? 'convo.translate.enabled' : 'convo.translate.disabled'))
          }
        }
        if (meta.idle) {
          const forceSource = batchAuxSourceTouchedRef.current
          batchAuxSourceTouchedRef.current = false
          syncFromConfig(saved, forceSource)
        } else {
          lastConfigRef.current = saved
        }
      },
      onError: (err, meta) => {
        const touchedSource =
          batchAuxSourceTouchedRef.current ||
          meta.failedPatch.aux_source !== undefined ||
          meta.droppedPatch?.aux_source !== undefined
        batchAuxSourceTouchedRef.current = false
        const serverCfg = lastConfigRef.current
        if (serverCfg) {
          setEnabled(Boolean(serverCfg.enabled))
          setMode(serverCfg.mode === 'summarize' ? 'summarize' : 'translate')
          setTargetLang(serverCfg.target_lang || 'zh-CN')
          if (touchedSource) {
            setAuxSource(initialSelectedSource(serverCfg))
          }
        }
        toastRef.current(errorText(err), true)
        void refreshRef.current()
      },
    })
  }

  useEffect(() => onDirty(connDirty), [connDirty, onDirty])
  useEffect(() => () => onDirty(false), [onDirty])
  const translateLoadedRef = useRef(config !== null)
  translateLoadedRef.current = config !== null
  useEffect(() => {
    let reqToken: TranslateFetchToken = beginTranslateConfigFetch()
    const ctl = createLoadRetryController<TranslateConfig>({
      load: (signal) => {
        reqToken = beginTranslateConfigFetch()
        return api<TranslateConfig>('GET', '/api/me/translate', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true })
      },
      hasData: () => translateLoadedRef.current,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (c) => {
        if (!c || typeof c !== 'object') throw new Error('invalid translate payload')
        translateLoadedRef.current = true
        applyTranslateConfig(c, reqToken)
      },
      onError: () => {},
    })
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => unbind()
  }, [])
  useEffect(() => () => queueRef.current?.reset(), [])

  useEffect(() => {
    if (!config) return
    if (queueRef.current?.isBusy()) {
      lastConfigRef.current = config
      return
    }
    syncFromConfig(config, false)
  }, [config])

  const ui = resolveTranslateUiState(config, auxSource)
  const personalConfigured = hasPersonalConnectionConfigured(config)
  const usableConnection = hasUsableTranslateConnection(config, auxSource)
  const disclosureHost = translateDisclosureHost(config, ui.selectedSource)
  const personalSummary = describeLlmConnection({
    baseUrl: config?.base_url,
    model: config?.model,
    scope: 'user',
    lang: getLang(),
    customLabel: t('llm.conn.custom'),
  })

  const toggleEnabled = (next: boolean) => {
    setEnabled(next)
    void queueRef.current?.enqueue({ enabled: next })
  }

  const handleModeChange = (next: TranslateMode) => {
    if (next === mode) return
    setMode(next)
    void queueRef.current?.enqueue({ mode: next })
  }

  const handleTargetLangChange = (next: string) => {
    if (next === targetLang) return
    setTargetLang(next)
    void queueRef.current?.enqueue({ target_lang: next })
  }

  const handleSourceChange = (next: 'org' | 'user') => {
    setAuxSource(next)
    if (next === 'org') {
      void queueRef.current?.enqueue({ aux_source: 'org' })
    } else if (personalConfigured) {
      void queueRef.current?.enqueue({ aux_source: 'user' })
    }
  }

  const handleConnSave = async (val: LlmConnectionValue) => {
    const saved = await saveTranslateConfig(buildUserConnectionSavePatch(val))
    syncFromConfig(saved, true)
    toast(t('settings.saved'))
  }

  const handleConnTest = async (val: LlmConnectionValue) => {
    return testTranslateConfig(buildUserConnectionTestPayload(config, val))
  }

  const handleConnFetchModels = async (val: { baseUrl: string; apiKey: string; clearKey?: boolean; signal?: AbortSignal }) => {
    return fetchUserTranslateModels(buildUserConnectionModelsPayload(val), val.signal)
  }

  return (
    <section className="section" data-settings-translate="" data-setting-item="translate">
      <div className="sm-sec-head">
        <h2>{t('settings.translate')}</h2>
        {ui.badgeText && (
          <span className={'sm-badge' + (ui.badgeTone === 'warn' ? ' is-warn' : ui.badgeTone === 'accent' ? ' is-accent' : '')}>
            {ui.badgeText}
          </span>
        )}
      </div>
      <div className="settings-group">
        <Switch
          label={t('settings.translateEnable')}
          hint={
            usableConnection
              ? t('settings.translateEnableHint')
              : ui.locked
                ? t('settings.translateNeedOrgConnectionHint')
                : t('settings.translateNeedConnectionHint')
          }
          icon={<Sparkles {...ROW_ICON} />}
          checked={enabled}
          disabled={!usableConnection && !enabled}
          onChange={toggleEnabled}
        />
        {enabled && (
          <div className="sm-aux-note" role="note" data-translate-disclosure="">
            <Info size={14} aria-hidden="true" />
            <div className="sm-aux-note-body">
              <p className="sm-aux-note-desc">
                {disclosureHost
                  ? t('settings.translateDataDisclosureHost', { host: disclosureHost })
                  : t('settings.translateDataDisclosureGeneric')}
              </p>
            </div>
          </div>
        )}
        <Setting
          label={t('settings.translateMode')}
          hint={t(mode === 'summarize' ? 'settings.translateModeSummarizeHint' : 'settings.translateModeTranslateHint')}
          icon={<Columns2 {...ROW_ICON} />}
          id={modeId}
        >
          <Seg
            labelledBy={modeId}
            value={mode}
            options={[['translate', t('settings.translateModeTranslate')], ['summarize', t('settings.translateModeSummarize')]]}
            onChange={handleModeChange}
          />
        </Setting>
        <Setting label={t('settings.translateLang')} icon={<Globe {...ROW_ICON} />} id={langId}>
          <select
            className="input sm-select"
            aria-labelledby={langId}
            value={targetLang}
            onChange={(e) => handleTargetLangChange(e.target.value)}
          >
            {TRANSLATE_LANGS.map((l) => (
              <option key={l.code} value={l.code}>{l.label}</option>
            ))}
          </select>
        </Setting>

        {ui.showSourceSelector && (
          <Setting
            label={t('settings.translateSource')}
            hint={ui.activeLabel || undefined}
            icon={<Cpu {...ROW_ICON} />}
            id={srcId}
          >
            <Seg
              labelledBy={srcId}
              value={ui.selectedSource}
              options={[
                ['org', t('settings.translateSourceOrg')],
                ['user', t('settings.translateSourceUser')],
              ]}
              onChange={handleSourceChange}
            />
          </Setting>
        )}

        {ui.locked && (
          <div className={'sm-aux-note' + (ui.showLockedUnconfigured ? ' is-warn' : '')} role="note">
            <Lock size={14} aria-hidden="true" />
            <div className="sm-aux-note-body">
              <div className="sm-aux-note-title">{t('settings.translateLockedByAdmin')}</div>
              <p className="sm-aux-note-desc">
                {ui.showLockedUnconfigured
                  ? t('settings.translateLockedUnconfigured')
                  : t('settings.translateLockedHint')}
              </p>
              {ui.activeLabel && <p className="sm-aux-note-active">{ui.activeLabel}</p>}
            </div>
          </div>
        )}

        {ui.showOrgModelRow && (
          <Setting
            label={t('settings.translateOrgModelLabel')}
            hint={ui.locked ? undefined : t('settings.translateOrgModelHint')}
            icon={<Cpu {...ROW_ICON} />}
            id={orgModelId}
          >
            <span className="sm-aux-model mono" aria-labelledby={orgModelId}>
              {ui.orgModel}
            </span>
          </Setting>
        )}

        {ui.showPersonalForm && (
          <Setting
            label={t('settings.translateUserConnLabel')}
            icon={<Plug {...ROW_ICON} />}
            hint={
              personalSummary.configured ? (
                <ConnectionSummary summary={personalSummary} hasKey={Boolean(config?.has_key)} />
              ) : (
                t('settings.translateUserConnUnset')
              )
            }
            id={userConnId}
          >
            <button
              type="button"
              className="btn user-aux-edit-btn"
              aria-labelledby={userConnId}
              onClick={() => setConnOpen(true)}
            >
              {t(personalSummary.configured ? 'settings.translateUserConnEdit' : 'settings.translateUserConnSetup')}
            </button>
          </Setting>
        )}
      </div>

      {connOpen && (
        <LlmConnectionDialog
          scope="user"
          title={t('settings.translateUserConnTitle')}
          subtitle={t('settings.translateUserConnSub')}
          initialBaseUrl={config?.base_url || ''}
          initialModel={config?.model || ''}
          hasSavedKey={!!config?.has_key}
          canClearKey={!!config?.has_key}
          onSave={handleConnSave}
          onTest={handleConnTest}
          onFetchModels={handleConnFetchModels}
          onDirty={setConnDirty}
          onClose={() => setConnOpen(false)}
        />
      )}
    </section>
  )
}

function SpeechSubpage({ onDirty }: { onDirty?: (dirty: boolean) => void }) {
  const toast = useToast()
  const [config, setConfig] = useState<UserSpeechConfig | null>(null)
  const [failed, setFailed] = useState(false)
  const [draftSource, setDraftSource] = useState<'org' | 'user'>('org')
  const [language, setLanguage] = useState<SpeechLanguage>('auto')
  const [terms, setTerms] = useState('')
  const [termsErr, setTermsErr] = useState('')
  const [savingSource, setSavingSource] = useState(false)
  const [savingPrefs, setSavingPrefs] = useState(false)
  const [clearingConn, setClearingConn] = useState(false)
  const [clearAsk, setClearAsk] = useState(false)
  const [connOpen, setConnOpen] = useState(false)
  const [connDirty, setConnDirty] = useState(false)
  const termsRef = useRef(terms)
  termsRef.current = terms
  const termsErrRef = useRef(termsErr)
  termsErrRef.current = termsErr
  const languageRef = useRef(language)
  languageRef.current = language

  const srcId = useId()
  const orgModelId = useId()
  const userConnId = useId()
  const langId = useId()
  const termsId = useId()

  const applyConfig = useCallback((cfg: UserSpeechConfig) => {
    setConfig(cfg)
    setFailed(false)
    setDraftSource(initialSpeechSelectedSource(cfg))
    setLanguage(cfg.language || 'auto')
    setTerms(cfg.terms || '')
    setTermsErr('')
  }, [])

  const applyConnectionConfig = useCallback((cfg: UserSpeechConfig) => {
    setConfig(cfg)
    setFailed(false)
    const merged = mergeSpeechConnectionUpdate(
      { terms: termsRef.current, termsErr: termsErrRef.current, language: languageRef.current },
      cfg,
    )
    setDraftSource(merged.draftSource)
  }, [])

  const configRef = useRef<UserSpeechConfig | null>(null)
  configRef.current = config
  const termsDirtyRef = useRef(false)
  const applyConfigRef = useRef(applyConfig)
  applyConfigRef.current = applyConfig
  const speechCtlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    speechCtlRef.current?.retryNow()
  }, [])

  useEffect(() => {
    const ctl = createLoadRetryController<UserSpeechConfig>({
      load: (signal) => api<UserSpeechConfig>('GET', '/api/speech/user-connection', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => configRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (res) => {
        if (!res || typeof res !== 'object') throw new Error('invalid speech payload')
        configRef.current = res
        if (termsDirtyRef.current) {
          setConfig(res)
          setFailed(false)
        } else {
          applyConfigRef.current(res)
        }
      },
      onError: () => setFailed(true),
    })
    speechCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (speechCtlRef.current === ctl) speechCtlRef.current = null
    }
  }, [])

  const ui = resolveSpeechUiState(config, draftSource)
  const personalConfigured = hasPersonalSpeechConnection(config)
  const personalSummary = describeLlmConnection({
    baseUrl: config?.base_url,
    model: config?.model,
    scope: 'user',
    lang: getLang(),
    customLabel: t('llm.conn.custom'),
    presets: SPEECH_PROVIDER_PRESETS,
  })

  const termsCount = countSpeechTermsChars(terms)
  const termsOverLimit = termsCount > SPEECH_TERMS_MAX_CHARS
  const termsDirty = config !== null && terms.trim() !== (config.terms || '').trim()
  termsDirtyRef.current = termsDirty

  useEffect(() => {
    onDirty?.(termsDirty || connDirty)
  }, [termsDirty, connDirty, onDirty])
  useEffect(() => () => onDirty?.(false), [onDirty])

  const handleSourceChange = async (next: 'org' | 'user') => {
    setDraftSource(next)
    if (next === 'user' && !personalConfigured) {
      return
    }
    setSavingSource(true)
    try {
      const saved = await api<UserSpeechConfig>('PUT', '/api/speech/user-connection', { source: next })
      configRef.current = saved
      applyConnectionConfig(saved)
      speechCtlRef.current?.markLoaded()
      void refreshSpeechConfig({ broadcast: true })
    } catch (err) {
      toast(errorText(err), true)
      if (config) setDraftSource(initialSpeechSelectedSource(config))
    } finally {
      setSavingSource(false)
    }
  }

  const handleConnSave = async (val: LlmConnectionValue) => {
    const saved = await api<UserSpeechConfig>(
      'PUT',
      '/api/speech/user-connection',
      buildUserSpeechConnSavePayload(val),
    )
    configRef.current = saved
    applyConnectionConfig(saved)
    speechCtlRef.current?.markLoaded()
    void refreshSpeechConfig({ broadcast: true })
    toast(t('settings.saved'))
  }

  const handleConnTest = async (val: LlmConnectionValue) => {
    return api<{ ok: boolean; latency_ms?: number; sample?: string }>(
      'POST',
      '/api/speech/user-connection/test',
      buildUserSpeechConnTestPayload(val),
    )
  }

  const handleConnFetchModels = async (val: { baseUrl: string; apiKey: string; clearKey?: boolean; signal?: AbortSignal }) => {
    const res = await api<{ models: { id: string }[] }>(
      'POST',
      '/api/speech/user-connection/models',
      buildUserSpeechConnModelsPayload(val),
      { signal: val.signal },
    )
    return (res.models ?? []).map((m) => m.id)
  }

  const handleClearPersonal = async () => {
    if (clearingConn) return
    setClearingConn(true)
    try {
      const saved = await api<UserSpeechConfig>('DELETE', '/api/speech/user-connection')
      configRef.current = saved
      applyConnectionConfig(saved)
      speechCtlRef.current?.markLoaded()
      void refreshSpeechConfig({ broadcast: true })
      toast(formatClearPersonalSpeechResult(saved))
    } catch (err) {
      toast(errorText(err), true)
      throw err
    } finally {
      setClearingConn(false)
    }
  }

  const handleLanguageChange = async (next: SpeechLanguage) => {
    if (next === language) return
    const prev = language
    setLanguage(next)
    try {
      const res = await api<{ language: SpeechLanguage; terms: string }>('PUT', '/api/speech/prefs', {
        language: next,
      })
      setConfig((c) => {
        const updated = c ? { ...c, language: res.language } : c
        configRef.current = updated
        return updated
      })
      speechCtlRef.current?.markLoaded()
      void refreshSpeechConfig({ broadcast: true })
      toast(t('settings.speech.langSaved'))
    } catch (err) {
      setLanguage(prev)
      toast(errorText(err), true)
    }
  }

  const handleSaveTerms = async (e: FormEvent) => {
    e.preventDefault()
    if (savingPrefs || !termsDirty) return
    const check = validateSpeechTerms(terms)
    if (!check.ok) {
      setTermsErr(check.error)
      return
    }
    setSavingPrefs(true)
    setTermsErr('')
    try {
      const res = await api<{ language: SpeechLanguage; terms: string }>('PUT', '/api/speech/prefs', {
        language,
        terms: check.value,
      })
      setTerms(res.terms)
      setConfig((c) => {
        const updated = c ? { ...c, language: res.language, terms: res.terms } : c
        configRef.current = updated
        return updated
      })
      speechCtlRef.current?.markLoaded()
      void refreshSpeechConfig({ broadcast: true })
      toast(t('settings.speech.prefsSaved'))
    } catch (err) {
      setTermsErr(errorText(err))
      toast(errorText(err), true)
    } finally {
      setSavingPrefs(false)
    }
  }

  if (config === null && failed) {
    return <LoadError onRetry={load} />
  }
  if (config === null) {
    return <p className="loading">{t('common.loading')}</p>
  }

  const quotaText = formatSpeechQuotaSummary(config.used_today_seconds, config.daily_quota_seconds)
  const insecureContext = typeof window !== 'undefined' && !window.isSecureContext

  return (
    <>
      {failed && <LoadError onRetry={load} />}
      <section className="section" data-settings-speech="">
        <div className="sm-sec-head">
          <h2>{t('settings.speech.title')}</h2>
          {ui.badgeText && (
            <span className={'sm-badge' + (ui.badgeTone === 'warn' ? ' is-warn' : ui.badgeTone === 'accent' ? ' is-accent' : '')}>
              {ui.badgeText}
            </span>
          )}
        </div>
        <div className="settings-group">
          {insecureContext && (
            <div className="sm-aux-note is-warn" role="note" data-speech-https-note="">
              <Info size={14} aria-hidden="true" />
              <div className="sm-aux-note-body">
                <div className="sm-aux-note-title">{t('settings.speech.httpsRequiredTitle')}</div>
                <p className="sm-aux-note-desc">{t('settings.speech.httpsRequiredHint')}</p>
              </div>
            </div>
          )}
          {ui.showSourceSelector && (
            <Setting
              label={t('settings.speech.source')}
              hint={ui.activeLabel || undefined}
              icon={<Cpu {...ROW_ICON} />}
              id={srcId}
              itemId="speechSource"
            >
              <Seg
                labelledBy={srcId}
                value={ui.selectedSource}
                options={[
                  ['org', t('settings.speech.sourceOrg')],
                  ['user', t('settings.speech.sourceUser')],
                ]}
                onChange={(v) => {
                  if (!savingSource) void handleSourceChange(v)
                }}
              />
            </Setting>
          )}

          {ui.locked && (
            <div className={'sm-aux-note' + (ui.showLockedUnconfigured ? ' is-warn' : '')} role="note">
              <Lock size={14} aria-hidden="true" />
              <div className="sm-aux-note-body">
                <div className="sm-aux-note-title">{t('settings.speech.lockedByAdmin')}</div>
                <p className="sm-aux-note-desc">
                  {ui.showLockedUnconfigured
                    ? t('settings.speech.lockedUnconfigured')
                    : t('settings.speech.lockedHint')}
                </p>
                {ui.activeLabel && <p className="sm-aux-note-active">{ui.activeLabel}</p>}
              </div>
            </div>
          )}

          {ui.showOrgUnconfiguredHint && (
            <div className="sm-aux-note" role="note">
              <Info size={14} aria-hidden="true" />
              <div className="sm-aux-note-body">
                <p className="sm-aux-note-desc">{t('settings.speech.orgUnconfiguredHint')}</p>
              </div>
            </div>
          )}

          {ui.showOrgModelRow && (
            <Setting
              className="speech-org-row"
              label={t('settings.speech.orgModelLabel')}
              hint={ui.activeSource === 'org' ? `${t('settings.speech.orgModelHint')} · ${quotaText}` : t('settings.speech.orgModelHint')}
              icon={<Mic {...ROW_ICON} />}
              id={orgModelId}
            >
              <span className="sm-aux-model mono" aria-labelledby={orgModelId}>
                {ui.orgProviderLabel ? `${ui.orgProviderLabel} · ${ui.orgModel}` : ui.orgModel}
              </span>
            </Setting>
          )}

          {ui.showPersonalForm && (
            <Setting
              label={t('settings.speech.userConnLabel')}
              icon={<Plug {...ROW_ICON} />}
              itemId="speechSource"
              hint={
                personalSummary.configured ? (
                  <ConnectionSummary summary={personalSummary} hasKey={Boolean(config.has_key)} />
                ) : (
                  t('settings.speech.userConnUnset')
                )
              }
              id={userConnId}
            >
              <div className="speech-conn-acts">
                <button
                  type="button"
                  className="btn user-aux-edit-btn"
                  aria-labelledby={userConnId}
                  onClick={() => setConnOpen(true)}
                >
                  {t(personalSummary.configured ? 'settings.speech.userConnEdit' : 'settings.speech.userConnSetup')}
                </button>
                {personalSummary.configured && (
                  <button
                    type="button"
                    className="btn btn-danger"
                    disabled={clearingConn}
                    onClick={() => setClearAsk(true)}
                  >
                    {t('settings.speech.userConnClear')}
                  </button>
                )}
              </div>
            </Setting>
          )}
        </div>
      </section>

      <section className="section">
        <h2>{t('settings.speech.prefsTitle')}</h2>
        <form className="settings-group" onSubmit={(e) => void handleSaveTerms(e)} noValidate>
          <Setting
            label={t('settings.speech.language')}
            hint={t('settings.speech.languageHint')}
            icon={<Languages {...ROW_ICON} />}
            id={langId}
            itemId="speechLanguage"
          >
            <Seg
              labelledBy={langId}
              value={language}
              options={[
                ['auto', t('settings.speech.langAuto')],
                ['zh', t('settings.speech.langZh')],
                ['en', t('settings.speech.langEn')],
              ]}
              onChange={(v) => void handleLanguageChange(v)}
            />
          </Setting>
          <Setting
            className="speech-terms-row"
            label={t('settings.speech.terms')}
            hint={t('settings.speech.termsHint')}
            icon={<FileText {...ROW_ICON} />}
            labelFor={termsId}
            itemId="speechTerms"
            stack
          >
            <div className="speech-terms-wrap">
              <textarea
                id={termsId}
                className="input speech-terms-input"
                rows={4}
                value={terms}
                placeholder={t('settings.speech.termsPlaceholder')}
                aria-invalid={termsOverLimit || !!termsErr ? true : undefined}
                onChange={(e) => {
                  const next = e.target.value
                  setTerms(next)
                  if (countSpeechTermsChars(next) > SPEECH_TERMS_MAX_CHARS) {
                    setTermsErr(t('settings.speech.termsTooLong'))
                  } else {
                    setTermsErr('')
                  }
                }}
              />
              <div className="speech-terms-foot">
                <span className={'speech-terms-count tnum' + (termsOverLimit ? ' is-over' : '')}>
                  {t('settings.speech.termsCount', { n: termsCount })}
                </span>
                <button
                  type="submit"
                  className="btn btn-primary"
                  disabled={savingPrefs || !termsDirty || termsOverLimit}
                >
                  {savingPrefs ? t('common.saving') : t('settings.speech.savePrefs')}
                </button>
              </div>
              {termsErr && (
                <p className="field-err speech-terms-err" role="alert">
                  {termsErr}
                </p>
              )}
            </div>
          </Setting>
        </form>
      </section>

      {connOpen && (
        <LlmConnectionDialog
          scope="user"
          presets={SPEECH_PROVIDER_PRESETS}
          icon={<Mic size={18} />}
          modelHint={t('admin.sysSettings.speechConn.modelHint')}
          title={t('settings.speech.userConnTitle')}
          subtitle={t('settings.speech.userConnSub')}
          initialBaseUrl={config.base_url || ''}
          initialModel={config.model || ''}
          hasSavedKey={Boolean(config.has_key)}
          canClearKey={Boolean(config.has_key)}
          onSave={handleConnSave}
          onTest={handleConnTest}
          onFetchModels={handleConnFetchModels}
          onDirty={setConnDirty}
          onClose={() => setConnOpen(false)}
        />
      )}
      {clearAsk && (
        <Confirm
          title={t('settings.speech.clearTitle')}
          body={t('settings.speech.clearBody')}
          confirm={t('settings.speech.userConnClear')}
          danger
          onConfirm={handleClearPersonal}
          onClose={() => setClearAsk(false)}
        />
      )}
    </>
  )
}

function webhookChannelIcon(iconKey: WebhookChannelIconKey): ReactNode {
  switch (iconKey) {
    case 'bellRing':
      return <BellRing {...ROW_ICON} />
    case 'messageSquare':
      return <MessageSquare {...ROW_ICON} />
    case 'send':
      return <Send {...ROW_ICON} />
    case 'radio':
      return <Radio {...ROW_ICON} />
    case 'hash':
      return <Hash {...ROW_ICON} />
    default:
      return <Webhook {...ROW_ICON} />
  }
}

function WebhookSubpage({ push, onDirty }: { push: ReturnType<typeof usePushInfo>; onDirty?: (dirty: boolean) => void }) {
  const toast = useToast()
  const urlId = useId()
  const signSecretId = useId()
  const serverUrlId = useId()
  const botTokenId = useId()
  const chatIdInputId = useId()
  const topicId = useId()
  const accessTokenId = useId()
  const urlInputRef = useRef<HTMLInputElement>(null)

  const [saved, setSaved] = useState<WebhookConfigResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [loadFailed, setLoadFailed] = useState(false)
  const [form, setForm] = useState<WebhookFormState>(() => createInitialWebhookForm(null))
  const [drafts, setDrafts] = useState<WebhookDraftMap>({})
  const [busy, setBusy] = useState(false)
  const [testBusy, setTestBusy] = useState(false)
  const [deleteAsk, setDeleteAsk] = useState(false)
  const [err, setErr] = useState('')

  const savedRef = useRef<WebhookConfigResponse | null>(null)
  savedRef.current = saved
  const hasEditsRef = useRef(false)
  const webhookCtlRef = useRef<LoadRetryController | null>(null)

  const loadConfig = useCallback(() => {
    if (savedRef.current === null) setLoading(true)
    setLoadFailed(false)
    webhookCtlRef.current?.retryNow()
  }, [])
  const reloadConfig = useCallback(() => {
    setLoadFailed(false)
    webhookCtlRef.current?.reload()
  }, [])

  useEffect(() => {
    const ctl = createLoadRetryController<WebhookConfigResponse>({
      load: (signal) => api<WebhookConfigResponse>('GET', '/api/push/webhook', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => savedRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (cfg) => {
        if (!cfg || typeof cfg !== 'object') throw new Error('invalid webhook payload')
        savedRef.current = cfg
        setSaved(cfg)
        if (!hasEditsRef.current) {
          setForm(createInitialWebhookForm(cfg))
          setDrafts({})
        }
        setLoadFailed(false)
        setLoading(false)
      },
      onError: () => {
        setLoadFailed(true)
        setLoading(false)
      },
    })
    webhookCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (webhookCtlRef.current === ctl) webhookCtlRef.current = null
    }
  }, [])

  const info = push.info
  const origins = saved?.webhook_origins ?? info?.webhook_origins ?? []
  const channelAllowed = saved?.channel_allowed ?? info?.webhook_channels_allowed
  const webhooksEnabled = Boolean(info?.webhooks)
  const barkPreset = webhooksEnabled
    ? resolveBarkWebhookPreset(origins)
    : { available: false as const, mode: 'unavailable' as const, fillUrl: null, matchedPrefix: null }

  const channelMeta = getWebhookChannelMeta(form.channel)
  const sameSavedChannel = Boolean(saved?.configured && saved.channel === form.channel)
  const hasSavedTopic = Boolean(sameSavedChannel && saved?.has_topic)
  const hasSavedSecret = Boolean(sameSavedChannel && saved?.has_secret)
  const prefixCheck = checkWebhookFormPrefix(form, saved, origins, channelAllowed)
  const formDirty = isWebhookFormDirty(form, saved)
  const anyDirty = hasAnyWebhookEdits(form, drafts, saved)
  hasEditsRef.current = anyDirty
  const saveBlocked = prefixCheck.checked && !prefixCheck.allowed
  const currentChannelOfficialBlocked = isWebhookChannelOfficialBlocked(form.channel, webhooksEnabled, origins, channelAllowed)

  useEffect(() => {
    onDirty?.(anyDirty)
  }, [anyDirty, onDirty])
  useEffect(() => () => onDirty?.(false), [onDirty])

  const selectChannel = (ch: WebhookChannel) => {
    setErr('')
    if (form.channel === ch) return
    const nextState = switchWebhookChannelDraft(form, ch, drafts, saved)
    setForm(nextState.form)
    setDrafts(nextState.drafts)
  }

  const applyChannelTemplate = () => {
    const fillUrl =
      form.channel === 'bark' && barkPreset.available
        ? barkPreset.fillUrl
        : resolveChannelFillUrl(form.channel)
    if (!fillUrl) return
    setErr('')
    if (form.channel === 'telegram' || form.channel === 'ntfy') {
      setForm((prev) => ({ ...prev, serverUrl: fillUrl }))
      return
    }
    setForm((prev) => ({ ...prev, url: fillUrl }))
    requestAnimationFrame(() => {
      const el = urlInputRef.current
      if (!el) return
      el.focus()
      el.setSelectionRange(fillUrl.length, fillUrl.length)
    })
  }

  const handleSave = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || !formDirty || saveBlocked) return
    const res = validateAndBuildWebhookPayload(form, saved, origins, channelAllowed)
    if (!res.ok) {
      setErr(res.error)
      return
    }
    setBusy(true)
    setErr('')
    try {
      const next = await api<WebhookConfigResponse>('PUT', '/api/push/webhook', res.payload)
      savedRef.current = next
      setSaved(next)
      setForm(createInitialWebhookForm(next))
      setDrafts((prev) => {
        const copy = { ...prev }
        delete copy[form.channel]
        return copy
      })
      setLoadFailed(false)
      webhookCtlRef.current?.markLoaded()
      void push.reload()
      toast(t('push.webhookSaved'))
    } catch (e) {
      if (e instanceof ApiError) {
        if (e.code === 'webhooks_disabled') setErr(t('push.webhookDisabled'))
        else if (e.code === 'webhook_not_allowed') {
          const req = prefixCheck.requiredPrefix
          setErr(req ? t('push.webhookNotAllowedWithPrefix', { prefix: req }) : t('push.webhookNotAllowed'))
        } else if (e.code === 'api_key_required') {
          setErr(form.channel === 'ntfy' && !form.topic.trim() && hasSavedTopic ? t('push.channel.ntfyTopicRequired') : t('push.webhookSecretRequired'))
        } else setErr(errorText(e))
      } else {
        setErr(errorText(e))
      }
    } finally {
      setBusy(false)
    }
  }

  const handleClear = async () => {
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      await api('DELETE', '/api/push/webhook', buildWebhookDeletePayload(saved))
      const cleared: WebhookConfigResponse = {
        ...(saved ?? {}),
        enabled: saved?.enabled ?? webhooksEnabled,
        configured: false,
        channel: 'generic',
        webhook_origins: saved?.webhook_origins ?? [],
        masked_url: '',
        server_url: '',
        chat_id: '',
        has_url: false,
        has_secret: false,
        has_topic: false,
        legacy: false,
        version: 0,
      }
      savedRef.current = cleared
      setSaved(cleared)
      setForm(createInitialWebhookForm(cleared))
      setDrafts({})
      reloadConfig()
      void push.reload()
      toast(t('push.webhookCleared'))
    } catch (e) {
      setErr(errorText(e))
      throw e
    } finally {
      setBusy(false)
    }
  }

  const handleSendTest = async () => {
    if (testBusy) return
    setTestBusy(true)
    try {
      const res = await api<PushTestResponse>('POST', '/api/push/test', { target: 'webhook' })
      const outcome = formatPushTestOutcome(res, 'webhook')
      toast(outcome.text, outcome.error)
    } catch (e) {
      toast(t('push.testFailed') + ' ' + errorText(e), true)
    } finally {
      setTestBusy(false)
    }
  }

  if (loading || push.view === 'loading') {
    return (
      <section className="section">
        <p className="loading">{t('common.loading')}</p>
      </section>
    )
  }
  if ((loadFailed && saved === null) || (push.view === 'load-failed' && push.info === null)) {
    return (
      <section className="section">
        <p className="inline-error" role="alert">
          <span>{t('common.loadFailed')}</span>
          <button type="button" className="link-btn" onClick={() => { void push.refresh(); void loadConfig() }}>{t('common.retry')}</button>
        </p>
      </section>
    )
  }

  return (
    <>
      {loadFailed && saved !== null && (
        <section className="section">
          <p className="inline-error" role="alert">
            <span>{t('common.loadFailed')}</span>
            <button type="button" className="link-btn" onClick={() => { void push.refresh(); void loadConfig() }}>{t('common.retry')}</button>
          </p>
        </section>
      )}
      {webhooksEnabled && saved?.configured && (
        <section className="section">
          <h2>{t('push.webhookSavedCardTitle')}</h2>
          <div className="settings-group">
            <div className="setting setting-stack">
              <div className="webhook-saved-head">
                <div className="webhook-saved-title">
                  <span className="setting-icon">{webhookChannelIcon(getWebhookChannelMeta(saved.channel).iconKey)}</span>
                  <strong>{formatWebhookChannelLabel(saved.channel)}</strong>
                </div>
              </div>
              <dl className="webhook-saved-meta">
                {saved.masked_url && (
                  <div className="webhook-saved-row">
                    <dt>{t('push.webhookSavedUrl')}</dt>
                    <dd className="mono">{saved.masked_url}</dd>
                  </div>
                )}
                {saved.channel === 'telegram' && saved.chat_id && (
                  <div className="webhook-saved-row">
                    <dt>{t('push.channel.telegramChatId')}</dt>
                    <dd className="mono">{saved.chat_id}</dd>
                  </div>
                )}
                {saved.channel === 'ntfy' && (
                  <div className="webhook-saved-row">
                    <dt>{t('push.channel.ntfyTopic')}</dt>
                    <dd>{saved.has_topic ? t('push.webhookSecretSet') : t('push.webhookSecretNotSet')}</dd>
                  </div>
                )}
                {(saved.channel === 'dingtalk' || saved.channel === 'feishu' || saved.channel === 'telegram' || saved.channel === 'ntfy') && (
                  <div className="webhook-saved-row">
                    <dt>{t('push.webhookSavedSecret')}</dt>
                    <dd>{saved.has_secret ? t('push.webhookSecretSet') : t('push.webhookSecretNotSet')}</dd>
                  </div>
                )}
              </dl>
              <div className="webhook-saved-foot">
                <button type="button" className="btn" disabled={testBusy || busy} onClick={() => void handleSendTest()}>
                  {t('push.sendTestNotification')}
                </button>
                <button type="button" className="btn btn-danger" disabled={busy} onClick={() => setDeleteAsk(true)}>
                  {t('push.webhookClear')}
                </button>
              </div>
            </div>
          </div>
        </section>
      )}

      {!webhooksEnabled && (
        <section className="section">
          <div className="settings-group">
            <div className="setting setting-stack">
              <span className="hint">{t('push.webhookOriginsNone')}</span>
            </div>
          </div>
        </section>
      )}

      <section className="section" data-setting-item={!webhooksEnabled ? 'webhook' : undefined}>
        <h2>{t('push.webhookChannelTitle')}</h2>
        <div className="settings-group">
          <div className="webhook-channel-list" role="radiogroup" aria-label={t('push.webhookChannelTitle')}>
            {WEBHOOK_CHANNELS.map((ch) => {
              const selected = form.channel === ch.id
              const needsAllow = isWebhookChannelOfficialBlocked(ch.id, webhooksEnabled, origins, channelAllowed)
              return (
                <button
                  key={ch.id}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  className={'webhook-channel-row' + (selected ? ' is-selected' : '') + (needsAllow ? ' is-blocked' : '')}
                  disabled={!webhooksEnabled}
                  onClick={() => selectChannel(ch.id)}
                >
                  <div className="webhook-channel-row-main">
                    <span className="webhook-channel-row-left">
                      <span className="webhook-channel-radio" aria-hidden="true" />
                      <span className="setting-icon">{webhookChannelIcon(ch.iconKey)}</span>
                      <span className="webhook-channel-name">{t(ch.labelKey)}</span>
                    </span>
                    {needsAllow && (
                      <span className="webhook-channel-status">{t('push.webhookPrefixBlockedBadge')}</span>
                    )}
                  </div>
                  {selected && <span className="webhook-channel-desc">{t(ch.descKey)}</span>}
                </button>
              )
            })}
          </div>
        </div>
      </section>

      {info?.webhooks && (
        <section className="section" data-setting-item="webhook">
          <h2>{t('push.webhookAddrTitle')}</h2>
          <form className="settings-group" onSubmit={(e) => void handleSave(e)} noValidate>
            {channelMeta.mode === 'telegram' ? (
              <>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <label htmlFor={serverUrlId}>{t('push.channel.telegramServer')}</label>
                  </div>
                  <input
                    id={serverUrlId}
                    type="url"
                    className="input mono"
                    value={form.serverUrl}
                    placeholder={
                      sameSavedChannel && !saved?.server_url
                        ? t('push.webhookKeepUrlPlaceholder')
                        : t('push.channel.telegramServerPlaceholder')
                    }
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    onChange={(e) => {
                      setForm((prev) => ({ ...prev, serverUrl: e.target.value }))
                      setErr('')
                    }}
                  />
                </div>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <label htmlFor={botTokenId}>{t('push.channel.telegramBotToken')}</label>
                    <span className="hint">{t('push.channel.telegramBotTokenHint')}</span>
                  </div>
                  <input
                    id={botTokenId}
                    type="password"
                    className="input mono"
                    value={form.botToken}
                    placeholder={hasSavedSecret ? t('push.channel.telegramBotTokenKeep') : t('push.channel.telegramBotTokenPlaceholder')}
                    autoComplete="off"
                    onChange={(e) => {
                      setForm((prev) => ({ ...prev, botToken: e.target.value }))
                      setErr('')
                    }}
                  />
                </div>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <label htmlFor={chatIdInputId}>{t('push.channel.telegramChatId')}</label>
                    <span className="hint">{t('push.channel.telegramChatIdHint')}</span>
                  </div>
                  <input
                    id={chatIdInputId}
                    type="text"
                    className="input mono"
                    value={form.chatId}
                    placeholder={t('push.channel.telegramChatIdPlaceholder')}
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    onChange={(e) => {
                      setForm((prev) => ({ ...prev, chatId: e.target.value }))
                      setErr('')
                    }}
                  />
                </div>
              </>
            ) : channelMeta.mode === 'ntfy' ? (
              <>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <label htmlFor={serverUrlId}>{t('push.channel.ntfyServer')}</label>
                  </div>
                  <input
                    id={serverUrlId}
                    type="url"
                    className="input mono"
                    value={form.serverUrl}
                    placeholder={
                      sameSavedChannel && !saved?.server_url
                        ? t('push.webhookKeepUrlPlaceholder')
                        : t('push.channel.ntfyServerPlaceholder')
                    }
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    onChange={(e) => {
                      setForm((prev) => ({ ...prev, serverUrl: e.target.value }))
                      setErr('')
                    }}
                  />
                </div>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <label htmlFor={topicId}>{t('push.channel.ntfyTopic')}</label>
                    <span className="hint">{t('push.channel.ntfyTopicHint')}</span>
                  </div>
                  <input
                    id={topicId}
                    type="password"
                    className="input mono"
                    value={form.topic}
                    placeholder={hasSavedTopic ? t('push.channel.ntfyTopicKeep') : t('push.channel.ntfyTopicPlaceholder')}
                    autoComplete="off"
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    onChange={(e) => {
                      setForm((prev) => ({ ...prev, topic: e.target.value }))
                      setErr('')
                    }}
                  />
                </div>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <label htmlFor={accessTokenId}>{t('push.channel.ntfyToken')}</label>
                    <span className="hint">{t('push.channel.ntfyTokenHint')}</span>
                  </div>
                  <input
                    id={accessTokenId}
                    type="password"
                    className="input mono"
                    value={form.accessToken}
                    placeholder={hasSavedSecret ? t('push.channel.ntfyTokenKeep') : t('push.channel.ntfyTokenPlaceholder')}
                    autoComplete="off"
                    disabled={form.clearSecret}
                    onChange={(e) => {
                      setForm((prev) => ({ ...prev, accessToken: e.target.value, clearSecret: false }))
                      setErr('')
                    }}
                  />
                  {hasSavedSecret && (
                    <label className="webhook-clear-secret-check">
                      <input
                        type="checkbox"
                        checked={form.clearSecret}
                        onChange={(e) => {
                          setForm((prev) => ({
                            ...prev,
                            clearSecret: e.target.checked,
                            accessToken: e.target.checked ? '' : prev.accessToken,
                          }))
                          setErr('')
                        }}
                      />
                      <span>{t('push.webhookClearSecret')}</span>
                    </label>
                  )}
                </div>
              </>
            ) : (
              <>
                <div className="setting setting-stack">
                  <div className="setting-label">
                    <span className="setting-title-line">
                      <label htmlFor={urlId}>{t('push.webhook')}</label>
                      {form.channel === 'generic' && (
                        <InfoTip label={t('push.webhook')}>{t('push.webhookPayloadInfo')}</InfoTip>
                      )}
                    </span>
                  </div>
                  <div className="push-webhook-wrap">
                    <input
                      ref={urlInputRef}
                      id={urlId}
                      type="url"
                      className="input mono push-webhook-input"
                      value={form.url}
                      onChange={(e) => {
                        setForm((prev) => ({ ...prev, url: e.target.value.replace(/[\r\n]+/g, '') }))
                        setErr('')
                      }}
                      placeholder={
                        sameSavedChannel
                          ? t('push.webhookKeepUrlPlaceholder')
                          : t(channelMeta.urlPlaceholderKey)
                      }
                      autoCapitalize="none"
                      autoCorrect="off"
                      spellCheck={false}
                      aria-invalid={!!err}
                    />
                    {channelMeta.templateUrl && !currentChannelOfficialBlocked && (
                      <div className="webhook-preset-inline">
                        <button
                          type="button"
                          className="btn"
                          disabled={busy}
                          onClick={applyChannelTemplate}
                        >
                          {form.channel === 'bark'
                            ? t('push.webhookBarkUse')
                            : t('push.webhookFillPreset')}
                        </button>
                      </div>
                    )}
                  </div>
                </div>
                {channelMeta.mode === 'url_with_sign' && (
                  <div className="setting setting-stack">
                    <div className="setting-label">
                      <label htmlFor={signSecretId}>{t('push.webhookSignSecret')}</label>
                      <span className="hint">{t('push.webhookSignSecretHint')}</span>
                    </div>
                    <input
                      id={signSecretId}
                      type="password"
                      className="input mono"
                      value={form.signSecret}
                      placeholder={hasSavedSecret ? t('push.webhookSignSecretKeepPlaceholder') : t('push.webhookSignSecretPlaceholder')}
                      autoComplete="off"
                      disabled={form.clearSecret}
                      onChange={(e) => {
                        setForm((prev) => ({ ...prev, signSecret: e.target.value, clearSecret: false }))
                        setErr('')
                      }}
                    />
                    {hasSavedSecret && (
                      <label className="webhook-clear-secret-check">
                        <input
                          type="checkbox"
                          checked={form.clearSecret}
                          onChange={(e) => {
                            setForm((prev) => ({
                              ...prev,
                              clearSecret: e.target.checked,
                              signSecret: e.target.checked ? '' : prev.signSecret,
                            }))
                            setErr('')
                          }}
                        />
                        <span>{t('push.webhookClearSecret')}</span>
                      </label>
                    )}
                  </div>
                )}
              </>
            )}

            {origins.length > 0 && (
              <div className="setting setting-stack webhook-origins-inline">
                <div className="setting-label">
                  <span className="hint">{t('push.webhookOriginsTitle')} · {t('push.webhookOriginsHint')}</span>
                </div>
                <ul className="webhook-prefix-list" aria-label={t('push.webhookOriginsTitle')}>
                  {origins.map((origin) => (
                    <li key={origin} className="webhook-prefix-chip mono">{origin}</li>
                  ))}
                </ul>
              </div>
            )}

            {saveBlocked && prefixCheck.requiredPrefix && (
              <div className="setting setting-stack">
                <p className="webhook-prefix-warn" role="status">
                  {t('push.webhookPrefixNeededHint', { prefix: prefixCheck.requiredPrefix })}
                </p>
              </div>
            )}

            <div className="setting setting-stack">
              <div className="push-webhook-acts">
                <button type="submit" className="btn btn-primary" disabled={busy || !formDirty || saveBlocked}>
                  {t(busy ? 'common.saving' : 'common.save')}
                </button>
              </div>
              {err && <p className="err push-webhook-err" role="alert">{err}</p>}
            </div>
          </form>
        </section>
      )}

      {deleteAsk && (
        <Confirm
          title={t('push.webhookDeleteTitle')}
          body={t('push.webhookDeleteBody')}
          confirm={t('push.webhookClear')}
          danger
          onConfirm={handleClear}
          onClose={() => setDeleteAsk(false)}
        />
      )}
    </>
  )
}

function formatDeliveryTime(ms: number): string {
  if (!ms) return ''
  try {
    return new Date(ms).toLocaleString(getLang() === 'zh-CN' ? 'zh-CN' : 'en-US', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    })
  } catch {
    return ''
  }
}

function DeliveriesSubpage({ push }: { push: ReturnType<typeof usePushInfo> }) {
  const toast = useToast()
  const [items, setItems] = useState<PushDeliveryItem[]>([])
  const [loading, setLoading] = useState(true)
  const [loadFailed, setLoadFailed] = useState(false)
  const [testBusy, setTestBusy] = useState(false)
  const timersRef = useRef<number[]>([])

  const deliveriesLoadedRef = useRef(false)
  const deliveriesCtlRef = useRef<LoadRetryController | null>(null)

  const loadDeliveries = useCallback(() => {
    setLoadFailed(false)
    deliveriesCtlRef.current?.retryNow()
  }, [])
  const reloadDeliveries = useCallback(() => {
    setLoadFailed(false)
    deliveriesCtlRef.current?.reload()
  }, [])

  useEffect(() => {
    const ctl = createLoadRetryController<{ items: PushDeliveryItem[] }>({
      load: (signal) => api<{ items: PushDeliveryItem[] }>('GET', '/api/push/deliveries', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => deliveriesLoadedRef.current,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (res) => {
        if (!res || typeof res !== 'object') throw new Error('invalid deliveries payload')
        deliveriesLoadedRef.current = true
        setItems(Array.isArray(res.items) ? res.items : [])
        setLoadFailed(false)
        setLoading(false)
      },
      onError: () => {
        setLoadFailed(true)
        setLoading(false)
      },
    })
    deliveriesCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (deliveriesCtlRef.current === ctl) deliveriesCtlRef.current = null
      for (const id of timersRef.current) window.clearTimeout(id)
      timersRef.current = []
    }
  }, [])

  const sendTest = async () => {
    if (testBusy) return
    setTestBusy(true)
    try {
      const res = await api<PushTestResponse>('POST', '/api/push/test', { target: 'all' })
      const outcome = formatPushTestOutcome(res, 'all')
      toast(outcome.text, outcome.error)
      reloadDeliveries()
    } catch (e) {
      toast(t('push.testFailed') + ' ' + errorText(e), true)
    } finally {
      setTestBusy(false)
    }
  }

  return (
    <section className="section sm-sub-head-sr" data-setting-item="deliveries">
      <h2>{t('push.delivery.title')}</h2>
      <div className="settings-group">
        <div className="setting setting-stack">
          <div className="delivery-toolbar">
            <span className="hint">{t('push.delivery.hint')}</span>
            <div className="delivery-toolbar-acts">
              <button type="button" className="btn" onClick={() => reloadDeliveries()} disabled={loading}>
                <RefreshCw size={14} aria-hidden="true" />
                <span>{t('push.delivery.refresh')}</span>
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={testBusy || push.info?.enabled === false}
                onClick={() => void sendTest()}
              >
                <Send size={14} aria-hidden="true" />
                <span>{t('push.sendTestNotification')}</span>
              </button>
            </div>
          </div>
        </div>

        {loadFailed && deliveriesLoadedRef.current && (
          <div className="setting">
            <p className="inline-error" role="alert">
              <span>{t('common.loadFailed')}</span>
              <button type="button" className="link-btn" onClick={() => void loadDeliveries()}>{t('common.retry')}</button>
            </p>
          </div>
        )}
        {loading ? (
          <div className="setting"><p className="loading">{t('common.loading')}</p></div>
        ) : loadFailed && !deliveriesLoadedRef.current ? (
          <div className="setting">
            <p className="inline-error" role="alert">
              <span>{t('common.loadFailed')}</span>
              <button type="button" className="link-btn" onClick={() => void loadDeliveries()}>{t('common.retry')}</button>
            </p>
          </div>
        ) : items.length === 0 ? (
          <div className="setting"><p className="hint">{t('push.delivery.empty')}</p></div>
        ) : (
          <ul className="delivery-list" aria-label={t('push.delivery.title')}>
            {items.map((d) => {
              const reasonText = formatDeliveryReason(d.status, d.reason)
              const toneClass = d.status === 'sent' ? 'is-sent' : d.status === 'failed' ? 'is-failed' : 'is-suppressed'
              const StatusIcon = d.status === 'sent' ? CheckCircle2 : d.status === 'failed' ? XCircle : MinusCircle
              return (
                <li key={d.id} className="delivery-row">
                  <div className="delivery-row-head">
                    <span className={'delivery-status ' + toneClass}>
                      <StatusIcon size={14} aria-hidden="true" />
                      <span>{formatDeliveryStatusLabel(d.status)}</span>
                    </span>
                    <span className="delivery-channel">
                      {formatWebhookChannelLabel(d.channel)}
                      {d.target ? ` · ${d.target}` : ''}
                    </span>
                    <time className="delivery-time tnum">{formatDeliveryTime(d.created_at)}</time>
                  </div>
                  {(d.title || d.kind) && (
                    <div className="delivery-row-title">
                      {d.kind && <span className="delivery-kind">{formatDeliveryKindLabel(d.kind)}</span>}
                      {d.title && <span className="delivery-title-text">{d.title}</span>}
                    </div>
                  )}
                  {reasonText && (
                    <p className={'delivery-reason ' + toneClass}>{reasonText}</p>
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </div>
    </section>
  )
}

function deniedPushGuideKey(): 'push.deniedGuideIOS' | 'push.deniedGuideSafari' | 'push.deniedGuideDesktop' {
  const ua = typeof navigator !== 'undefined' ? navigator.userAgent : ''
  const isIOS = /iPhone|iPad|iPod/.test(ua) || (typeof navigator !== 'undefined' && navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)
  if (isIOS) return 'push.deniedGuideIOS'
  if (/Safari/.test(ua) && !/Chrome|Chromium|Edg|Firefox|OPR/.test(ua)) return 'push.deniedGuideSafari'
  return 'push.deniedGuideDesktop'
}

function NotificationsHome({
  push,
  visibility,
  onOpenSub,
}: {
  push: ReturnType<typeof usePushInfo>
  visibility: SettingsVisibility
  onOpenSub: (sub: SettingsSubId) => void
}) {
  const toast = useToast()
  const prefs = usePrefs()
  const chimeId = useId()
  const chimeToneId = useId()

  let deviceBody: ReactNode = null
  if (push.view === 'needs-home-screen') {
    deviceBody = (
      <div className="setting setting-stack push-device-row" data-setting-item="pushDevice">
        <div className="setting-label">
          <span className="setting-title-line">
            <span>{t('push.thisDevice')}</span>
            <InfoTip label={t('push.thisDevice')}>{t('push.needsHomeScreenInfo')}</InfoTip>
          </span>
          <span className="hint">{t('push.needsHomeScreen')}</span>
        </div>
      </div>
    )
  } else if (push.view === 'unsupported') {
    deviceBody = <p className="hint push-device-note" data-setting-item="pushDevice">{t('push.unsupported')}</p>
  } else if (push.view === 'denied') {
    deviceBody = (
      <div className="sm-aux-note is-warn push-denied-banner" role="note" data-setting-item="pushDevice">
        <CircleAlert size={15} aria-hidden="true" />
        <div className="sm-aux-note-body">
          <div className="sm-aux-note-title">{t('push.denied')}</div>
          <p className="sm-aux-note-desc">{t(deniedPushGuideKey())}</p>
          <p className="sm-aux-note-desc">
            {t(push.info?.webhook_configured ? 'push.deniedScopeWithWebhook' : 'push.deniedScopeNoWebhook')}
          </p>
          <div className="push-denied-acts">
            <button type="button" className="link-btn" onClick={() => void push.refresh()}>{t('push.recheck')}</button>
          </div>
        </div>
      </div>
    )
  } else {
    const on = push.view === 'on'
    deviceBody = (
      <>
        <Switch
          label={t('push.thisDevice')}
          icon={<Bell {...ROW_ICON} />}
          itemId="pushDevice"
          hint={
            <span className={push.view === 'unregistered' ? 'state-danger' : undefined}>
              {push.view === 'unregistered' ? t('push.unregistered') : on ? t('push.enabled') : t('push.offHint')}
            </span>
          }
          checked={on}
          disabled={push.busy}
          onChange={(checked) =>
            void push.run(async () => {
              if (checked) await enablePush(push.info!.public_key!)
              else await disablePush()
              push.reload()
            }, checked ? t('push.failed') : t('push.disableFailed'))
          }
        />
        {on && (
          <Setting label={t('push.test')} hint={t('push.testHint')} icon={<Send {...ROW_ICON} />}>
            <button
              type="button"
              className="btn"
              disabled={push.busy}
              onClick={() =>
                void push.run(async () => {
                  const endpoint = await currentPushEndpoint()
                  const res = await api<PushTestResponse>('POST', '/api/push/test', {
                    target: 'webpush',
                    ...(endpoint ? { endpoint } : {}),
                  })
                  const outcome = formatPushTestOutcome(res, 'webpush')
                  toast(outcome.text, outcome.error)
                }, t('push.testFailed'))
              }
            >
              {t('push.testSend')}
            </button>
          </Setting>
        )}
      </>
    )
  }

  let pushDeviceSectionBody: ReactNode = null
  let pushAccountSection: ReactNode = null
  if (push.view === 'loading') pushDeviceSectionBody = <p className="loading">{t('common.loading')}</p>
  else if (push.view === 'load-failed') {
    pushDeviceSectionBody = (
      <p className="inline-error" role="alert">
        <span>{t('common.loadFailed')}</span>
        <button type="button" className="link-btn" onClick={() => void push.refresh()}>{t('common.retry')}</button>
      </p>
    )
  } else if (push.info && !push.info.enabled) {
    pushDeviceSectionBody = <p className="hint">{t('push.unavailable')}</p>
  } else {
    pushDeviceSectionBody = <div className="settings-group">{deviceBody}</div>
    pushAccountSection = (
      <section className="section" data-notify-scope="account">
        <h2>{t('push.scopeAllDevices')}</h2>
        <p className="hint">{t('push.scopeAllDevicesHint')}</p>
        <div className="settings-group">
          <Switch
            label={t('push.notifyNeeds')}
            hint={t('push.notifyNeedsHint')}
            icon={<BellRing {...ROW_ICON} />}
            itemId="notifyNeeds"
            checked={prefs.notifyNeeds}
            onChange={(v) => setPrefs({ notifyNeeds: v })}
          />
          <Switch
            label={t('push.notifyFailed')}
            hint={t('push.notifyFailedHint')}
            icon={<CircleAlert {...ROW_ICON} />}
            itemId="notifyFailed"
            checked={prefs.notifyFailed}
            onChange={(v) => setPrefs({ notifyFailed: v })}
          />
          <Switch
            label={t('push.notifyDone')}
            hint={t('push.notifyDoneHint')}
            icon={<CircleCheck {...ROW_ICON} />}
            itemId="notifyDone"
            checked={prefs.notifyDone}
            onChange={(v) => setPrefs({ notifyDone: v })}
          />
          <Switch
            label={t('push.notifyTitleOnly')}
            hint={t('push.notifyTitleOnlyHint')}
            icon={<EyeOff {...ROW_ICON} />}
            itemId="notifyTitleOnly"
            checked={prefs.notifyTitleOnly}
            onChange={(v) => setPrefs({ notifyTitleOnly: v })}
          />
        </div>
      </section>
    )
  }

  const webhookSummary = formatWebhookEntrySummary(push.info)

  return (
    <>
      <section className="section">
        <h2>{t('settings.chime')}</h2>
        <div className="settings-group">
          <Setting label={t('settings.chimeWhen')} hint={t('settings.chimeWhenHint')} icon={<Volume2 {...ROW_ICON} />} id={chimeId} itemId="chime">
            <Seg
              labelledBy={chimeId}
              value={prefs.chime}
              options={[['off', t('settings.chimeOff')], ['done', t('settings.chimeDone')], ['all', t('settings.chimeAll')]]}
              onChange={(v) => setPrefs({ chime: v })}
            />
          </Setting>
          {isSettingItemVisible('chimeTone', visibility) && (
            <Setting label={t('settings.chimeTone')} icon={<AudioLines {...ROW_ICON} />} id={chimeToneId} itemId="chimeTone">
              <div className="settings-inline">
                <Seg
                  labelledBy={chimeToneId}
                  value={prefs.chimeTone}
                  options={[['bell', t('settings.chimeToneBell')], ['soft', t('settings.chimeToneSoft')], ['ping', t('settings.chimeTonePing')]]}
                  onChange={(v) => (setPrefs({ chimeTone: v }), playChime(v))}
                />
                <button type="button" className="btn" onClick={() => playChime(prefs.chimeTone)}>
                  {t('settings.chimeTry')}
                </button>
              </div>
            </Setting>
          )}
          {isSettingItemVisible('notifyDoneSound', visibility) && (
            <Switch
              label={t('push.notifyDoneSound')}
              hint={prefs.notifyDone ? t('push.notifyDoneSoundHint') : t('push.notifyDoneSoundDisabledHint')}
              icon={<Volume1 {...ROW_ICON} />}
              itemId="notifyDoneSound"
              checked={prefs.notifyDoneSound}
              disabled={!prefs.notifyDone}
              onChange={(v) => setPrefs({ notifyDoneSound: v })}
            />
          )}
        </div>
      </section>

      <section className="section" data-notify-scope="device">
        <h2>{t('push.scopeThisDevice')}</h2>
        {pushDeviceSectionBody}
        {push.error && <p className="err" role="alert">{push.error}</p>}
      </section>

      {pushAccountSection}

      <section className="section">
        <h2>{t('settings.section.more')}</h2>
        <div className="settings-group">
          <SettingNavRow
            label={t('settings.sub.advanced')}
            hint={t('settings.sub.notifyAdvHint')}
            icon={<SlidersHorizontal {...ROW_ICON} />}
            onClick={() => onOpenSub('advanced')}
          />
          <SettingNavRow
            label={t('settings.sub.webhook')}
            hint={t('settings.sub.webhookHint')}
            summary={webhookSummary}
            icon={<Webhook {...ROW_ICON} />}
            onClick={() => onOpenSub('webhook')}
          />
          <SettingNavRow
            label={t('settings.sub.deliveries')}
            hint={t('settings.sub.deliveriesHint')}
            icon={<History {...ROW_ICON} />}
            onClick={() => onOpenSub('deliveries')}
          />
        </div>
      </section>
    </>
  )
}

function NotificationsAdvancedSubpage({ visibility }: { visibility: SettingsVisibility }) {
  const prefs = usePrefs()
  const subagentsId = useId()
  const subdelayId = useId()
  const installId = useId()

  return (
    <>
      <section className="section">
        <h2>{t('settings.section.notifyDetails')}</h2>
        <div className="settings-group">
          <Setting label={t('push.subagents')} hint={t('push.subagentsHint')} icon={<Bot {...ROW_ICON} />} id={subagentsId} itemId="notifySubagents">
            <Seg
              labelledBy={subagentsId}
              value={prefs.notifySubagents}
              options={[
                ['needs', t('push.subagentsNeeds')],
                ['all', t('push.subagentsAll')],
                ['off', t('push.subagentsOff')],
              ]}
              onChange={(v) => setPrefs({ notifySubagents: v })}
            />
          </Setting>
          {isSettingItemVisible('notifySubagentDelay', visibility) && (
            <Setting label={t('push.subagentDelay')} hint={t('push.subagentDelayHint')} icon={<Timer {...ROW_ICON} />} id={subdelayId} itemId="notifySubagentDelay">
              <Seg
                labelledBy={subdelayId}
                value={String(prefs.notifySubagentDelay)}
                options={[
                  ['0', t('push.delay0')],
                  ['30', t('push.delay30')],
                  ['60', t('push.delay60')],
                  ['120', t('push.delay120')],
                ]}
                onChange={(v) => setPrefs({ notifySubagentDelay: Number(v) as 0 | 30 | 60 | 120 })}
              />
            </Setting>
          )}
          <Switch
            label={t('push.notifyBells')}
            hint={t('push.notifyBellsHint')}
            icon={<Terminal {...ROW_ICON} />}
            itemId="notifyBells"
            checked={prefs.notifyBells}
            onChange={(v) => setPrefs({ notifyBells: v })}
          />
          <Switch
            label={t('settings.chimeBells')}
            hint={prefs.chime === 'off' ? t('settings.chimeOffNote') : t('settings.chimeBellsHint')}
            info={prefs.chime === 'off' ? t('settings.chimeBellsHint') : undefined}
            icon={<BellDot {...ROW_ICON} />}
            itemId="chimeBells"
            checked={prefs.chimeBells}
            onChange={(v) => setPrefs({ chimeBells: v })}
          />
        </div>
      </section>

      <section className="section">
        <h2>{t('settings.section.inAppHints')}</h2>
        <div className="settings-group">
          <Switch
            label={t('settings.corraldHints')}
            hint={t('settings.corraldHintsHint')}
            icon={<Cpu {...ROW_ICON} />}
            itemId="corraldHints"
            checked={prefs.corraldHints}
            onChange={(v) => {
              void setPrefsNow({ corraldHints: v }).then(() => {
                if (v) triggerCorraldHintsCheck({ resetSession: true })
              })
            }}
          />
          <Setting label={t('settings.installHints')} hint={t('settings.installHintsHint')} icon={<Download {...ROW_ICON} />} id={installId} itemId="installHints">
            <Seg
              labelledBy={installId}
              value={prefs.installHints}
              options={[
                ['ask', t('settings.installHints.ask')],
                ['never', t('settings.installHints.never')],
              ]}
              onChange={(m) => void setPrefsNow({ installHints: m })}
            />
          </Setting>
        </div>
      </section>
    </>
  )
}

function ChatHome({
  visibility,
  onOpenSub,
}: {
  visibility: SettingsVisibility
  onOpenSub: (sub: SettingsSubId) => void
}) {
  const prefs = usePrefs()
  const { config: translateCfg } = useTranslateConfig()
  const ceId = useId()
  const subHoldId = useId()

  const groupText =
    prefs.sidebarGroup === 'status'
      ? t('convo.order.groupStatus')
      : prefs.sidebarGroup === 'project'
        ? t('convo.order.groupProject')
        : t('convo.order.groupSession')
  const sortText =
    prefs.sidebarSort === 'recent'
      ? t('convo.order.sortRecent')
      : prefs.sidebarSort === 'smart'
        ? t('convo.order.sortSmart')
        : t('convo.order.sortName')
  const translateSummary = formatTranslateEntrySummary(translateCfg)

  return (
    <section className="section">
      <h2>{t('settings.chat.inputDisplay')}</h2>
      <div className="settings-group">
        {isSettingItemVisible('composerEnter', visibility) && (
          <Setting
            label={t('settings.composerEnter')}
            hint={t('settings.composerEnterHint')}
            info={t('settings.composerEnterInfo', { mod: isMac ? t('settings.modEnterMac') : t('settings.modEnterOther') })}
            icon={<CornerDownLeft {...ROW_ICON} />}
            id={ceId}
            itemId="composerEnter"
          >
            <Seg
              labelledBy={ceId}
              value={prefs.composerEnter}
              options={[['send', t('settings.composerEnterSend')], ['newline', t('settings.composerEnterNewline')]]}
              onChange={(v) => setPrefs({ composerEnter: v })}
            />
          </Setting>
        )}
        {isSettingItemVisible('subagentPermHold', visibility) && (
          <Setting
            label={t('settings.subagentPermHold')}
            hint={t('settings.subagentPermHoldHint')}
            icon={<Timer {...ROW_ICON} />}
            id={subHoldId}
            itemId="subagentPermHold"
          >
            <select
              className="input sm-select"
              aria-labelledby={subHoldId}
              value={String(prefs.subagentPermHold)}
              onChange={(e) => setPrefs({ subagentPermHold: Number(e.target.value) as 0 | 15 | 30 | 60 | 120 | 300 | 600 })}
            >
              <option value="0">{t('settings.subagentPermHold0')}</option>
              <option value="15">{t('settings.subagentPermHold15')}</option>
              <option value="30">{t('settings.subagentPermHold30')}</option>
              <option value="60">{t('settings.subagentPermHold60')}</option>
              <option value="120">{t('settings.subagentPermHold120')}</option>
              <option value="300">{t('settings.subagentPermHold300')}</option>
              <option value="600">{t('settings.subagentPermHold600')}</option>
            </select>
          </Setting>
        )}
        <SettingNavRow
          label={t('settings.sub.sidebar')}
          hint={t('settings.sub.sidebarHint')}
          summary={`${groupText} · ${sortText}`}
          icon={<PanelLeft {...ROW_ICON} />}
          onClick={() => onOpenSub('sidebar')}
        />
        <SettingNavRow
          label={t('settings.sub.speech')}
          hint={t('settings.sub.speechHint')}
          icon={<Mic {...ROW_ICON} />}
          onClick={() => onOpenSub('speech')}
        />
        <SettingNavRow
          label={t('settings.translate')}
          hint={t('settings.sub.translateHint')}
          summary={translateSummary}
          icon={<Sparkles {...ROW_ICON} />}
          itemId="translate"
          onClick={() => onOpenSub('translate')}
        />
      </div>
    </section>
  )
}

interface SettingsContentProps {
  cat: SettingsCatId
  sub: SettingsSubId | null
  visibility: SettingsVisibility
  desktopView?: boolean
  modal?: boolean
  onClose?: () => void
  onOpenSub: (sub: SettingsSubId) => void
  onSelectCat: (cat: SettingsCatId, sub?: SettingsSubId | null) => void
  onProfileDirty: (dirty: boolean) => void
  onTranslateDirty: (dirty: boolean) => void
  onSpeechDirty: (dirty: boolean) => void
  onWebhookDirty: (dirty: boolean) => void
  onSysconfDirty: (dirty: boolean) => void
  lang: Lang
  onRequestLang: (next: Lang) => void
  onOpenSchemes: () => void
  push: ReturnType<typeof usePushInfo>
  subscriptionsVia?: string
}

type ReloadGuardReason = 'draft' | 'active'

function manualReloadGuardReason(hasDirty = false): ReloadGuardReason | null {
  if (hasDirty || hasTrackedDrafts()) return 'draft'
  if (Boolean(activeReloadBlocker()) || hasActiveUploads() || hasActiveDownloads()) return 'active'
  return null
}

function SettingsCategoryContent(props: SettingsContentProps) {
  const { cat, sub, visibility, modal, onClose, onOpenSub, onSelectCat, onProfileDirty, onTranslateDirty, onSpeechDirty, onWebhookDirty, onSysconfDirty, lang, onRequestLang, onOpenSchemes, push } = props
  const { boot, me, setMe } = useSession()
  const prefs = usePrefs()
  const reader = useScreenReader()
  const toast = useToast()
  const isPhoneTouch = useMedia('(pointer: coarse) and (max-width: 759.98px)')
  const [unpinAsk, setUnpinAsk] = useState(false)
  const [aboutReloadAsk, setAboutReloadAsk] = useState<ReloadGuardReason | null>(null)
  const triggerAboutReload = useCallback(() => {
    const reason = manualReloadGuardReason()
    if (reason) {
      setAboutReloadAsk(reason)
      return
    }
    reloadPage()
  }, [])

  const themeId = useId()
  const langId = useId()
  const keysFirstId = useId()
  const grpId = useId()
  const srtId = useId()
  const pinId = useId()
  const ttId = useId()
  const fsId = useId()
  const clipId = useId()
  const defaultHomeId = useId()

  const stepFont = (d: number) => setPrefs({ fontSize: Math.min(FONT_MAX, Math.max(FONT_MIN, prefs.fontSize + d)) })

  switch (cat) {
    case 'general':
      if (sub === 'shortcuts') {
        return (
          <>
            <section className="section sm-sub-head-sr" data-setting-item="shortcuts">
              <h2>{t('settings.sub.shortcuts')}</h2>
              <div className="settings-group">
                <Setting label={t('settings.general.scSettings')}>
                  <span className="sm-kbd">{isMac ? '⌘,' : 'Ctrl+,'}</span>
                </Setting>
                <Setting label={t('settings.general.scSettingsSearch')} hint={t('settings.general.scSettingsSearchHint')}>
                  <span className="sm-kbd">{isMac ? '⌘F' : 'Ctrl+F'}</span>
                </Setting>
                <Setting label={t('settings.general.scPalette')}>
                  <span className="sm-kbd">{isMac ? '⌘K' : 'Ctrl+Shift+K'}</span>
                </Setting>
                <Setting label={t('settings.general.scPaletteCmd')}>
                  <span className="sm-kbd">{isMac ? '⌘⇧P' : 'Ctrl+Shift+P'}</span>
                </Setting>
                <Setting
                  label={t('settings.general.scNewAgent')}
                  hint={t('settings.general.scNewAgentHint', { pwaKey: isMac ? '⌘N' : 'Ctrl+N' })}
                >
                  <span className="sm-kbd">{isMac ? '⌥N' : 'Alt+N'}</span>
                </Setting>
                <Setting label={t('settings.general.scSearch')}>
                  <span className="sm-kbd">{isMac ? '⌘P' : 'Ctrl+P'}</span>
                </Setting>
                <Setting label={t('settings.general.scSidebar')}>
                  <span className="sm-kbd">{isMac ? '⌘B' : 'Ctrl+B'}</span>
                </Setting>
                <Setting label={t('settings.general.scSwitch')}>
                  <span className="sm-kbd">{isMac ? '⌥↑↓' : 'Alt+↑↓'}</span>
                </Setting>
                <Setting label={t('settings.general.scTabStep')}>
                  <span className="sm-kbd">{isMac ? '⌥[ / ⌥]' : 'Alt+[ / Alt+]'}</span>
                </Setting>
                <Setting label={t('settings.general.scSplitToggle')}>
                  <span className="sm-kbd">{isMac ? '⌥\\' : 'Alt+\\'}</span>
                </Setting>
                <Setting label={t('settings.general.scRail')}>
                  <span className="sm-kbd">{isMac ? '⌥1–9' : 'Alt+1–9'}</span>
                </Setting>
                <Setting label={t('settings.general.scTermView')}>
                  <span className="sm-kbd">Ctrl+`</span>
                </Setting>
                <Setting label={t('settings.general.scFilesPanel')}>
                  <span className="sm-kbd">{isMac ? '⌘⇧E' : 'Ctrl+Shift+E'}</span>
                </Setting>
                <Setting label={t('settings.general.scChangesPanel')}>
                  <span className="sm-kbd">{isMac ? '⌥⇧D' : 'Alt+Shift+D'}</span>
                </Setting>
                <Setting label={t('settings.general.scFindConvo')}>
                  <span className="sm-kbd">{isMac ? '⌥F' : 'Alt+F'}</span>
                </Setting>
                <Setting label={t('settings.general.scModelPick')}>
                  <span className="sm-kbd">{isMac ? '⌥M' : 'Alt+M'}</span>
                </Setting>
                <Setting label={t('settings.general.scSubs')}>
                  <span className="sm-kbd">{isMac ? '⌥U' : 'Alt+U'}</span>
                </Setting>
              </div>
            </section>
            <section className="section" data-setting-item="shortcuts-terminal">
              <h2>{t('pageKeys.gTerminal')}</h2>
              <div className="settings-group">
                <Setting label={t('pageKeys.termCopy')}>
                  <span className="sm-kbd">{isMac ? '⌘C' : 'Ctrl+Shift+C'}</span>
                </Setting>
                <Setting label={t('pageKeys.termPaste')}>
                  <span className="sm-kbd">{isMac ? '⌘V' : 'Ctrl+Shift+V'}</span>
                </Setting>
                <Setting label={t('pageKeys.termComposer')}>
                  <span className="sm-kbd">{isMac ? '⇧⌘↩' : 'Ctrl+Shift+Enter'}</span>
                </Setting>
              </div>
            </section>
          </>
        )
      }
      if (sub === 'advanced') {
        return (
          <section className="section sm-sub-head-sr">
            <h2>{t('settings.sub.advanced')}</h2>
            <div className="settings-group">
              {isSettingItemVisible('keysFirst', visibility) && (
                <Setting
                  label={t('settings.general.keysFirst')}
                  id={keysFirstId}
                  itemId="keysFirst"
                  icon={<Keyboard {...ROW_ICON} />}
                  hint={t(prefs.keysFirst === 'corral' ? 'settings.general.keysFirstCorralHint' : 'settings.general.keysFirstTermHint')}
                  info={t(prefs.keysFirst === 'corral' ? 'settings.general.keysFirstCorralInfo' : 'settings.general.keysFirstTermInfo')}
                >
                  <Seg
                    labelledBy={keysFirstId}
                    value={prefs.keysFirst}
                    options={[['terminal', t('settings.general.keysFirstTerm')], ['corral', t('settings.general.keysFirstCorral')]]}
                    onChange={(v) => setPrefs({ keysFirst: v })}
                  />
                </Setting>
              )}
              <Switch
                label={t('settings.confirmLeave')}
                icon={<ShieldAlert {...ROW_ICON} />}
                itemId="confirmLeave"
                hint={t('settings.confirmLeaveHint')}
                info={t('settings.confirmLeaveInfo', { key: isMac ? '⌘W' : 'Ctrl+W' })}
                checked={prefs.confirmLeave}
                onChange={(v) => setPrefs({ confirmLeave: v })}
              />
            </div>
          </section>
        )
      }
      if (sub === 'about') {
        const versionInfo = formatVersionInfo(boot?.version, boot?.commit)
        const versionText = versionInfo.copy
        const fullCommitText = versionInfo.fullCommit
          ? t('settings.about.fullCommit', { commit: versionInfo.fullCommit })
          : undefined
        const docs = corralDocLinks(getLang())
        return (
          <>
            <section className="section sm-sub-head-sr">
              <h2>{t('settings.sub.about')}</h2>
              <div className="settings-group">
                <AboutMascotHero />
                <Setting label={t('settings.about.version')} hint={fullCommitText} icon={<Hash {...ROW_ICON} />} itemId="version">
                  <div className="settings-inline">
                    <span className="sm-version-val mono" title={fullCommitText}>{versionInfo.display}</span>
                    <CopyButton text={versionText} label={t('settings.about.copyVersion')} />
                  </div>
                </Setting>
                <Setting label={t('settings.mobile.reloadApp')} hint={t('settings.about.reloadAppHint')} icon={<RotateCw {...ROW_ICON} />}>
                  <button
                    type="button"
                    className="btn settings-about-reload-btn"
                    data-settings-action="reload-app"
                    onClick={triggerAboutReload}
                  >
                    <RotateCw size={15} strokeWidth={1.85} aria-hidden="true" />
                    <span>{t('settings.mobile.reloadApp')}</span>
                  </button>
                </Setting>
                <AppLink className="setting setting-link" href="/THIRD-PARTY-NOTICES.txt" newTab data-setting-item="notices">
                  <span className="setting-row-ic" aria-hidden="true"><FileText {...ROW_ICON} /></span>
                  <span className="setting-label"><span>{t('settings.notices')}</span></span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </AppLink>
              </div>
            </section>
            <section className="section">
              <h2>{t('settings.about.docs')}</h2>
              <div className="settings-group">
                <button
                  type="button"
                  className="setting setting-link"
                  data-setting-item="onboardingGuide"
                  onClick={() => {
                    setPrefs({ onboardingDismissed: false })
                    onClose?.()
                    navigate('/hosts?guide=1')
                  }}
                >
                  <span className="setting-row-ic" aria-hidden="true"><BookOpen {...ROW_ICON} /></span>
                  <span className="setting-label">
                    <span>{t('onboarding.reopen')}</span>
                    <span className="hint">{t('onboarding.reopenHint')}</span>
                  </span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </button>
                <AppLink className="setting setting-link" href={docs.quickStart} newTab data-setting-item="doc-quickstart">
                  <span className="setting-row-ic" aria-hidden="true"><BookOpen {...ROW_ICON} /></span>
                  <span className="setting-label">
                    <span>{t('settings.about.quickStart')}</span>
                    <span className="hint">{t('settings.about.quickStartHint')}</span>
                  </span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </AppLink>
                <AppLink className="setting setting-link" href={docs.hostRequirements} newTab data-setting-item="doc-hosts">
                  <span className="setting-row-ic" aria-hidden="true"><ServerCog {...ROW_ICON} /></span>
                  <span className="setting-label">
                    <span>{t('settings.about.hostReqs')}</span>
                    <span className="hint">{t('settings.about.hostReqsHint')}</span>
                  </span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </AppLink>
                <AppLink className="setting setting-link" href={docs.faq} newTab data-setting-item="doc-faq">
                  <span className="setting-row-ic" aria-hidden="true"><CircleHelp {...ROW_ICON} /></span>
                  <span className="setting-label">
                    <span>{t('settings.about.faq')}</span>
                    <span className="hint">{t('settings.about.faqHint')}</span>
                  </span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </AppLink>
                <AppLink
                  className="setting setting-link"
                  href={docs.changelog}
                  newTab
                  data-setting-item="doc-changelog"
                  onClick={(e) => {
                    if (isPlainPrimaryClick(e)) {
                      e.preventDefault()
                      openAppChangelog()
                    }
                  }}
                >
                  <span className="setting-row-ic" aria-hidden="true"><History {...ROW_ICON} /></span>
                  <span className="setting-label">
                    <span>{t('settings.about.changelog')}</span>
                    <span className="hint">{t('settings.about.changelogHint')}</span>
                  </span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </AppLink>
              </div>
            </section>
            {aboutReloadAsk && (
              <Confirm
                title={t(aboutReloadAsk === 'draft' ? 'app.reloadConfirmTitle' : 'app.reloadActiveTitle')}
                body={t(aboutReloadAsk === 'draft' ? 'app.reloadConfirmBody' : 'app.reloadActiveBody')}
                confirm={t('app.reloadAnyway')}
                danger
                onClose={() => setAboutReloadAsk(null)}
                onConfirm={() => {
                  setAboutReloadAsk(null)
                  reloadPage()
                }}
              />
            )}
          </>
        )
      }
      return (
        <>
          <section className="section">
            <h2>{t('settings.appearance')}</h2>
            <div className="settings-group">
              <Setting label={t('settings.theme')} hint={t('settings.themeHint')} icon={<Palette {...ROW_ICON} />} id={themeId} itemId="theme">
                <Seg
                  labelledBy={themeId}
                  value={prefs.theme}
                  options={[['system', t('settings.themeSystem')], ['light', t('settings.themeLight')], ['dark', t('settings.themeDark')]]}
                  onChange={(v) => {
                    const name = t(v === 'light' ? 'settings.themeLight' : v === 'dark' ? 'settings.themeDark' : 'settings.themeSystem')
                    applyPrefsPatchWithUndo({ theme: v }, t('theme.switchedToast', { name }), toast)
                  }}
                />
              </Setting>
              <Setting label={t('settings.language')} hint={t('settings.themeHint')} icon={<Languages {...ROW_ICON} />} id={langId} itemId="language">
                <Seg
                  labelledBy={langId}
                  value={lang}
                  options={[['zh-CN', '简体中文'], ['en', 'English']]}
                  onChange={(v) => {
                    if (v !== lang) onRequestLang(v)
                  }}
                />
              </Setting>
              <Setting label={t('settings.defaultHome')} hint={t('settings.defaultHomeHint')} icon={<Bot {...ROW_ICON} />} id={defaultHomeId} itemId="defaultHome" wide>
                <Seg
                  labelledBy={defaultHomeId}
                  value={prefs.defaultHome}
                  options={[['agents', t('settings.defaultHomeAgents')], ['hosts', t('settings.defaultHomeHosts')]]}
                  onChange={(v) => setPrefs({ defaultHome: v })}
                />
              </Setting>
            </div>
          </section>
          <section className="section">
            <h2>{t('settings.section.more')}</h2>
            <div className="settings-group">
              {!isPhoneTouch && isSettingItemVisible('shortcuts', visibility) && (
                <SettingNavRow
                  label={t('settings.sub.shortcuts')}
                  hint={t('settings.sub.shortcutsHint')}
                  icon={<Command {...ROW_ICON} />}
                  onClick={() => onOpenSub('shortcuts')}
                />
              )}
              <SettingNavRow
                label={t('settings.sub.advanced')}
                hint={t('settings.sub.generalAdvHint')}
                icon={<SlidersHorizontal {...ROW_ICON} />}
                onClick={() => onOpenSub('advanced')}
              />
              <SettingNavRow
                label={t('settings.sub.about')}
                hint={t('settings.sub.aboutHint')}
                icon={<Info {...ROW_ICON} />}
                onClick={() => onOpenSub('about')}
              />
            </div>
          </section>
        </>
      )

    case 'chat':
      if (sub === 'speech') {
        return <SpeechSubpage onDirty={onSpeechDirty} />
      }
      if (sub === 'translate') {
        return <TranslateSettingsCard onDirty={onTranslateDirty} />
      }
      if (sub === 'sidebar') {
        const pinnedCount = prefs.pinnedAgents.length
        return (
          <section className="section sm-sub-head-sr">
            <h2>{t('settings.sub.sidebar')}</h2>
            <div className="settings-group">
              <Setting label={t('convo.order.groupBy')} hint={t('settings.syncedHint')} icon={<Layers {...ROW_ICON} />} id={grpId} itemId="sidebarGroup" wide>
                <Seg
                  labelledBy={grpId}
                  value={prefs.sidebarGroup}
                  options={[['status', t('convo.order.groupStatus')], ['project', t('convo.order.groupProject')], ['session', t('convo.order.groupSession')]]}
                  onChange={(v) => setPrefs({ sidebarGroup: v })}
                />
              </Setting>
              <Setting label={t('convo.order.sortBy')} icon={<ArrowUpDown {...ROW_ICON} />} id={srtId} itemId="sidebarSort" wide>
                <Seg
                  labelledBy={srtId}
                  value={prefs.sidebarSort}
                  options={[['recent', t('convo.order.sortRecent')], ['smart', t('convo.order.sortSmart')], ['name', t('convo.order.sortName')]]}
                  onChange={(v) => setPrefs({ sidebarSort: v })}
                />
              </Setting>
              <Switch
                label={t('convo.order.nestChildren')}
                icon={<GitBranch {...ROW_ICON} />}
                itemId="sidebarNestChildren"
                checked={prefs.sidebarNestChildren}
                onChange={(v) => setPrefs({ sidebarNestChildren: v })}
              />
              <Switch
                label={t('convo.order.pinFixed')}
                icon={<Pin {...ROW_ICON} />}
                itemId="pinFixedOrder"
                checked={prefs.pinFixedOrder}
                onChange={(v) => setPrefs({ pinFixedOrder: v })}
              />
              <Setting
                label={t('settings.pinned')}
                hint={pinnedCount ? t('settings.pinnedHint', { n: pinnedCount }) : t('settings.pinnedNone')}
                icon={<PinOff {...ROW_ICON} />}
                id={pinId}
                itemId="pinnedAgents"
              >
                <button type="button" className="btn" aria-describedby={pinId} disabled={!pinnedCount} onClick={() => setUnpinAsk(true)}>
                  {t('settings.unpinAll')}
                </button>
              </Setting>
            </div>
            {unpinAsk && (
              <Confirm
                title={t('settings.unpinAllTitle', { n: pinnedCount })}
                body={t('settings.unpinAllBody', { n: pinnedCount })}
                confirm={t('settings.unpinAll')}
                danger
                onConfirm={() => {
                  const prev = [...prefs.pinnedAgents]
                  setPrefs({ pinnedAgents: [] })
                  toast(t('settings.unpinAllDone', { n: prev.length }), false, {
                    label: t('common.undo'),
                    run: () => setPrefs({ pinnedAgents: prev }),
                  })
                }}
                onClose={() => setUnpinAsk(false)}
              />
            )}
          </section>
        )
      }
      return <ChatHome visibility={visibility} onOpenSub={onOpenSub} />

    case 'notifications':
      if (sub === 'advanced') return <NotificationsAdvancedSubpage visibility={visibility} />
      if (sub === 'webhook') return <WebhookSubpage push={push} onDirty={onWebhookDirty} />
      if (sub === 'deliveries') return <DeliveriesSubpage push={push} />
      return <NotificationsHome push={push} visibility={visibility} onOpenSub={onOpenSub} />

    case 'terminal':
      if (sub === 'advanced') {
        return (
          <section className="section sm-sub-head-sr">
            <h2>{t('settings.sub.advanced')}</h2>
            <div className="settings-group">
              {isSettingItemVisible('optionIsMeta', visibility) && (
                <Switch
                  label={t('settings.optionIsMeta')}
                  hint={t('settings.optionIsMetaHint')}
                  icon={<Command {...ROW_ICON} />}
                  itemId="optionIsMeta"
                  checked={prefs.optionIsMeta}
                  onChange={(v) => setPrefs({ optionIsMeta: v })}
                />
              )}
              <Switch
                label={t('settings.webgl')}
                hint={t('settings.webglHint')}
                icon={<Cpu {...ROW_ICON} />}
                itemId="webgl"
                checked={prefs.webgl}
                onChange={(v) => setPrefs({ webgl: v })}
              />
              <Setting
                label={t('settings.remoteClipboard')}
                hint={t('settings.remoteClipboardHint')}
                icon={<Clipboard {...ROW_ICON} />}
                id={clipId}
                itemId="remoteClipboard"
              >
                <Seg
                  labelledBy={clipId}
                  value={prefs.remoteClipboard}
                  options={[
                    ['off', t('settings.remoteClipboardOff')],
                    ['ask', t('settings.remoteClipboardAsk')],
                    ['allow', t('settings.remoteClipboardAllow')],
                  ]}
                  onChange={(v) => setPrefs({ remoteClipboard: v })}
                />
              </Setting>
              <Switch
                label={t('settings.screenReader')}
                hint={t('settings.screenReaderHint')}
                icon={<Eye {...ROW_ICON} />}
                itemId="screenReader"
                checked={reader}
                onChange={setScreenReader}
              />
            </div>
          </section>
        )
      }
      return (
        <>
          <section className="section">
            <h2>{t('settings.terminal.display')}</h2>
            <div className="settings-group">
              <Setting label={t('settings.termTheme')} hint={t('settings.syncedHint')} icon={<Palette {...ROW_ICON} />} id={ttId} itemId="termTheme">
                <button type="button" className="btn scheme-btn" aria-labelledby={`${ttId} ${ttId}-v`} onClick={onOpenSchemes}>
                  <span id={`${ttId}-v`}><CurrentScheme /></span>
                  <ChevronRight size={15} />
                </button>
              </Setting>
              <Setting label={t('settings.fontSize')} hint={t('settings.fontSizeHint')} icon={<Type {...ROW_ICON} />} id={fsId} itemId="fontSize">
                <div className="font-size-ctl">
                  <div className="font-presets" role="group" aria-label={t('settings.fontSizePresets')}>
                    {FONT_SIZE_PRESETS.map((sz) => (
                      <button
                        key={sz}
                        type="button"
                        className={'font-preset-chip' + (prefs.fontSize === sz ? ' is-active' : '')}
                        aria-pressed={prefs.fontSize === sz}
                        onClick={() => setPrefs({ fontSize: sz })}
                      >
                        {sz}
                      </button>
                    ))}
                  </div>
                  <div className="stepper" role="group" aria-labelledby={fsId}>
                    <button type="button" className="icon-btn" aria-label={t('settings.fontSmaller')} disabled={prefs.fontSize <= FONT_MIN} onClick={() => stepFont(-1)}>
                      <Minus size={15} />
                    </button>
                    <span className="value" aria-live="polite">{prefs.fontSize}</span>
                    <button type="button" className="icon-btn" aria-label={t('settings.fontLarger')} disabled={prefs.fontSize >= FONT_MAX} onClick={() => stepFont(1)}>
                      <Plus size={15} />
                    </button>
                  </div>
                </div>
              </Setting>
            </div>
          </section>
          <section className="section">
            <h2>{t('settings.section.more')}</h2>
            <div className="settings-group">
              <SettingNavRow
                label={t('settings.sub.advanced')}
                hint={t('settings.sub.termAdvHint')}
                icon={<SlidersHorizontal {...ROW_ICON} />}
                onClick={() => onOpenSub('advanced')}
              />
            </div>
          </section>
        </>
      )

    case 'touch': {
      if (sub === 'keybar') {
        return (
          <div data-setting-item="customKeys">
            <CustomKeysSection />
          </div>
        )
      }
      const touchLayout = layoutIn(prefs.keyLayout, prefs.customKeys)
      const customKeyCount = [...touchLayout.pinned, ...touchLayout.row].filter((k) => !isBuiltin(k)).length
      return (
        <section className="section sm-sub-head-sr">
          <h2>{t('settings.touch')}</h2>
          <div className="settings-group">
            <Switch
              label={t('settings.keybar')}
              hint={t('settings.keybarHint')}
              icon={<Keyboard {...ROW_ICON} />}
              itemId="keybar"
              checked={prefs.keybar}
              onChange={(v) => setPrefs({ keybar: v })}
            />
            {isSettingItemVisible('tapKeyboard', visibility) && (
              <Switch
                label={t('settings.tapKeyboard')}
                hint={t('settings.tapKeyboardHint')}
                info={t('settings.tapKeyboardInfo')}
                icon={<Hand {...ROW_ICON} />}
                itemId="tapKeyboard"
                checked={prefs.tapKeyboard}
                onChange={(v) => setPrefs({ tapKeyboard: v })}
              />
            )}
            <SettingNavRow
              label={t('keybar.customizeTitle')}
              hint={t('keybar.customizeHint')}
              summary={customKeyCount > 0 ? t('settings.status.customKeyCount', { n: customKeyCount }) : t('keybar.defaultSummary')}
              icon={<SlidersHorizontal {...ROW_ICON} />}
              itemId="customKeys"
              onClick={() => onOpenSub('keybar')}
            />
          </div>
        </section>
      )
    }

    case 'subscriptions':
      return (
        <div data-setting-item="subscriptions">
          <SubscriptionsSection via={props.subscriptionsVia} heading={false} />
        </div>
      )

    case 'account':
      if (sub === 'tokens') return <AccessTokensSubpage />
      return (
        <>
          <section className="section sm-sub-head-sr">
            <h2>{t('settings.account')}</h2>
            <div className="settings-group">
              <div className="sm-profile-banner">
                <Avatar id={me?.id} at={me?.avatar_at} name={me?.display_name || me?.username || '?'} className="sm-avatar" />
                <div className="sm-profile-meta">
                  <span className="sm-profile-name">{me?.display_name || me?.username}</span>
                  <span className="hint">
                    @{me?.username}
                    {me?.role === 'admin' ? ` · ${t('admin.roleAdmin')}` : ''}
                  </span>
                </div>
              </div>
              <AvatarSetting preview={false} />
              <ProfileSetting onDirty={onProfileDirty} />
            </div>
          </section>
          <section className="section">
            <h2>{t('settings.account.security')}</h2>
            <div className="settings-group">
              <PasswordSetting />
              {isSettingItemVisible('sso', visibility) && <SSOSetting />}
              <TwoStepSetting />
              <SettingNavRow
                label={t('settings.sub.tokens')}
                hint={t('settings.sub.tokensHint')}
                icon={<KeyRound {...ROW_ICON} />}
                itemId="accessTokens"
                onClick={() => onOpenSub('tokens')}
              />
            </div>
          </section>
          <section className="section">
            <h2>{t('settings.account.session')}</h2>
            <div className="settings-group">
              <Setting label={t('nav.signOut')} hint={me?.username ? `@${me.username}` : undefined} icon={<LogOut {...ROW_ICON} />} itemId="signOut">
                <button
                  type="button"
                  className="btn"
                  onClick={() => {
                    if (modal) onClose?.()
                    void signOut(setMe, toast)
                  }}
                >
                  <LogOut size={14} strokeWidth={1.75} aria-hidden="true" />
                  <span>{t('nav.signOut')}</span>
                </button>
              </Setting>
            </div>
          </section>
        </>
      )

    case 'sysconf':
      if (me?.role !== 'admin') return null
      return (
        <AdminSystemSettingsContent
          sub={isSystemSettingsSubId(sub) ? sub : null}
          onOpenSub={(s) => onOpenSub(s)}
          onDirty={onSysconfDirty}
          onOpenAccount={() => onSelectCat('account', null)}
        />
      )
  }
}

function SettingsSearchResults(props: {
  items: SettingsItemDef[]
  cats?: SettingsCatDef[]
  links: SettingsLinkDef[]
  onSelectItem: (item: SettingsItemDef) => void
  onSelectCat?: (cat: SettingsCatId) => void
  onSelectLink?: (e: React.MouseEvent<HTMLAnchorElement>) => void
}) {
  const fallbackCats = props.cats ?? []
  if (props.items.length === 0 && props.links.length === 0 && fallbackCats.length === 0) {
    return <p className="sm-empty">{t('settings.searchNone')}</p>
  }
  return (
    <>
      {props.items.length > 0 && (
        <section className="section">
          <h2>{t('settings.searchResults')}</h2>
          <div className="settings-group">
            {props.items.map((item) => {
              const catDef = getCatDef(item.cat)
              const subDef = item.sub ? getSubpageDef(item.cat, item.sub) : null
              const pathLabel = subDef ? `${t(catDef.labelKey)} / ${t(subDef.labelKey)}` : t(catDef.labelKey)
              return (
                <button
                  key={item.id}
                  type="button"
                  className="setting setting-link"
                  onClick={() => props.onSelectItem(item)}
                >
                  {renderSettingsIcon(catDef.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                  <span className="setting-label">
                    <span>{t(item.labelKey)}</span>
                    <span className="hint">{pathLabel}</span>
                  </span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </button>
              )
            })}
          </div>
        </section>
      )}
      {fallbackCats.length > 0 && props.onSelectCat && (
        <section className="section">
          <h2>{t('settings.searchCategories')}</h2>
          <div className="settings-group">
            {fallbackCats.map((c) => (
              <button
                key={c.id}
                type="button"
                className="setting setting-link"
                onClick={() => props.onSelectCat?.(c.id)}
              >
                {renderSettingsIcon(c.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                <span className="setting-label"><span>{t(c.labelKey)}</span></span>
                <ChevronRight size={15} className="chev" aria-hidden="true" />
              </button>
            ))}
          </div>
        </section>
      )}
      {props.links.length > 0 && (
        <section className="section">
          <h2>{t('settings.more')}</h2>
          <div className="settings-group">
            {props.links.map((link) => (
              <AppLink
                key={link.id}
                href={link.href}
                className="setting setting-link"
                onClick={props.onSelectLink}
              >
                {renderSettingsIcon(link.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                <span className="setting-label"><span>{t(link.labelKey)}</span></span>
                <ChevronRight size={15} className="chev" aria-hidden="true" />
              </AppLink>
            ))}
          </div>
        </section>
      )}
    </>
  )
}

function SettingsWorkbench({
  modal,
  initialCat,
  initialSub,
  initialFocusItem,
  subscriptionsVia,
  targetNonce,
  closeRequestNonce,
  onClose,
  onDirtyChange,
}: {
  modal?: boolean
  initialCat?: SettingsCatId
  initialSub?: SettingsSubId | null
  initialFocusItem?: string | null
  subscriptionsVia?: string
  targetNonce?: number
  closeRequestNonce?: number
  onClose?: () => void
  onDirtyChange?: (dirty: boolean) => void
}) {
  const { me, boot } = useSession()
  const prefs = usePrefs()
  const path = usePath()
  const urlRoute = useMemo(() => (modal ? { cat: null, sub: null } : parseSettingsPath(path)), [modal, path])
  const push = usePushInfo()
  const [lang, setLangState] = useState<Lang>(getLang())
  useEffect(() => subscribeLang(() => setLangState(getLang())), [])
  const [profileDirty, setProfileDirty] = useState(false)
  const [translateDirty, setTranslateDirty] = useState(false)
  const [speechDirty, setSpeechDirty] = useState(false)
  const [webhookDirty, setWebhookDirty] = useState(false)
  const [sysconfDirty, setSysconfDirty] = useState(false)
  const [schemesOpen, setSchemesOpen] = useState(false)
  const [langAsk, setLangAsk] = useState<Lang | null>(null)
  const [leaveAction, setLeaveAction] = useState<(() => void) | null>(null)
  const [discardNonce, setDiscardNonce] = useState(0)
  const isAdmin = me?.role === 'admin'
  const initSafeCat: SettingsCatId = initialCat && (initialCat !== 'sysconf' || isAdmin) ? initialCat : 'general'
  const initSafeSub: SettingsSubId | null = initialSub && getSubpageDef(initSafeCat, initialSub) ? initialSub : null
  const [modalCat, setModalCat] = useState<SettingsCatId>(initSafeCat)
  const [modalSub, setModalSub] = useState<SettingsSubId | null>(initSafeSub)
  const [query, setQuery] = useState('')
  const [focusItemId, setFocusItemId] = useState<string | null>(() => {
    if (initialFocusItem) return initialFocusItem
    if (!modal) return new URLSearchParams(location.search).get('focus') || null
    return null
  })
  const shellRef = useRef<HTMLDivElement>(null)
  const navRef = useRef<HTMLElement>(null)
  const searchRef = useRef<HTMLInputElement>(null)
  const bodyRef = useRef<HTMLDivElement>(null)
  const handledTargetNonce = useRef(targetNonce ?? 0)
  const handledCloseNonce = useRef(closeRequestNonce ?? 0)
  const skipDirtyForTargetRef = useRef(false)
  const modalCatRef = useRef(modalCat)
  modalCatRef.current = modalCat
  const modalSubRef = useRef(modalSub)
  modalSubRef.current = modalSub
  const pathRef = useRef(path)
  pathRef.current = path
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose

  const hasDirty = profileDirty || translateDirty || speechDirty || webhookDirty || sysconfDirty
  const hasDirtyRef = useRef(hasDirty)
  hasDirtyRef.current = hasDirty
  useEffect(() => {
    onDirtyChange?.(hasDirty)
  }, [hasDirty, onDirtyChange])

  useEffect(() => registerDraftCheck(() => hasDirtyRef.current, { alwaysConfirm: true }), [])

  useEffect(() => {
    return registerNavGuard((to, proceed) => {
      if (!hasDirtyRef.current) return false
      const targetPath = to.split(/[?#]/)[0]
      const fromAdminSettings = modal && pathRef.current === '/admin/settings'
      const staysInAdminModal = fromAdminSettings && targetPath === '/admin/settings'
      setLeaveAction(() => () => {
        if (staysInAdminModal) {
          skipDirtyForTargetRef.current = true
          proceed()
          return
        }
        // When leaving /admin/settings, app.tsx closes the modal once path changes;
        // calling onClose() before an async history traversal would run navigate('/', true).
        if (modal && !fromAdminSettings) onCloseRef.current?.()
        proceed()
      })
      return true
    })
  }, [modal])

  useEffect(() => {
    if (modal) return
    const f = new URLSearchParams(location.search).get('focus')
    if (f) setFocusItemId(f)
  }, [modal, path])

  const resetScrollTop = useCallback(() => {
    if (bodyRef.current) bodyRef.current.scrollTop = 0
    if (shellRef.current) shellRef.current.scrollTop = 0
  }, [])

  useEffect(() => {
    if (!modal || !initialCat) return
    const nextNonce = targetNonce ?? 0
    if (nextNonce === handledTargetNonce.current) return
    handledTargetNonce.current = nextNonce
    const safeCat: SettingsCatId = initialCat === 'sysconf' && !isAdmin ? 'general' : initialCat
    const safeSub: SettingsSubId | null = initialSub && getSubpageDef(safeCat, initialSub) ? initialSub : null
    if (safeCat === modalCatRef.current && safeSub === modalSubRef.current) {
      skipDirtyForTargetRef.current = false
      setQuery('')
      setFocusItemId(initialFocusItem ?? null)
      return
    }
    const applyTarget = () => {
      setModalCat(safeCat)
      setModalSub(safeSub)
      setQuery('')
      setFocusItemId(initialFocusItem ?? null)
      resetScrollTop()
    }
    const skipDirty = skipDirtyForTargetRef.current
    skipDirtyForTargetRef.current = false
    if (hasDirtyRef.current && !skipDirty) {
      setLeaveAction(() => applyTarget)
    } else {
      applyTarget()
    }
  }, [modal, initialCat, initialSub, initialFocusItem, targetNonce, isAdmin, resetScrollTop])

  useEffect(() => {
    if (!modal || !onClose || !closeRequestNonce || closeRequestNonce === handledCloseNonce.current) return
    handledCloseNonce.current = closeRequestNonce
    if (hasDirtyRef.current) {
      setLeaveAction(() => onClose)
    } else {
      onClose()
    }
  }, [modal, onClose, closeRequestNonce])

  // Redirect /settings?sso=... to account on desktop page too
  useEffect(() => {
    if (modal) return
    const q = new URLSearchParams(location.search)
    if ((q.has('sso') || q.has('sso_error')) && urlRoute.cat !== 'account') {
      navigate('/settings/account' + location.search, true)
    }
  }, [modal, urlRoute.cat])

  const rawCat: SettingsCatId = modal ? modalCat : (urlRoute.cat ?? 'general')
  const cat: SettingsCatId = rawCat === 'sysconf' && !isAdmin ? 'general' : rawCat
  const sub: SettingsSubId | null = rawCat === 'sysconf' && !isAdmin ? null : (modal ? modalSub : urlRoute.sub)

  const switchLang = (v: Lang) => {
    setLang(v)
    setLangState(v)
    void syncUserLang(v).finally(() => reloadPage())
  }
  const requestLang = (v: Lang) => {
    if (v !== lang && hasDirty) setLangAsk(v)
    else if (v !== lang) switchLang(v)
  }

  useEffect(() => {
    if (!modal) return
    const onKey = (e: KeyboardEvent) => {
      const active = document.activeElement
      if (
        shouldInterceptSettingsSearchShortcut({
          modal: true,
          key: e.key,
          metaKey: e.metaKey,
          ctrlKey: e.ctrlKey,
          shiftKey: e.shiftKey,
          altKey: e.altKey,
          focusInModal: Boolean(shellRef.current && active && shellRef.current.contains(active)),
          focusInSearch: active === searchRef.current,
        })
      ) {
        e.preventDefault()
        searchRef.current?.focus()
        searchRef.current?.select()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [modal])

  const hasRecordings = !!boot?.recordings
  const oidcEnabled = !!boot?.oidc?.enabled
  const pushEnabled = push.info ? Boolean(push.info.enabled) : true
  const visibility: SettingsVisibility = useMemo(
    () => ({
      isMac,
      oidcEnabled,
      chimeOn: prefs.chime !== 'off',
      notifySubagentsOn: prefs.notifySubagents !== 'off',
      keybarOn: prefs.keybar,
      pushEnabled,
    }),
    [oidcEnabled, prefs.chime, prefs.notifySubagents, prefs.keybar, pushEnabled],
  )
  const i18nRev = getI18nRev()
  const { cats: matchedCats, unmatchedCats, links: matchedLinks, groups: navGroups, items: matchedItems } = useMemo(
    () => filterSettingsNav({ query, isAdmin, hasRecordings, visibility }),
    [query, isAdmin, hasRecordings, visibility, i18nRev],
  )

  // Keep activeCat pinned to the selected category while searching so
  // SettingsCategoryContent stays mounted and unsaved drafts are never lost (S3).
  const activeCat = cat
  const activeDef = getCatDef(activeCat)
  const activeSubDef = sub ? getSubpageDef(activeCat, sub) : null
  const workbenchWindowTitle = modal ? null : t((activeSubDef ?? activeDef).labelKey)
  useEffect(() => {
    if (modal) return
    setScopedLocationTitle('settings', workbenchWindowTitle)
  }, [modal, workbenchWindowTitle])
  useEffect(() => {
    if (modal) return
    return () => setScopedLocationTitle('settings', null)
  }, [modal])
  const searching = query.trim().length > 0

  const doSelectCat = (id: SettingsCatId, nextSub: SettingsSubId | null = null) => {
    if (modal) {
      setModalCat(id)
      setModalSub(nextSub)
    } else {
      navigate(buildSettingsPath(id, nextSub), false, null, true)
    }
    resetScrollTop()
  }

  const guardNavigation = (run: () => void) => {
    if (hasDirty) {
      setLeaveAction(() => run)
      return
    }
    run()
  }

  const selectCat = (id: SettingsCatId, nextSub: SettingsSubId | null = null) => {
    if (id === activeCat && nextSub === (activeSubDef?.id ?? null)) return
    guardNavigation(() => doSelectCat(id, nextSub))
  }

  const requestClose = () => {
    if (!onClose) return
    guardNavigation(onClose)
  }

  const handleSelectSearchItem = (item: SettingsItemDef) => {
    const targetSub = item.sub ?? null
    if (item.cat === activeCat && targetSub === (activeSubDef?.id ?? null)) {
      setQuery('')
      setFocusItemId(item.id)
      return
    }
    guardNavigation(() => {
      setQuery('')
      doSelectCat(item.cat, targetSub)
      setFocusItemId(item.id)
    })
  }

  const handleSelectExternalLink = (e: React.MouseEvent<HTMLAnchorElement>, href: string) => {
    if (!isPlainPrimaryClick(e)) return
    if (hasDirty) {
      e.preventDefault()
      setLeaveAction(() => () => {
        onClose?.()
        navigate(href, false, null, true)
      })
    } else {
      onClose?.()
    }
  }

  const [shortViewport, setShortViewport] = useState(false)

  const scrollFocusedFieldIntoView = useCallback(() => {
    const shell = shellRef.current
    const body = bodyRef.current
    const active = document.activeElement
    if (!shell || !(active instanceof HTMLElement) || !shell.contains(active)) return
    if (!active.matches('input, textarea, select, [contenteditable="true"]')) return
    const vv = window.visualViewport
    const zoomed = vv ? (vv.scale ?? 1) > 1.01 : false
    const vvTop = vv && !zoomed ? Math.max(0, vv.offsetTop) : 0
    const vvBottom = vv && !zoomed ? vvTop + vv.height : window.innerHeight
    const shellOverflow = getComputedStyle(shell).overflowY
    const shellScrolls =
      (shellOverflow === 'auto' || shellOverflow === 'scroll') && shell.scrollHeight > shell.clientHeight
    const scroller = shellScrolls ? shell : body
    if (!scroller) return
    const sr = scroller.getBoundingClientRect()
    const head = shell.querySelector<HTMLElement>('.sm-head')
    const inBody = Boolean(body && body.contains(active))
    const topBound =
      Math.max(sr.top, vvTop) +
      (shellScrolls && inBody && head ? Math.ceil(head.getBoundingClientRect().height) : 0)
    const bottomBound = Math.min(sr.bottom, vvBottom)
    const ar = active.getBoundingClientRect()
    const avail = Math.max(0, bottomBound - topBound)
    const pad = Math.min(8, Math.max(0, Math.floor((avail - ar.height) / 2)))
    if (ar.bottom > bottomBound - pad) {
      scroller.scrollTop += ar.bottom - (bottomBound - pad)
    } else if (ar.top < topBound + pad) {
      scroller.scrollTop -= topBound + pad - ar.top
    }
  }, [])

  useEffect(() => {
    if (!modal || typeof window === 'undefined') {
      setShortViewport(false)
      return
    }
    let raf = 0
    const syncShort = () => {
      const vv = window.visualViewport
      const zoomed = vv ? (vv.scale ?? 1) > 1.01 : false
      const effH = vv && !zoomed ? vv.height : window.innerHeight
      setShortViewport(effH <= 420)
    }
    const ensureFocusedVisible = () => {
      syncShort()
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(scrollFocusedFieldIntoView)
    }
    syncShort()
    const shell = shellRef.current
    const vv = window.visualViewport
    shell?.addEventListener('focusin', ensureFocusedVisible)
    window.addEventListener('resize', ensureFocusedVisible)
    vv?.addEventListener('resize', ensureFocusedVisible)
    vv?.addEventListener('scroll', ensureFocusedVisible)
    return () => {
      cancelAnimationFrame(raf)
      shell?.removeEventListener('focusin', ensureFocusedVisible)
      window.removeEventListener('resize', ensureFocusedVisible)
      vv?.removeEventListener('resize', ensureFocusedVisible)
      vv?.removeEventListener('scroll', ensureFocusedVisible)
    }
  }, [modal, scrollFocusedFieldIntoView])

  useLayoutEffect(() => {
    if (!modal || !shortViewport) return
    scrollFocusedFieldIntoView()
  }, [modal, shortViewport, scrollFocusedFieldIntoView])

  const prevViewRef = useRef<string | null>(null)
  const activeSubId = activeSubDef?.id ?? null
  useLayoutEffect(() => {
    const viewKey = `${activeCat}:${activeSubId ?? ''}`
    if (prevViewRef.current !== null && prevViewRef.current !== viewKey) {
      resetScrollTop()
    }
    prevViewRef.current = viewKey
  }, [activeCat, activeSubId, resetScrollTop])

  useSearchItemFocus(bodyRef, focusItemId, () => setFocusItemId(null), [activeCat, sub, searching])

  useLayoutEffect(() => {
    if (searching) return
    const nav = navRef.current
    if (!nav) return
    const cur = nav.querySelector<HTMLElement>('.sm-nav-item[aria-current="page"]')
    if (!cur) return
    const group = cur.closest<HTMLElement>('.sm-group[data-settings-group="admin"]')
    ;(group ?? cur).scrollIntoView({ block: 'nearest' })
  }, [activeCat, searching])

  const renderCatNavBtn = (item: SettingsCatDef) => (
    <button
      key={item.id}
      type="button"
      className="sm-nav-item"
      aria-current={!searching && activeCat === item.id ? 'page' : undefined}
      onClick={() => {
        if (item.id === activeCat && (activeSubDef?.id ?? null) === null) {
          setQuery('')
          return
        }
        guardNavigation(() => {
          setQuery('')
          doSelectCat(item.id, null)
        })
      }}
    >
      {renderSettingsIcon(item.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true })}
      <span>{t(item.labelKey)}</span>
    </button>
  )

  const renderLinkNavItem = (link: SettingsLinkDef) => (
    <AppLink
      key={link.id}
      href={link.href}
      className="sm-nav-item sm-nav-link"
      onClick={(e) => handleSelectExternalLink(e, link.href)}
    >
      {renderSettingsIcon(link.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true })}
      <span>{t(link.labelKey)}</span>
      <ChevronRight size={13} className="sm-nav-chev" aria-hidden="true" />
    </AppLink>
  )

  return (
    <div ref={shellRef} className={'sm-shell' + (modal ? ' is-modal' : ' is-page') + (modal && shortViewport ? ' is-short-vv' : '')}>
      <aside className="sm-side" aria-label={t('settings.title')}>
        <div className="sm-side-top">
          <span className="sm-brand">{t('settings.title')}</span>
        </div>
        <div className="sm-search-wrap">
          <label className="sm-search">
            <Search size={14} strokeWidth={1.75} className="sm-search-ic" aria-hidden="true" />
            <input
              ref={searchRef}
              type="text"
              data-touch-nofocus=""
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && searching && matchedItems.length > 0) {
                  e.preventDefault()
                  handleSelectSearchItem(matchedItems[0])
                }
              }}
              placeholder={t('settings.searchPlaceholder')}
              aria-label={t('settings.searchPlaceholder')}
            />
            {query ? (
              <button type="button" className="icon-btn sm-search-clear" onClick={() => setQuery('')} aria-label={t('settings.searchClear')}>
                <X size={13} aria-hidden="true" />
              </button>
            ) : modal ? (
              <span className="sm-search-kbd" aria-hidden="true">{isMac ? '⌘F' : 'Ctrl+F'}</span>
            ) : null}
          </label>
        </div>
        <nav ref={navRef} className="sm-nav" aria-label={t('settings.title')}>
          {navGroups.map((g) => (
            <div key={g.id} className="sm-group" data-settings-group={g.id}>
              <div className="sm-group-label">{t(g.labelKey)}</div>
              {g.id === 'admin' ? (
                <>
                  {g.links.map(renderLinkNavItem)}
                  {g.cats.map(renderCatNavBtn)}
                </>
              ) : (
                <>
                  {g.cats.map(renderCatNavBtn)}
                  {g.links.map(renderLinkNavItem)}
                </>
              )}
            </div>
          ))}
          {matchedCats.length === 0 && matchedLinks.length === 0 && <p className="sm-empty">{t('settings.searchNone')}</p>}
        </nav>
      </aside>
      <div className="sm-main">
        <header className="sm-head">
          <div className="sm-crumb-bar">
            {!searching && activeSubDef && (
              <BackButton
                className="sm-sub-back"
                size={16}
                label={t('settings.back')}
                title={t('settings.back')}
                onClick={() => selectCat(activeCat, null)}
              />
            )}
            <nav className="sm-crumb" aria-label={t('settings.title')}>
              <span className="sm-crumb-root">{t('settings.title')}</span>
              <span className="sm-crumb-sep" aria-hidden="true">/</span>
              {searching ? (
                <span className="sm-crumb-cur">{t('settings.searchResults')}</span>
              ) : activeSubDef ? (
                <>
                  <button
                    type="button"
                    className="sm-crumb-btn"
                    onClick={() => selectCat(activeCat, null)}
                  >
                    {t(activeDef.labelKey)}
                  </button>
                  <span className="sm-crumb-sep" aria-hidden="true">/</span>
                  <span className="sm-crumb-cur">{t(activeSubDef.labelKey)}</span>
                </>
              ) : (
                <span className="sm-crumb-cur">{t(activeDef.labelKey)}</span>
              )}
            </nav>
          </div>
          {modal && onClose && (
            <button type="button" className="icon-btn sm-close" onClick={requestClose} aria-label={t('common.close')} title={t('common.close')}>
              <X size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
        </header>
        <div className="sm-body" ref={bodyRef}>
          {searching && (
            <SettingsSearchResults
              items={matchedItems}
              cats={unmatchedCats}
              links={matchedLinks}
              onSelectItem={handleSelectSearchItem}
              onSelectCat={(cid) => {
                if (cid === activeCat && (activeSubDef?.id ?? null) === null) {
                  setQuery('')
                  return
                }
                guardNavigation(() => {
                  setQuery('')
                  doSelectCat(cid, null)
                })
              }}
              onSelectLink={(e) => {
                const href = e.currentTarget.getAttribute('href')
                if (href) handleSelectExternalLink(e, href)
              }}
            />
          )}
          <div className="sm-content-wrap" hidden={searching}>
            <SettingsCategoryContent
              key={discardNonce}
              cat={activeCat}
              sub={activeSubDef?.id ?? null}
              visibility={visibility}
              desktopView
              modal={modal}
              onClose={onClose}
              onOpenSub={(s) => selectCat(activeCat, s)}
              onSelectCat={(cid, nextSub) => selectCat(cid, nextSub ?? null)}
              onProfileDirty={setProfileDirty}
              onTranslateDirty={setTranslateDirty}
              onSpeechDirty={setSpeechDirty}
              onWebhookDirty={setWebhookDirty}
              onSysconfDirty={setSysconfDirty}
              lang={lang}
              onRequestLang={requestLang}
              onOpenSchemes={() => setSchemesOpen(true)}
              push={push}
              subscriptionsVia={subscriptionsVia}
            />
          </div>
        </div>
      </div>
      {schemesOpen && <SchemeDialog onClose={() => setSchemesOpen(false)} />}
      {langAsk && (
        <Confirm title={t('settings.langTitle')} body={t('settings.langUnsaved')} confirm={t('settings.langSwitch')} onClose={() => setLangAsk(null)} onConfirm={() => switchLang(langAsk)} />
      )}
      {leaveAction && (
        <Confirm
          title={t('settings.unsavedTitle')}
          body={t('settings.unsavedBody')}
          confirm={t('settings.unsavedLeave')}
          danger
          onClose={() => setLeaveAction(null)}
          onConfirm={() => {
            const run = leaveAction
            setLeaveAction(null)
            setProfileDirty(false)
            setTranslateDirty(false)
            setSpeechDirty(false)
            setWebhookDirty(false)
            setSysconfDirty(false)
            hasDirtyRef.current = false
            setDiscardNonce((n) => n + 1)
            run()
          }}
        />
      )}
    </div>
  )
}

function findVisibleSettingsEntry(): HTMLElement | null {
  const candidates = document.querySelectorAll<HTMLElement>(
    '.wb-rail a[href="/settings"], .tabbar a[href="/settings"], .sidebar a[href="/settings"]',
  )
  for (const el of candidates) {
    if (!el.isConnected || el.closest('[inert], .inactive, [hidden]')) continue
    const cs = getComputedStyle(el)
    if (cs.display === 'none' || cs.visibility === 'hidden') continue
    const r = el.getBoundingClientRect()
    if (r.width > 0 && r.height > 0) return el
  }
  return null
}

export function SettingsDialog({
  initialCat,
  initialSub,
  initialFocusItem,
  subscriptionsVia,
  targetNonce,
  closeRequestNonce,
  onClose,
}: {
  initialCat?: SettingsCatId
  initialSub?: SettingsSubId | null
  initialFocusItem?: string | null
  subscriptionsVia?: string
  targetNonce?: number
  closeRequestNonce?: number
  onClose: () => void
}) {
  const [dirty, setDirty] = useState(false)
  const [guardedCloseNonce, setGuardedCloseNonce] = useState(0)
  return (
    <Dialog
      title={t('settings.title')}
      onClose={onClose}
      onGuardedClose={() => setGuardedCloseNonce((n) => n + 1)}
      hideTitle
      guard={dirty}
      fallbackFocus={findVisibleSettingsEntry}
      className="dlg settings-modal"
      dialogProps={{ 'data-touch-nofocus': '' } as React.HTMLAttributes<HTMLDivElement>}
    >
      <SettingsWorkbench
        modal
        initialCat={initialCat}
        initialSub={initialSub}
        initialFocusItem={initialFocusItem}
        subscriptionsVia={subscriptionsVia}
        targetNonce={targetNonce}
        closeRequestNonce={(closeRequestNonce ?? 0) + guardedCloseNonce}
        onClose={onClose}
        onDirtyChange={setDirty}
      />
    </Dialog>
  )
}

function useCategorySummaries(push: ReturnType<typeof usePushInfo>, lang: Lang): Record<SettingsCatId, ReactNode> {
  const { me } = useSession()
  const prefs = usePrefs()
  const schemeName = useCurrentSchemeName()
  const { config: translateCfg } = useTranslateConfig()

  const themeText =
    prefs.theme === 'system'
      ? t('settings.themeSystem')
      : prefs.theme === 'light'
        ? t('settings.themeLight')
        : t('settings.themeDark')
  const langText = lang === 'zh-CN' ? '简体中文' : 'English'

  const groupText =
    prefs.sidebarGroup === 'status'
      ? t('convo.order.groupStatus')
      : prefs.sidebarGroup === 'project'
        ? t('convo.order.groupProject')
        : t('convo.order.groupSession')
  const translateText = translateCfg?.enabled ? t('settings.status.translateOn') : t('settings.status.translateOff')

  const chimeText =
    prefs.chime === 'off'
      ? t('settings.chimeOff')
      : prefs.chime === 'done'
        ? t('settings.chimeDone')
        : t('settings.chimeAll')
  const toneText =
    prefs.chimeTone === 'bell'
      ? t('settings.chimeToneBell')
      : prefs.chimeTone === 'soft'
        ? t('settings.chimeToneSoft')
        : t('settings.chimeTonePing')
  const notifyParts = [chimeText]
  if (prefs.chime !== 'off') notifyParts.push(toneText)
  if (push.view === 'on') notifyParts.push(t('push.enabled'))

  const layout = layoutIn(prefs.keyLayout, prefs.customKeys)
  const ownKeys = [...layout.pinned, ...layout.row].filter((k) => !isBuiltin(k)).length
  const touchParts = [prefs.keybar ? t('settings.status.on') : t('settings.status.off')]
  if (ownKeys > 0) touchParts.push(t('settings.status.customKeyCount', { n: ownKeys }))

  const accountSummary = me?.display_name
    ? `${me.display_name} (@${me.username})`
    : me?.username
      ? `@${me.username}`
      : ''

  return {
    general: `${themeText} · ${langText}`,
    chat: `${t('settings.status.groupBy', { by: groupText })} · ${translateText}`,
    notifications: notifyParts.join(' · '),
    terminal: `${schemeName} · ${prefs.fontSize}`,
    touch: touchParts.join(' · '),
    account: accountSummary,
    subscriptions: t('subs.entryHint'),
    sysconf: t('admin.sysSettings.scopeBanner'),
  }
}

export function SettingsPage() {
  // Follow the live viewport presentation immediately when there is no unsaved
  // draft; lock the current presentation while a draft is dirty so resizing or
  // rotating across the threshold never remounts forms and drops edits.
  const liveDesktop = useDesktopSettings()
  const [desktop, setDesktop] = useState(liveDesktop)
  const [workbenchDirty, setWorkbenchDirty] = useState(false)
  const [mobileDirty, setMobileDirty] = useState(false)
  const anyDirty = desktop ? workbenchDirty : mobileDirty
  useEffect(() => {
    if (!anyDirty && desktop !== liveDesktop) {
      setDesktop(liveDesktop)
    }
  }, [anyDirty, desktop, liveDesktop])

  if (desktop) {
    return (
      <main className="page page-settings-desktop">
        <SettingsWorkbench onDirtyChange={setWorkbenchDirty} />
      </main>
    )
  }
  return <MobileSettingsPage onDirtyChange={setMobileDirty} />
}

function MobileSettingsPage({ onDirtyChange }: { onDirtyChange: (dirty: boolean) => void }) {
  const path = usePath()
  const { me, setMe, boot } = useSession()
  const toast = useToast()
  const prefs = usePrefs()
  const push = usePushInfo()
  const [lang, setLangState] = useState<Lang>(getLang())
  useEffect(() => subscribeLang(() => setLangState(getLang())), [])
  const [profileDirty, setProfileDirty] = useState(false)
  const [translateDirty, setTranslateDirty] = useState(false)
  const [speechDirty, setSpeechDirty] = useState(false)
  const [webhookDirty, setWebhookDirty] = useState(false)
  const [sysconfDirty, setSysconfDirty] = useState(false)
  const [schemesOpen, setSchemesOpen] = useState(false)
  const [langAsk, setLangAsk] = useState<Lang | null>(null)
  const [reloadAsk, setReloadAsk] = useState<ReloadGuardReason | null>(null)
  const [leaveAction, setLeaveAction] = useState<(() => void) | null>(null)
  const [discardNonce, setDiscardNonce] = useState(0)
  const [query, setQuery] = useState('')
  const [focusItemId, setFocusItemId] = useState<string | null>(() => new URLSearchParams(location.search).get('focus') || null)
  const pageRef = useRef<HTMLElement>(null)

  const hasDirty = profileDirty || translateDirty || speechDirty || webhookDirty || sysconfDirty
  const hasDirtyRef = useRef(hasDirty)
  hasDirtyRef.current = hasDirty
  useEffect(() => {
    onDirtyChange(hasDirty)
  }, [hasDirty, onDirtyChange])
  useEffect(() => () => onDirtyChange(false), [onDirtyChange])
  const routeState = useMemo(() => parseSettingsPath(path), [path])
  const summaries = useCategorySummaries(push, lang)

  useEffect(() => {
    const f = new URLSearchParams(location.search).get('focus')
    if (f) setFocusItemId(f)
  }, [path])

  useEffect(() => registerDraftCheck(() => hasDirtyRef.current, { alwaysConfirm: true }), [])

  useEffect(
    () =>
      registerNavGuard((_to, proceed) => {
        if (!hasDirtyRef.current) return false
        setLeaveAction(() => proceed)
        return true
      }),
    [],
  )

  const switchLang = (v: Lang) => {
    setLang(v)
    setLangState(v)
    void syncUserLang(v).finally(() => reloadPage())
  }
  const requestLang = (v: Lang) => {
    if (v !== lang && hasDirty) setLangAsk(v)
    else if (v !== lang) switchLang(v)
  }

  const guardMobileNav = (run: () => void) => {
    if (hasDirty) {
      setLeaveAction(() => run)
      return
    }
    run()
  }

  const handleMobileReload = () => {
    const reason = manualReloadGuardReason(hasDirty)
    if (reason) {
      setReloadAsk(reason)
      return
    }
    reloadPage()
  }

  const mobileVersionLabel =
    formatChangelogVersion(boot?.version, boot?.commit) ?? formatVersionInfo(boot?.version, boot?.commit).display

  // OIDC callback lands on /settings?sso=linked or ?sso_error=... — jump to account so SSOSetting handles it.
  useEffect(() => {
    const q = new URLSearchParams(location.search)
    if ((q.has('sso') || q.has('sso_error')) && routeState.cat !== 'account') {
      navigate('/settings/account' + location.search, true)
    }
  }, [routeState.cat])

  // Back from a page opened here (phones): restore home scroll.
  useLayoutEffect(() => {
    if (routeState.cat !== null) return
    const y = takeSettingsScroll()
    if (y) window.scrollTo(0, y)
  }, [routeState.cat])

  useSearchItemFocus(pageRef, focusItemId, () => setFocusItemId(null), [routeState.cat, routeState.sub])

  const morePage = () => {
    rememberSettingsScroll()
  }

  const isAdmin = me?.role === 'admin'
  const hasRecordings = !!boot.recordings
  const oidcEnabled = !!boot.oidc?.enabled
  const pushEnabled = push.info ? Boolean(push.info.enabled) : true
  const visibility: SettingsVisibility = useMemo(
    () => ({
      isMac,
      oidcEnabled,
      chimeOn: prefs.chime !== 'off',
      notifySubagentsOn: prefs.notifySubagents !== 'off',
      keybarOn: prefs.keybar,
      pushEnabled,
    }),
    [oidcEnabled, prefs.chime, prefs.notifySubagents, prefs.keybar, pushEnabled],
  )
  const i18nRev = getI18nRev()
  const { items: matchedItems, unmatchedCats, links: matchedLinks } = useMemo(
    () => filterSettingsNav({ query, isAdmin, hasRecordings, visibility }),
    [query, isAdmin, hasRecordings, visibility, i18nRev],
  )

  const pageSections = fullPageSettingsSections({ isAdmin, hasRecordings })
  const searching = query.trim().length > 0

  const activeCat = routeState.cat === 'sysconf' && !isAdmin ? null : routeState.cat
  const validSub = activeCat && routeState.sub ? getSubpageDef(activeCat, routeState.sub) : null
  const mobileWindowTitle = activeCat ? t((validSub ?? getCatDef(activeCat)).labelKey) : null
  useEffect(() => {
    setScopedLocationTitle('settings', mobileWindowTitle)
  }, [mobileWindowTitle, lang])
  useEffect(() => () => setScopedLocationTitle('settings', null), [])

  const openCat = (c: SettingsCatId, s: SettingsSubId | null = null) => {
    if (activeCat === null) rememberSettingsScroll()
    navigate(buildSettingsPath(c, s), false, null, true)
    window.scrollTo({ top: 0 })
  }

  const handleSelectSearchItem = (item: SettingsItemDef) => {
    setQuery('')
    openCat(item.cat, item.sub ?? null)
    setFocusItemId(item.id)
  }

  // Category or subpage view (mobile & touch tablet)
  if (activeCat) {
    const catDef = getCatDef(activeCat)
    const backHref = validSub ? buildSettingsPath(activeCat) : '/settings'
    return (
      <main className="page page-form page-settings" ref={pageRef}>
        <div className="page-head settings-mobile-head">
          <BackButton
            className="settings-back-btn"
            label={t('settings.back')}
            onClick={() => guardMobileNav(() => navigate(backHref, false, null, true))}
          />
          <div className="settings-mobile-head-text">
            <nav className="sm-crumb settings-mobile-crumb" aria-label={t('settings.title')}>
              <button type="button" className="sm-crumb-btn" onClick={() => guardMobileNav(() => navigate('/settings', false, null, true))}>
                {t('settings.title')}
              </button>
              {validSub && (
                <>
                  <span className="sm-crumb-sep" aria-hidden="true">/</span>
                  <button type="button" className="sm-crumb-btn" onClick={() => guardMobileNav(() => navigate(buildSettingsPath(activeCat), false, null, true))}>
                    {t(catDef.labelKey)}
                  </button>
                </>
              )}
            </nav>
            <h1>{validSub ? t(validSub.labelKey) : t(catDef.labelKey)}</h1>
          </div>
        </div>

        <SettingsCategoryContent
          key={discardNonce}
          cat={activeCat}
          sub={validSub?.id ?? null}
          visibility={visibility}
          onOpenSub={(s) => guardMobileNav(() => openCat(activeCat, s))}
          onSelectCat={(cid, nextSub) => guardMobileNav(() => openCat(cid, nextSub ?? null))}
          onProfileDirty={setProfileDirty}
          onTranslateDirty={setTranslateDirty}
          onSpeechDirty={setSpeechDirty}
          onWebhookDirty={setWebhookDirty}
          onSysconfDirty={setSysconfDirty}
          lang={lang}
          onRequestLang={requestLang}
          onOpenSchemes={() => setSchemesOpen(true)}
          push={push}
        />

        {schemesOpen && <SchemeDialog onClose={() => setSchemesOpen(false)} />}
        {langAsk && (
          <Confirm title={t('settings.langTitle')} body={t('settings.langUnsaved')} confirm={t('settings.langSwitch')} onClose={() => setLangAsk(null)} onConfirm={() => switchLang(langAsk)} />
        )}
        {leaveAction && (
          <Confirm
            title={t('settings.unsavedTitle')}
            body={t('settings.unsavedBody')}
            confirm={t('settings.unsavedLeave')}
            danger
            onClose={() => setLeaveAction(null)}
            onConfirm={() => {
              const run = leaveAction
              setLeaveAction(null)
              setProfileDirty(false)
              setTranslateDirty(false)
              setSpeechDirty(false)
              setWebhookDirty(false)
              setSysconfDirty(false)
              hasDirtyRef.current = false
              setDiscardNonce((n) => n + 1)
              run()
            }}
          />
        )}
      </main>
    )
  }

  // Settings Home (mobile & touch tablet): category list + bottom admin/more group
  return (
    <main className="page page-form page-settings" ref={pageRef}>
      <div className="page-head"><h1>{t('settings.title')}</h1></div>

      <div className="settings-mobile-search">
        <label className="sm-search">
          <Search size={15} strokeWidth={1.75} className="sm-search-ic" aria-hidden="true" />
          <input
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && searching && matchedItems.length > 0) {
                e.preventDefault()
                handleSelectSearchItem(matchedItems[0])
              }
            }}
            placeholder={t('settings.searchPlaceholder')}
            aria-label={t('settings.searchPlaceholder')}
          />
          {query && (
            <button type="button" className="icon-btn sm-search-clear" onClick={() => setQuery('')} aria-label={t('settings.searchClear')}>
              <X size={14} aria-hidden="true" />
            </button>
          )}
        </label>
      </div>

      {searching ? (
        <SettingsSearchResults
          items={matchedItems}
          cats={unmatchedCats}
          links={matchedLinks}
          onSelectItem={handleSelectSearchItem}
          onSelectCat={(cid) => {
            setQuery('')
            openCat(cid)
          }}
          onSelectLink={morePage}
        />
      ) : (
        <>
          <section className="section" data-settings-home-list="">
            <div className="settings-group">
              {SETTINGS_CATS.filter((c) => !c.requiresAdmin).map((catItem) => (
                <button
                  key={catItem.id}
                  type="button"
                  className="setting setting-link settings-cat-row"
                  data-settings-cat={catItem.id}
                  onClick={() => openCat(catItem.id)}
                >
                  {renderSettingsIcon(catItem.iconKey, { size: 18, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                  <span className="setting-label">
                    <span>{t(catItem.labelKey)}</span>
                    <span className="hint settings-cat-summary">{summaries[catItem.id]}</span>
                  </span>
                  <ChevronRight size={16} className="chev" aria-hidden="true" />
                </button>
              ))}
            </div>
          </section>

          {pageSections.map((sec) => (
            <section key={sec.id} className="section" data-settings-section={sec.id}>
              <h2>{t(sec.labelKey)}</h2>
              <div className="settings-group">
                {sec.links.map((link) => (
                  <AppLink key={link.id} className="setting setting-link" href={link.href} onClick={morePage}>
                    {renderSettingsIcon(link.iconKey, { size: 18, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                    <span className="setting-label"><span>{t(link.labelKey)}</span></span>
                    <ChevronRight size={16} className="chev" aria-hidden="true" />
                  </AppLink>
                ))}
                {sec.cats.map((catItem) => (
                  <button
                    key={catItem.id}
                    type="button"
                    className="setting setting-link"
                    data-settings-cat={catItem.id}
                    onClick={() => openCat(catItem.id)}
                  >
                    {renderSettingsIcon(catItem.iconKey, { size: 18, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                    <span className="setting-label"><span>{t(catItem.labelKey)}</span></span>
                    <ChevronRight size={16} className="chev" aria-hidden="true" />
                  </button>
                ))}
              </div>
            </section>
          ))}

          <section className="section" data-settings-section="signOut">
            <div className="settings-group">
              <button
                type="button"
                className="setting setting-link settings-signout-row"
                onClick={() => void signOut(setMe, toast)}
              >
                <LogOut size={18} strokeWidth={1.75} className="row-icon" aria-hidden="true" />
                <span className="setting-label">
                  <span>{t('nav.signOut')}</span>
                  {me?.username && <span className="hint settings-cat-summary">@{me.username}</span>}
                </span>
              </button>
            </div>
          </section>

          <footer className="settings-mobile-pwa-foot" data-settings-section="appInfo">
            <div className="settings-mobile-pwa-ver">
              <span className="settings-mobile-pwa-name mono">
                Corral {mobileVersionLabel}
              </span>
            </div>
            <div className="settings-mobile-pwa-acts">
              <button
                type="button"
                className="btn settings-mobile-pwa-btn"
                data-settings-action="open-changelog"
                onClick={() => openAppChangelog()}
              >
                <History size={15} strokeWidth={1.85} aria-hidden="true" />
                <span>{t('settings.about.changelog')}</span>
              </button>
              <button
                type="button"
                className="btn settings-mobile-pwa-btn settings-mobile-reload-btn"
                data-settings-action="reload-app"
                onClick={handleMobileReload}
              >
                <RotateCw size={15} strokeWidth={1.85} aria-hidden="true" />
                <span>{t('settings.mobile.reloadApp')}</span>
              </button>
            </div>
          </footer>
        </>
      )}
      {reloadAsk && (
        <Confirm
          title={t(reloadAsk === 'draft' ? 'app.reloadConfirmTitle' : 'app.reloadActiveTitle')}
          body={t(reloadAsk === 'draft' ? 'app.reloadConfirmBody' : 'app.reloadActiveBody')}
          confirm={t('app.reloadAnyway')}
          danger
          onClose={() => setReloadAsk(null)}
          onConfirm={() => {
            setReloadAsk(null)
            reloadPage()
          }}
        />
      )}
    </main>
  )
}

// The account's picture (doc UI item 6, 11-24): chosen from the device, made a
// small square in the browser (squareAvatar) and only then sent.
function AvatarSetting({ preview }: { preview: boolean }) {
  const { me, patchMe } = useSession()
  const toast = useToast()
  const input = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const has = !!me?.avatar_at
  const send = async (f: File | undefined) => {
    if (!f || busy) return
    setBusy(true)
    const endUpload = beginActiveUpload()
    try {
      const gen = authGen()
      let pic: Blob
      try {
        pic = await squareAvatar(f)
      } catch (err) {
        if (gen === authGen()) toast(t(err instanceof AvatarTooLarge ? 'settings.avatarTooLarge' : 'settings.avatarUnreadable'), true)
        return
      }
      if (gen !== authGen()) return
      const m = await api<Me>('PUT', '/api/me/avatar', pic, { timeoutMs: 30000 })
      if (gen !== authGen()) return
      patchMe({ avatar_at: m.avatar_at })
      toast(t('settings.avatarSaved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      endUpload()
      setBusy(false)
      if (input.current) input.current.value = ''
    }
  }
  const remove = async () => {
    if (busy) return
    setBusy(true)
    try {
      const gen = authGen()
      await api<Me>('DELETE', '/api/me/avatar', undefined, { timeoutMs: 30000 })
      if (gen !== authGen()) return
      patchMe({ avatar_at: undefined })
      toast(t('settings.avatarRemoved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setBusy(false)
    }
  }
  return (
    <Setting label={t('settings.avatar')} hint={t('settings.avatarHint')} icon={<Image {...ROW_ICON} />} itemId="avatar">
      {preview && <Avatar id={me?.id} at={me?.avatar_at} name={me?.display_name || me?.username || '?'} className="sm-avatar" />}
      <label className={'btn avatar-pick' + (busy ? ' is-busy' : '')} aria-disabled={busy || undefined}>
        <input ref={input} type="file" accept="image/png,image/jpeg,image/gif,image/webp,image/avif,image/bmp" className="sr-only" disabled={busy} onChange={(e) => void send(e.target.files?.[0])} />
        {t(has ? 'settings.avatarChange' : 'settings.avatarSet')}
      </label>
      {has && (
        <button type="button" className="btn" disabled={busy} onClick={() => void remove()}>
          {t('settings.avatarRemove')}
        </button>
      )}
    </Setting>
  )
}

function ProfileSetting({ onDirty }: { onDirty: (dirty: boolean) => void }) {
  const { me, patchMe } = useSession()
  const toast = useToast()
  const [display, setDisplay] = useState(me?.display_name ?? '')
  const [busy, setBusy] = useState(false)
  const dirty = display !== (me?.display_name ?? '')
  const tooLong = isDisplayNameTooLong(display)
  // (Before paint: the guard on leaving the page must agree with the Save button.)
  useLayoutEffect(() => onDirty(dirty), [dirty, onDirty])
  useEffect(() => () => onDirty(false), [onDirty])
  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || !dirty) return
    if (tooLong) {
      toast(t('error.display_name_too_long'), true)
      return
    }
    setBusy(true)
    try {
      const gen = authGen()
      const m = await api<Me>('PUT', '/api/me', { display_name: display })
      if (gen === authGen()) patchMe({ display_name: m.display_name })
      toast(t('settings.saved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="setting setting-wide" onSubmit={save} data-setting-item="displayName">
      <div className="setting-head">
        <span className="setting-row-ic" aria-hidden="true"><User {...ROW_ICON} /></span>
        <div className="setting-label">
          <label htmlFor="s-display">{t('settings.displayName')}</label>
          <span className="hint" id="s-display-hint">{t('settings.username', { name: me?.username ?? '' })}</span>
          {tooLong && <span className="field-err" id="s-display-err" role="alert">{t('error.display_name_too_long')}</span>}
        </div>
      </div>
      <div className="setting-control">
        <input
          id="s-display"
          className="input"
          aria-describedby={tooLong ? 's-display-hint s-display-err' : 's-display-hint'}
          aria-invalid={tooLong || undefined}
          value={display}
          onChange={(e) => setDisplay(e.target.value)}
        />
        {dirty && <button className="btn" disabled={busy || tooLong}>{t('common.save')}</button>}
      </div>
    </form>
  )
}

function PasswordSetting() {
  const [open, setOpen] = useState(false)
  const { me } = useSession()
  const none = me?.has_password === false
  return (
    <Setting label={t('settings.passwordRow')} hint={none ? t('sso.noPassword') : undefined} icon={<KeyRound {...ROW_ICON} />} itemId="password">
      <button type="button" className="btn" onClick={() => setOpen(true)} disabled={none}>{t('settings.password')}</button>
      {open && <PasswordDialog onClose={() => setOpen(false)} />}
    </Setting>
  )
}

function SSOSetting() {
  const toast = useToast()
  const { boot } = useSession()
  const [me, setMe] = useState<Me | null>(null)
  const [busy, setBusy] = useState(false)
  const [asking, setAsking] = useState(false)
  const [err, setErr] = useState(() => new URLSearchParams(location.search).get('sso_error') ?? '')
  const [failed, setFailed] = useState(false)
  const meRef = useRef<Me | null>(null)
  const ssoCtlRef = useRef<LoadRetryController | null>(null)
  const load = () => {
    setFailed(false)
    ssoCtlRef.current?.retryNow()
  }
  const reload = () => {
    setFailed(false)
    ssoCtlRef.current?.reload()
  }
  useEffect(() => {
    const ctl = createLoadRetryController<Me>({
      load: (signal) => api<Me>('GET', '/api/me', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => meRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (u) => {
        if (!u || typeof u !== 'object' || typeof u.id !== 'number') throw new Error('invalid me payload')
        meRef.current = u
        setMe(u)
        setFailed(false)
      },
      onError: () => setFailed(true),
    })
    ssoCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    const q = new URLSearchParams(location.search)
    if (q.get('sso') === 'linked') toast(t('sso.linked'))
    if (q.has('sso') || q.has('sso_error')) history.replaceState(history.state, '', location.pathname)
    return () => {
      unbind()
      if (ssoCtlRef.current === ctl) ssoCtlRef.current = null
    }
  }, [toast])
  const id = me?.sso?.[0]
  const link = async () => {
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      const r = await api<{ url: string }>('POST', '/api/me/oidc/link')
      location.assign(r.url)
    } catch (e) {
      toast(e instanceof ApiError && hasKey('sso.error.' + e.code) ? ssoErrorText(e.code) : errorText(e), true)
      setBusy(false)
    }
  }
  const unlink = async () => {
    await api('DELETE', '/api/me/oidc')
    if (meRef.current) {
      const next = { ...meRef.current, sso: [] }
      meRef.current = next
      setMe(next)
    }
    toast(t('sso.unlinked'))
    reload()
  }
  const pwOK = !!me?.has_password && (boot?.local_login === 'all' || !boot?.local_login || (boot.local_login === 'admins' && me?.role === 'admin'))
  const who = id ? id.username_hint || id.email || id.subject : ''
  const host = id ? (() => { try { return new URL(id.issuer).host } catch { return id.issuer } })() : ''
  if (failed && me === null) {
    return (
      <Setting label={t('sso.row')} icon={<Link2 {...ROW_ICON} />} itemId="sso">
        <LoadError text={t('sso.loadFailed')} onRetry={() => void load()} />
      </Setting>
    )
  }
  return (
    <Setting
      label={t('sso.row')}
      icon={<Link2 {...ROW_ICON} />}
      itemId="sso"
      hint={
        <>
          {!me ? t('common.loading') : id ? t('sso.linkedAs', { who, host }) : t('sso.notLinked')}
          {id && !pwOK && (
            <span className="hint-block">
              {t(boot?.local_login === 'off' ? 'sso.onlyWayOff' : me?.has_password ? 'sso.onlyWayMode' : 'sso.onlyWay')}
            </span>
          )}
          {err && <span className="err hint-block" role="alert">{ssoErrorText(err)}</span>}
          {failed && me !== null && <LoadError text={t('sso.loadFailed')} onRetry={load} />}
        </>
      }
    >
      {id ? (
        <button type="button" className="btn" onClick={() => setAsking(true)} disabled={!pwOK}>
          {t('sso.unlink')}
        </button>
      ) : (
        <button type="button" className="btn" onClick={link} disabled={busy || !me}>
          {t('sso.link')}
        </button>
      )}
      {asking && <Confirm title={t('sso.unlinkTitle')} body={t('sso.unlinkBody')} confirm={t('sso.unlink')} danger onConfirm={unlink} onClose={() => setAsking(false)} />}
    </Setting>
  )
}

function PasswordDialog({ onClose }: { onClose: () => void }) {
  const toast = useToast()
  const [cur, setCur] = useState('')
  const [next, setNext] = useState('')
  const [again, setAgain] = useState('')
  const [mismatch, setMismatch] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [activeTokenCount, setActiveTokenCount] = useState<number | null>(null)
  useEffect(() => {
    let cancelled = false
    api<PersonalAccessToken[]>('GET', '/api/me/tokens')
      .then((list) => {
        if (!cancelled) setActiveTokenCount(countActiveTokens(list))
      })
      .catch(() => {})
    return () => {
      cancelled = true
    }
  }, [])
  const revokeNote =
    activeTokenCount === 1
      ? t('settings.passwordRevokeNoteCountOne')
      : activeTokenCount !== null && activeTokenCount > 1
        ? t('settings.passwordRevokeNoteCount', { n: activeTokenCount })
        : t('settings.passwordRevokeNote')
  const close = () => !busy && onClose()
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    if (next !== again) {
      setError('')
      setMismatch(true)
      document.getElementById('s-again')?.focus()
      return
    }
    setMismatch(false)
    setBusy(true)
    setError('')
    try {
      await api('POST', '/api/me/password', { current: cur, next })
      toast(t(activeTokenCount === 0 ? 'settings.passwordChanged' : 'settings.passwordChangedWithTokens'))
      setBusy(false)
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title={t('settings.password')} onClose={close} busy={busy} guard={!!(cur || next || again)} icon={<KeyRound size={18} />}>
      <form className="form" onSubmit={submit}>
        <Field label={t('settings.currentPassword')} htmlFor="s-cur">
          <input id="s-cur" className="input" type="password" autoComplete="current-password" value={cur} onChange={(e) => setCur(e.target.value)} required />
        </Field>
        <Field label={t('settings.newPassword')} htmlFor="s-next" hint={t('setup.passwordHint')}>
          <input id="s-next" className="input" type="password" autoComplete="new-password" minLength={8} value={next} onChange={(e) => setNext(e.target.value)} required />
        </Field>
        <Field label={t('settings.againPassword')} htmlFor="s-again" error={mismatch ? t('settings.passwordMismatch') : undefined}>
          <input id="s-again" className="input" type="password" autoComplete="new-password" value={again} onChange={(e) => (setAgain(e.target.value), setMismatch(false))} required aria-invalid={mismatch} />
        </Field>
        <p className="hint pw-revoke-note" role="note">{revokeNote}</p>
        {error && <p className="err" role="alert">{error}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
          <button type="submit" className="btn btn-primary" disabled={busy || !cur || next.length < 8 || !again}>{t('settings.password')}</button>
        </div>
      </form>
    </Dialog>
  )
}

function AboutMascotHero() {
  const [petted, setPetted] = useState(false)
  const pettedRef = useRef(false)
  const timerRef = useRef<number | null>(null)
  const rafRef = useRef<number | null>(null)

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current)
      if (rafRef.current !== null) cancelAnimationFrame(rafRef.current)
    }
  }, [])

  const handlePet = () => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current)
      timerRef.current = null
    }
    if (rafRef.current !== null) {
      cancelAnimationFrame(rafRef.current)
      rafRef.current = null
    }
    const armReset = () => {
      timerRef.current = window.setTimeout(() => {
        pettedRef.current = false
        setPetted(false)
        timerRef.current = null
      }, 1200)
    }
    if (pettedRef.current) {
      pettedRef.current = false
      setPetted(false)
      rafRef.current = requestAnimationFrame(() => {
        rafRef.current = null
        pettedRef.current = true
        setPetted(true)
        armReset()
      })
      return
    }
    pettedRef.current = true
    setPetted(true)
    armReset()
  }

  return (
    <div className="setting about-mascot-row">
      <button
        type="button"
        className="about-mascot-btn"
        aria-label={t('settings.about.petMascot')}
        title={t('settings.about.petMascot')}
        onClick={handlePet}
      >
        <CorralMascot variant="chibi" mood={petted ? 'petted' : 'alert'} height={60} />
      </button>
      <div className="setting-label about-mascot-copy">
        <span>Corral</span>
        <span className="hint">{t('settings.about.appDesc')}</span>
        <span className="about-mascot-caption">{t(petted ? 'settings.about.pettedHint' : 'settings.about.petHint')}</span>
      </div>
    </div>
  )
}
