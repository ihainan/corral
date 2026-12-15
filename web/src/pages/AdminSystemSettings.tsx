import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import {
  Activity,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  HardDrive,
  Lock,
  Mic,
  RotateCcw,
  Save,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Terminal,
} from 'lucide-react'
import {
  api,
  ApiError,
  authGen,
  errorText,
  onAuthChange,
  type AdminAuxLLMTestResult,
  type AdminSecurityPolicy,
  type AdminSettingItem,
  type AdminSystemSettingsResponse,
  type AdminSystemStatus,
} from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, isLoadRetryNoRetryStatus, type LoadRetryController } from '../loadRetry'
import { formatDateTime, getLang, t } from '../i18n'
import { ssoErrorText } from './Auth'
import { PhoneBack, useSession } from '../app'
import { Confirm, Dialog, LoadError, useToast } from '../components/ui'
import { Seg, Setting, SettingNavRow, Switch } from '../components/SettingsControls'
import { LlmConnectionDialog, type LlmConnectionValue } from '../components/LlmConnectionDialog'
import { ConnectionSummary } from '../components/ConnectionSummary'
import { SPEECH_PROVIDER_PRESETS, describeLlmConnection } from '../lib/llmProviders'
import { registerDraftCheck } from '../leaveGuard'
import { markTranslateConfigStale } from '../terminal/thoughtTranslate'
import { refreshSpeechConfig } from '../speech/api'
import { useDeskPages } from '../workbench'
import { SecurityPolicyRows } from './AdminPhase2'
import type { SystemSettingsSubId } from './settingsNav'
import {
  AUX_CONN_KEYS,
  AUX_THOUGHT_DEFAULT_KEYS,
  DISK_POLL_INTERVAL_MS,
  SPEECH_CONN_KEYS,
  WEBHOOK_PREFIX_PRESETS,
  appendWebhookPrefix,
  applyResetToAuxDefaultsDraft,
  buildAuxConnSavePayload,
  buildAuxConnTestPayload,
  buildAuxThoughtDefaultsSavePayload,
  buildSpeechConnSavePayload,
  buildSpeechConnTestPayload,
  canResetSetting,
  clearFieldError,
  collectGroupSettingsChanges,
  describePendingSettingChange,
  draftFromSettings,
  draftValueFromDefault,
  draftValueForPreset,
  enumOptionLabel,
  formatAuxThoughtDefaultsSummary,
  formatBytes,
  formatPresetChipLabel,
  formatSystemGroupSummary,
  formatUptime,
  getSettingPresets,
  groupSettings,
  initialCustomExpandedFromSettings,
  isAuxConnectionKey,
  isAuxThoughtDefaultKey,
  isSpeechConnectionKey,
  isWebhookPrefixesKey,
  isSettingControlDisabled,
  mergeKeysIntoDraft,
  mergeStatusOnly,
  presetChipStates,
  settingDesc,
  settingGroupTitle,
  settingInfoDetails,
  settingLabel,
  settingLockText,
  settingLockTooltip,
  shouldPollDiskStatus,
  syncCustomExpandedOnDefault,
  type AuxThoughtDefaultsDraft,
  type DurationDraft,
  type DurationUnit,
  type SettingDraftMap,
  type SettingDraftValue,
  type SettingGroupKey,
} from './adminSettingsLogic'
import { formatVersionInfo, whenText } from './pageText'

export const SYSCONF_SAVED_EVENT = 'corral:sysconf-saved'

function broadcastSysconfSaved(keys: readonly string[]) {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent(SYSCONF_SAVED_EVENT, { detail: { keys } }))
  }
}

const DURATION_UNITS: DurationUnit[] = ['m', 'h', 'd']

function renderGroupIcon(group: string): ReactNode {
  const p = { size: 16, 'aria-hidden': true as const }
  switch (group) {
    case 'aux_llm':
      return <Sparkles {...p} />
    case 'speech':
      return <Mic {...p} />
    case 'storage':
      return <HardDrive {...p} />
    case 'sessions':
      return <Terminal {...p} />
    case 'security':
      return <ShieldCheck {...p} />
    case 'features':
    default:
      return <SlidersHorizontal {...p} />
  }
}

function SystemStatusPanel({ status, desk }: { status: AdminSystemStatus; desk: boolean }) {
  const versionInfo = formatVersionInfo(status.version, status.commit)
  const fullCommitText = versionInfo.fullCommit
    ? t('settings.about.fullCommit', { commit: versionInfo.fullCommit })
    : undefined
  const corraldText = !status.corrald_enabled
    ? t('admin.sysSettings.status.corraldDisabled')
    : status.corrald_available
      ? t('admin.sysSettings.status.corraldEnabled')
      : t('admin.sysSettings.status.corraldUnavailable')

  const diskHint = status.disk_usage_updated_at
    ? t('admin.sysSettings.status.diskUpdatedAt', { time: whenText(status.disk_usage_updated_at) })
    : status.disk_usage_calculating
      ? t('admin.sysSettings.status.diskCalculating')
      : ''

  return (
    <section
      className={desk ? 'admin-sys-section admin-sys-status-section' : 'section admin-section admin-sys-status-section'}
      aria-labelledby="admin-sys-status-title"
    >
      <div className="admin-section-head">
        <Activity size={16} aria-hidden="true" />
        <h2 id="admin-sys-status-title">{t('admin.sysSettings.status.title')}</h2>
        {diskHint && <span className="admin-sys-status-updated">{diskHint}</span>}
      </div>
      <dl className="admin-sys-status-grid">
        <div className="admin-sys-stat admin-sys-stat-version">
          <dt>{t('admin.sysSettings.status.version')}</dt>
          <dd className="mono" title={fullCommitText}>
            <span>{versionInfo.display}</span>
            {fullCommitText && <span className="admin-sys-stat-sub">{fullCommitText}</span>}
          </dd>
        </div>
        <div className="admin-sys-stat">
          <dt>{t('admin.sysSettings.status.uptime')}</dt>
          <dd className="tnum">{formatUptime(status.uptime_seconds)}</dd>
        </div>
        <div className="admin-sys-stat">
          <dt>{t('admin.sysSettings.status.dataDir')}</dt>
          <dd className="tnum">{formatBytes(status.data_dir_bytes)}</dd>
        </div>
        <div className="admin-sys-stat">
          <dt>{t('admin.sysSettings.status.recordingsDir')}</dt>
          <dd className="tnum">{formatBytes(status.recordings_dir_bytes)}</dd>
        </div>
        <div className="admin-sys-stat">
          <dt>{t('admin.sysSettings.status.onlineSessions')}</dt>
          <dd className="tnum">{status.online_sessions}</dd>
        </div>
        <div className="admin-sys-stat">
          <dt>{t('admin.sysSettings.status.corrald')}</dt>
          <dd>{corraldText}</dd>
        </div>
      </dl>
      {status.sso_last_failure && (
        <div className="admin-sys-sso-fail" role="status">
          <div className="admin-sys-sso-fail-head">
            <span className="admin-sys-sso-fail-title">{t('admin.sysSettings.status.ssoLastFailure')}</span>
            <span className="tnum desk-dim" title={formatDateTime(status.sso_last_failure.at * 1000)}>
              {whenText(status.sso_last_failure.at)}
            </span>
          </div>
          <p className="admin-sys-sso-fail-reason">
            {ssoErrorText(status.sso_last_failure.reason)}
            {' · '}
            <code className="mono">{status.sso_last_failure.reason}</code>
          </p>
          {status.sso_last_failure.detail && (
            <p className="admin-sys-sso-fail-detail mono">{status.sso_last_failure.detail}</p>
          )}
        </div>
      )}
    </section>
  )
}

function LockedBadge({ tooltip }: { tooltip: string }) {
  return (
    <span className="admin-sys-badge is-locked" title={tooltip}>
      <Lock size={11} aria-hidden="true" />
      <span>{t('admin.sysSettings.lockedBadge')}</span>
    </span>
  )
}

function groupLockTooltip(items: (AdminSettingItem | undefined)[]): string {
  const locked = items.filter((x): x is AdminSettingItem => Boolean(x?.locked))
  if (locked.length === 0) return ''
  return locked.map((x) => settingLockTooltip(x)).filter(Boolean).join('\n')
}

function AuxConnectionSummaryRow({
  urlItem,
  modelItem,
  keyItem,
  busy,
  onOpen,
}: {
  urlItem?: AdminSettingItem
  modelItem?: AdminSettingItem
  keyItem?: AdminSettingItem
  busy: boolean
  onOpen: () => void
}) {
  const lang = getLang()
  const baseUrl = String(urlItem?.value ?? '').trim()
  const model = String(modelItem?.value ?? '').trim()
  const keySet = Boolean(keyItem?.value)
  const keyHint = keyItem?.secret_hint
  const summary = describeLlmConnection({
    baseUrl,
    model,
    scope: 'admin',
    lang,
    customLabel: t('llm.conn.custom'),
  })

  const lockTip = groupLockTooltip([urlItem, modelItem, keyItem])
  const allLocked = Boolean(urlItem?.locked && modelItem?.locked && keyItem?.locked)

  return (
    <div className={'admin-sys-item admin-sys-aux-summary' + (allLocked ? ' is-locked' : '')} data-setting-item="aux_llm_conn">
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <span className="admin-sys-label">{t('admin.sysSettings.auxConn.label')}</span>
          {lockTip && <LockedBadge tooltip={lockTip} />}
        </div>
        {summary.configured ? (
          <ConnectionSummary summary={summary} hasKey={keySet} keyHint={keyHint} />
        ) : (
          <p className="admin-sys-desc">
            {t('llm.conn.unconfigured')} · {t('admin.sysSettings.auxConn.unsetHint')}
          </p>
        )}
      </div>
      <div className="admin-sys-controls">
        <button
          type="button"
          className="btn admin-sys-aux-btn"
          disabled={busy || allLocked}
          onClick={onOpen}
        >
          {t(summary.configured ? 'llm.conn.edit' : 'llm.conn.configure')}
        </button>
      </div>
    </div>
  )
}

function SpeechConnectionSummaryRow({
  urlItem,
  modelItem,
  keyItem,
  busy,
  onOpen,
}: {
  urlItem?: AdminSettingItem
  modelItem?: AdminSettingItem
  keyItem?: AdminSettingItem
  busy: boolean
  onOpen: () => void
}) {
  const lang = getLang()
  const baseUrl = String(urlItem?.value ?? '').trim()
  const model = String(modelItem?.value ?? '').trim()
  const keySet = Boolean(keyItem?.value)
  const keyHint = keyItem?.secret_hint
  const summary = describeLlmConnection({
    baseUrl,
    model,
    scope: 'admin',
    lang,
    customLabel: t('llm.conn.custom'),
    presets: SPEECH_PROVIDER_PRESETS,
  })

  const lockTip = groupLockTooltip([urlItem, modelItem, keyItem])
  const allLocked = Boolean(urlItem?.locked && modelItem?.locked && keyItem?.locked)

  return (
    <div className={'admin-sys-item admin-sys-aux-summary' + (allLocked ? ' is-locked' : '')} data-setting-item="speech_conn">
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <span className="admin-sys-label">{t('admin.sysSettings.speechConn.label')}</span>
          {lockTip && <LockedBadge tooltip={lockTip} />}
        </div>
        {summary.configured ? (
          <ConnectionSummary summary={summary} hasKey={keySet} keyHint={keyHint} />
        ) : (
          <p className="admin-sys-desc">
            {t('llm.conn.unconfigured')} · {t('admin.sysSettings.speechConn.unsetHint')}
          </p>
        )}
      </div>
      <div className="admin-sys-controls">
        <button
          type="button"
          className="btn admin-sys-aux-btn"
          disabled={busy || allLocked}
          onClick={onOpen}
        >
          {t(summary.configured ? 'llm.conn.edit' : 'llm.conn.configure')}
        </button>
      </div>
    </div>
  )
}

function AuxThoughtDefaultsRow({
  items,
  busy,
  onOpen,
}: {
  items: AdminSettingItem[]
  busy: boolean
  onOpen: () => void
}) {
  if (items.length === 0) return null
  const lockTip = groupLockTooltip(items)
  const summaryText = formatAuxThoughtDefaultsSummary(items)

  return (
    <button
      type="button"
      className="admin-sys-item admin-sys-nav-row"
      data-setting-item="aux_llm_thought_defaults"
      disabled={busy}
      onClick={onOpen}
    >
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <span className="admin-sys-label">{t('admin.sysSettings.auxDefaults.label')}</span>
          {lockTip && <LockedBadge tooltip={lockTip} />}
        </div>
        <p className="admin-sys-desc">{t('admin.sysSettings.auxDefaults.hint')}</p>
      </div>
      <div className="admin-sys-nav-trail">
        {summaryText && <span className="admin-sys-nav-summary">{summaryText}</span>}
        <ChevronRight size={15} className="chev" aria-hidden="true" />
      </div>
    </button>
  )
}

function AuxThoughtDefaultsDialog({
  items,
  onSave,
  onDirty,
  onClose,
}: {
  items: AdminSettingItem[]
  onSave: (val: AuxThoughtDefaultsDraft, resetKeys: string[]) => Promise<void>
  onDirty?: (dirty: boolean) => void
  onClose: () => void
}) {
  const byKey = useMemo(() => new Map(items.map((x) => [x.key, x])), [items])
  const enItem = byKey.get('aux_llm_thought_default_enabled')
  const modeItem = byKey.get('aux_llm_thought_default_mode')
  const langItem = byKey.get('aux_llm_thought_default_lang')

  const [formVal, setFormVal] = useState<AuxThoughtDefaultsDraft>(() => ({
    enabled: Boolean(enItem?.value),
    mode: String(modeItem?.value ?? 'translate'),
    lang: String(langItem?.value ?? 'zh-CN'),
  }))
  const [pendingResets, setPendingResets] = useState<Set<string>>(() => new Set())
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const [discardAsk, setDiscardAsk] = useState(false)
  const modeId = useId()
  const langId = useId()

  const pending = useMemo(
    () => buildAuxThoughtDefaultsSavePayload(items, formVal, pendingResets),
    [items, formVal, pendingResets],
  )
  const dirty = Object.keys(pending.values).length > 0 || pending.resetKeys.length > 0
  const busy = saving

  useEffect(() => {
    onDirty?.(dirty)
  }, [dirty, onDirty])

  useEffect(() => () => onDirty?.(false), [onDirty])

  const requestClose = () => {
    if (busy) return
    if (dirty) {
      setDiscardAsk(true)
      return
    }
    onClose()
  }

  const unqueueReset = (key: string) => {
    setPendingResets((prev) => {
      if (!prev.has(key)) return prev
      const next = new Set(prev)
      next.delete(key)
      return next
    })
  }

  const handleResetItem = (item: AdminSettingItem) => {
    setFormVal((prev) => applyResetToAuxDefaultsDraft(prev, { key: item.key, value: item.default_value }))
    setPendingResets((prev) => {
      const next = new Set(prev)
      next.add(item.key)
      return next
    })
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    if (!dirty) {
      onClose()
      return
    }
    setSaving(true)
    setError('')
    try {
      await onSave(formVal, pending.resetKeys)
      onClose()
    } catch (err) {
      setError(errorText(err))
      setSaving(false)
    }
  }

  const renderItemMeta = (item: AdminSettingItem | undefined) => {
    if (!item) return { badge: undefined, info: undefined, footer: undefined, resetBtn: undefined, isDirty: false }
    const isResetPending = pendingResets.has(item.key)
    const isDirty = isResetPending || item.key in pending.values
    const badge = item.locked ? (
      <LockedBadge tooltip={settingLockTooltip(item)} />
    ) : isResetPending ? (
      <span className="admin-sys-badge is-dirty">{t('admin.sysSettings.resetPendingBadge')}</span>
    ) : isDirty ? (
      <span className="admin-sys-badge is-dirty">{t('admin.sysSettings.modifiedBadge')}</span>
    ) : undefined
    const infoLines = settingInfoDetails(item)
    const info = infoLines.length > 0 ? infoLines.join(' · ') : undefined
    const lockText = settingLockText(item)
    const footer =
      item.locked && lockText ? (
        <span className="admin-sys-lock" role="note">
          <Lock size={12} aria-hidden="true" />
          <span>{lockText}</span>
        </span>
      ) : undefined
    const resetBtn = !isResetPending && canResetSetting(item, busy) ? (
      <button
        type="button"
        className="link-btn admin-sys-reset admin-sys-reset-link"
        disabled={busy}
        onClick={() => handleResetItem(item)}
      >
        <RotateCcw size={12} aria-hidden="true" />
        <span>{t('admin.sysSettings.resetDefault')}</span>
      </button>
    ) : undefined
    return { badge, info, footer, resetBtn, isDirty }
  }

  const enMeta = renderItemMeta(enItem)
  const modeMeta = renderItemMeta(modeItem)
  const langMeta = renderItemMeta(langItem)

  return (
    <>
      <Dialog
        title={t('admin.sysSettings.auxDefaults.dialogTitle')}
        sub={t('admin.sysSettings.auxDefaults.dialogSub')}
        onClose={requestClose}
        onGuardedClose={requestClose}
        busy={busy}
        guard={dirty}
        sheet
        icon={<Sparkles size={18} />}
        className="admin-sys-defaults-dialog"
      >
      <form className="form admin-sys-defaults-form" onSubmit={(e) => void submit(e)}>
        <div className="settings-group">
          {enItem && (
            <Switch
              className={enMeta.isDirty ? 'is-dirty' : undefined}
              label={settingLabel(enItem.key)}
              hint={settingDesc(enItem.key)}
              badge={enMeta.badge}
              info={enMeta.info}
              titleAction={enMeta.resetBtn}
              footer={enMeta.footer}
              checked={formVal.enabled}
              disabled={isSettingControlDisabled(enItem, busy)}
              onChange={(v) => {
                unqueueReset(enItem.key)
                setFormVal((prev) => ({ ...prev, enabled: v }))
              }}
            />
          )}
          {modeItem && (
            <Setting
              className={modeMeta.isDirty ? 'is-dirty' : undefined}
              label={settingLabel(modeItem.key)}
              hint={settingDesc(modeItem.key)}
              badge={modeMeta.badge}
              info={modeMeta.info}
              titleAction={modeMeta.resetBtn}
              footer={modeMeta.footer}
              id={modeId}
            >
              <Seg
                labelledBy={modeId}
                value={formVal.mode}
                options={(modeItem.options ?? ['translate', 'summarize']).map((opt) => [
                  opt,
                  enumOptionLabel(modeItem, opt),
                ])}
                onChange={(v) => {
                  if (!isSettingControlDisabled(modeItem, busy)) {
                    unqueueReset(modeItem.key)
                    setFormVal((prev) => ({ ...prev, mode: v }))
                  }
                }}
              />
            </Setting>
          )}
          {langItem && (
            <Setting
              className={langMeta.isDirty ? 'is-dirty' : undefined}
              label={settingLabel(langItem.key)}
              hint={settingDesc(langItem.key)}
              badge={langMeta.badge}
              info={langMeta.info}
              titleAction={langMeta.resetBtn}
              footer={langMeta.footer}
              labelFor={langId}
            >
              <select
                id={langId}
                className="select admin-sys-select"
                value={formVal.lang}
                disabled={isSettingControlDisabled(langItem, busy)}
                onChange={(e) => {
                  unqueueReset(langItem.key)
                  setFormVal((prev) => ({ ...prev, lang: e.target.value }))
                }}
              >
                {(langItem.options ?? ['zh-CN', 'zh-TW', 'en', 'ja', 'ko', 'fr', 'de', 'es']).map((opt) => (
                  <option key={opt} value={opt}>
                    {enumOptionLabel(langItem, opt)}
                  </option>
                ))}
              </select>
            </Setting>
          )}
        </div>
        <p className="hint llm-conn-immediate-note">{t('admin.sysSettings.dialogImmediateNote')}</p>
        {error && <p className="err" role="alert">{error}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={requestClose} disabled={busy}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy || !dirty}>
            {saving ? t('common.saving') : t('admin.sysSettings.saveImmediate')}
          </button>
        </div>
      </form>
      </Dialog>
      {discardAsk && (
        <Confirm
          title={t('settings.unsavedTitle')}
          body={t('settings.unsavedBody')}
          confirm={t('settings.unsavedLeave')}
          danger
          onClose={() => setDiscardAsk(false)}
          onConfirm={() => {
            setDiscardAsk(false)
            onClose()
          }}
        />
      )}
    </>
  )
}

function SettingRow({
  item,
  draftVal,
  error,
  busy,
  dirty,
  resetPending,
  customExpanded,
  onCustomExpand,
  onChange,
  onReset,
}: {
  item: AdminSettingItem
  draftVal: SettingDraftValue
  error?: string
  busy: boolean
  dirty: boolean
  resetPending: boolean
  customExpanded: boolean
  onCustomExpand: (open: boolean) => void
  onChange: (val: SettingDraftValue) => void
  onReset: () => void
}) {
  const disabled = isSettingControlDisabled(item, busy)
  const resettable = !resetPending && canResetSetting(item, busy)
  const lockText = settingLockText(item)
  const infoLines = settingInfoDetails(item)
  const infoContent = infoLines.length > 0 ? infoLines.join(' · ') : undefined
  const inputId = `sys-setting-${item.key}`
  const unitId = `sys-setting-${item.key}-unit`
  const errId = `sys-setting-${item.key}-err`
  const customInputRef = useRef<HTMLInputElement>(null)

  const badge = item.locked ? (
    <LockedBadge tooltip={settingLockTooltip(item)} />
  ) : resetPending ? (
    <span className="admin-sys-badge is-dirty">{t('admin.sysSettings.resetPendingBadge')}</span>
  ) : dirty ? (
    <span className="admin-sys-badge is-dirty">{t('admin.sysSettings.modifiedBadge')}</span>
  ) : undefined

  const footer =
    (item.locked && lockText) || error ? (
      <>
        {item.locked && lockText && (
          <span className="admin-sys-lock" role="note">
            <Lock size={12} aria-hidden="true" />
            <span>{lockText}</span>
          </span>
        )}
        {error && (
          <span className="field-err admin-sys-err" id={errId} role="alert">
            {error}
          </span>
        )}
      </>
    ) : undefined

  const resetButton = resettable ? (
    <button
      type="button"
      className="link-btn admin-sys-reset admin-sys-reset-link"
      disabled={busy}
      onClick={onReset}
    >
      <RotateCcw size={12} aria-hidden="true" />
      <span>{item.type === 'secret' ? t('admin.sysSettings.clearSecret') : t('admin.sysSettings.resetDefault')}</span>
    </button>
  ) : undefined

  if (item.type === 'bool') {
    return (
      <Switch
        id={inputId}
        itemId={item.key}
        className={
          'admin-sys-switch' +
          (item.locked ? ' is-locked' : '') +
          (dirty ? ' is-dirty' : '') +
          (error ? ' has-error' : '')
        }
        label={settingLabel(item.key)}
        hint={settingDesc(item.key)}
        badge={badge}
        info={infoContent}
        titleAction={resetButton}
        footer={footer}
        checked={Boolean(draftVal)}
        disabled={disabled}
        onChange={(checked) => onChange(checked)}
      />
    )
  }

  const presets = getSettingPresets(item.key)
  const { matchedPreset, showCustomInput, customChipActive } = presetChipStates(item, draftVal, customExpanded)

  const durationVal: DurationDraft =
    item.type === 'duration' && typeof draftVal === 'object' && draftVal !== null
      ? draftVal
      : { amount: '', unit: 'h' }
  const unitChoices: DurationUnit[] =
    durationVal.unit === 's' ? ['s', ...DURATION_UNITS] : DURATION_UNITS

  const focusCustomInput = () => {
    requestAnimationFrame(() => {
      customInputRef.current?.focus()
      customInputRef.current?.select()
    })
  }

  let controlNode: ReactNode
  if (item.type === 'int' || item.type === 'duration') {
    const customBox =
      item.type === 'int' ? (
        <div className="admin-sys-num-wrap">
          <input
            ref={customInputRef}
            id={inputId}
            type="number"
            inputMode="numeric"
            className="input tnum admin-sys-num"
            value={typeof draftVal === 'string' ? draftVal : ''}
            min={item.min}
            max={item.max}
            step={1}
            disabled={disabled}
            aria-invalid={error ? true : undefined}
            aria-describedby={error ? errId : undefined}
            onChange={(e) => {
              onCustomExpand(true)
              onChange(e.target.value)
            }}
          />
          {item.unit && (
            <span className="admin-sys-unit">
              {t(`admin.sysSettings.unit.${item.unit}` as 'admin.sysSettings.unit.days')}
            </span>
          )}
        </div>
      ) : (
        <div className="admin-sys-dur-wrap">
          <input
            ref={customInputRef}
            id={inputId}
            type="number"
            inputMode="numeric"
            className="input tnum admin-sys-num"
            value={durationVal.amount}
            min={1}
            step={1}
            disabled={disabled}
            aria-invalid={error ? true : undefined}
            aria-describedby={error ? errId : undefined}
            onChange={(e) => {
              onCustomExpand(true)
              onChange({ ...durationVal, amount: e.target.value })
            }}
          />
          <select
            id={unitId}
            className="select admin-sys-unit-select"
            value={durationVal.unit}
            disabled={disabled}
            aria-label={t('admin.sysSettings.durationUnit')}
            onChange={(e) => {
              onCustomExpand(true)
              onChange({ ...durationVal, unit: e.target.value as DurationUnit })
            }}
          >
            {unitChoices.map((u) => (
              <option key={u} value={u}>
                {t(`admin.sysSettings.durUnit.${u}` as 'admin.sysSettings.durUnit.h')}
              </option>
            ))}
          </select>
        </div>
      )

    controlNode = (
      <div className="admin-sys-preset-block">
        {presets && (
          <div
            className="admin-sys-presets"
            data-chip-count={presets.length + 1}
            role="group"
            aria-labelledby={`${inputId}-label`}
          >
            {presets.map((val) => {
              const active = matchedPreset === val
              return (
                <button
                  key={val}
                  type="button"
                  className={'preset-chip' + (active ? ' is-active' : '')}
                  aria-pressed={active}
                  disabled={disabled}
                  onClick={() => {
                    onCustomExpand(false)
                    onChange(draftValueForPreset(item, val))
                  }}
                >
                  {formatPresetChipLabel(item, val)}
                </button>
              )
            })}
            <button
              type="button"
              className={'preset-chip' + (customChipActive ? ' is-active' : '')}
              aria-pressed={customChipActive}
              aria-expanded={showCustomInput}
              disabled={disabled}
              onClick={() => {
                onCustomExpand(true)
                focusCustomInput()
              }}
            >
              {t('admin.sysSettings.custom')}
            </button>
          </div>
        )}
        {showCustomInput && <div className="admin-sys-custom-row">{customBox}</div>}
      </div>
    )
  } else if (item.type === 'string' && isWebhookPrefixesKey(item.key)) {
    const rawStr = typeof draftVal === 'string' ? draftVal : ''
    controlNode = (
      <div className="admin-sys-prefixes-wrap">
        <textarea
          id={inputId}
          className="input mono admin-sys-prefixes-input"
          rows={4}
          value={rawStr}
          placeholder={t('admin.sysSettings.webhookPrefixes.placeholder')}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          disabled={disabled}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? errId : undefined}
          onChange={(e) => onChange(e.target.value)}
        />
        {!disabled && (
          <div className="admin-sys-presets is-wrap" role="group" aria-label={t('admin.sysSettings.webhookPrefixes.quickAdd')}>
            {WEBHOOK_PREFIX_PRESETS.map((preset) => {
              const present = rawStr.split(/[\r\n,]+/).some((line) => line.trim() === preset.prefix)
              return (
                <button
                  key={preset.id}
                  type="button"
                  className={'preset-chip' + (present ? ' is-active' : '')}
                  disabled={present}
                  onClick={() => onChange(appendWebhookPrefix(rawStr, preset.prefix))}
                >
                  + {t(preset.labelKey)}
                </button>
              )
            })}
          </div>
        )}
      </div>
    )
  } else if (item.type === 'string') {
    controlNode = (
      <input
        id={inputId}
        type="text"
        className="input admin-sys-text"
        value={typeof draftVal === 'string' ? draftVal : ''}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        disabled={disabled}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? errId : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
    )
  } else if (item.type === 'secret') {
    controlNode = (
      <input
        id={inputId}
        type="password"
        className="input admin-sys-text"
        value={typeof draftVal === 'string' ? draftVal : ''}
        placeholder={
          item.value
            ? t('admin.sysSettings.secretPlaceholderSet')
            : t('admin.sysSettings.secretPlaceholderUnset')
        }
        autoComplete="new-password"
        disabled={disabled}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? errId : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
    )
  } else {
    controlNode = (
      <select
        id={inputId}
        className="select admin-sys-select"
        value={typeof draftVal === 'string' ? draftVal : ''}
        disabled={disabled}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? errId : undefined}
        onChange={(e) => onChange(e.target.value)}
      >
        {(item.options ?? ['', 'zh-CN', 'en']).map((opt) => (
          <option key={opt} value={opt}>
            {enumOptionLabel(item, opt)}
          </option>
        ))}
      </select>
    )
  }

  return (
    <Setting
      id={`${inputId}-label`}
      labelFor={showCustomInput || !presets ? inputId : undefined}
      itemId={item.key}
      stack={Boolean(presets) || isWebhookPrefixesKey(item.key)}
      className={
        'admin-sys-row' +
        (item.locked ? ' is-locked' : '') +
        (dirty ? ' is-dirty' : '') +
        (error ? ' has-error' : '')
      }
      label={settingLabel(item.key)}
      hint={settingDesc(item.key)}
      badge={badge}
      info={infoContent}
      titleAction={resetButton}
      footer={footer}
    >
      {controlNode}
    </Setting>
  )
}

export function AdminSystemSettingsContent({
  sub,
  onOpenSub,
  onDirty,
  onOpenAccount,
}: {
  sub: SystemSettingsSubId | null
  onOpenSub: (sub: SystemSettingsSubId) => void
  onDirty?: (dirty: boolean) => void
  onOpenAccount?: () => void
}) {
  const { patchBoot } = useSession()
  const toast = useToast()
  const [data, setData] = useState<AdminSystemSettingsResponse | null>(null)
  const [securityPolicy, setSecurityPolicy] = useState<AdminSecurityPolicy | null>(null)
  const [securityPolicyFailed, setSecurityPolicyFailed] = useState(false)
  const [draft, setDraft] = useState<SettingDraftMap>({})
  const [pendingResets, setPendingResets] = useState<Set<string>>(() => new Set())
  const [customExpanded, setCustomExpanded] = useState<Record<string, boolean>>({})
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [failed, setFailed] = useState(false)
  const [saving, setSaving] = useState(false)
  const [dirtyListOpen, setDirtyListOpen] = useState(false)
  const [discardAsk, setDiscardAsk] = useState(false)
  const [auxDialogOpen, setAuxDialogOpen] = useState(false)
  const [speechDialogOpen, setSpeechDialogOpen] = useState(false)
  const [defaultsDialogOpen, setDefaultsDialogOpen] = useState(false)
  const [auxDialogDirty, setAuxDialogDirty] = useState(false)
  const [speechDialogDirty, setSpeechDialogDirty] = useState(false)
  const [defaultsDialogDirty, setDefaultsDialogDirty] = useState(false)
  const [securityDialog, setSecurityDialog] = useState<ReactNode>(null)
  const subRef = useRef(sub)
  subRef.current = sub

  const handleSecurityDialog = useCallback((node: ReactNode) => {
    setSecurityDialog(subRef.current === 'security' ? node : null)
  }, [])

  const syncBootFromSettings = useCallback(
    (items: AdminSettingItem[]) => {
      const byKey = new Map(items.map((x) => [x.key, x.value]))
      const patch: Record<string, unknown> = {}
      if (byKey.has('recording')) {
        const rec = Boolean(byKey.get('recording'))
        patch.recording = rec
        if (rec) patch.recordings = true
      }
      if (byKey.has('code_server')) {
        patch.code = Boolean(byKey.get('code_server'))
      }
      if (byKey.has('upload_max_mb')) {
        const mb = Number(byKey.get('upload_max_mb'))
        if (Number.isFinite(mb) && mb > 0) patch.upload_max_bytes = mb * 1024 * 1024
      }
      if (byKey.has('default_language')) {
        patch.default_language = String(byKey.get('default_language') ?? '')
      }
      if (Object.keys(patch).length > 0) {
        patchBoot(patch)
      }
    },
    [patchBoot],
  )

  const applyResponse = useCallback((res: AdminSystemSettingsResponse) => {
    const nextDraft = draftFromSettings(res.settings)
    setData(res)
    setDraft(nextDraft)
    setPendingResets(new Set())
    setDirtyListOpen(false)
    setDiscardAsk(false)
    setCustomExpanded(initialCustomExpandedFromSettings(res.settings, nextDraft))
    setFieldErrors({})
    setFailed(false)
  }, [])

  const dataRef = useRef<AdminSystemSettingsResponse | null>(null)
  dataRef.current = data
  const policyLoadedRef = useRef(false)
  const applyResponseRef = useRef(applyResponse)
  applyResponseRef.current = applyResponse
  const settingsCtlRef = useRef<LoadRetryController | null>(null)
  const policyCtlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    setSecurityPolicyFailed(false)
    settingsCtlRef.current?.retryNow()
    policyCtlRef.current?.retryNow()
  }, [])
  const retrySecurityPolicy = useCallback(() => {
    setSecurityPolicyFailed(false)
    policyCtlRef.current?.retryNow()
  }, [])
  const handleSecurityPolicyChange = useCallback((p: AdminSecurityPolicy) => {
    policyLoadedRef.current = true
    setSecurityPolicy(p)
    setSecurityPolicyFailed(false)
    policyCtlRef.current?.markLoaded()
  }, [])

  useEffect(() => {
    const settingsCtl = createLoadRetryController<AdminSystemSettingsResponse>({
      load: (signal) => api<AdminSystemSettingsResponse>('GET', '/api/admin/settings', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => dataRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (res) => {
        if (!res || typeof res !== 'object' || !Array.isArray(res.settings)) throw new Error('invalid admin settings payload')
        dataRef.current = res
        if (anyDirtyRef.current) {
          setData(res)
          setFailed(false)
        } else {
          applyResponseRef.current(res)
        }
      },
      onError: () => setFailed(true),
    })
    const policyCtl = createLoadRetryController<AdminSecurityPolicy>({
      load: (signal) => api<AdminSecurityPolicy>('GET', '/api/admin/security-policy', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => policyLoadedRef.current,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (p) => {
        if (!p || typeof p !== 'object') throw new Error('invalid security policy payload')
        policyLoadedRef.current = true
        setSecurityPolicy(p)
        setSecurityPolicyFailed(false)
      },
      onError: () => setSecurityPolicyFailed(true),
    })
    settingsCtlRef.current = settingsCtl
    policyCtlRef.current = policyCtl
    const cleanups = [
      bindLoadRetryBrowserEvents(settingsCtl, onAuthChange),
      bindLoadRetryBrowserEvents(policyCtl, onAuthChange),
    ]
    settingsCtl.trigger()
    policyCtl.trigger()
    return () => {
      for (const fn of cleanups) fn()
      if (settingsCtlRef.current === settingsCtl) settingsCtlRef.current = null
      if (policyCtlRef.current === policyCtl) policyCtlRef.current = null
    }
  }, [])

  // Reset per-subpage draft state when switching between subpages or returning home.
  useEffect(() => {
    if (sub !== 'security') setSecurityDialog(null)
    if (!data) return
    const nextDraft = draftFromSettings(data.settings)
    setDraft(nextDraft)
    setPendingResets(new Set())
    setDirtyListOpen(false)
    setDiscardAsk(false)
    setCustomExpanded(initialCustomExpandedFromSettings(data.settings, nextDraft))
    setFieldErrors({})
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sub])

  const pollingDisk = shouldPollDiskStatus(data?.status)
  useEffect(() => {
    if (!pollingDisk) return
    let cancelled = false
    let timer: number | undefined
    const poll = () => {
      api<AdminSystemSettingsResponse>('GET', '/api/admin/settings')
        .then((res) => {
          if (cancelled) return
          setData((prev) => mergeStatusOnly(prev, res.status))
          if (shouldPollDiskStatus(res.status)) {
            timer = window.setTimeout(poll, DISK_POLL_INTERVAL_MS)
          }
        })
        .catch((err) => {
          if (!cancelled && !isLoadRetryNoRetryStatus(err)) {
            timer = window.setTimeout(poll, DISK_POLL_INTERVAL_MS)
          }
        })
    }
    timer = window.setTimeout(poll, DISK_POLL_INTERVAL_MS)
    return () => {
      cancelled = true
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [pollingDisk])

  const groups = useMemo(() => (data ? groupSettings(data.settings) : []), [data])
  const pending = useMemo(
    () =>
      data && sub
        ? collectGroupSettingsChanges(data.settings, sub, draft, pendingResets)
        : { values: {}, errors: {}, dirtyKeys: [], resetKeys: [] },
    [data, sub, draft, pendingResets],
  )
  const dirtySet = useMemo(() => new Set(pending.dirtyKeys), [pending.dirtyKeys])
  const hasChanges = pending.dirtyKeys.length > 0
  const anyDirty = hasChanges || auxDialogDirty || speechDialogDirty || defaultsDialogDirty

  useEffect(() => {
    onDirty?.(anyDirty)
  }, [anyDirty, onDirty])

  useEffect(() => () => onDirty?.(false), [onDirty])

  const anyDirtyRef = useRef(anyDirty)
  anyDirtyRef.current = anyDirty
  useEffect(() => registerDraftCheck(() => anyDirtyRef.current, { alwaysConfirm: true }), [])

  useEffect(() => {
    if (!hasChanges) {
      setDirtyListOpen(false)
      setDiscardAsk(false)
    }
  }, [hasChanges])

  const byKey = useMemo(() => new Map((data?.settings ?? []).map((x) => [x.key, x])), [data])
  const pendingSummaries = useMemo(
    () =>
      pending.dirtyKeys
        .map((k) => {
          const item = byKey.get(k)
          return item ? describePendingSettingChange(item, draft[k], pendingResets.has(k)) : null
        })
        .filter((x): x is NonNullable<typeof x> => x !== null),
    [pending.dirtyKeys, byKey, draft, pendingResets],
  )
  const auxUrlItem = byKey.get('aux_llm_base_url')
  const auxModelItem = byKey.get('aux_llm_model')
  const auxKeyItem = byKey.get('aux_llm_api_key')
  const speechUrlItem = byKey.get('speech_base_url')
  const speechModelItem = byKey.get('speech_model')
  const speechKeyItem = byKey.get('speech_api_key')
  const auxThoughtDefaultItems = useMemo(
    () => (data?.settings ?? []).filter((x) => isAuxThoughtDefaultKey(x.key)),
    [data],
  )

  const speechProviderName = useMemo(() => {
    const baseUrl = String(speechUrlItem?.value ?? '').trim()
    const model = String(speechModelItem?.value ?? '').trim()
    if (!baseUrl || !model) return undefined
    const desc = describeLlmConnection({
      baseUrl,
      model,
      scope: 'admin',
      lang: getLang(),
      customLabel: t('llm.conn.custom'),
      presets: SPEECH_PROVIDER_PRESETS,
    })
    return desc.configured && desc.providerName ? desc.providerName : undefined
  }, [speechUrlItem?.value, speechModelItem?.value])

  const setDraftValue = (key: string, val: SettingDraftValue) => {
    setDraft((prev) => ({ ...prev, [key]: val }))
    setPendingResets((prev) => {
      if (!prev.has(key)) return prev
      const next = new Set(prev)
      next.delete(key)
      return next
    })
    setFieldErrors((prev) => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }

  const handleQueueReset = (item: AdminSettingItem) => {
    if (!data || saving || item.locked || item.source !== 'db') return
    setDraft((prev) => ({ ...prev, [item.key]: draftValueFromDefault(item) }))
    setPendingResets((prev) => {
      const next = new Set(prev)
      next.add(item.key)
      return next
    })
    setCustomExpanded((prev) => syncCustomExpandedOnDefault(prev, item))
    setFieldErrors((prev) => clearFieldError(prev, item.key))
  }

  const handleDiscard = () => {
    if (!data || saving) return
    const nextDraft = draftFromSettings(data.settings)
    setDraft(nextDraft)
    setPendingResets(new Set())
    setDirtyListOpen(false)
    setDiscardAsk(false)
    setCustomExpanded(initialCustomExpandedFromSettings(data.settings, nextDraft))
    setFieldErrors({})
  }

  const handleSave = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!data || !sub || saving) return
    const check = collectGroupSettingsChanges(data.settings, sub, draft, pendingResets)
    if (Object.keys(check.errors).length > 0) {
      setFieldErrors(check.errors)
      toast(t('admin.sysSettings.fixErrors'), true)
      return
    }
    const putKeys = Object.keys(check.values)
    if (putKeys.length === 0 && check.resetKeys.length === 0) {
      return
    }
    setSaving(true)
    setFieldErrors({})
    let latestRes: AdminSystemSettingsResponse | null = null
    const completedResets = new Set<string>()
    try {
      if (putKeys.length > 0) {
        latestRes = await api<AdminSystemSettingsResponse>('PUT', '/api/admin/settings', {
          values: check.values,
        })
      }
      for (const k of check.resetKeys) {
        latestRes = await api<AdminSystemSettingsResponse>('DELETE', '/api/admin/settings/' + encodeURIComponent(k))
        completedResets.add(k)
      }
      if (latestRes) {
        dataRef.current = latestRes
        applyResponse(latestRes)
        settingsCtlRef.current?.markLoaded()
        syncBootFromSettings(latestRes.settings)
      }
      const touchedKeys = [...putKeys, ...check.resetKeys]
      if (touchedKeys.some((k) => k.startsWith('aux_llm_'))) {
        markTranslateConfigStale({ broadcast: true })
      }
      if (touchedKeys.some((k) => k.startsWith('speech_'))) {
        void refreshSpeechConfig({ broadcast: true })
      }
      broadcastSysconfSaved(touchedKeys)
      toast(putKeys.length === 0 && check.resetKeys.length > 0 ? t('admin.sysSettings.resetDone') : t('settings.saved'))
    } catch (err) {
      if (latestRes) {
        const appliedKeys = [...putKeys, ...completedResets]
        setData(latestRes)
        setDraft((prev) => mergeKeysIntoDraft(prev, latestRes!.settings, appliedKeys))
        setPendingResets((prev) => {
          const next = new Set(prev)
          for (const k of completedResets) next.delete(k)
          return next
        })
        syncBootFromSettings(latestRes.settings)
        broadcastSysconfSaved(appliedKeys)
      }
      if (err instanceof ApiError && typeof err.extra?.field === 'string') {
        setFieldErrors({ [err.extra.field]: errorText(err) })
      }
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  // Save ONLY the 3 auxiliary model connection keys atomically without touching or
  // losing unsaved edits on any other settings on the page.
  const handleAuxConnSave = async (val: LlmConnectionValue) => {
    if (!data) return
    const { values, errors } = buildAuxConnSavePayload(data.settings, val)
    const firstErr = Object.values(errors)[0]
    if (firstErr) {
      throw new Error(firstErr)
    }
    if (Object.keys(values).length === 0) {
      return
    }
    const updated = await api<AdminSystemSettingsResponse>('PUT', '/api/admin/settings', { values })
    dataRef.current = updated
    setData(updated)
    settingsCtlRef.current?.markLoaded()
    setDraft((prev) => mergeKeysIntoDraft(prev, updated.settings, AUX_CONN_KEYS))
    setFieldErrors((prev) => {
      let next = prev
      for (const k of AUX_CONN_KEYS) next = clearFieldError(next, k)
      return next
    })
    markTranslateConfigStale({ broadcast: true })
    broadcastSysconfSaved(AUX_CONN_KEYS)
    toast(t('settings.saved'))
  }

  // Save ONLY the 3 new-user thinking default keys atomically without touching
  // unsaved edits on any other settings on the page.
  const handleAuxDefaultsSave = async (
    val: { enabled: boolean; mode: string; lang: string },
    resetKeys: string[],
  ) => {
    if (!data) return
    const resetSet = new Set(resetKeys)
    const { values, errors, resetKeys: validResets } = buildAuxThoughtDefaultsSavePayload(data.settings, val, resetSet)
    const firstErr = Object.values(errors)[0]
    if (firstErr) {
      throw new Error(firstErr)
    }
    const putKeys = Object.keys(values)
    if (putKeys.length === 0 && validResets.length === 0) {
      return
    }
    let updated: AdminSystemSettingsResponse | null = null
    if (putKeys.length > 0) {
      updated = await api<AdminSystemSettingsResponse>('PUT', '/api/admin/settings', { values })
    }
    for (const k of validResets) {
      updated = await api<AdminSystemSettingsResponse>('DELETE', '/api/admin/settings/' + encodeURIComponent(k))
    }
    if (updated) {
      dataRef.current = updated
      setData(updated)
      settingsCtlRef.current?.markLoaded()
      setDraft((prev) => mergeKeysIntoDraft(prev, updated!.settings, AUX_THOUGHT_DEFAULT_KEYS))
      setFieldErrors((prev) => {
        let next = prev
        for (const k of AUX_THOUGHT_DEFAULT_KEYS) next = clearFieldError(next, k)
        return next
      })
    }
    markTranslateConfigStale({ broadcast: true })
    broadcastSysconfSaved(AUX_THOUGHT_DEFAULT_KEYS)
    toast(putKeys.length === 0 && validResets.length > 0 ? t('admin.sysSettings.resetDone') : t('settings.saved'))
  }

  const handleAuxConnTest = async (val: LlmConnectionValue) => {
    if (!data) throw new Error(t('llm.conn.needUrlAndModel'))
    const { canTest, payload } = buildAuxConnTestPayload(data.settings, draft, val)
    if (!canTest) throw new Error(t('llm.conn.needUrlAndModel'))
    return api<AdminAuxLLMTestResult>('POST', '/api/admin/settings/aux-llm/test', payload)
  }

  const handleAuxFetchModels = async (val: {
    baseUrl: string
    apiKey: string
    clearKey?: boolean
    signal?: AbortSignal
  }): Promise<string[]> => {
    const payload: { base_url?: string; api_key?: string; clear_key?: boolean } = {}
    if (!auxUrlItem?.locked && val.baseUrl) payload.base_url = val.baseUrl
    if (!auxKeyItem?.locked && val.apiKey) payload.api_key = val.apiKey
    else if (!auxKeyItem?.locked && val.clearKey) payload.clear_key = true
    const res = await api<{ models: { id: string }[] }>(
      'POST',
      '/api/admin/settings/aux-llm/models',
      payload,
      { signal: val.signal },
    )
    return (res.models ?? []).map((m) => m.id)
  }

  const handleSpeechConnSave = async (val: LlmConnectionValue) => {
    if (!data) return
    const { values, errors } = buildSpeechConnSavePayload(data.settings, val)
    const firstErr = Object.values(errors)[0]
    if (firstErr) {
      throw new Error(firstErr)
    }
    if (Object.keys(values).length === 0) {
      return
    }
    const updated = await api<AdminSystemSettingsResponse>('PUT', '/api/admin/settings', { values })
    dataRef.current = updated
    setData(updated)
    settingsCtlRef.current?.markLoaded()
    setDraft((prev) => mergeKeysIntoDraft(prev, updated.settings, SPEECH_CONN_KEYS))
    setFieldErrors((prev) => {
      let next = prev
      for (const k of SPEECH_CONN_KEYS) next = clearFieldError(next, k)
      return next
    })
    void refreshSpeechConfig({ broadcast: true })
    broadcastSysconfSaved(SPEECH_CONN_KEYS)
    toast(t('settings.saved'))
  }

  const handleSpeechConnTest = async (val: LlmConnectionValue) => {
    if (!data) throw new Error(t('llm.conn.needUrlAndModel'))
    const { canTest, payload } = buildSpeechConnTestPayload(data.settings, val)
    if (!canTest) throw new Error(t('llm.conn.needUrlAndModel'))
    return api<AdminAuxLLMTestResult>('POST', '/api/admin/settings/speech/test', payload)
  }

  const handleSpeechFetchModels = async (val: {
    baseUrl: string
    apiKey: string
    clearKey?: boolean
    signal?: AbortSignal
  }): Promise<string[]> => {
    const payload: { base_url?: string; api_key?: string; clear_key?: boolean } = {}
    if (!speechUrlItem?.locked && val.baseUrl) payload.base_url = val.baseUrl
    if (!speechKeyItem?.locked && val.apiKey) payload.api_key = val.apiKey
    else if (!speechKeyItem?.locked && val.clearKey) payload.clear_key = true
    const res = await api<{ models: { id: string }[] }>(
      'POST',
      '/api/admin/settings/speech/models',
      payload,
      { signal: val.signal },
    )
    return (res.models ?? []).map((m) => m.id)
  }

  const scopeBanner = (
    <div className="admin-sys-scope-banner" role="note">
      {t('admin.sysSettings.scopeBanner')}
    </div>
  )

  if (data === null && failed) {
    return (
      <div className="admin-sys-content">
        {scopeBanner}
        <LoadError onRetry={load} />
      </div>
    )
  }

  if (data === null) {
    return (
      <div className="admin-sys-content">
        {scopeBanner}
        <p className="loading">{t('common.loading')}</p>
      </div>
    )
  }

  // System Settings Home: scope notice, compact system status, and 6 group summary rows.
  if (!sub) {
    return (
      <div className="admin-sys-content">
        {scopeBanner}
        {failed && <LoadError onRetry={load} />}
        <section className="section">
          <div className="settings-group">
            {groups.map((g) => (
              <SettingNavRow
                key={g.group}
                label={settingGroupTitle(g.group)}
                icon={renderGroupIcon(g.group)}
                summary={formatSystemGroupSummary({
                  group: g.group as SettingGroupKey,
                  items: data.settings,
                  securityPolicy,
                  speechProvider: speechProviderName,
                })}
                onClick={() => onOpenSub(g.group as SystemSettingsSubId)}
              />
            ))}
          </div>
        </section>
        <SystemStatusPanel status={data.status} desk={false} />
      </div>
    )
  }

  const activeGroup = groups.find((g) => g.group === sub)
  const visibleItems = activeGroup
    ? activeGroup.group === 'aux_llm'
      ? activeGroup.items.filter((x) => !isAuxConnectionKey(x.key) && !isAuxThoughtDefaultKey(x.key))
      : activeGroup.group === 'speech'
        ? activeGroup.items.filter((x) => !isSpeechConnectionKey(x.key))
        : activeGroup.items
    : []

  return (
    <div className="admin-sys-content">
      {scopeBanner}
      {failed && <LoadError onRetry={load} />}
      <form id="admin-sys-settings-form" className="admin-sys-form" onSubmit={(e) => void handleSave(e)} noValidate>
        <p className="admin-sys-note">{t('admin.sysSettings.hotReloadNote')}</p>
        {activeGroup && (
          <section
            id={`sys-section-${activeGroup.group}`}
            className="section admin-sys-group"
            aria-labelledby={`sys-group-${activeGroup.group}`}
          >
            <div className="admin-section-head">
              {renderGroupIcon(activeGroup.group)}
              <h2 id={`sys-group-${activeGroup.group}`}>{settingGroupTitle(activeGroup.group)}</h2>
            </div>
            <div className="admin-sys-list">
              {activeGroup.group === 'aux_llm' && (
                <AuxConnectionSummaryRow
                  urlItem={auxUrlItem}
                  modelItem={auxModelItem}
                  keyItem={auxKeyItem}
                  busy={saving}
                  onOpen={() => setAuxDialogOpen(true)}
                />
              )}
              {activeGroup.group === 'speech' && (
                <SpeechConnectionSummaryRow
                  urlItem={speechUrlItem}
                  modelItem={speechModelItem}
                  keyItem={speechKeyItem}
                  busy={saving}
                  onOpen={() => setSpeechDialogOpen(true)}
                />
              )}
              {visibleItems.map((item) => (
                <SettingRow
                  key={item.key}
                  item={item}
                  draftVal={draft[item.key]}
                  error={fieldErrors[item.key]}
                  busy={saving}
                  dirty={dirtySet.has(item.key)}
                  resetPending={pendingResets.has(item.key)}
                  customExpanded={Boolean(customExpanded[item.key])}
                  onCustomExpand={(open) => setCustomExpanded((prev) => ({ ...prev, [item.key]: open }))}
                  onChange={(val) => setDraftValue(item.key, val)}
                  onReset={() => handleQueueReset(item)}
                />
              ))}
              {activeGroup.group === 'aux_llm' && (
                <AuxThoughtDefaultsRow
                  items={auxThoughtDefaultItems}
                  busy={saving}
                  onOpen={() => setDefaultsDialogOpen(true)}
                />
              )}
              {activeGroup.group === 'security' && (
                <SecurityPolicyRows
                  onDialog={handleSecurityDialog}
                  onOpenAccount={onOpenAccount}
                  policy={securityPolicy}
                  failed={securityPolicyFailed}
                  onRetry={retrySecurityPolicy}
                  onPolicyChange={handleSecurityPolicyChange}
                />
              )}
            </div>
          </section>
        )}

        {hasChanges && (
          <div className="admin-sys-savebar" role="region" aria-label={pending.dirtyKeys.length === 1 ? t('admin.sysSettings.unsavedCountOne') : t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}>
            {dirtyListOpen && pendingSummaries.length > 0 && (
              <ul id="admin-sys-dirty-list" className="admin-sys-savebar-list">
                {pendingSummaries.map((chg) => (
                  <li key={chg.key}>
                    <button
                      type="button"
                      className="admin-sys-savebar-item"
                      onClick={() => {
                        const el = document.querySelector<HTMLElement>(`[data-setting-item="${chg.key}"]`)
                        const reduced = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
                        el?.scrollIntoView({ behavior: reduced ? 'auto' : 'smooth', block: 'center' })
                      }}
                    >
                      <span className="admin-sys-savebar-item-name">{chg.label}</span>
                      <span className="admin-sys-savebar-item-val">{chg.summary}</span>
                    </button>
                  </li>
                ))}
              </ul>
            )}
            <div className="admin-sys-savebar-row">
              <button
                type="button"
                className="admin-sys-dirty admin-sys-dirty-toggle"
                aria-expanded={dirtyListOpen}
                aria-controls="admin-sys-dirty-list"
                aria-label={t('admin.sysSettings.toggleChangesList')}
                onClick={() => setDirtyListOpen((v) => !v)}
              >
                <span role="status">{pending.dirtyKeys.length === 1 ? t('admin.sysSettings.unsavedCountOne') : t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}</span>
                {dirtyListOpen ? <ChevronDown size={15} aria-hidden="true" /> : <ChevronUp size={15} aria-hidden="true" />}
              </button>
              <div className="spacer" />
              <div className="admin-sys-savebar-acts">
                <button
                  type="button"
                  className="btn"
                  disabled={saving}
                  onClick={() => setDiscardAsk(true)}
                >
                  {t('admin.sysSettings.discard')}
                </button>
                <button
                  type="submit"
                  className="btn btn-primary"
                  disabled={saving}
                >
                  <Save size={15} aria-hidden="true" />
                  <span>{saving ? t('common.saving') : t('common.save')}</span>
                </button>
              </div>
            </div>
          </div>
        )}
      </form>

      {discardAsk && (
        <Confirm
          title={
            pending.dirtyKeys.length === 1
              ? t('admin.sysSettings.discardConfirmTitleOne')
              : t('admin.sysSettings.discardConfirmTitle', { n: pending.dirtyKeys.length })
          }
          body={
            pending.dirtyKeys.length === 1
              ? t('admin.sysSettings.discardConfirmBodyOne')
              : t('admin.sysSettings.discardConfirmBody', { n: pending.dirtyKeys.length })
          }
          confirm={t('admin.sysSettings.discardConfirmBtn')}
          danger
          onClose={() => setDiscardAsk(false)}
          onConfirm={handleDiscard}
        />
      )}

      {auxDialogOpen && (
        <LlmConnectionDialog
          scope="admin"
          title={t('admin.sysSettings.auxConn.dialogTitle')}
          subtitle={t('admin.sysSettings.auxConn.dialogSub')}
          initialBaseUrl={String(auxUrlItem?.value ?? '')}
          initialModel={String(auxModelItem?.value ?? '')}
          hasSavedKey={Boolean(auxKeyItem?.value)}
          savedKeyHint={auxKeyItem?.secret_hint}
          locks={{
            baseUrl: auxUrlItem?.locked ? settingLockText(auxUrlItem) : undefined,
            model: auxModelItem?.locked ? settingLockText(auxModelItem) : undefined,
            apiKey: auxKeyItem?.locked ? settingLockText(auxKeyItem) : undefined,
          }}
          allowEmptyClear={!auxUrlItem?.locked && !auxModelItem?.locked}
          canClearKey={Boolean(auxKeyItem?.value && !auxKeyItem.locked)}
          saveLabel={t('admin.sysSettings.saveImmediate')}
          immediateNote={t('admin.sysSettings.dialogImmediateNote')}
          onSave={handleAuxConnSave}
          onTest={handleAuxConnTest}
          onFetchModels={handleAuxFetchModels}
          onDirty={setAuxDialogDirty}
          onClose={() => setAuxDialogOpen(false)}
        />
      )}

      {speechDialogOpen && (
        <LlmConnectionDialog
          scope="admin"
          presets={SPEECH_PROVIDER_PRESETS}
          icon={<Mic size={18} />}
          modelHint={t('admin.sysSettings.speechConn.modelHint')}
          title={t('admin.sysSettings.speechConn.dialogTitle')}
          subtitle={t('admin.sysSettings.speechConn.dialogSub')}
          initialBaseUrl={String(speechUrlItem?.value ?? '')}
          initialModel={String(speechModelItem?.value ?? '')}
          hasSavedKey={Boolean(speechKeyItem?.value)}
          savedKeyHint={speechKeyItem?.secret_hint}
          locks={{
            baseUrl: speechUrlItem?.locked ? settingLockText(speechUrlItem) : undefined,
            model: speechModelItem?.locked ? settingLockText(speechModelItem) : undefined,
            apiKey: speechKeyItem?.locked ? settingLockText(speechKeyItem) : undefined,
          }}
          allowEmptyClear={!speechUrlItem?.locked && !speechModelItem?.locked}
          canClearKey={Boolean(speechKeyItem?.value && !speechKeyItem.locked)}
          saveLabel={t('admin.sysSettings.saveImmediate')}
          immediateNote={t('admin.sysSettings.dialogImmediateNote')}
          onSave={handleSpeechConnSave}
          onTest={handleSpeechConnTest}
          onFetchModels={handleSpeechFetchModels}
          onDirty={setSpeechDialogDirty}
          onClose={() => setSpeechDialogOpen(false)}
        />
      )}

      {defaultsDialogOpen && (
        <AuxThoughtDefaultsDialog
          items={auxThoughtDefaultItems}
          onSave={handleAuxDefaultsSave}
          onDirty={setDefaultsDialogDirty}
          onClose={() => setDefaultsDialogOpen(false)}
        />
      )}

      {sub === 'security' && securityDialog}
    </div>
  )
}

export function AdminSystemSettingsPage() {
  const desk = useDeskPages()
  const [sub, setSub] = useState<SystemSettingsSubId | null>(null)
  const content = <AdminSystemSettingsContent sub={sub} onOpenSub={setSub} />

  if (desk) {
    return (
      <main className="page page-desk admin-sys-page">
        <div className="desk-bar admin-sys-bar">
          <div className="admin-sys-bar-inner">
            <h1>{t('admin.sysSettings.title')}</h1>
          </div>
        </div>
        <div className="desk-scroll">
          <div className="admin-sys-content is-desk">{content}</div>
        </div>
      </main>
    )
  }

  return (
    <main className="page admin-sys-page">
      <div className="page-head">
        <PhoneBack />
        <h1>{t('admin.sysSettings.title')}</h1>
      </div>
      {content}
    </main>
  )
}
