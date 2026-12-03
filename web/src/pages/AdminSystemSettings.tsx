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
import { t } from '../i18n'
import { PhoneBack, useSession } from '../app'
import { LoadError, useToast } from '../components/ui'
import { markTranslateConfigStale } from '../terminal/thoughtTranslate'
import { useDeskPages } from '../workbench'
import {
  DISK_POLL_INTERVAL_MS,
  buildAuxLLMTestState,
  canResetSetting,
  clearFieldError,
  collectSettingsChanges,
  draftFromSettings,
  enumOptionLabel,
  formatBytes,
  formatSettingRange,
  formatSettingValue,
  formatUptime,
  groupSettings,
  isSettingControlDisabled,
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
    <section className={desk ? 'admin-desk-section admin-sys-status-section' : 'section admin-section admin-sys-status-section'} aria-labelledby="admin-sys-status-title">
      <div className="admin-section-head">
        <Activity size={16} aria-hidden="true" />
        <h2 id="admin-sys-status-title">{t('admin.sysSettings.status.title')}</h2>
        {diskHint && <span className="admin-sys-status-updated">{diskHint}</span>}
      </div>
      <dl className={desk ? 'admin-sys-status-grid is-desk' : 'admin-sys-status-grid'}>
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

  return (
    <div className={'admin-sys-item' + (item.locked ? ' is-locked' : '') + (error ? ' has-error' : '')}>
      <div className="admin-sys-info">
        <div className="admin-sys-head">
          <label className="admin-sys-label" htmlFor={item.type === 'bool' ? undefined : inputId} id={`${inputId}-label`}>
            {settingLabel(item.key)}
          </label>
          <span className={'admin-sys-badge is-' + item.source}>{settingSourceLabel(item.source)}</span>
        </div>
        <p className="admin-sys-desc">{settingDesc(item.key)}</p>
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
            className={
              item.key === 'aux_llm_base_url' || item.key === 'aux_llm_model'
                ? 'input mono admin-sys-text'
                : 'input admin-sys-text'
            }
            value={typeof draftVal === 'string' ? draftVal : ''}
            placeholder={
              item.key === 'aux_llm_base_url'
                ? 'https://api.openai.com/v1'
                : item.key === 'aux_llm_model'
                  ? 'gpt-4o-mini'
                  : ''
            }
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
            <RotateCcw size={14} aria-hidden="true" />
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
  const [auxTesting, setAuxTesting] = useState(false)
  const [auxTestState, setAuxTestState] = useState<{ ok: boolean; latency?: number; sample?: string; error?: string } | null>(null)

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
    () => (data ? collectSettingsChanges(data.settings, draft) : { values: {}, errors: {}, dirtyKeys: [] }),
    [data, draft],
  )
  const auxTest = useMemo(
    () => (data ? buildAuxLLMTestState(data.settings, draft) : { canTest: false, payload: {} }),
    [data, draft],
  )
  const hasChanges = pending.dirtyKeys.length > 0

  const setDraftValue = (key: string, val: SettingDraftValue) => {
    setDraft((prev) => ({ ...prev, [key]: val }))
    if (key.startsWith('aux_llm_')) {
      setAuxTestState(null)
    }
    setFieldErrors((prev) => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }

  const handleAuxTest = async () => {
    if (!data || auxTesting || saving || resettingKey) return
    if (!auxTest.canTest) {
      setAuxTestState({ ok: false, error: t('admin.sysSettings.auxTest.needEndpoint') })
      return
    }
    setAuxTesting(true)
    setAuxTestState(null)
    try {
      const res = await api<AdminAuxLLMTestResult>('POST', '/api/admin/settings/aux-llm/test', auxTest.payload)
      setAuxTestState({ ok: true, latency: res.latency_ms, sample: res.sample })
    } catch (err) {
      setAuxTestState({ ok: false, error: errorText(err) })
    } finally {
      setAuxTesting(false)
    }
  }

  const handleSave = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!data || saving || resettingKey) return
    const check = collectSettingsChanges(data.settings, draft)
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
          {groups.map((g) => (
            <section
              key={g.group}
              className={desk ? 'admin-desk-section admin-sys-group' : 'section admin-section admin-sys-group'}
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
              <div className={desk ? 'admin-sys-list is-desk' : 'admin-sys-list'}>
                {g.items.map((item) => (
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
                {g.group === 'aux_llm' && (
                  <div className="admin-sys-aux-test">
                    <div className="admin-sys-aux-test-info">
                      <p className="admin-sys-aux-test-hint">{t('admin.sysSettings.auxTest.hint')}</p>
                      {auxTestState && (
                        <p
                          className={auxTestState.ok ? 'admin-sys-aux-test-ok' : 'admin-sys-aux-test-err'}
                          title={auxTestState.ok ? auxTestState.sample : auxTestState.error}
                          role={auxTestState.ok ? 'status' : 'alert'}
                        >
                          {auxTestState.ok
                            ? t('admin.sysSettings.auxTest.ok', { ms: auxTestState.latency ?? 0 })
                            : auxTestState.error}
                        </p>
                      )}
                    </div>
                    <button
                      type="button"
                      className="btn admin-sys-aux-test-btn"
                      disabled={auxTesting || saving || !!resettingKey || !auxTest.canTest}
                      onClick={() => void handleAuxTest()}
                    >
                      {t(auxTesting ? 'admin.sysSettings.auxTest.testing' : 'admin.sysSettings.auxTest.button')}
                    </button>
                  </div>
                )}
              </div>
            </section>
          ))}
          <div className={desk ? 'admin-sys-footer is-desk' : 'admin-sys-footer'}>
            {hasChanges && (
              <span className="admin-sys-dirty">{t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}</span>
            )}
            <div className="spacer" />
            {saveButton}
          </div>
        </form>
      </div>
    )

  if (desk) {
    return (
      <main className="page page-desk admin-sys-page">
        <div className="desk-bar">
          <h1>{t('admin.sysSettings.title')}</h1>
          <div className="spacer" />
          {hasChanges && (
            <span className="admin-sys-dirty">{t('admin.sysSettings.unsavedCount', { n: pending.dirtyKeys.length })}</span>
          )}
          {saveButton}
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
