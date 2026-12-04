import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import { Activity, Lock, RotateCcw, Save, SlidersHorizontal, Sparkles } from 'lucide-react'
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
import { LoadError, useToast } from '../components/ui'
import { LlmConnectionDialog, type LlmConnectionValue } from '../components/LlmConnectionDialog'
import { LlmProviderIcon } from '../components/LlmProviderIcon'
import { describeLlmConnection } from '../lib/llmProviders'
import { markTranslateConfigStale } from '../terminal/thoughtTranslate'
import { useDeskPages } from '../workbench'
import {
  AUX_CONN_KEYS,
  DISK_POLL_INTERVAL_MS,
  buildAuxConnSavePayload,
  buildAuxConnTestPayload,
  canResetSetting,
  clearFieldError,
  collectPageSettingsChanges,
  draftFromSettings,
  enumOptionLabel,
  formatBytes,
  formatSettingRange,
  formatSettingValue,
  formatUptime,
  groupSettings,
  isAuxConnectionKey,
  isSettingControlDisabled,
  mergeKeysIntoDraft,
  mergeResetIntoDraft,
  mergeStatusOnly,
  settingDesc,
  settingGroupTitle,
  settingLabel,
  settingLockText,
  settingSourceLabel,
  shouldPollDiskStatus,
  type DurationDraft,
  type DurationUnit,
  type SettingDraftMap,
  type SettingDraftValue,
} from './adminSettingsLogic'
import { whenText } from './pageText'

const DURATION_UNITS: DurationUnit[] = ['m', 'h', 'd']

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
          <span className={'admin-sys-badge is-' + effectiveSource}>{settingSourceLabel(effectiveSource)}</span>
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

function SettingRow({
  item,
  draftVal,
  error,
  busy,
  resetting,
  onChange,
  onReset,
}: {
  item: AdminSettingItem
  draftVal: SettingDraftValue
  error?: string
  busy: boolean
  resetting: boolean
  onChange: (val: SettingDraftValue) => void
  onReset: () => void
}) {
  const disabled = isSettingControlDisabled(item, busy || resetting)
  const resettable = canResetSetting(item, busy || resetting)
  const rangeText = formatSettingRange(item)
  const lockText = settingLockText(item)
  const inputId = `sys-setting-${item.key}`
  const unitId = `sys-setting-${item.key}-unit`
  const errId = `sys-setting-${item.key}-err`

  const durationVal: DurationDraft =
    item.type === 'duration' && typeof draftVal === 'object' && draftVal !== null
      ? draftVal
      : { amount: '', unit: 'h' }
  const unitChoices: DurationUnit[] =
    durationVal.unit === 's' ? ['s', ...DURATION_UNITS] : DURATION_UNITS

  const showMeta = item.type !== 'bool' || item.source !== 'default'

  return (
    <div className={'admin-sys-item' + (item.locked ? ' is-locked' : '') + (error ? ' has-error' : '')}>
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <label className="admin-sys-label" htmlFor={item.type === 'bool' ? undefined : inputId} id={`${inputId}-label`}>
            {settingLabel(item.key)}
          </label>
          {item.source !== 'default' && (
            <span className={'admin-sys-badge is-' + item.source}>{settingSourceLabel(item.source)}</span>
          )}
        </div>
        <p className="admin-sys-desc">{settingDesc(item.key)}</p>
        {showMeta && (
          <div className="admin-sys-meta">
            <span>
              {t('admin.sysSettings.effectiveValue', { value: formatSettingValue(item, item.value) })}
            </span>
            {item.source !== 'default' && (
              <span>
                {t('admin.sysSettings.defaultValue', { value: formatSettingValue(item, item.default_value) })}
              </span>
            )}
            {rangeText && <span>{rangeText}</span>}
          </div>
        )}
        {item.locked && lockText && (
          <p className="admin-sys-lock" role="note">
            <Lock size={13} aria-hidden="true" />
            <span>{lockText}</span>
          </p>
        )}
        {error && (
          <p className="field-err admin-sys-err" id={errId} role="alert">
            {error}
          </p>
        )}
      </div>

      <div className="admin-sys-controls">
        {item.type === 'bool' ? (
          <div className="seg admin-sys-seg" role="group" aria-labelledby={`${inputId}-label`}>
            <button
              type="button"
              aria-pressed={Boolean(draftVal)}
              disabled={disabled}
              onClick={() => onChange(true)}
            >
              {t('admin.sysSettings.turnOn')}
            </button>
            <button
              type="button"
              aria-pressed={!Boolean(draftVal)}
              disabled={disabled}
              onClick={() => onChange(false)}
            >
              {t('admin.sysSettings.turnOff')}
            </button>
          </div>
        ) : item.type === 'int' ? (
          <div className="admin-sys-num-wrap">
            <input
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
              onChange={(e) => onChange(e.target.value)}
            />
            {item.unit && (
              <span className="admin-sys-unit">
                {t(`admin.sysSettings.unit.${item.unit}` as 'admin.sysSettings.unit.days')}
              </span>
            )}
          </div>
        ) : item.type === 'duration' ? (
          <div className="admin-sys-dur-wrap">
            <input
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
              onChange={(e) => onChange({ ...durationVal, amount: e.target.value })}
            />
            <select
              id={unitId}
              className="select admin-sys-unit-select"
              value={durationVal.unit}
              disabled={disabled}
              aria-label={t('admin.sysSettings.durationUnit')}
              onChange={(e) => onChange({ ...durationVal, unit: e.target.value as DurationUnit })}
            >
              {unitChoices.map((u) => (
                <option key={u} value={u}>
                  {t(`admin.sysSettings.durUnit.${u}` as 'admin.sysSettings.durUnit.h')}
                </option>
              ))}
            </select>
          </div>
        ) : item.type === 'string' ? (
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
        ) : item.type === 'secret' ? (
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
        ) : (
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
        )}

        {resettable && (
          <button
            type="button"
            className="btn admin-sys-reset"
            disabled={busy || resetting}
            onClick={onReset}
          >
            <RotateCcw size={13} aria-hidden="true" />
            <span>{item.type === 'secret' ? t('admin.sysSettings.clearSecret') : t('admin.sysSettings.resetDefault')}</span>
          </button>
        )}
      </div>
    </div>
  )
}

export function AdminSystemSettingsPage() {
  const { patchBoot } = useSession()
  const toast = useToast()
  const desk = useDeskPages()
  const [data, setData] = useState<AdminSystemSettingsResponse | null>(null)
  const [draft, setDraft] = useState<SettingDraftMap>({})
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [failed, setFailed] = useState(false)
  const [saving, setSaving] = useState(false)
  const [resettingKey, setResettingKey] = useState<string | null>(null)
  const [auxDialogOpen, setAuxDialogOpen] = useState(false)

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
    setData(res)
    setDraft(draftFromSettings(res.settings))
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

  const setDraftValue = (key: string, val: SettingDraftValue) => {
    setDraft((prev) => ({ ...prev, [key]: val }))
    setFieldErrors((prev) => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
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

  const handleReset = async (key: string) => {
    if (!data || saving || resettingKey) return
    setResettingKey(key)
    try {
      const updated = await api<AdminSystemSettingsResponse>('DELETE', '/api/admin/settings/' + encodeURIComponent(key))
      setData(updated)
      setDraft((prev) => mergeResetIntoDraft(prev, updated.settings, key))
      setFieldErrors((prev) => clearFieldError(prev, key))
      setFailed(false)
      syncBootFromSettings(updated.settings)
      if (key.startsWith('aux_llm_')) {
        markTranslateConfigStale({ broadcast: true })
      }
      toast(t('admin.sysSettings.resetDone'))
    } catch (err) {
      toast(errorText(err), true)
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

  const handleAuxConnTest = async (val: LlmConnectionValue) => {
    if (!data) throw new Error(t('llm.conn.needUrlAndModel'))
    const { canTest, payload } = buildAuxConnTestPayload(data.settings, draft, val)
    if (!canTest) throw new Error(t('llm.conn.needUrlAndModel'))
    return api<AdminAuxLLMTestResult>('POST', '/api/admin/settings/aux-llm/test', payload)
  }

  const handleAuxFetchModels = async (val: { baseUrl: string; apiKey: string }): Promise<string[]> => {
    const payload: { base_url?: string; api_key?: string } = {}
    if (!auxUrlItem?.locked && val.baseUrl) payload.base_url = val.baseUrl
    if (!auxKeyItem?.locked && val.apiKey) payload.api_key = val.apiKey
    const res = await api<{ models: { id: string }[] }>('POST', '/api/admin/settings/aux-llm/models', payload)
    return (res.models ?? []).map((m) => m.id)
  }

  const handleAuxClearKey = async () => {
    const updated = await api<AdminSystemSettingsResponse>('DELETE', '/api/admin/settings/aux_llm_api_key')
    setData(updated)
    setDraft((prev) => mergeResetIntoDraft(prev, updated.settings, 'aux_llm_api_key'))
    markTranslateConfigStale({ broadcast: true })
    toast(t('admin.sysSettings.resetDone'))
  }

  const saveButton = (
    <button
      type="submit"
      form="admin-sys-settings-form"
      className={desk ? 'btn btn-primary desk-btn' : 'btn btn-primary'}
      disabled={!data || saving || !!resettingKey || !hasChanges}
    >
      <Save size={15} aria-hidden="true" />
      <span>{saving ? t('common.saving') : t('common.save')}</span>
    </button>
  )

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
            const visibleItems = g.group === 'aux_llm' ? g.items.filter((x) => !isAuxConnectionKey(x.key)) : g.items
            return (
              <section
                key={g.group}
                className={desk ? 'admin-sys-section admin-sys-group' : 'section admin-section admin-sys-group'}
                aria-labelledby={`sys-group-${g.group}`}
              >
                <div className="admin-section-head">
                  {g.group === 'aux_llm' ? (
                    <Sparkles size={16} aria-hidden="true" />
                  ) : (
                    <SlidersHorizontal size={16} aria-hidden="true" />
                  )}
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
                  {visibleItems.map((item) => (
                    <SettingRow
                      key={item.key}
                      item={item}
                      draftVal={draft[item.key]}
                      error={fieldErrors[item.key]}
                      busy={saving}
                      resetting={resettingKey === item.key}
                      onChange={(val) => setDraftValue(item.key, val)}
                      onReset={() => void handleReset(item.key)}
                    />
                  ))}
                </div>
              </section>
            )
          })}
          <div className="admin-sys-footer">
            {hasChanges && (
              <span className="admin-sys-dirty">{t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}</span>
            )}
            <div className="spacer" />
            {saveButton}
          </div>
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
            onSave={handleAuxConnSave}
            onTest={handleAuxConnTest}
            onFetchModels={handleAuxFetchModels}
            onClearKey={auxKeyItem && !auxKeyItem.locked ? handleAuxClearKey : undefined}
            onClose={() => setAuxDialogOpen(false)}
          />
        )}
      </div>
    )

  if (desk) {
    return (
      <main className="page page-desk admin-sys-page">
        <div className="desk-bar admin-sys-bar">
          <div className="admin-sys-bar-inner">
            <h1>{t('admin.sysSettings.title')}</h1>
            <div className="spacer" />
            {hasChanges && (
              <span className="admin-sys-dirty">{t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}</span>
            )}
            {saveButton}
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
        <div className="spacer" />
        {saveButton}
      </div>
      {body}
    </main>
  )
}
