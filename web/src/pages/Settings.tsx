import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { ArrowLeft, Bot, Brain, ChevronDown, ChevronRight, Film, Gauge, Keyboard, KeyRound, Languages, Lock, LogOut, Minus, Plus, ScrollText, Search, ServerCog, SlidersHorizontal, SquareTerminal, User, Users, X } from 'lucide-react'
import { disablePush, enablePush, pushState, syncPush, type PushState } from '../push'
import { api, ApiError, authGen, errorText, type Me } from '../api'
import { getLang, hasKey, setLang, t, type Lang } from '../i18n'
import { reloadPage } from '../leaveGuard'
import { savePrefStrict, setPrefs, setPrefsNow, usePrefs } from '../prefs'
import { triggerCorraldHintsCheck } from '../corraldApi'
import { navigate } from '../router'
import { rememberSettingsScroll, signOut, takeSettingsScroll, useSession } from '../app'
import { Confirm, Dialog, DialogHead, Field, isCoarse, LoadError, useToast } from '../components/ui'
import { AppLink } from '../components/AppLink'
import { isPlainPrimaryClick } from '../linkPolicy'
import { filterSettingsNav, fullPageSettingsSections, SETTINGS_CATS, type SettingsCatId, type SettingsIconKey } from './settingsNav'
import { CurrentScheme, SchemeDialog } from '../terminal/SchemePicker'
import { TwoStepSetting } from './TwoStep'
import { ssoErrorText } from './Auth'
import { CustomKeysSection } from './CustomKeys'
import { playChime } from '../terminal/chime'
import { setScreenReader, useScreenReader } from '../terminal/screenReader'
import { saveTranslateConfig, testTranslateConfig, TRANSLATE_LANGS, useTranslateConfig, type TranslateConfig, type TranslateMode } from '../terminal/thoughtTranslate'
import {
  buildUserTranslateSavePatch,
  buildUserTranslateTestPayload,
  canSubmitTranslateForm,
  initialSelectedSource,
  isLocalTranslateUrl,
  isTranslateFormDirty,
  needsPersonalApiKey,
  resolveTranslateUiState,
} from './translateSettingsLogic'
import { Markdown } from '../terminal/markdown'
import { Avatar, AvatarTooLarge, squareAvatar } from '../components/Avatar'
import { SubscriptionsSection } from './Subscriptions'

// Desktop Settings modal event: opens the two-column native-style Settings
// dialog over the current workspace (preserving live agents & terminals).
export const OPEN_SETTINGS = 'corral.openSettings'
const DESKTOP_SETTINGS_MQ = '(min-width: 820px) and (pointer: fine)'
export function isDesktopSettings(): boolean {
  return !isCoarse() && window.matchMedia(DESKTOP_SETTINGS_MQ).matches
}
export function openSettingsModal(cat?: SettingsCatId) {
  if (isDesktopSettings()) window.dispatchEvent(new CustomEvent(OPEN_SETTINGS, { detail: { cat } }))
  else navigate(cat === 'subscriptions' ? '/subscriptions' : '/settings')
}

function useDesktopSettings(): boolean {
  const [ok, setOk] = useState(isDesktopSettings)
  useEffect(() => {
    const mq = window.matchMedia(DESKTOP_SETTINGS_MQ)
    const on = () => setOk(!isCoarse() && mq.matches)
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [])
  return ok
}

export type { SettingsCatId } from './settingsNav'

function renderSettingsIcon(key: SettingsIconKey, p: { size: number; strokeWidth: number; 'aria-hidden': true; className?: string }): ReactNode {
  switch (key) {
    case 'sliders':
      return <SlidersHorizontal {...p} />
    case 'bot':
      return <Bot {...p} />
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

function Setting(props: { label: string; hint?: ReactNode; id?: string; children: ReactNode }) {
  return (
    <div className="setting">
      <div className="setting-label">
        <span id={props.id}>{props.label}</span>
        {props.hint && <span className="hint">{props.hint}</span>}
      </div>
      <div className="setting-control">{props.children}</div>
    </div>
  )
}

function Switch(props: { label: string; checked: boolean; onChange: (v: boolean) => void; hint?: ReactNode }) {
  return (
    <label className="setting">
      <span className="setting-label">
        <span>{props.label}</span>
        {props.hint && <span className="hint">{props.hint}</span>}
      </span>
      <span className="setting-control">
        <input type="checkbox" role="switch" className="switch" checked={props.checked} onChange={(e) => props.onChange(e.target.checked)} />
      </span>
    </label>
  )
}

function Seg<T extends string>(props: { labelledBy: string; value: T; options: [T, string][]; onChange: (v: T) => void }) {
  return (
    <div className="seg" role="group" aria-labelledby={props.labelledBy}>
      {props.options.map(([v, label]) => (
        <button key={v} type="button" aria-pressed={props.value === v} onClick={() => props.onChange(v)}>
          {label}
        </button>
      ))}
    </div>
  )
}

function InlineTranslateCard({ onDirty }: { onDirty: (d: boolean) => void }) {
  const toast = useToast()
  const { config, refresh } = useTranslateConfig()
  const [mode, setMode] = useState<TranslateMode>(config?.mode === 'summarize' ? 'summarize' : 'translate')
  const [targetLang, setTargetLang] = useState(config?.target_lang || 'zh-CN')
  const [auxSource, setAuxSource] = useState<'org' | 'user'>(() => initialSelectedSource(config))
  const [baseUrl, setBaseUrl] = useState(config?.base_url || 'https://api.deepseek.com/v1')
  const [model, setModel] = useState(config?.model || 'deepseek-flash')
  const [apiKey, setApiKey] = useState('')
  const [toggling, setToggling] = useState(false)
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [testState, setTestState] = useState<{ ok: boolean; latency?: number; sample?: string; error?: string } | null>(null)
  const lastConfigRef = useRef<TranslateConfig | null>(null)

  useEffect(() => {
    void refresh()
  }, [refresh])

  useEffect(() => {
    if (!config) return
    const prev = lastConfigRef.current
    lastConfigRef.current = config
    if (!prev) {
      setMode(config.mode === 'summarize' ? 'summarize' : 'translate')
      setTargetLang(config.target_lang || 'zh-CN')
      setAuxSource(initialSelectedSource(config))
      setBaseUrl(config.base_url || 'https://api.deepseek.com/v1')
      setModel(config.model || 'deepseek-flash')
      return
    }
    if (
      prev.org_aux?.configured !== config.org_aux?.configured ||
      prev.org_aux?.allow_user !== config.org_aux?.allow_user ||
      prev.active_source !== config.active_source
    ) {
      setAuxSource(initialSelectedSource(config))
      if (config.base_url) setBaseUrl(config.base_url)
      if (config.model) setModel(config.model)
    }
  }, [config])

  const draft = { mode, targetLang, source: auxSource, baseUrl, model, apiKey }
  const ui = resolveTranslateUiState(config, auxSource, baseUrl)
  const dirty = isTranslateFormDirty(config, draft)
  const { canSave, canTest } = canSubmitTranslateForm(config, draft)

  useEffect(() => onDirty(dirty), [dirty, onDirty])

  const toggleEnabled = async (next: boolean) => {
    if (toggling) return
    setToggling(true)
    try {
      const saved = await saveTranslateConfig({ enabled: next })
      if (needsPersonalApiKey(saved)) {
        toast(t('convo.translate.needKey'))
      } else {
        toast(t(saved.enabled ? 'convo.translate.enabled' : 'convo.translate.disabled'))
      }
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setToggling(false)
    }
  }

  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (saving || !canSave) return
    setSaving(true)
    try {
      const patch = buildUserTranslateSavePatch(config, draft)
      const saved = await saveTranslateConfig(patch)
      setAuxSource(initialSelectedSource(saved))
      setApiKey('')
      toast(t('settings.saved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  const clearKey = async () => {
    if (saving) return
    setSaving(true)
    try {
      await saveTranslateConfig({ clear_key: true })
      setApiKey('')
      toast(t('settings.saved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  const runTest = async () => {
    if (testing || !canTest) return
    setTesting(true)
    try {
      const res = await testTranslateConfig(buildUserTranslateTestPayload(config, draft))
      setTestState({ ok: true, latency: res.latency_ms, sample: res.sample })
    } catch (err) {
      setTestState({ ok: false, error: errorText(err) })
    } finally {
      setTesting(false)
    }
  }

  return (
    <section className="section">
      <div className="sm-sec-head">
        <h2>{t('settings.translate')}</h2>
        {ui.badgeText && (
          <span className={'sm-badge' + (ui.badgeTone === 'warn' ? ' is-warn' : ui.badgeTone === 'accent' ? ' is-accent' : '')}>
            {ui.badgeText}
          </span>
        )}
      </div>
      <form className="settings-group" onSubmit={save}>
        <Switch
          label={t('settings.translateEnable')}
          hint={t('settings.translateEnableHint')}
          checked={!!config?.enabled}
          onChange={(v) => void toggleEnabled(v)}
        />
        <Setting label={t('settings.translateMode')} hint={t(mode === 'summarize' ? 'settings.translateModeSummarizeHint' : 'settings.translateModeTranslateHint')} id="sm-tr-mode">
          <Seg
            labelledBy="sm-tr-mode"
            value={mode}
            options={[['translate', t('settings.translateModeTranslate')], ['summarize', t('settings.translateModeSummarize')]]}
            onChange={(v) => { setMode(v); setTestState(null) }}
          />
        </Setting>
        <Setting label={t('settings.translateLang')} id="sm-tr-lang">
          <select className="input sm-select" aria-labelledby="sm-tr-lang" value={targetLang} onChange={(e) => { setTargetLang(e.target.value); setTestState(null) }}>
            {TRANSLATE_LANGS.map((l) => (
              <option key={l.code} value={l.code}>{l.label}</option>
            ))}
          </select>
        </Setting>

        {ui.showSourceSelector && (
          <Setting
            label={t('settings.translateSource')}
            hint={ui.activeLabel || undefined}
            id="sm-tr-source"
          >
            <Seg
              labelledBy="sm-tr-source"
              value={ui.selectedSource}
              options={[
                ['org', t('settings.translateSourceOrg')],
                ['user', t('settings.translateSourceUser')],
              ]}
              onChange={(v) => { setAuxSource(v); setTestState(null) }}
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
            id="sm-tr-org-model"
          >
            <span className="sm-aux-model mono" aria-labelledby="sm-tr-org-model">
              {ui.orgModel}
            </span>
          </Setting>
        )}

        {ui.showPersonalForm && (
          <>
            <Setting label={t('settings.translateBaseUrl')} id="sm-tr-url">
              <input
                className="input sm-field-input mono"
                aria-labelledby="sm-tr-url"
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
                placeholder="https://api.deepseek.com/v1"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
              />
            </Setting>
            <Setting label={t('settings.translateModel')} id="sm-tr-model">
              <input
                className="input sm-field-input mono"
                aria-labelledby="sm-tr-model"
                value={model}
                onChange={(e) => setModel(e.target.value)}
                placeholder="deepseek-flash"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
              />
            </Setting>
            <Setting
              label={t('settings.translateKey')}
              hint={config?.has_key ? t('settings.translateKeySaved') : t('settings.translateKeyPlaceholder')}
              id="sm-tr-key"
            >
              <div className="sm-key-inline">
                <input
                  type="password"
                  className="input sm-field-input"
                  aria-labelledby="sm-tr-key"
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                  placeholder={config?.has_key ? '••••••••' : 'sk-...'}
                  autoComplete="new-password"
                />
                {config?.has_key && (
                  <button type="button" className="btn" disabled={saving} onClick={() => void clearKey()}>
                    {t('settings.translateClearKey')}
                  </button>
                )}
              </div>
            </Setting>
          </>
        )}

        <div className="sm-card-foot">
          <div className="sm-card-foot-msg">
            {testState && (
              <span className={testState.ok ? 'sm-test-ok' : 'sm-test-err'} title={testState.ok ? testState.sample : testState.error}>
                {/* (The sample's words only in the tooltip: run on after "Connected" with no label they read as noise — doc item 43, 11-24.) */}
                {testState.ok ? t('settings.translateTestOk', { ms: testState.latency ?? 0 }) : testState.error}
              </span>
            )}
          </div>
          <div className="sm-card-foot-acts">
            <button type="button" className="btn" disabled={testing || saving || !canTest} onClick={() => void runTest()}>
              {t(testing ? 'settings.translateTesting' : 'settings.translateTest')}
            </button>
            <button type="submit" className="btn btn-primary" disabled={saving || !dirty || !canSave}>
              {t(saving ? 'common.saving' : 'common.save')}
            </button>
          </div>
        </div>
      </form>
    </section>
  )
}

function SettingsWorkbench({ modal, initialCat, onClose }: { modal?: boolean; initialCat?: SettingsCatId; onClose?: () => void }) {
  const { me, setMe, boot } = useSession()
  const prefs = usePrefs()
  const reader = useScreenReader()
  const toast = useToast()
  const [lang, setLangState] = useState<Lang>(getLang())
  const [profileDirty, setProfileDirty] = useState(false)
  const [translateDirty, setTranslateDirty] = useState(false)
  const [schemesOpen, setSchemesOpen] = useState(false)
  const [langAsk, setLangAsk] = useState<Lang | null>(null)
  const [cat, setCat] = useState<SettingsCatId>(initialCat ?? 'general')
  const [query, setQuery] = useState('')
  const searchRef = useRef<HTMLInputElement>(null)
  const bodyRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (initialCat) setCat(initialCat)
  }, [initialCat])

  const switchLang = (v: Lang) => {
    setLang(v)
    setLangState(v)
    reloadPage()
  }
  const stepFont = (d: number) => setPrefs({ fontSize: Math.min(FONT_MAX, Math.max(FONT_MIN, prefs.fontSize + d)) })

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'f') {
        e.preventDefault()
        searchRef.current?.focus()
        searchRef.current?.select()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const isAdmin = me?.role === 'admin'
  const hasRecordings = !!boot?.recordings
  const { cats: matchedCats, links: matchedLinks, groups: navGroups } = useMemo(
    () => filterSettingsNav({ query, isAdmin, hasRecordings }),
    [query, isAdmin, hasRecordings],
  )

  const activeCat = matchedCats.some((c) => c.id === cat) ? cat : (matchedCats[0]?.id ?? cat)
  const activeDef = SETTINGS_CATS.find((c) => c.id === activeCat) ?? SETTINGS_CATS[0]
  const crumbLabel = matchedCats.length > 0 ? t(activeDef.labelKey) : navGroups[0] ? t(navGroups[0].labelKey) : t(activeDef.labelKey)

  const selectCat = (id: SettingsCatId) => {
    setCat(id)
    bodyRef.current?.scrollTo({ top: 0 })
  }

  const renderCategory = (id: SettingsCatId): ReactNode => {
    switch (id) {
      case 'general':
        return (
          <>
            <section className="section">
              <h2>{t('settings.appearance')}</h2>
              <div className="settings-group">
                <Setting label={t('settings.theme')} hint={t('settings.themeHint')} id="sm-theme-l">
                  <Seg
                    labelledBy="sm-theme-l"
                    value={prefs.theme}
                    options={[['system', t('settings.themeSystem')], ['light', t('settings.themeLight')], ['dark', t('settings.themeDark')]]}
                    onChange={(v) => setPrefs({ theme: v })}
                  />
                </Setting>
                <Setting label={t('settings.language')} id="sm-lang-l">
                  <Seg
                    labelledBy="sm-lang-l"
                    value={lang}
                    options={[['zh-CN', '简体中文'], ['en', 'English']]}
                    onChange={(v) => {
                      if (v !== lang && (profileDirty || translateDirty)) setLangAsk(v)
                      else if (v !== lang) switchLang(v)
                    }}
                  />
                </Setting>
              </div>
            </section>
            <section className="section">
              <h2>{t('settings.general.shortcuts')}</h2>
              <div className="settings-group">
                <Setting label={t('settings.general.scSettings')}>
                  <span className="sm-kbd">{isMac ? '⌘,' : 'Ctrl+,'}</span>
                </Setting>
                {isMac && (
                  <Setting label={t('settings.general.scPalette')}>
                    <span className="sm-kbd">⌘K</span>
                  </Setting>
                )}
                <Setting label={t('settings.general.scSearch')}>
                  <span className="sm-kbd">{isMac ? '⌘P' : 'Ctrl+P'}</span>
                </Setting>
                <Setting label={t('settings.general.scSidebar')}>
                  <span className="sm-kbd">{isMac ? '⌘B' : 'Ctrl+B'}</span>
                </Setting>
                <Setting label={t('settings.general.scSwitch')}>
                  <span className="sm-kbd">{isMac ? '⌥↑↓' : 'Alt+↑↓'}</span>
                </Setting>
                <Setting label={t('settings.general.scRail')}>
                  <span className="sm-kbd">{isMac ? '⌥1–9' : 'Alt+1–9'}</span>
                </Setting>
                <Setting label={t('settings.general.scTermView')}>
                  <span className="sm-kbd">Ctrl+`</span>
                </Setting>
                {/* (Who has a key a terminal could use, a terminal focused: workbench 11-23.) */}
                <Setting label={t('settings.general.keysFirst')} id="sm-keysfirst-l" hint={t(prefs.keysFirst === 'corral' ? 'settings.general.keysFirstCorralHint' : 'settings.general.keysFirstTermHint')}>
                  <Seg
                    labelledBy="sm-keysfirst-l"
                    value={prefs.keysFirst}
                    options={[['terminal', t('settings.general.keysFirstTerm')], ['corral', t('settings.general.keysFirstCorral')]]}
                    onChange={(v) => setPrefs({ keysFirst: v })}
                  />
                </Setting>
                <Switch
                  label={t('settings.confirmLeave')}
                  hint={t('settings.confirmLeaveHint', { key: isMac ? '⌘W' : 'Ctrl+W' })}
                  checked={prefs.confirmLeave}
                  onChange={(v) => setPrefs({ confirmLeave: v })}
                />
                <AppLink className="setting setting-link" href="/THIRD-PARTY-NOTICES.txt" newTab>
                  <span className="setting-label"><span>{t('settings.notices')}</span></span>
                  <ChevronRight size={15} className="chev" aria-hidden="true" />
                </AppLink>
              </div>
            </section>
          </>
        )
      case 'chat':
        return (
          <>
            <section className="section">
              <h2>{t('settings.chat.composerSidebar')}</h2>
              <div className="settings-group">
                <Setting label={t('settings.composerEnter')} hint={t('settings.composerEnterHint', { mod: isMac ? t('settings.modEnterMac') : t('settings.modEnterOther') })} id="sm-ce-l">
                  <Seg
                    labelledBy="sm-ce-l"
                    value={prefs.composerEnter}
                    options={[['send', t('settings.composerEnterSend')], ['newline', t('settings.composerEnterNewline')]]}
                    onChange={(v) => setPrefs({ composerEnter: v })}
                  />
                </Setting>
                <Setting label={t('convo.order.groupBy')} id="sm-grp-l">
                  <Seg
                    labelledBy="sm-grp-l"
                    value={prefs.sidebarGroup}
                    options={[['status', t('convo.order.groupStatus')], ['project', t('convo.order.groupProject')], ['session', t('convo.order.groupSession')]]}
                    onChange={(v) => setPrefs({ sidebarGroup: v })}
                  />
                </Setting>
                <Setting label={t('convo.order.sortBy')} id="sm-srt-l">
                  <Seg
                    labelledBy="sm-srt-l"
                    value={prefs.sidebarSort}
                    options={[['recent', t('convo.order.sortRecent')], ['smart', t('convo.order.sortSmart')], ['name', t('convo.order.sortName')]]}
                    onChange={(v) => setPrefs({ sidebarSort: v })}
                  />
                </Setting>
                <Switch label={t('convo.order.nestChildren')} checked={prefs.sidebarNestChildren} onChange={(v) => setPrefs({ sidebarNestChildren: v })} />
                <Switch label={t('convo.order.pinFixed')} checked={prefs.pinFixedOrder} onChange={(v) => setPrefs({ pinFixedOrder: v })} />
                <Setting label={t('settings.pinned')} hint={prefs.pinnedAgents.length ? t('settings.pinnedHint', { n: prefs.pinnedAgents.length }) : t('settings.pinnedNone')} id="sm-pin-l">
                  <button type="button" className="btn" aria-describedby="sm-pin-l" disabled={!prefs.pinnedAgents.length} onClick={() => setPrefs({ pinnedAgents: [] })}>
                    {t('settings.unpinAll')}
                  </button>
                </Setting>
              </div>
            </section>
            <InlineTranslateCard onDirty={setTranslateDirty} />
            <section className="section">
              <h2>{t('settings.chat.alerts')}</h2>
              <div className="settings-group">
                <Setting label={t('settings.chimeWhen')} hint={t('settings.chimeWhenHint')} id="sm-chime-l">
                  <Seg
                    labelledBy="sm-chime-l"
                    value={prefs.chime}
                    options={[['off', t('settings.chimeOff')], ['done', t('settings.chimeDone')], ['all', t('settings.chimeAll')]]}
                    onChange={(v) => setPrefs({ chime: v })}
                  />
                </Setting>
                {prefs.chime !== 'off' && (
                  <>
                    <Setting label={t('settings.chimeTone')} id="sm-chime-tone-l">
                      <div className="settings-inline">
                        <Seg
                          labelledBy="sm-chime-tone-l"
                          value={prefs.chimeTone}
                          options={[['bell', t('settings.chimeToneBell')], ['soft', t('settings.chimeToneSoft')], ['ping', t('settings.chimeTonePing')]]}
                          onChange={(v) => (setPrefs({ chimeTone: v }), playChime(v))}
                        />
                        <button type="button" className="btn" onClick={() => playChime(prefs.chimeTone)}>
                          {t('settings.chimeTry')}
                        </button>
                      </div>
                    </Setting>
                    <Switch label={t('settings.chimeBells')} hint={t('settings.chimeBellsHint')} checked={prefs.chimeBells} onChange={(v) => setPrefs({ chimeBells: v })} />
                  </>
                )}
              </div>
            </section>
            <PushSection />
          </>
        )
      case 'terminal':
        return (
          <>
            <section className="section">
              <h2>{t('settings.terminal.display')}</h2>
              <div className="settings-group">
                <Setting label={t('settings.termTheme')} id="sm-tt-l">
                  <button type="button" className="btn scheme-btn" aria-labelledby="sm-tt-l sm-tt-v" onClick={() => setSchemesOpen(true)}>
                    <span id="sm-tt-v"><CurrentScheme /></span>
                    <ChevronRight size={15} />
                  </button>
                </Setting>
                <Setting label={t('settings.fontSize')} id="sm-fs-l">
                  <div className="stepper" role="group" aria-labelledby="sm-fs-l">
                    <button type="button" className="icon-btn" aria-label={t('settings.fontSmaller')} disabled={prefs.fontSize <= FONT_MIN} onClick={() => stepFont(-1)}>
                      <Minus size={15} />
                    </button>
                    <span className="value" aria-live="polite">{prefs.fontSize}</span>
                    <button type="button" className="icon-btn" aria-label={t('settings.fontLarger')} disabled={prefs.fontSize >= FONT_MAX} onClick={() => stepFont(1)}>
                      <Plus size={15} />
                    </button>
                  </div>
                </Setting>
              </div>
            </section>
            <section className="section">
              <h2>{t('settings.terminal.behavior')}</h2>
              <div className="settings-group">
                {isMac && <Switch label={t('settings.optionIsMeta')} hint={t('settings.optionIsMetaHint')} checked={prefs.optionIsMeta} onChange={(v) => setPrefs({ optionIsMeta: v })} />}
                <Switch label={t('settings.webgl')} hint={t('settings.webglHint')} checked={prefs.webgl} onChange={(v) => setPrefs({ webgl: v })} />
                <Switch label={t('settings.remoteClipboard')} hint={t('settings.remoteClipboardHint')} checked={prefs.remoteClipboard} onChange={(v) => setPrefs({ remoteClipboard: v })} />
                <Switch label={t('settings.screenReader')} hint={t('settings.screenReaderHint')} checked={reader} onChange={setScreenReader} />
              </div>
            </section>
          </>
        )
      case 'touch':
        return (
          <>
            <section className="section">
              <h2>{t('settings.touch')}</h2>
              <div className="settings-group">
                <Switch label={t('settings.keybar')} checked={prefs.keybar} onChange={(v) => setPrefs({ keybar: v })} />
                {prefs.keybar && <Switch label={t('settings.tapKeyboard')} hint={t('settings.tapKeyboardHint')} checked={prefs.tapKeyboard} onChange={(v) => setPrefs({ tapKeyboard: v })} />}
              </div>
            </section>
            <div className="sm-card-wrap">
              <CustomKeysSection />
            </div>
          </>
        )
      case 'subscriptions':
        return <SubscriptionsSection />
      case 'account':
        return (
          <>
            <section className="section">
              <h2>{t('settings.account')}</h2>
              <div className="settings-group">
                <div className="sm-profile-banner">
                  <Avatar id={me?.id} at={me?.avatar_at} name={me?.display_name || me?.username || '?'} className="sm-avatar" />
                  <div className="sm-profile-meta">
                    <span className="sm-profile-name">{me?.display_name || me?.username}</span>
                    <span className="hint">@{me?.username}{me?.role === 'admin' ? ' · Admin' : ''}</span>
                  </div>
                </div>
                <AvatarSetting preview={false} />
                <ProfileSetting onDirty={setProfileDirty} />
                <Switch
                  label={t('settings.corraldHints')}
                  hint={t('settings.corraldHintsHint')}
                  checked={prefs.corraldHints}
                  onChange={(v) => {
                    void setPrefsNow({ corraldHints: v }).then(() => {
                      if (v) triggerCorraldHintsCheck({ resetSession: true })
                    })
                  }}
                />
                <Setting label={t('settings.installHints')} hint={t('settings.installHintsHint')}>
                  <div className="seg" role="group" aria-label={t('settings.installHints')}>
                    {(['ask', 'never'] as const).map((m) => (
                      <button
                        key={m}
                        type="button"
                        aria-pressed={prefs.installHints === m}
                        onClick={() => void setPrefsNow({ installHints: m })}
                      >
                        {t(m === 'ask' ? 'settings.installHints.ask' : 'settings.installHints.never')}
                      </button>
                    ))}
                  </div>
                </Setting>
              </div>
            </section>
            <section className="section">
              <h2>{t('settings.account.security')}</h2>
              <div className="settings-group">
                <PasswordSetting />
                {boot?.oidc?.enabled && <SSOSetting />}
                <TwoStepSetting />
              </div>
            </section>
            {modal && (
              <section className="section">
                <h2>{t('settings.account.session')}</h2>
                <div className="settings-group">
                  <Setting label={t('nav.signOut')} hint={me?.username}>
                    <button type="button" className="btn" onClick={() => { onClose?.(); void signOut(setMe, toast) }}>
                      <LogOut size={14} strokeWidth={1.75} aria-hidden="true" />
                      <span>{t('nav.signOut')}</span>
                    </button>
                  </Setting>
                </div>
              </section>
            )}
          </>
        )
    }
  }

  return (
    <div className={'sm-shell' + (modal ? ' is-modal' : ' is-page')}>
      <aside className="sm-side" aria-label={t('settings.title')}>
        <div className="sm-side-top">
          {modal && onClose ? (
            <button type="button" className="sm-back" onClick={onClose}>
              <ArrowLeft size={14} strokeWidth={1.75} aria-hidden="true" />
              <span>{t('settings.backToApp')}</span>
            </button>
          ) : (
            <span className="sm-brand">{t('settings.title')}</span>
          )}
        </div>
        <div className="sm-search-wrap">
          <label className="sm-search">
            <Search size={14} strokeWidth={1.75} className="sm-search-ic" aria-hidden="true" />
            <input
              ref={searchRef}
              type="text"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t('settings.searchPlaceholder')}
              aria-label={t('settings.searchPlaceholder')}
            />
            {query ? (
              <button type="button" className="icon-btn sm-search-clear" onClick={() => setQuery('')} aria-label={t('settings.searchClear')}>
                <X size={13} aria-hidden="true" />
              </button>
            ) : (
              <span className="sm-search-kbd" aria-hidden="true">{isMac ? '⌘F' : 'Ctrl+F'}</span>
            )}
          </label>
        </div>
        <nav className="sm-nav" aria-label={t('settings.title')}>
          {navGroups.map((g) => (
            <div key={g.id} className="sm-group">
              <div className="sm-group-label">{t(g.labelKey)}</div>
              {g.cats.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className="sm-nav-item"
                  aria-current={matchedCats.length > 0 && activeCat === item.id ? 'page' : undefined}
                  onClick={() => selectCat(item.id)}
                >
                  {renderSettingsIcon(item.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true })}
                  <span>{t(item.labelKey)}</span>
                </button>
              ))}
              {g.links.map((link) => (
                <AppLink
                  key={link.id}
                  href={link.href}
                  className="sm-nav-item sm-nav-link"
                  onClick={(e) => {
                    if (isPlainPrimaryClick(e)) onClose?.()
                  }}
                >
                  {renderSettingsIcon(link.iconKey, { size: 15, strokeWidth: 1.75, 'aria-hidden': true })}
                  <span>{t(link.labelKey)}</span>
                  <ChevronRight size={13} className="sm-nav-chev" aria-hidden="true" />
                </AppLink>
              ))}
            </div>
          ))}
          {matchedCats.length === 0 && matchedLinks.length === 0 && <p className="sm-empty">{t('settings.searchNone')}</p>}
        </nav>
      </aside>
      <div className="sm-main">
        <header className="sm-head">
          <div className="sm-crumb">
            <span className="sm-crumb-root">{t('settings.title')}</span>
            <span className="sm-crumb-sep" aria-hidden="true">/</span>
            <span className="sm-crumb-cur">{crumbLabel}</span>
          </div>
          {modal && onClose && (
            <button type="button" className="icon-btn sm-close" onClick={onClose} aria-label={t('common.close')} title={t('common.close')}>
              <X size={16} strokeWidth={1.75} aria-hidden="true" />
            </button>
          )}
        </header>
        <div className="sm-body" ref={bodyRef}>
          {matchedCats.length > 0 ? (
            renderCategory(activeCat)
          ) : matchedLinks.length > 0 ? (
            navGroups
              .filter((g) => g.links.length > 0)
              .map((g) => (
                <section key={g.id} className="section">
                  <h2>{t(g.labelKey)}</h2>
                  <div className="settings-group">
                    {g.links.map((link) => (
                      <AppLink
                        key={link.id}
                        href={link.href}
                        className="setting setting-link"
                        onClick={(e) => {
                          if (isPlainPrimaryClick(e)) onClose?.()
                        }}
                      >
                        {renderSettingsIcon(link.iconKey, { size: 16, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                        <span className="setting-label"><span>{t(link.labelKey)}</span></span>
                        <ChevronRight size={15} className="chev" aria-hidden="true" />
                      </AppLink>
                    ))}
                  </div>
                </section>
              ))
          ) : (
            <p className="sm-empty">{t('settings.searchNone')}</p>
          )}
        </div>
      </div>
      {schemesOpen && <SchemeDialog onClose={() => setSchemesOpen(false)} />}
      {langAsk && (
        <Confirm title={t('settings.langTitle')} body={t('settings.langUnsaved')} confirm={t('settings.langSwitch')} onClose={() => setLangAsk(null)} onConfirm={() => switchLang(langAsk)} />
      )}
    </div>
  )
}

export function SettingsDialog({ initialCat, onClose }: { initialCat?: SettingsCatId; onClose: () => void }) {
  return (
    <Dialog title={t('settings.title')} onClose={onClose} hideTitle className="dlg settings-modal">
      <SettingsWorkbench modal initialCat={initialCat} onClose={onClose} />
    </Dialog>
  )
}

export function SettingsPage() {
  const desktop = useDesktopSettings()
  const { me, setMe, boot } = useSession()
  const prefs = usePrefs()
  const reader = useScreenReader()
  const toast = useToast()
  const [lang, setLangState] = useState<Lang>(getLang())
  const [profileDirty, setProfileDirty] = useState(false)
  const [translateDirty, setTranslateDirty] = useState(false)
  const [schemesOpen, setSchemesOpen] = useState(false)
  const [langAsk, setLangAsk] = useState<Lang | null>(null)
  const switchLang = (v: Lang) => {
    setLang(v)
    setLangState(v)
    reloadPage()
  }
  // Back from a page opened here (phones): where the list was.
  useLayoutEffect(() => {
    if (desktop) return
    const y = takeSettingsScroll()
    if (y) window.scrollTo(0, y)
  }, [desktop])
  const morePage = () => {
    rememberSettingsScroll()
  }
  const stepFont = (d: number) => setPrefs({ fontSize: Math.min(FONT_MAX, Math.max(FONT_MIN, prefs.fontSize + d)) })

  if (desktop) {
    return (
      <main className="page page-settings-desktop">
        <SettingsWorkbench />
      </main>
    )
  }

  const pageSections = fullPageSettingsSections({
    isAdmin: me?.role === 'admin',
    hasRecordings: !!boot.recordings,
  })

  return (
    <main className="page page-form page-settings">
      <div className="page-head"><h1>{t('settings.title')}</h1></div>

      {/* Full-page settings (phones and touch tablets): surface administration
          and recordings at the top so they are reachable on both phone and tablet
          without duplicating entries in the desktop Settings modal. */}
      {pageSections.map((sec) => (
        <section key={sec.id} className="section" data-settings-section={sec.id}>
          <h2>{t(sec.labelKey)}</h2>
          <div className="settings-group">
            {sec.links.map((link) => (
              <AppLink key={link.id} className="setting setting-link" href={link.href} onClick={morePage}>
                {renderSettingsIcon(link.iconKey, { size: 18, strokeWidth: 1.75, 'aria-hidden': true, className: 'row-icon' })}
                <span className="setting-label">{t(link.labelKey)}</span>
                <ChevronRight size={16} className="chev" aria-hidden="true" />
              </AppLink>
            ))}
          </div>
        </section>
      ))}

      <section className="section">
        <h2>{t('settings.appearance')}</h2>
        <div className="settings-group">
          <Setting label={t('settings.theme')} hint={t('settings.themeHint')} id="theme-l">
            <Seg
              labelledBy="theme-l"
              value={prefs.theme}
              options={[['system', t('settings.themeSystem')], ['light', t('settings.themeLight')], ['dark', t('settings.themeDark')]]}
              onChange={(v) => setPrefs({ theme: v })}
            />
          </Setting>
          <Setting label={t('settings.language')} id="lang-l">
            <Seg
              labelledBy="lang-l"
              value={lang}
              options={[['zh-CN', '简体中文'], ['en', 'English']]}
              onChange={(v) => {
                // (The page reloads: a display name typed and not saved would go — ux1101 PG-55.)
                if (v !== lang && (profileDirty || translateDirty)) setLangAsk(v)
                else if (v !== lang) switchLang(v)
              }}
            />
          </Setting>
        </div>
      </section>

      <section className="section">
        <h2>{t('settings.terminal')}</h2>
        <div className="settings-group">
          <Setting label={t('settings.termTheme')} id="tt-l">
            <button type="button" className="btn scheme-btn" aria-labelledby="tt-l tt-v" onClick={() => setSchemesOpen(true)}>
              <span id="tt-v"><CurrentScheme /></span>
              <ChevronRight size={16} />
            </button>
          </Setting>
          <Setting label={t('settings.fontSize')} id="fs-l">
            <div className="stepper" role="group" aria-labelledby="fs-l">
              <button type="button" className="icon-btn" aria-label={t('settings.fontSmaller')} disabled={prefs.fontSize <= FONT_MIN} onClick={() => stepFont(-1)}>
                <Minus size={16} />
              </button>
              <span className="value" aria-live="polite">{prefs.fontSize}</span>
              <button type="button" className="icon-btn" aria-label={t('settings.fontLarger')} disabled={prefs.fontSize >= FONT_MAX} onClick={() => stepFont(1)}>
                <Plus size={16} />
              </button>
            </div>
          </Setting>
          <Switch label={t('settings.webgl')} hint={t('settings.webglHint')} checked={prefs.webgl} onChange={(v) => setPrefs({ webgl: v })} />
          <Switch label={t('settings.screenReader')} hint={t('settings.screenReaderHint')} checked={reader} onChange={setScreenReader} />
          <Switch label={t('settings.remoteClipboard')} hint={t('settings.remoteClipboardHint')} checked={prefs.remoteClipboard} onChange={(v) => setPrefs({ remoteClipboard: v })} />
        </div>
      </section>

      {schemesOpen && <SchemeDialog onClose={() => setSchemesOpen(false)} />}
      {langAsk && (
        <Confirm title={t('settings.langTitle')} body={t('settings.langUnsaved')} confirm={t('settings.langSwitch')} onClose={() => setLangAsk(null)} onConfirm={() => switchLang(langAsk)} />
      )}

      <section className="section">
        <h2>{t('settings.keyboard')}</h2>
        <div className="settings-group">
          <Setting label={t('settings.composerEnter')} hint={t('settings.composerEnterHint', { mod: isMac ? t('settings.modEnterMac') : t('settings.modEnterOther') })} id="ce-l">
            <Seg
              labelledBy="ce-l"
              value={prefs.composerEnter}
              options={[['send', t('settings.composerEnterSend')], ['newline', t('settings.composerEnterNewline')]]}
              onChange={(v) => setPrefs({ composerEnter: v })}
            />
          </Setting>
          {/* (Option is a Mac key: elsewhere the setting means nothing — ux1101 PG-23.) */}
          {isMac && <Switch label={t('settings.optionIsMeta')} hint={t('settings.optionIsMetaHint')} checked={prefs.optionIsMeta} onChange={(v) => setPrefs({ optionIsMeta: v })} />}
          <Switch
            label={t('settings.confirmLeave')}
            hint={t('settings.confirmLeaveHint', { key: isMac ? '⌘W' : 'Ctrl+W' })}
            checked={prefs.confirmLeave}
            onChange={(v) => setPrefs({ confirmLeave: v })}
          />
        </div>
      </section>

      <section className="section">
        <h2>{t('settings.agents')}</h2>
        <div className="settings-group">
          {/* (Pinned at the top of the agents page: let go of all at once, those out of sight too.) */}
          <Setting label={t('settings.pinned')} hint={prefs.pinnedAgents.length ? t('settings.pinnedHint', { n: prefs.pinnedAgents.length }) : t('settings.pinnedNone')} id="pin-l">
            <button type="button" className="btn" aria-describedby="pin-l" disabled={!prefs.pinnedAgents.length} onClick={() => setPrefs({ pinnedAgents: [] })}>
              {t('settings.unpinAll')}
            </button>
          </Setting>
        </div>
      </section>

      <TranslateSection onDirty={setTranslateDirty} />

      {/* (A sound on this device when an agent finishes, needs you, or a program rings: terminal/chime.ts.) */}
      <section className="section">
        <h2>{t('settings.chime')}</h2>
        <div className="settings-group">
          <Setting label={t('settings.chimeWhen')} hint={t('settings.chimeWhenHint')} id="chime-l">
            <Seg
              labelledBy="chime-l"
              value={prefs.chime}
              options={[['off', t('settings.chimeOff')], ['done', t('settings.chimeDone')], ['all', t('settings.chimeAll')]]}
              onChange={(v) => setPrefs({ chime: v })}
            />
          </Setting>
          {prefs.chime !== 'off' && (
            <>
              <Setting label={t('settings.chimeTone')} id="chime-tone-l">
                <div className="settings-inline">
                  <Seg
                    labelledBy="chime-tone-l"
                    value={prefs.chimeTone}
                    options={[['bell', t('settings.chimeToneBell')], ['soft', t('settings.chimeToneSoft')], ['ping', t('settings.chimeTonePing')]]}
                    onChange={(v) => (setPrefs({ chimeTone: v }), playChime(v))}
                  />
                  <button type="button" className="btn" onClick={() => playChime(prefs.chimeTone)}>
                    {t('settings.chimeTry')}
                  </button>
                </div>
              </Setting>
              <Switch label={t('settings.chimeBells')} hint={t('settings.chimeBellsHint')} checked={prefs.chimeBells} onChange={(v) => setPrefs({ chimeBells: v })} />
            </>
          )}
        </div>
      </section>

      <section className="section">
        <h2>{t('settings.touch')}</h2>
        <div className="settings-group">
          <Switch label={t('settings.keybar')} checked={prefs.keybar} onChange={(v) => setPrefs({ keybar: v })} />
          {prefs.keybar && <Switch label={t('settings.tapKeyboard')} hint={t('settings.tapKeyboardHint')} checked={prefs.tapKeyboard} onChange={(v) => setPrefs({ tapKeyboard: v })} />}
        </div>
      </section>

      <CustomKeysSection />

      <PushSection />

      <section className="section">
        <h2>{t('settings.account')}</h2>
        <div className="settings-group">
          <AppLink className="setting setting-link" href="/subscriptions" onClick={morePage}>
            <Gauge size={18} strokeWidth={1.75} className="row-icon" />
            <span className="setting-label">
              {t('nav.subscriptions')}
              <span className="hint">{t('subs.entryHint')}</span>
            </span>
            <ChevronRight size={16} className="chev" />
          </AppLink>
          <AvatarSetting preview />
          <ProfileSetting onDirty={setProfileDirty} />
          <PasswordSetting />
          {boot?.oidc?.enabled && <SSOSetting />}
          <TwoStepSetting />
          <Switch
            label={t('settings.corraldHints')}
            hint={t('settings.corraldHintsHint')}
            checked={prefs.corraldHints}
            onChange={(v) => {
              void setPrefsNow({ corraldHints: v }).then(() => {
                if (v) triggerCorraldHintsCheck({ resetSession: true })
              })
            }}
          />
          <Setting label={t('settings.installHints')} hint={t('settings.installHintsHint')}>
            <div className="seg" role="group" aria-label={t('settings.installHints')}>
              {(['ask', 'never'] as const).map((m) => (
                <button
                  key={m}
                  type="button"
                  aria-pressed={prefs.installHints === m}
                  onClick={() => void setPrefsNow({ installHints: m })}
                >
                  {t(m === 'ask' ? 'settings.installHints.ask' : 'settings.installHints.never')}
                </button>
              ))}
            </div>
          </Setting>
          {/* Phones have no sidebar: sign-out is the account's last row. (Not
              in red: signing out loses nothing — ux1101 PG-56.) */}
          <button className="setting setting-link phone-only" onClick={() => signOut(setMe, toast)}>
            <LogOut size={18} strokeWidth={1.75} className="row-icon" />
            <span className="setting-label">
              {t('nav.signOut')}
              <span className="hint">{me?.username}</span>
            </span>
          </button>
        </div>
      </section>

      <p className="notices">
        <AppLink href="/THIRD-PARTY-NOTICES.txt" newTab>{t('settings.notices')}</AppLink>
      </p>
    </main>
  )
}

const previewSampleFor = (targetLang: string) =>
  targetLang === 'en'
    ? '先检查缓存命中情况，再返回结果。\n\n- 确认 `cache.get(key)` 返回的是有效条目。\n- 如果缓存已过期，则回退请求上游接口。'
    : 'Checking the cache lookup before returning a response.\n\n- Verify `cache.get(key)` returns a fresh entry.\n- Fall back to the upstream API if the entry has expired.'

const previewTitleOf = (text: string) => {
  const line = text.split('\n').find((l) => l.trim()) ?? ''
  return line.replace(/^\s*(?:Thinking\s*:?\s*)?/i, '').replace(/^[-*#>\s]+/, '').replace(/`([^`]+)`/g, '$1').trim()
}

function TranslateSection({ onDirty }: { onDirty: (d: boolean) => void }) {
  const toast = useToast()
  const { config, refresh } = useTranslateConfig()
  const [open, setOpen] = useState(false)
  const [saving, setSaving] = useState(false)

  useEffect(() => onDirty(false), [onDirty])
  useEffect(() => {
    void refresh()
  }, [refresh])

  const toggleEnabled = async (next: boolean) => {
    if (saving) return
    setSaving(true)
    try {
      const saved = await saveTranslateConfig({ enabled: next })
      if (needsPersonalApiKey(saved)) {
        toast(t('convo.translate.needKey'))
        setOpen(true)
      } else {
        toast(t(saved.enabled ? 'convo.translate.enabled' : 'convo.translate.disabled'))
      }
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  const ui = resolveTranslateUiState(config, initialSelectedSource(config))
  const modeLabel = config?.mode === 'summarize' ? t('settings.translateModeSummarize') : t('settings.translateModeTranslate')
  const langLabel = TRANSLATE_LANGS.find((l) => l.code === (config?.target_lang || 'zh-CN'))?.label ?? (config?.target_lang || 'zh-CN')
  const summaryParts = [modeLabel, langLabel]
  if (ui.locked) {
    summaryParts.push(t('settings.translateLockedByAdmin'))
    if (ui.orgModel) summaryParts.push(ui.orgModel)
  } else if (ui.orgConfigured && ui.activeSource === 'org') {
    summaryParts.push(t('settings.translateSourceOrg'))
    if (ui.orgModel) summaryParts.push(ui.orgModel)
  } else {
    summaryParts.push(config?.model || 'deepseek-flash')
    summaryParts.push(
      !config || config.has_key || isLocalTranslateUrl(config.base_url)
        ? t('settings.translateKeyReady')
        : t('settings.translateKeyMissing'),
    )
  }
  const summaryHint = summaryParts.join(' · ')

  return (
    <section className="section">
      <h2>{t('settings.translate')}</h2>
      <div className="settings-group">
        <Switch
          label={t('settings.translateEnable')}
          hint={t('settings.translateEnableHint')}
          checked={!!config?.enabled}
          onChange={(v) => void toggleEnabled(v)}
        />
        <Setting label={t('settings.translateConfig')} hint={summaryHint} id="tr-cfg-l">
          <button type="button" className="btn" aria-labelledby="tr-cfg-l" onClick={() => setOpen(true)}>
            {t('settings.translateConfigure')}
          </button>
        </Setting>
      </div>
      {open && <TranslateConfigDialog config={config} onClose={() => setOpen(false)} />}
    </section>
  )
}

function TranslateConfigDialog({ config, onClose }: { config: TranslateConfig | null; onClose: () => void }) {
  const toast = useToast()
  const [mode, setMode] = useState<TranslateMode>(config?.mode === 'summarize' ? 'summarize' : 'translate')
  const [targetLang, setTargetLang] = useState(config?.target_lang || 'zh-CN')
  const [auxSource, setAuxSource] = useState<'org' | 'user'>(() => initialSelectedSource(config))
  const [baseUrl, setBaseUrl] = useState(config?.base_url || 'https://api.deepseek.com/v1')
  const [model, setModel] = useState(config?.model || 'deepseek-flash')
  const [apiKey, setApiKey] = useState('')
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [previewOpen, setPreviewOpen] = useState(true)
  const [showOrig, setShowOrig] = useState(false)
  const [testState, setTestState] = useState<{ ok: boolean; mode?: TranslateMode; latency?: number; original?: string; translated?: string; error?: string } | null>(null)

  const draft = { mode, targetLang, source: auxSource, baseUrl, model, apiKey }
  const ui = resolveTranslateUiState(config, auxSource, baseUrl)
  const dirty = isTranslateFormDirty(config, draft)
  const { canSave, canTest } = canSubmitTranslateForm(config, draft)

  const onLangChange = (next: string) => {
    setTargetLang(next)
    setTestState(null)
    setShowOrig(false)
  }

  const onModeChange = (next: TranslateMode) => {
    setMode(next)
    setTestState(null)
    setShowOrig(false)
  }

  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (saving || !canSave) return
    setSaving(true)
    try {
      await saveTranslateConfig(buildUserTranslateSavePatch(config, draft))
      toast(t('settings.saved'))
      onClose()
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  const clearKey = async () => {
    if (saving) return
    setSaving(true)
    try {
      await saveTranslateConfig({ clear_key: true })
      setApiKey('')
      toast(t('settings.saved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  const runTest = async () => {
    if (testing || !canTest) return
    setTesting(true)
    setPreviewOpen(true)
    setShowOrig(false)
    try {
      const res = await testTranslateConfig(buildUserTranslateTestPayload(config, draft))
      setTestState({
        ok: true,
        mode: res.mode || mode,
        latency: res.latency_ms,
        original: res.original || previewSampleFor(targetLang),
        translated: res.sample,
      })
    } catch (err) {
      setTestState({ ok: false, error: errorText(err) })
    } finally {
      setTesting(false)
    }
  }

  const originalText = testState?.original || previewSampleFor(targetLang)
  const translatedText = testState?.ok ? testState.translated : undefined
  const shownText = translatedText && !showOrig ? translatedText : originalText
  const headTitle = previewTitleOf(shownText)

  return (
    <Dialog
      wide
      hideTitle
      className="dlg"
      title={t('settings.translateDialogTitle')}
      guard={dirty}
      busy={saving}
      onClose={onClose}
    >
      <DialogHead
        title={t('settings.translateDialogTitle')}
        sub={t('settings.translateDialogSub')}
        icon={<Languages size={18} />}
        tile
        onClose={onClose}
      />
      <form className="tr-dialog-form" onSubmit={save}>
        <div className="dlg-body">
        <Field label={t('settings.translateMode')} hint={t(mode === 'summarize' ? 'settings.translateModeSummarizeHint' : 'settings.translateModeTranslateHint')}>
          <div className="seg" role="radiogroup" aria-label={t('settings.translateMode')}>
            {(['translate', 'summarize'] as const).map((m) => (
              <button key={m} type="button" role="radio" aria-checked={mode === m} aria-pressed={mode === m} onClick={() => onModeChange(m)}>
                {t(m === 'summarize' ? 'settings.translateModeSummarize' : 'settings.translateModeTranslate')}
              </button>
            ))}
          </div>
        </Field>
        <Field label={t('settings.translateLang')}>
          <select className="select" value={targetLang} onChange={(e) => onLangChange(e.target.value)}>
            {TRANSLATE_LANGS.map((l) => (
              <option key={l.code} value={l.code}>{l.label}</option>
            ))}
          </select>
        </Field>

        {ui.showSourceSelector && (
          <Field label={t('settings.translateSource')} hint={ui.activeLabel || undefined}>
            <div className="seg" role="radiogroup" aria-label={t('settings.translateSource')}>
              {(['org', 'user'] as const).map((src) => (
                <button
                  key={src}
                  type="button"
                  role="radio"
                  aria-checked={ui.selectedSource === src}
                  aria-pressed={ui.selectedSource === src}
                  onClick={() => { setAuxSource(src); setTestState(null) }}
                >
                  {t(src === 'org' ? 'settings.translateSourceOrg' : 'settings.translateSourceUser')}
                </button>
              ))}
            </div>
          </Field>
        )}

        {ui.locked && (
          <div className={'tr-aux-note' + (ui.showLockedUnconfigured ? ' is-warn' : '')} role="note">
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
          <Field label={t('settings.translateOrgModelLabel')} hint={ui.locked ? undefined : t('settings.translateOrgModelHint')}>
            <div className="tr-aux-model-box mono">{ui.orgModel}</div>
          </Field>
        )}

        {ui.showPersonalForm && (
          <>
            <Field label={t('settings.translateBaseUrl')} hint={t('settings.translateBaseUrlHint')}>
              <input className="input" value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} placeholder="https://api.deepseek.com/v1" />
            </Field>
            <Field label={t('settings.translateModel')} hint={t('settings.translateModelHint')}>
              <input className="input" value={model} onChange={(e) => setModel(e.target.value)} placeholder="deepseek-flash" />
            </Field>
            <Field label={t('settings.translateKey')} hint={config?.has_key ? t('settings.translateKeySaved') : t('settings.translateKeyPlaceholder')}>
              <div className="tr-key-row">
                <input
                  type="password"
                  autoComplete="off"
                  className="input"
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                  placeholder={config?.has_key ? '••••••••' : 'sk-...'}
                />
                {config?.has_key && (
                  <button type="button" className="btn" disabled={saving} onClick={() => void clearKey()}>
                    {t('settings.translateClearKey')}
                  </button>
                )}
              </div>
            </Field>
          </>
        )}

        <div className="tr-preview">
          <div className="tr-preview-meta">
            <span className="tr-preview-label">{t('settings.translatePreview')}</span>
            {testing ? (
              <span className="tr-preview-status">{t('convo.translate.loading')}</span>
            ) : testState?.ok ? (
              <span className="tr-preview-status is-ok">{t('settings.translateTestOk', { ms: testState.latency ?? 0 })}</span>
            ) : testState && !testState.ok ? (
              <span className="tr-preview-status is-err">{testState.error}</span>
            ) : (
              <span className="tr-preview-status">{t('settings.translatePreviewIdle')}</span>
            )}
          </div>
          <div className="tr-preview-card">
            <button
              type="button"
              className="tr-preview-head"
              aria-expanded={previewOpen}
              onClick={() => setPreviewOpen((v) => !v)}
            >
              <Brain size={14} className="tr-preview-ic" aria-hidden="true" />
              <span className="tr-preview-title">{previewOpen ? t('convo.thinking') : headTitle}</span>
              {previewOpen ? <ChevronDown size={14} className="tr-preview-chev" aria-hidden="true" /> : <ChevronRight size={14} className="tr-preview-chev" aria-hidden="true" />}
            </button>
            {previewOpen && (
              <div className="tr-preview-body">
                {mode === 'summarize' ? (
                  <>
                    <Markdown text={originalText} />
                    {(translatedText || testing) && (
                      <div className="tr-preview-sum">
                        <div className="tr-preview-sum-head">{t('convo.translate.summaryLabel')}</div>
                        {testing ? (
                          <span className="tr-preview-status">{t('convo.translate.summarizing')}</span>
                        ) : (
                          translatedText && <Markdown text={translatedText} />
                        )}
                      </div>
                    )}
                  </>
                ) : (
                  <>
                    {(translatedText || testing) && (
                      <div className="tr-preview-bar">
                        {testing && <span className="tr-preview-status">{t('convo.translate.loading')}</span>}
                        {translatedText && (
                          <button
                            type="button"
                            className="tr-preview-toggle"
                            aria-pressed={showOrig}
                            onClick={() => setShowOrig((v) => !v)}
                          >
                            {t(showOrig ? 'convo.translate.translated' : 'convo.translate.original')}
                          </button>
                        )}
                      </div>
                    )}
                    <Markdown text={shownText} />
                  </>
                )}
              </div>
            )}
            <p className="tr-preview-reply">{t('settings.translatePreviewReply')}</p>
          </div>
        </div>

        </div>
        <div className="dlg-foot">
          <button type="button" className="btn" disabled={testing || saving || !canTest} onClick={() => void runTest()}>
            {testing ? t('settings.translateTesting') : t('settings.translateTest')}
          </button>
          <span className="tr-actions-spacer" />
          <button type="button" className="btn" disabled={saving} onClick={onClose}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={saving || !dirty || !canSave}>
            {t('common.save')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

// The display name, edited in place; Save shows once it differs.
// The account's picture (doc UI item 6, 11-24): chosen from the device, made a
// small square in the browser (squareAvatar) and only then sent. preview: shown
// in the row itself — the dialog's account part has it in its head already.
function AvatarSetting({ preview }: { preview: boolean }) {
  const { me, patchMe } = useSession()
  const toast = useToast()
  const input = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const has = !!me?.avatar_at
  const send = async (f: File | undefined) => {
    if (!f || busy) return
    setBusy(true)
    try {
      // (Of the account it was chosen for: one signed out meanwhile, another in, is not sent it — review of 11-24.)
      const gen = authGen()
      let pic: Blob
      try {
        pic = await squareAvatar(f)
      } catch (err) {
        if (gen === authGen()) toast(t(err instanceof AvatarTooLarge ? 'settings.avatarTooLarge' : 'settings.avatarUnreadable'), true)
        return
      }
      if (gen !== authGen()) return
      // (Not waited on for ever: one stuck left the button off, the picker never opened again.)
      const m = await api<Me>('PUT', '/api/me/avatar', pic, { timeoutMs: 30000 })
      if (gen !== authGen()) return
      patchMe({ avatar_at: m.avatar_at })
      toast(t('settings.avatarSaved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setBusy(false)
      if (input.current) input.current.value = '' // (the same file chosen again is a change too)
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
    <Setting label={t('settings.avatar')} hint={t('settings.avatarHint')}>
      {preview && <Avatar id={me?.id} at={me?.avatar_at} name={me?.display_name || me?.username || '?'} className="sm-avatar" />}
      {/* (A label round the file input, not a button clicking a hidden one: the browser's own way to its
          picker — a click made by script is not let open it everywhere; user report of 11-24, "no picker".) */}
      <label className={'btn avatar-pick' + (busy ? ' is-busy' : '')} aria-disabled={busy || undefined}>
        <input ref={input} type="file" accept="image/*" className="sr-only" disabled={busy} onChange={(e) => void send(e.target.files?.[0])} />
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
  useEffect(() => onDirty(dirty), [dirty, onDirty])
  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || !dirty) return
    setBusy(true)
    try {
      const gen = authGen()
      const m = await api<Me>('PUT', '/api/me', { display_name: display })
      if (gen === authGen()) patchMe({ display_name: m.display_name }) // (its name only: a picture set meanwhile stays)
      toast(t('settings.saved'))
    } catch (err) {
      toast(errorText(err), true)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="setting setting-wide" onSubmit={save}>
      <div className="setting-label">
        <label htmlFor="s-display">{t('settings.displayName')}</label>
        <span className="hint" id="s-display-hint">{t('settings.username', { name: me?.username ?? '' })}</span>
      </div>
      <div className="setting-control">
        <input id="s-display" className="input" aria-describedby="s-display-hint" value={display} onChange={(e) => setDisplay(e.target.value)} />
        {dirty && <button className="btn" disabled={busy}>{t('common.save')}</button>}
      </div>
    </form>
  )
}

function PasswordSetting() {
  const [open, setOpen] = useState(false)
  const { me } = useSession()
  // (Single sign-on its only way in: no password to change — an administrator gives it one.)
  const none = me?.has_password === false
  return (
    <Setting label={t('settings.passwordRow')} hint={none ? t('sso.noPassword') : undefined}>
      <button type="button" className="btn" onClick={() => setOpen(true)} disabled={none}>{t('settings.password')}</button>
      {open && <PasswordDialog onClose={() => setOpen(false)} />}
    </Setting>
  )
}

// The account's single sign-on: the identity it is linked to (and undoing
// that, where a password is left to sign in with), or linking one — off to
// the provider and back here.
function SSOSetting() {
  const toast = useToast()
  const { boot } = useSession()
  const [me, setMe] = useState<Me | null>(null)
  const [busy, setBusy] = useState(false)
  const [asking, setAsking] = useState(false)
  const [err, setErr] = useState(() => new URLSearchParams(location.search).get('sso_error') ?? '')
  // (Not read: said so, with a retry — never shown as "not linked".)
  const [failed, setFailed] = useState(false)
  const load = () => {
    setFailed(false)
    return api<Me>('GET', '/api/me').then(setMe, () => setFailed(true))
  }
  useEffect(() => {
    void load()
    const q = new URLSearchParams(location.search)
    if (q.get('sso') === 'linked') toast(t('sso.linked'))
    // (Said once: not again on a reload.)
    if (q.has('sso') || q.has('sso_error')) history.replaceState(history.state, '', location.pathname)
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
      // (The provider's state in the page's words: sso.error.*, as the sign-in page says it.)
      toast(e instanceof ApiError && hasKey('sso.error.' + e.code) ? ssoErrorText(e.code) : errorText(e), true)
      setBusy(false)
    }
  }
  const unlink = async () => {
    await api('DELETE', '/api/me/oidc')
    toast(t('sso.unlinked'))
    await load()
  }
  // (Its password one it may sign in with: else single sign-on is its only way in, and it stays.)
  const pwOK = !!me?.has_password && (boot?.local_login === 'all' || !boot?.local_login || (boot.local_login === 'admins' && me?.role === 'admin'))
  const who = id ? id.username_hint || id.email || id.subject : ''
  const host = id ? (() => { try { return new URL(id.issuer).host } catch { return id.issuer } })() : ''
  if (failed) {
    return (
      <Setting label={t('sso.row')}>
        <LoadError text={t('sso.loadFailed')} onRetry={() => void load()} />
      </Setting>
    )
  }
  return (
    <Setting
      label={t('sso.row')}
      hint={
        <>
          {!me ? t('common.loading') : id ? t('sso.linkedAs', { who, host }) : t('sso.notLinked')}
          {id && !pwOK && (
            <span className="hint-block">
              {t(boot?.local_login === 'off' ? 'sso.onlyWayOff' : me?.has_password ? 'sso.onlyWayMode' : 'sso.onlyWay')}
            </span>
          )}
          {err && <span className="err hint-block" role="alert">{ssoErrorText(err)}</span>}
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
  // The new one twice, as when a password must be changed (ux1101 PG-51).
  const [again, setAgain] = useState('')
  const [mismatch, setMismatch] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const close = () => !busy && onClose()
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    if (next !== again) {
      setError('') // (not the last try's error beside this one — review)
      setMismatch(true)
      document.getElementById('s-again')?.focus()
      return
    }
    setMismatch(false)
    setBusy(true)
    setError('')
    try {
      await api('POST', '/api/me/password', { current: cur, next })
      toast(t('settings.passwordChanged'))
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
        {error && <p className="err" role="alert">{error}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
          <button className="btn btn-primary" disabled={busy || !cur || next.length < 8 || !again}>{t('settings.password')}</button>
        </div>
      </form>
    </Dialog>
  )
}

type PushInfo = {
  enabled: boolean
  public_key?: string
  webhooks?: boolean
  devices?: { id: number; user_agent: string; created_at: number }[]
}

// What the notification section shows: a server-side reason it cannot work,
// a browser state, or "registered" only once the server has confirmed it.
type PushView = PushState | 'loading' | 'load-failed' | 'unregistered'

function validWebhookInput(raw: string): boolean {
  if (raw === '') return true
  if (raw.length > 2048 || /\s/.test(raw)) return false
  try {
    const u = new URL(raw)
    return (u.protocol === 'https:' || u.protocol === 'http:') && !!u.hostname && !u.username && !u.password
  } catch {
    return false
  }
}

function PushSection() {
  const toast = useToast()
  const prefs = usePrefs()
  const subagentsId = useId()
  const subdelayId = useId()
  const webhookId = useId()
  const [info, setInfo] = useState<PushInfo | null>(null)
  const [view, setView] = useState<PushView>('loading')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [webhookDraft, setWebhookDraft] = useState(prefs.webhook)
  const [webhookBusy, setWebhookBusy] = useState(false)
  const [webhookErr, setWebhookErr] = useState('')
  const syncedWebhookRef = useRef(prefs.webhook)

  useEffect(() => {
    if (prefs.webhook !== syncedWebhookRef.current) {
      syncedWebhookRef.current = prefs.webhook
      setWebhookDraft(prefs.webhook)
      setWebhookErr('')
    }
  }, [prefs.webhook])

  const refresh = async () => {
    setError('')
    let i: PushInfo
    try {
      i = await api<PushInfo>('GET', '/api/push')
    } catch {
      setView('load-failed')
      return
    }
    setInfo(i)
    if (!i.enabled) return setView('off')
    const st = await pushState().catch((): PushState => 'unsupported')
    // A subscription that exists in the browser but not on the server for
    // this account would never deliver, so confirm it before saying "on".
    if (st === 'on' && !(await syncPush())) return setView('unregistered')
    setView(st)
  }
  useEffect(() => {
    void refresh()
  }, [])

  const run = async (fn: () => Promise<unknown>, failText: string) => {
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
  }

  const submitWebhook = async (raw: string) => {
    if (webhookBusy) return
    const next = raw.replace(/[\r\n]+/g, '').trim()
    if (!validWebhookInput(next)) {
      setWebhookErr(t('push.webhookInvalid'))
      return
    }
    setWebhookBusy(true)
    setWebhookErr('')
    try {
      await savePrefStrict('webhook', next)
      syncedWebhookRef.current = next
      setWebhookDraft(next)
      toast(t(next ? 'push.webhookSaved' : 'push.webhookCleared'))
    } catch (e) {
      if (e instanceof ApiError) {
        if (e.code === 'webhooks_disabled') setWebhookErr(t('push.webhookDisabled'))
        else if (e.code === 'webhook_not_allowed') setWebhookErr(t('push.webhookNotAllowed'))
        else if (e.code === 'bad_setting') setWebhookErr(t('push.webhookInvalid'))
        else setWebhookErr(errorText(e))
      } else {
        setWebhookErr(errorText(e))
      }
    } finally {
      setWebhookBusy(false)
    }
  }

  const webhookTrimmed = webhookDraft.replace(/[\r\n]+/g, '').trim()
  const webhookDirty = webhookTrimmed !== prefs.webhook

  let deviceBody: ReactNode = null
  if (view === 'needs-home-screen') deviceBody = <p className="hint push-device-note">{t('push.needsHomeScreen')}</p>
  else if (view === 'unsupported') deviceBody = <p className="hint push-device-note">{t('push.unsupported')}</p>
  // Blocked in the browser: said plainly, with a way to look again once
  // allowed there (not as an error of ours — ux1101 PG-22).
  else if (view === 'denied')
    deviceBody = (
      <p className="hint push-denied push-device-note">
        <span>{t('push.denied')}</span>{' '}
        <button type="button" className="link-btn" onClick={() => void refresh()}>{t('push.recheck')}</button>
      </p>
    )
  else {
    const on = view === 'on'
    deviceBody = (
      <>
        <label className="setting">
          <span className="setting-label">
            <span>{t('push.thisDevice')}</span>
            <span className={view === 'unregistered' ? 'hint state-danger' : 'hint'}>
              {view === 'unregistered' ? t('push.unregistered') : on ? t('push.enabled') : t('push.offHint')}
            </span>
          </span>
          <span className="setting-control">
            <input
              type="checkbox"
              role="switch"
              className="switch"
              checked={on}
              disabled={busy}
              onChange={(e) =>
                run(async () => {
                  if (e.target.checked) await enablePush(info!.public_key!)
                  else await disablePush()
                  await refresh()
                }, e.target.checked ? t('push.failed') : t('push.disableFailed'))
              }
            />
          </span>
        </label>
        {on && (
          <Setting label={t('push.test')} hint={t('push.testHint')}>
            <button
              type="button"
              className="btn"
              disabled={busy}
              onClick={() =>
                run(async () => {
                  await api('POST', '/api/push/test')
                  toast(t('push.testSent'))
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

  let body: ReactNode = null
  if (view === 'loading') body = <p className="loading">{t('common.loading')}</p>
  else if (view === 'load-failed')
    body = (
      <p className="inline-error" role="alert">
        <span>{t('common.loadFailed')}</span>
        <button type="button" className="link-btn" onClick={refresh}>{t('common.retry')}</button>
      </p>
    )
  else if (info && !info.enabled) body = <p className="hint">{t('push.unavailable')}</p>
  else {
    body = (
      <div className="settings-group">
        {deviceBody}
        <Switch
          label={t('push.notifyNeeds')}
          hint={t('push.notifyNeedsHint')}
          checked={prefs.notifyNeeds}
          onChange={(v) => setPrefs({ notifyNeeds: v })}
        />
        <Switch
          label={t('push.notifyFailed')}
          hint={t('push.notifyFailedHint')}
          checked={prefs.notifyFailed}
          onChange={(v) => setPrefs({ notifyFailed: v })}
        />
        <Switch
          label={t('push.notifyDone')}
          hint={t('push.notifyDoneHint')}
          checked={prefs.notifyDone}
          onChange={(v) => setPrefs({ notifyDone: v })}
        />
        {prefs.notifyDone && (
          <Switch
            label={t('push.notifyDoneSound')}
            hint={t('push.notifyDoneSoundHint')}
            checked={prefs.notifyDoneSound}
            onChange={(v) => setPrefs({ notifyDoneSound: v })}
          />
        )}
        <Setting label={t('push.subagents')} hint={t('push.subagentsHint')} id={subagentsId}>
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
        {prefs.notifySubagents !== 'off' && (
          <Setting label={t('push.subagentDelay')} hint={t('push.subagentDelayHint')} id={subdelayId}>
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
          checked={prefs.notifyBells}
          onChange={(v) => setPrefs({ notifyBells: v })}
        />
        {info?.webhooks && (
          <div className="setting setting-stack">
            <div className="setting-label">
              <label htmlFor={webhookId}>{t('push.webhook')}</label>
              <span className="hint">{t('push.webhookHint')}</span>
            </div>
            <div className="push-webhook-wrap">
              <textarea
                id={webhookId}
                className="input mono push-webhook-input"
                rows={2}
                value={webhookDraft}
                onChange={(e) => {
                  setWebhookDraft(e.target.value.replace(/[\r\n]+/g, ''))
                  setWebhookErr('')
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    if (webhookDirty) void submitWebhook(webhookDraft)
                  }
                }}
                placeholder={t('push.webhookPlaceholder')}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                aria-invalid={!!webhookErr}
              />
              <div className="push-webhook-acts">
                {(prefs.webhook || webhookDraft) && (
                  <button
                    type="button"
                    className="btn"
                    disabled={webhookBusy}
                    onClick={() => void submitWebhook('')}
                  >
                    {t('push.webhookClear')}
                  </button>
                )}
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={webhookBusy || !webhookDirty}
                  onClick={() => void submitWebhook(webhookDraft)}
                >
                  {t(webhookBusy ? 'common.saving' : 'common.save')}
                </button>
              </div>
              {webhookErr && <p className="err push-webhook-err" role="alert">{webhookErr}</p>}
            </div>
          </div>
        )}
      </div>
    )
  }
  return (
    <section className="section section-ruled">
      <h2>{t('push.title')}</h2>
      <p className="hint">{t('push.intro')}</p>
      {body}
      {error && <p className="err" role="alert">{error}</p>}
    </section>
  )
}
