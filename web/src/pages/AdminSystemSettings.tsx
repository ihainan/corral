import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import {
  Activity,
  ChevronRight,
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
  errorText,
  type AdminAuxLLMTestResult,
  type AdminSettingItem,
  type AdminSystemSettingsResponse,
  type AdminSystemStatus,
} from '../api'
import { getLang, t } from '../i18n'
import { PhoneBack, useSession } from '../app'
import { Dialog, LoadError, useToast } from '../components/ui'
import { Seg, Setting, Switch } from '../components/SettingsControls'
import { LlmConnectionDialog, type LlmConnectionValue } from '../components/LlmConnectionDialog'
import { LlmProviderIcon } from '../components/LlmProviderIcon'
import { SPEECH_PROVIDER_PRESETS, describeLlmConnection } from '../lib/llmProviders'
import { markTranslateConfigStale } from '../terminal/thoughtTranslate'
import { refreshSpeechConfig } from '../speech/api'
import { useDeskPages } from '../workbench'
import { SecurityPolicyRows } from './AdminPhase2'
import {
  AUX_CONN_KEYS,
  AUX_THOUGHT_DEFAULT_KEYS,
  DISK_POLL_INTERVAL_MS,
  SPEECH_CONN_KEYS,
  applyResetToAuxDefaultsDraft,
  buildAuxConnSavePayload,
  buildAuxConnTestPayload,
  buildAuxThoughtDefaultsSavePayload,
  buildSpeechConnSavePayload,
  buildSpeechConnTestPayload,
  canResetSetting,
  clearFieldError,
  collectPageSettingsChanges,
  draftFromSettings,
  draftValueForPreset,
  enumOptionLabel,
  formatAuxThoughtDefaultsSummary,
  formatBytes,
  formatPresetChipLabel,
  formatSettingValue,
  formatUptime,
  getSettingPresets,
  groupSettings,
  initialCustomExpandedFromSettings,
  isAuxConnectionKey,
  isAuxThoughtDefaultKey,
  isSpeechConnectionKey,
  isDifferentFromDefault,
  isSettingControlDisabled,
  mergeKeysIntoDraft,
  mergeResetIntoDraft,
  mergeStatusOnly,
  presetChipStates,
  settingDesc,
  settingGroupTitle,
  settingInfoDetails,
  settingLabel,
  settingLockText,
  settingSourceLabel,
  shouldPollDiskStatus,
  syncCustomExpandedOnReset,
  type AuxThoughtDefaultsDraft,
  type DurationDraft,
  type DurationUnit,
  type SettingDraftMap,
  type SettingDraftValue,
} from './adminSettingsLogic'
import { whenText } from './pageText'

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
  const versionText = status.commit ? `${status.version} (${status.commit})` : status.version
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
        <div className="admin-sys-stat">
          <dt>{t('admin.sysSettings.status.version')}</dt>
          <dd className="mono">{versionText}</dd>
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
    </section>
  )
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

  const sources = [urlItem?.source, modelItem?.source, keyItem?.source].filter(Boolean)
  const effectiveSource: AdminSettingItem['source'] = sources.includes('env')
    ? 'env'
    : sources.includes('db')
      ? 'db'
      : 'default'

  const allLocked = Boolean(urlItem?.locked && modelItem?.locked && keyItem?.locked)
  const keyText = keySet
    ? keyHint
      ? t('llm.conn.keyStatusSetHint', { hint: keyHint })
      : t('llm.conn.keyStatusSet')
    : t('llm.conn.keyStatusUnset')

  return (
    <div className={'admin-sys-item admin-sys-aux-summary' + (allLocked ? ' is-locked' : '')}>
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <span className="admin-sys-label">{t('admin.sysSettings.auxConn.label')}</span>
          {effectiveSource !== 'default' && (
            <span className={'admin-sys-badge is-' + effectiveSource}>{settingSourceLabel(effectiveSource)}</span>
          )}
        </div>
        {summary.configured ? (
          <div className="admin-sys-aux-detail">
            <span className="admin-sys-aux-provider">
              <LlmProviderIcon provider={summary.providerId} size={16} />
              <span>{summary.providerName}</span>
            </span>
            <span className="admin-sys-aux-sep" aria-hidden="true">·</span>
            <span className="admin-sys-aux-model mono">{summary.model}</span>
            {summary.host && (
              <>
                <span className="admin-sys-aux-sep" aria-hidden="true">·</span>
                <span className="admin-sys-aux-host mono">{summary.host}</span>
              </>
            )}
            <span className="admin-sys-aux-sep" aria-hidden="true">·</span>
            <span className="admin-sys-aux-key">{keyText}</span>
          </div>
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

  const sources = [urlItem?.source, modelItem?.source, keyItem?.source].filter(Boolean)
  const effectiveSource: AdminSettingItem['source'] = sources.includes('env')
    ? 'env'
    : sources.includes('db')
      ? 'db'
      : 'default'

  const allLocked = Boolean(urlItem?.locked && modelItem?.locked && keyItem?.locked)
  const keyText = keySet
    ? keyHint
      ? t('llm.conn.keyStatusSetHint', { hint: keyHint })
      : t('llm.conn.keyStatusSet')
    : t('llm.conn.keyStatusUnset')

  return (
    <div className={'admin-sys-item admin-sys-aux-summary' + (allLocked ? ' is-locked' : '')}>
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <span className="admin-sys-label">{t('admin.sysSettings.speechConn.label')}</span>
          {effectiveSource !== 'default' && (
            <span className={'admin-sys-badge is-' + effectiveSource}>{settingSourceLabel(effectiveSource)}</span>
          )}
        </div>
        {summary.configured ? (
          <div className="admin-sys-aux-detail">
            <span className="admin-sys-aux-provider">
              <LlmProviderIcon provider={summary.providerId} size={16} />
              <span>{summary.providerName}</span>
            </span>
            <span className="admin-sys-aux-sep" aria-hidden="true">·</span>
            <span className="admin-sys-aux-model mono">{summary.model}</span>
            {summary.host && (
              <>
                <span className="admin-sys-aux-sep" aria-hidden="true">·</span>
                <span className="admin-sys-aux-host mono">{summary.host}</span>
              </>
            )}
            <span className="admin-sys-aux-sep" aria-hidden="true">·</span>
            <span className="admin-sys-aux-key">{keyText}</span>
          </div>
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
  const sources = items.map((x) => x.source)
  const effectiveSource: AdminSettingItem['source'] = sources.includes('env')
    ? 'env'
    : sources.includes('db')
      ? 'db'
      : 'default'
  const summaryText = formatAuxThoughtDefaultsSummary(items)

  return (
    <button
      type="button"
      className="admin-sys-item admin-sys-nav-row"
      disabled={busy}
      onClick={onOpen}
    >
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <span className="admin-sys-label">{t('admin.sysSettings.auxDefaults.label')}</span>
          {effectiveSource !== 'default' && (
            <span className={'admin-sys-badge is-' + effectiveSource}>{settingSourceLabel(effectiveSource)}</span>
          )}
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
  resettingKey,
  onSave,
  onReset,
  onClose,
}: {
  items: AdminSettingItem[]
  resettingKey: string | null
  onSave: (val: AuxThoughtDefaultsDraft) => Promise<void>
  onReset: (key: string) => Promise<AdminSettingItem | null>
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
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const modeId = useId()
  const langId = useId()

  const pending = useMemo(
    () => buildAuxThoughtDefaultsSavePayload(items, formVal),
    [items, formVal],
  )
  const dirty = Object.keys(pending.values).length > 0
  const busy = saving || !!resettingKey

  const handleResetItem = async (key: string) => {
    const updatedItem = await onReset(key)
    if (!updatedItem) return
    setFormVal((prev) => applyResetToAuxDefaultsDraft(prev, updatedItem))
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
      await onSave(formVal)
      onClose()
    } catch (err) {
      setError(errorText(err))
      setSaving(false)
    }
  }

  const renderItemMeta = (item: AdminSettingItem | undefined) => {
    if (!item) return { badge: undefined, info: undefined, footer: undefined, resetBtn: undefined }
    const badge =
      item.source !== 'default' ? (
        <span className={'admin-sys-badge is-' + item.source}>{settingSourceLabel(item.source)}</span>
      ) : undefined
    const infoLines = settingInfoDetails(item)
    const info = infoLines.length > 0 ? infoLines.join(' · ') : undefined
    const lockText = settingLockText(item)
    const showDef = isDifferentFromDefault(item)
    const footer =
      showDef || (item.locked && lockText) ? (
        <>
          {showDef && (
            <span className="admin-sys-default-note">
              {t('admin.sysSettings.defaultShort', { value: formatSettingValue(item, item.default_value) })}
            </span>
          )}
          {item.locked && lockText && (
            <span className="admin-sys-lock" role="note">
              <Lock size={12} aria-hidden="true" />
              <span>{lockText}</span>
            </span>
          )}
        </>
      ) : undefined
    const resetBtn = canResetSetting(item, busy) ? (
      <button
        type="button"
        className="link-btn admin-sys-reset admin-sys-reset-link"
        disabled={busy}
        onClick={() => void handleResetItem(item.key)}
      >
        <RotateCcw size={12} aria-hidden="true" />
        <span>{t('admin.sysSettings.resetDefault')}</span>
      </button>
    ) : undefined
    return { badge, info, footer, resetBtn }
  }

  const enMeta = renderItemMeta(enItem)
  const modeMeta = renderItemMeta(modeItem)
  const langMeta = renderItemMeta(langItem)

  return (
    <Dialog
      title={t('admin.sysSettings.auxDefaults.dialogTitle')}
      sub={t('admin.sysSettings.auxDefaults.dialogSub')}
      onClose={() => !busy && onClose()}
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
              label={settingLabel(enItem.key)}
              hint={settingDesc(enItem.key)}
              badge={enMeta.badge}
              info={enMeta.info}
              titleAction={enMeta.resetBtn}
              footer={enMeta.footer}
              checked={formVal.enabled}
              disabled={isSettingControlDisabled(enItem, busy)}
              onChange={(v) => setFormVal((prev) => ({ ...prev, enabled: v }))}
            />
          )}
          {modeItem && (
            <Setting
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
                    setFormVal((prev) => ({ ...prev, mode: v }))
                  }
                }}
              />
            </Setting>
          )}
          {langItem && (
            <Setting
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
                onChange={(e) => setFormVal((prev) => ({ ...prev, lang: e.target.value }))}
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
        {error && <p className="err" role="alert">{error}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy || !dirty}>
            {saving ? t('common.saving') : t('common.save')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

function SettingRow({
  item,
  draftVal,
  error,
  busy,
  resetting,
  customExpanded,
  onCustomExpand,
  onChange,
  onReset,
}: {
  item: AdminSettingItem
  draftVal: SettingDraftValue
  error?: string
  busy: boolean
  resetting: boolean
  customExpanded: boolean
  onCustomExpand: (open: boolean) => void
  onChange: (val: SettingDraftValue) => void
  onReset: () => void
}) {
  const disabled = isSettingControlDisabled(item, busy || resetting)
  const resettable = canResetSetting(item, busy || resetting)
  const lockText = settingLockText(item)
  const infoLines = settingInfoDetails(item)
  const infoContent = infoLines.length > 0 ? infoLines.join(' · ') : undefined
  const showDefault = isDifferentFromDefault(item)
  const inputId = `sys-setting-${item.key}`
  const unitId = `sys-setting-${item.key}-unit`
  const errId = `sys-setting-${item.key}-err`
  const customInputRef = useRef<HTMLInputElement>(null)

  const badge =
    item.source !== 'default' ? (
      <span className={'admin-sys-badge is-' + item.source}>{settingSourceLabel(item.source)}</span>
    ) : undefined

  const footer =
    showDefault || (item.locked && lockText) || error ? (
      <>
        {showDefault && (
          <span className="admin-sys-default-note">
            {t('admin.sysSettings.defaultShort', { value: formatSettingValue(item, item.default_value) })}
          </span>
        )}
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
      disabled={busy || resetting}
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
        className={'admin-sys-switch' + (item.locked ? ' is-locked' : '') + (error ? ' has-error' : '')}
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
      stack={Boolean(presets)}
      className={'admin-sys-row' + (item.locked ? ' is-locked' : '') + (error ? ' has-error' : '')}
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

export function AdminSystemSettingsPage() {
  const { patchBoot } = useSession()
  const toast = useToast()
  const desk = useDeskPages()
  const [data, setData] = useState<AdminSystemSettingsResponse | null>(null)
  const [draft, setDraft] = useState<SettingDraftMap>({})
  const [customExpanded, setCustomExpanded] = useState<Record<string, boolean>>({})
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [failed, setFailed] = useState(false)
  const [saving, setSaving] = useState(false)
  const [resettingKey, setResettingKey] = useState<string | null>(null)
  const [auxDialogOpen, setAuxDialogOpen] = useState(false)
  const [speechDialogOpen, setSpeechDialogOpen] = useState(false)
  const [defaultsDialogOpen, setDefaultsDialogOpen] = useState(false)
  const [securityDialog, setSecurityDialog] = useState<ReactNode>(null)
  const scrolledHashRef = useRef(false)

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
    setCustomExpanded(initialCustomExpandedFromSettings(res.settings, nextDraft))
    setFieldErrors({})
    setFailed(false)
  }, [])

  const load = useCallback(() => {
    setFailed(false)
    api<AdminSystemSettingsResponse>('GET', '/api/admin/settings')
      .then((res) => applyResponse(res))
      .catch(() => setFailed(true))
  }, [applyResponse])

  useEffect(() => {
    load()
  }, [load])

  // Support deep links like /admin/settings#security or /admin/settings#features.
  useEffect(() => {
    if (!data || scrolledHashRef.current) return
    const hash = window.location.hash.replace(/^#/, '')
    if (!hash) return
    scrolledHashRef.current = true
    const target =
      document.getElementById(`sys-group-${hash}`) ??
      document.getElementById(hash)
    if (target) {
      requestAnimationFrame(() => target.scrollIntoView({ behavior: 'smooth', block: 'start' }))
    }
  }, [data])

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
        .catch(() => {
          if (!cancelled) {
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
    () => (data ? collectPageSettingsChanges(data.settings, draft) : { values: {}, errors: {}, dirtyKeys: [] }),
    [data, draft],
  )
  const hasChanges = pending.dirtyKeys.length > 0

  const byKey = useMemo(() => new Map((data?.settings ?? []).map((x) => [x.key, x])), [data])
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

  const setDraftValue = (key: string, val: SettingDraftValue) => {
    setDraft((prev) => ({ ...prev, [key]: val }))
    setFieldErrors((prev) => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }

  const handleDiscard = () => {
    if (!data || saving || resettingKey) return
    const nextDraft = draftFromSettings(data.settings)
    setDraft(nextDraft)
    setCustomExpanded(initialCustomExpandedFromSettings(data.settings, nextDraft))
    setFieldErrors({})
  }

  const handleSave = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!data || saving || resettingKey) return
    const check = collectPageSettingsChanges(data.settings, draft)
    if (Object.keys(check.errors).length > 0) {
      setFieldErrors(check.errors)
      toast(t('admin.sysSettings.fixErrors'), true)
      return
    }
    if (Object.keys(check.values).length === 0) {
      return
    }
    setSaving(true)
    setFieldErrors({})
    try {
      const updated = await api<AdminSystemSettingsResponse>('PUT', '/api/admin/settings', {
        values: check.values,
      })
      applyResponse(updated)
      syncBootFromSettings(updated.settings)
      if (Object.keys(check.values).some((k) => k.startsWith('aux_llm_'))) {
        markTranslateConfigStale({ broadcast: true })
      }
      if (Object.keys(check.values).some((k) => k.startsWith('speech_'))) {
        void refreshSpeechConfig({ broadcast: true })
      }
      toast(t('settings.saved'))
    } catch (err) {
      if (err instanceof ApiError && typeof err.extra?.field === 'string') {
        setFieldErrors({ [err.extra.field]: errorText(err) })
      }
      toast(errorText(err), true)
    } finally {
      setSaving(false)
    }
  }

  const handleReset = async (key: string): Promise<AdminSettingItem | null> => {
    if (!data || saving || resettingKey) return null
    setResettingKey(key)
    try {
      const updated = await api<AdminSystemSettingsResponse>('DELETE', '/api/admin/settings/' + encodeURIComponent(key))
      setData(updated)
      setDraft((prev) => mergeResetIntoDraft(prev, updated.settings, key))
      setCustomExpanded((prev) => syncCustomExpandedOnReset(prev, updated.settings, key))
      setFieldErrors((prev) => clearFieldError(prev, key))
      setFailed(false)
      syncBootFromSettings(updated.settings)
      if (key.startsWith('aux_llm_')) {
        markTranslateConfigStale({ broadcast: true })
      }
      if (key.startsWith('speech_')) {
        void refreshSpeechConfig({ broadcast: true })
      }
      toast(t('admin.sysSettings.resetDone'))
      return updated.settings.find((x) => x.key === key) ?? null
    } catch (err) {
      toast(errorText(err), true)
      return null
    } finally {
      setResettingKey(null)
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
    setData(updated)
    setDraft((prev) => mergeKeysIntoDraft(prev, updated.settings, AUX_CONN_KEYS))
    setFieldErrors((prev) => {
      let next = prev
      for (const k of AUX_CONN_KEYS) next = clearFieldError(next, k)
      return next
    })
    markTranslateConfigStale({ broadcast: true })
    toast(t('settings.saved'))
  }

  // Save ONLY the 3 new-user thinking default keys atomically without touching
  // unsaved edits on any other settings on the page.
  const handleAuxDefaultsSave = async (val: { enabled: boolean; mode: string; lang: string }) => {
    if (!data) return
    const { values, errors } = buildAuxThoughtDefaultsSavePayload(data.settings, val)
    const firstErr = Object.values(errors)[0]
    if (firstErr) {
      throw new Error(firstErr)
    }
    if (Object.keys(values).length === 0) {
      return
    }
    const updated = await api<AdminSystemSettingsResponse>('PUT', '/api/admin/settings', { values })
    setData(updated)
    setDraft((prev) => mergeKeysIntoDraft(prev, updated.settings, AUX_THOUGHT_DEFAULT_KEYS))
    setFieldErrors((prev) => {
      let next = prev
      for (const k of AUX_THOUGHT_DEFAULT_KEYS) next = clearFieldError(next, k)
      return next
    })
    markTranslateConfigStale({ broadcast: true })
    toast(t('settings.saved'))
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
    signal?: AbortSignal
  }): Promise<string[]> => {
    const payload: { base_url?: string; api_key?: string } = {}
    if (!auxUrlItem?.locked && val.baseUrl) payload.base_url = val.baseUrl
    if (!auxKeyItem?.locked && val.apiKey) payload.api_key = val.apiKey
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
    setData(updated)
    setDraft((prev) => mergeKeysIntoDraft(prev, updated.settings, SPEECH_CONN_KEYS))
    setFieldErrors((prev) => {
      let next = prev
      for (const k of SPEECH_CONN_KEYS) next = clearFieldError(next, k)
      return next
    })
    void refreshSpeechConfig({ broadcast: true })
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
    signal?: AbortSignal
  }): Promise<string[]> => {
    const payload: { base_url?: string; api_key?: string } = {}
    if (!speechUrlItem?.locked && val.baseUrl) payload.base_url = val.baseUrl
    if (!speechKeyItem?.locked && val.apiKey) payload.api_key = val.apiKey
    const res = await api<{ models: { id: string }[] }>(
      'POST',
      '/api/admin/settings/speech/models',
      payload,
      { signal: val.signal },
    )
    return (res.models ?? []).map((m) => m.id)
  }

  const body =
    data === null && failed ? (
      <div className={desk ? 'admin-desk-body' : undefined}>
        <LoadError onRetry={load} />
      </div>
    ) : data === null ? (
      <p className={desk ? 'loading admin-desk-body' : 'loading'}>{t('common.loading')}</p>
    ) : (
      <div className={desk ? 'admin-sys-content is-desk' : 'admin-sys-content'}>
        <SystemStatusPanel status={data.status} desk={desk} />
        <form id="admin-sys-settings-form" className="admin-sys-form" onSubmit={(e) => void handleSave(e)} noValidate>
          <p className="admin-sys-note">{t('admin.sysSettings.hotReloadNote')}</p>
          {groups.map((g) => {
            const visibleItems =
              g.group === 'aux_llm'
                ? g.items.filter((x) => !isAuxConnectionKey(x.key) && !isAuxThoughtDefaultKey(x.key))
                : g.group === 'speech'
                  ? g.items.filter((x) => !isSpeechConnectionKey(x.key))
                  : g.items
            return (
              <section
                key={g.group}
                id={`sys-section-${g.group}`}
                className={desk ? 'admin-sys-section admin-sys-group' : 'section admin-section admin-sys-group'}
                aria-labelledby={`sys-group-${g.group}`}
              >
                <div className="admin-section-head">
                  {renderGroupIcon(g.group)}
                  <h2 id={`sys-group-${g.group}`}>{settingGroupTitle(g.group)}</h2>
                </div>
                <div className="admin-sys-list">
                  {g.group === 'aux_llm' && (
                    <AuxConnectionSummaryRow
                      urlItem={auxUrlItem}
                      modelItem={auxModelItem}
                      keyItem={auxKeyItem}
                      busy={saving || !!resettingKey}
                      onOpen={() => setAuxDialogOpen(true)}
                    />
                  )}
                  {g.group === 'speech' && (
                    <SpeechConnectionSummaryRow
                      urlItem={speechUrlItem}
                      modelItem={speechModelItem}
                      keyItem={speechKeyItem}
                      busy={saving || !!resettingKey}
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
                      resetting={resettingKey === item.key}
                      customExpanded={Boolean(customExpanded[item.key])}
                      onCustomExpand={(open) => setCustomExpanded((prev) => ({ ...prev, [item.key]: open }))}
                      onChange={(val) => setDraftValue(item.key, val)}
                      onReset={() => void handleReset(item.key)}
                    />
                  ))}
                  {g.group === 'aux_llm' && (
                    <AuxThoughtDefaultsRow
                      items={auxThoughtDefaultItems}
                      busy={saving || !!resettingKey}
                      onOpen={() => setDefaultsDialogOpen(true)}
                    />
                  )}
                  {g.group === 'security' && <SecurityPolicyRows onDialog={setSecurityDialog} />}
                </div>
              </section>
            )
          })}

          {hasChanges && (
            <div className="admin-sys-savebar" role="region" aria-label={t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}>
              <span className="admin-sys-dirty" role="status">
                {t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}
              </span>
              <div className="spacer" />
              <div className="admin-sys-savebar-acts">
                <button
                  type="button"
                  className="btn"
                  disabled={saving || !!resettingKey}
                  onClick={handleDiscard}
                >
                  {t('admin.sysSettings.discard')}
                </button>
                <button
                  type="submit"
                  className="btn btn-primary"
                  disabled={saving || !!resettingKey}
                >
                  <Save size={15} aria-hidden="true" />
                  <span>{saving ? t('common.saving') : t('common.save')}</span>
                </button>
              </div>
            </div>
          )}
        </form>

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
            onSave={handleAuxConnSave}
            onTest={handleAuxConnTest}
            onFetchModels={handleAuxFetchModels}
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
            onSave={handleSpeechConnSave}
            onTest={handleSpeechConnTest}
            onFetchModels={handleSpeechFetchModels}
            onClose={() => setSpeechDialogOpen(false)}
          />
        )}

        {defaultsDialogOpen && (
          <AuxThoughtDefaultsDialog
            items={auxThoughtDefaultItems}
            resettingKey={resettingKey}
            onSave={handleAuxDefaultsSave}
            onReset={handleReset}
            onClose={() => setDefaultsDialogOpen(false)}
          />
        )}

        {securityDialog}
      </div>
    )

  if (desk) {
    return (
      <main className="page page-desk admin-sys-page">
        <div className="desk-bar admin-sys-bar">
          <div className="admin-sys-bar-inner">
            <h1>{t('admin.sysSettings.title')}</h1>
          </div>
        </div>
        <div className="desk-scroll">{body}</div>
      </main>
    )
  }

  return (
    <main className="page admin-sys-page">
      <div className="page-head">
        <PhoneBack />
        <h1>{t('admin.sysSettings.title')}</h1>
      </div>
      {body}
    </main>
  )
}
