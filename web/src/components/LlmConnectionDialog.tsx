import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Check, ChevronDown, ChevronRight, Eye, EyeOff, Lock, RefreshCw, Search, Sparkles } from 'lucide-react'
import { errorText } from '../api'
import { getLang, t } from '../i18n'
import {
  LLM_PROVIDER_PRESETS,
  getLlmProviderPreset,
  inferLlmProviderFromUrl,
  isModelsFetchResponseCurrent,
  isPresetDefaultModel,
  isTestConnectionResponseCurrent,
  llmProviderName,
  llmProvidersForScope,
  resolveProviderForUrlInput,
  validateLlmBaseUrlInput,
  type LlmConnectionTestParams,
  type LlmProviderId,
  type LlmProviderPreset,
  type LlmProviderScope,
} from '../lib/llmProviders'
import { Confirm, Dialog, DialogHead, Field } from './ui'
import { LlmProviderIcon } from './LlmProviderIcon'

export interface LlmConnectionValue {
  baseUrl: string
  model: string
  apiKey: string
  clearKey?: boolean
}

export interface LlmConnectionLocks {
  baseUrl?: string
  model?: string
  apiKey?: string
}

export interface LlmConnectionTestResult {
  latency_ms?: number
  sample?: string
}

export interface LlmConnectionDialogProps {
  scope: LlmProviderScope
  presets?: readonly LlmProviderPreset[]
  icon?: ReactNode
  modelHint?: string
  title: string
  subtitle?: string
  initialBaseUrl: string
  initialModel: string
  hasSavedKey: boolean
  savedKeyHint?: string
  locks?: LlmConnectionLocks
  allowEmptyClear?: boolean
  canClearKey?: boolean
  saveLabel?: string
  immediateNote?: string
  onSave: (val: LlmConnectionValue) => Promise<void>
  onTest: (val: LlmConnectionValue) => Promise<LlmConnectionTestResult>
  onFetchModels: (val: { baseUrl: string; apiKey: string; clearKey?: boolean; signal?: AbortSignal }) => Promise<string[]>
  onDirty?: (dirty: boolean) => void
  onClose: () => void
}

export function LlmConnectionDialog(props: LlmConnectionDialogProps) {
  const {
    scope,
    presets = LLM_PROVIDER_PRESETS,
    icon,
    modelHint,
    title,
    subtitle,
    initialBaseUrl,
    initialModel,
    hasSavedKey,
    savedKeyHint,
    locks,
    allowEmptyClear = false,
    canClearKey = false,
    saveLabel,
    immediateNote,
    onSave,
    onTest,
    onFetchModels,
    onDirty,
    onClose,
  } = props

  const lang = getLang()
  const providers = useMemo(() => llmProvidersForScope(scope, presets), [scope, presets])
  const initialPreset = useMemo(
    () => inferLlmProviderFromUrl(initialBaseUrl, scope, presets),
    [initialBaseUrl, scope, presets],
  )
  const initialIsEmpty = !initialBaseUrl.trim() && !initialModel.trim()

  const [selectedProvider, setSelectedProvider] = useState<LlmProviderId>(() => {
    if (initialPreset) return initialPreset.id
    if (initialIsEmpty) return providers[0]?.id ?? 'custom'
    return 'custom'
  })
  const [initialForm] = useState(() => ({
    baseUrl: initialBaseUrl.trim() || (initialIsEmpty && providers[0] ? providers[0].baseUrl : ''),
    model: initialModel.trim() || (initialIsEmpty && providers[0] ? providers[0].defaultModel : ''),
  }))
  const [baseUrl, setBaseUrl] = useState<string>(() => initialForm.baseUrl)
  const [model, setModel] = useState<string>(() => initialForm.model)
  const [apiKey, setApiKey] = useState('')
  const [clearKeyPending, setClearKeyPending] = useState(false)
  const [discardAsk, setDiscardAsk] = useState(false)
  const [showKey, setShowKey] = useState(false)
  const [advancedOpen, setAdvancedOpen] = useState(false)

  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [testState, setTestState] = useState<{ ok: boolean; latency?: number; sample?: string; error?: string } | null>(null)
  const [formError, setFormError] = useState('')

  const [fetchingModels, setFetchingModels] = useState(false)
  const [models, setModels] = useState<string[] | null>(null)
  const [modelsOpen, setModelsOpen] = useState(false)
  const [modelsFilter, setModelsFilter] = useState('')
  const [modelsError, setModelsError] = useState('')

  const urlId = useId()
  const keyId = useId()
  const modelId = useId()
  const modelPickerRef = useRef<HTMLDivElement>(null)
  const modelsReqSeqRef = useRef(0)
  const modelsAbortRef = useRef<AbortController | null>(null)
  const testReqSeqRef = useRef(0)
  const currentBaseUrlRef = useRef(baseUrl)
  currentBaseUrlRef.current = baseUrl
  const currentTestParamsRef = useRef<LlmConnectionTestParams>({
    baseUrl,
    model,
    apiKey,
    clearKey: clearKeyPending && !apiKey.trim(),
  })
  currentTestParamsRef.current = {
    baseUrl,
    model,
    apiKey,
    clearKey: clearKeyPending && !apiKey.trim(),
  }

  useEffect(() => {
    return () => {
      modelsReqSeqRef.current += 1
      modelsAbortRef.current?.abort()
      modelsAbortRef.current = null
      testReqSeqRef.current += 1
    }
  }, [])

  useEffect(() => {
    if (!modelsOpen) return
    const onDown = (e: PointerEvent) => {
      if (!modelPickerRef.current?.contains(e.target as Node)) {
        setModelsOpen(false)
      }
    }
    document.addEventListener('pointerdown', onDown, true)
    return () => document.removeEventListener('pointerdown', onDown, true)
  }, [modelsOpen])

  const activePreset = getLlmProviderPreset(selectedProvider, presets)
  const baseUrlLocked = Boolean(locks?.baseUrl)
  const modelLocked = Boolean(locks?.model)
  const apiKeyLocked = Boolean(locks?.apiKey)

  const invalidateModelsFetch = () => {
    modelsReqSeqRef.current += 1
    modelsAbortRef.current?.abort()
    modelsAbortRef.current = null
    setFetchingModels(false)
    setModels(null)
    setModelsOpen(false)
    setModelsError('')
    setModelsFilter('')
  }

  const invalidateTest = () => {
    testReqSeqRef.current += 1
    setTesting(false)
    setTestState(null)
  }

  const selectProvider = (id: LlmProviderId) => {
    if (baseUrlLocked) return
    setSelectedProvider(id)
    invalidateTest()
    setFormError('')
    invalidateModelsFetch()
    if (id === 'custom') {
      setAdvancedOpen(true)
      // If coming directly from an untouched preset, clear the preset URL so user can type cleanly;
      // if editing an existing custom URL, keep it.
      if (activePreset && baseUrl.trim() === activePreset.baseUrl) {
        currentBaseUrlRef.current = ''
        setBaseUrl('')
      }
      if (!modelLocked && activePreset && model.trim() === activePreset.defaultModel) {
        setModel('')
      }
      return
    }
    const nextPreset = getLlmProviderPreset(id, presets)
    if (!nextPreset) return
    setAdvancedOpen(false)
    currentBaseUrlRef.current = nextPreset.baseUrl
    setBaseUrl(nextPreset.baseUrl)
    if (!modelLocked && isPresetDefaultModel(model, presets)) {
      setModel(nextPreset.defaultModel)
    }
  }

  const trimmedUrl = baseUrl.trim()
  const trimmedModel = model.trim()
  const trimmedKey = apiKey.trim()

  const normUrl = (raw: string): string => {
    const s = raw.trim().replace(/\/+$/, '')
    try {
      const u = new URL(s)
      const defaultPort = (u.protocol === 'https:' && u.port === '443') || (u.protocol === 'http:' && u.port === '80')
      const port = defaultPort ? '' : u.port ? `:${u.port}` : ''
      const path = (u.pathname || '').replace(/\/+$/, '')
      return `${u.protocol}//${u.hostname.toLowerCase()}${port}${path}${u.search}`
    } catch {
      return s
    }
  }
  const urlChangedWithSavedKey = Boolean(
    hasSavedKey &&
      !apiKeyLocked &&
      !clearKeyPending &&
      initialBaseUrl.trim() !== '' &&
      trimmedUrl !== '' &&
      normUrl(trimmedUrl) !== normUrl(initialBaseUrl),
  )

  const urlCheck = validateLlmBaseUrlInput(trimmedUrl, allowEmptyClear && !trimmedModel && !trimmedKey)
  const canTest = Boolean(
    !testing &&
      !saving &&
      trimmedUrl &&
      trimmedModel &&
      validateLlmBaseUrlInput(trimmedUrl, false).ok,
  )

  const isDirty =
    trimmedUrl !== initialForm.baseUrl ||
    trimmedModel !== initialForm.model ||
    trimmedKey !== '' ||
    clearKeyPending

  useEffect(() => {
    onDirty?.(isDirty)
  }, [isDirty, onDirty])

  useEffect(() => () => onDirty?.(false), [onDirty])

  const canSave = Boolean(
    !saving &&
      urlCheck.ok &&
      ((trimmedUrl && trimmedModel) || (allowEmptyClear && !trimmedUrl && !trimmedModel && !trimmedKey)),
  )

  const filteredModels = useMemo(() => {
    if (!models) return []
    const q = modelsFilter.trim().toLowerCase()
    if (!q) return models
    return models.filter((m) => m.toLowerCase().includes(q))
  }, [models, modelsFilter])

  const handleFetchModels = async () => {
    if (fetchingModels || saving) return
    const check = validateLlmBaseUrlInput(trimmedUrl, false)
    if (!check.ok) {
      setModelsError(t(check.code === 'required' ? 'llm.conn.errUrlRequired' : 'llm.conn.errUrl'))
      return
    }
    modelsAbortRef.current?.abort()
    const ac = new AbortController()
    modelsAbortRef.current = ac
    const seq = ++modelsReqSeqRef.current
    const reqUrl = check.value

    setFetchingModels(true)
    setModelsError('')
    try {
      const list = await onFetchModels({
        baseUrl: reqUrl,
        apiKey: trimmedKey,
        clearKey: clearKeyPending && !trimmedKey,
        signal: ac.signal,
      })
      if (
        !isModelsFetchResponseCurrent({
          reqSeq: seq,
          latestSeq: modelsReqSeqRef.current,
          reqUrl,
          currentUrl: currentBaseUrlRef.current,
          aborted: ac.signal.aborted,
        })
      ) {
        return
      }
      setModels(list)
      setModelsFilter('')
      setModelsOpen(list.length > 0)
      if (list.length === 0) {
        setModelsError(t('llm.conn.modelsEmpty'))
      }
    } catch (err) {
      if (
        !isModelsFetchResponseCurrent({
          reqSeq: seq,
          latestSeq: modelsReqSeqRef.current,
          reqUrl,
          currentUrl: currentBaseUrlRef.current,
          aborted: ac.signal.aborted,
        })
      ) {
        return
      }
      setModels(null)
      setModelsOpen(false)
      setModelsError(t('llm.conn.modelsFailed', { err: errorText(err) }))
    } finally {
      if (modelsReqSeqRef.current === seq) {
        if (modelsAbortRef.current === ac) modelsAbortRef.current = null
        setFetchingModels(false)
      }
    }
  }

  const handleTest = async () => {
    if (!canTest) {
      setTestState({ ok: false, error: t('llm.conn.needUrlAndModel') })
      return
    }
    const check = validateLlmBaseUrlInput(trimmedUrl, false)
    if (!check.ok) {
      setTestState({ ok: false, error: t('llm.conn.errUrl') })
      return
    }
    if (urlChangedWithSavedKey && !trimmedKey) {
      setTestState({ ok: false, error: t('error.api_key_required') })
      return
    }
    const seq = ++testReqSeqRef.current
    const reqParams: LlmConnectionTestParams = {
      baseUrl: check.value,
      model: trimmedModel,
      apiKey: trimmedKey,
      clearKey: clearKeyPending && !trimmedKey,
    }
    setTesting(true)
    setTestState(null)
    setFormError('')
    try {
      const res = await onTest({
        baseUrl: reqParams.baseUrl,
        model: reqParams.model,
        apiKey: reqParams.apiKey,
        clearKey: reqParams.clearKey,
      })
      if (
        !isTestConnectionResponseCurrent({
          reqSeq: seq,
          latestSeq: testReqSeqRef.current,
          req: reqParams,
          current: currentTestParamsRef.current,
        })
      ) {
        return
      }
      setTestState({ ok: true, latency: res.latency_ms, sample: res.sample })
    } catch (err) {
      if (
        !isTestConnectionResponseCurrent({
          reqSeq: seq,
          latestSeq: testReqSeqRef.current,
          req: reqParams,
          current: currentTestParamsRef.current,
        })
      ) {
        return
      }
      setTestState({ ok: false, error: errorText(err) })
    } finally {
      if (testReqSeqRef.current === seq) {
        setTesting(false)
      }
    }
  }

  const handleToggleClearKey = () => {
    if (!canClearKey || !hasSavedKey || saving || apiKeyLocked) return
    setClearKeyPending((prev) => !prev)
    setApiKey('')
    invalidateTest()
    setFormError('')
    invalidateModelsFetch()
  }

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (saving) return
    setFormError('')

    const clearingAll = allowEmptyClear && !trimmedUrl && !trimmedModel && !trimmedKey
    if (!clearingAll) {
      const check = validateLlmBaseUrlInput(trimmedUrl, false)
      if (!check.ok) {
        setFormError(
          t(
            check.code === 'required'
              ? 'llm.conn.errUrlRequired'
              : check.code === 'tooLong'
                ? 'llm.conn.errTooLong'
                : 'llm.conn.errUrl',
          ),
        )
        return
      }
      if (!trimmedModel) {
        setFormError(t('llm.conn.errModelRequired'))
        return
      }
      if (trimmedModel.length > 128) {
        setFormError(t('llm.conn.errTooLong'))
        return
      }
      if (urlChangedWithSavedKey && !trimmedKey) {
        setFormError(t('error.api_key_required'))
        return
      }
    }

    setSaving(true)
    try {
      await onSave({
        baseUrl: clearingAll ? '' : trimmedUrl.replace(/\/+$/, ''),
        model: clearingAll ? '' : trimmedModel,
        apiKey: trimmedKey,
        clearKey: clearKeyPending && !trimmedKey,
      })
      onClose()
    } catch (err) {
      setFormError(errorText(err))
    } finally {
      setSaving(false)
    }
  }

  const close = () => {
    if (saving) return
    if (isDirty) {
      setDiscardAsk(true)
      return
    }
    onClose()
  }

  const keyPlaceholder = clearKeyPending
    ? t('llm.conn.apiKeyPendingClearPlaceholder')
    : urlChangedWithSavedKey
      ? t('llm.conn.apiKeyReenterPlaceholder')
      : hasSavedKey
        ? savedKeyHint
          ? `${t('llm.conn.apiKeySetPlaceholder')} (${savedKeyHint})`
          : t('llm.conn.apiKeySetPlaceholder')
        : activePreset?.keyOptional
          ? t('llm.conn.apiKeyOptionalHint')
          : t('llm.conn.apiKeyPlaceholder')

  const keyHint = clearKeyPending ? (
    <span className="llm-key-clear-hint">{t('llm.conn.apiKeyPendingClearHint')}</span>
  ) : urlChangedWithSavedKey ? (
    <span className="llm-key-clear-hint">{t('llm.conn.apiKeyReenterHint')}</span>
  ) : hasSavedKey ? (
    t('llm.conn.apiKeySavedHint')
  ) : activePreset?.keyOptional ? (
    t('llm.conn.apiKeyOptionalHint')
  ) : (
    t('llm.conn.apiKeyHint')
  )

  return (
    <>
      <Dialog
        wide
        hideTitle
        sheet
        className="dlg llm-conn-dialog"
        title={title}
        guard={isDirty}
        busy={saving}
        onClose={close}
        onGuardedClose={close}
      >
      <DialogHead
        title={title}
        sub={subtitle}
        icon={icon ?? <Sparkles size={18} />}
        tile
        onClose={close}
      />
      <form className="llm-conn-form" onSubmit={(e) => void handleSubmit(e)} noValidate>
        <div className="dlg-body llm-conn-body">
          {/* Step 1: Provider selection */}
          <div className="llm-conn-sec">
            <span className="field-label">{t('llm.conn.provider')}</span>
            <div className="llm-provider-grid" role="radiogroup" aria-label={t('llm.conn.provider')}>
              {providers.map((p) => {
                const active = selectedProvider === p.id
                return (
                  <button
                    key={p.id}
                    type="button"
                    role="radio"
                    aria-checked={active}
                    className={'llm-provider-tile' + (active ? ' is-active' : '')}
                    disabled={baseUrlLocked}
                    onClick={() => selectProvider(p.id)}
                  >
                    <LlmProviderIcon provider={p.id} size={18} />
                    <span className="llm-provider-name">{llmProviderName(p, lang)}</span>
                  </button>
                )
              })}
              <button
                type="button"
                role="radio"
                aria-checked={selectedProvider === 'custom'}
                className={'llm-provider-tile is-custom-tile' + (selectedProvider === 'custom' ? ' is-active' : '')}
                disabled={baseUrlLocked}
                onClick={() => selectProvider('custom')}
              >
                <LlmProviderIcon provider="custom" size={18} />
                <span className="llm-provider-name">{t('llm.conn.customShort')}</span>
              </button>
            </div>

            {selectedProvider !== 'custom' && activePreset && (
              <div className="llm-endpoint-bar">
                <div className="llm-endpoint-readonly">
                  <span className="llm-endpoint-label">{t('llm.conn.baseUrl')}</span>
                  <code className="llm-endpoint-url mono">{baseUrl || activePreset.baseUrl}</code>
                </div>
                {!baseUrlLocked && (
                  <button
                    type="button"
                    className="llm-adv-toggle"
                    aria-expanded={advancedOpen}
                    onClick={() => setAdvancedOpen((v) => !v)}
                  >
                    {advancedOpen ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
                    <span>{t('llm.conn.advanced')}</span>
                  </button>
                )}
              </div>
            )}

            {(selectedProvider === 'custom' || advancedOpen) && (
              <Field
                label={t('llm.conn.baseUrl')}
                htmlFor={urlId}
                hint={locks?.baseUrl ? undefined : t('llm.conn.baseUrlHint')}
              >
                <input
                  id={urlId}
                  type="url"
                  className="input mono"
                  value={baseUrl}
                  disabled={baseUrlLocked || saving}
                  placeholder="https://api.openai.com/v1"
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  data-touch-nofocus=""
                  onChange={(e) => {
                    const nextUrl = e.target.value
                    currentBaseUrlRef.current = nextUrl
                    setBaseUrl(nextUrl)
                    const nextProvider = resolveProviderForUrlInput(nextUrl, scope, presets)
                    setSelectedProvider(nextProvider)
                    if (nextProvider !== 'custom') {
                      setAdvancedOpen(true)
                    }
                    invalidateTest()
                    setFormError('')
                    invalidateModelsFetch()
                  }}
                />
              </Field>
            )}

            {locks?.baseUrl && (
              <p className="llm-conn-lock" role="note">
                <Lock size={13} aria-hidden="true" />
                <span>{locks.baseUrl}</span>
              </p>
            )}
          </div>

          {/* Step 2: API Key */}
          <Field
            label={t('llm.conn.apiKey')}
            htmlFor={keyId}
            hint={locks?.apiKey ? undefined : keyHint}
          >
            <div className="llm-key-row">
              <div className={'llm-key-input-wrap' + (clearKeyPending ? ' is-clear-pending' : '')}>
                <input
                  id={keyId}
                  type={showKey ? 'text' : 'password'}
                  className="input"
                  value={apiKey}
                  disabled={apiKeyLocked || saving}
                  placeholder={keyPlaceholder}
                  autoComplete="new-password"
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  data-touch-nofocus=""
                  onChange={(e) => {
                    const nextKey = e.target.value
                    setApiKey(nextKey)
                    if (nextKey) setClearKeyPending(false)
                    invalidateTest()
                    setFormError('')
                    invalidateModelsFetch()
                  }}
                />
                {!apiKeyLocked && (
                  <button
                    type="button"
                    className="icon-btn llm-key-eye"
                    aria-label={t(showKey ? 'llm.conn.hideKey' : 'llm.conn.showKey')}
                    onClick={() => setShowKey((v) => !v)}
                  >
                    {showKey ? <EyeOff size={15} aria-hidden="true" /> : <Eye size={15} aria-hidden="true" />}
                  </button>
                )}
              </div>
              {canClearKey && hasSavedKey && !apiKeyLocked && (
                <button
                  type="button"
                  className="btn"
                  disabled={saving}
                  onClick={handleToggleClearKey}
                >
                  {t(clearKeyPending ? 'llm.conn.undoClearKey' : 'llm.conn.clearKey')}
                </button>
              )}
            </div>
            {locks?.apiKey && (
              <p className="llm-conn-lock" role="note">
                <Lock size={13} aria-hidden="true" />
                <span>{locks.apiKey}</span>
              </p>
            )}
          </Field>

          {/* Step 3: Model (with Fetch Models searchable picker + manual fallback) */}
          <Field
            label={t('llm.conn.model')}
            htmlFor={modelId}
            hint={locks?.model ? undefined : (modelHint ?? t('llm.conn.modelHint'))}
          >
            <div className="llm-model-picker" ref={modelPickerRef}>
              <div className="llm-model-row">
                <input
                  id={modelId}
                  type="text"
                  className="input mono"
                  value={model}
                  disabled={modelLocked || saving}
                  placeholder={activePreset?.defaultModel || t('llm.conn.modelPlaceholder')}
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  data-touch-nofocus=""
                  onFocus={() => {
                    if (models && models.length > 0) setModelsOpen(true)
                  }}
                  onChange={(e) => {
                    setModel(e.target.value)
                    invalidateTest()
                    setFormError('')
                  }}
                />
                {!modelLocked && (
                  <button
                    type="button"
                    className="btn llm-fetch-btn"
                    disabled={fetchingModels || saving || !trimmedUrl}
                    onClick={() => void handleFetchModels()}
                  >
                    <RefreshCw size={14} className={fetchingModels ? 'spin' : undefined} aria-hidden="true" />
                    <span>{t(fetchingModels ? 'llm.conn.fetchingModels' : 'llm.conn.fetchModels')}</span>
                  </button>
                )}
              </div>

              {models && models.length > 0 && !modelsOpen && (
                <button
                  type="button"
                  className="llm-models-reopen"
                  onClick={() => setModelsOpen(true)}
                >
                  {t('llm.conn.modelsCount', { n: models.length })}
                </button>
              )}

              {modelsOpen && models && models.length > 0 && (
                <div className="llm-models-panel" role="region" aria-label={t('llm.conn.model')}>
                  <label className="llm-models-search">
                    <Search size={13} aria-hidden="true" />
                    <input
                      type="text"
                      value={modelsFilter}
                      onChange={(e) => setModelsFilter(e.target.value)}
                      placeholder={t('llm.conn.modelsFilter')}
                      autoCapitalize="none"
                      autoCorrect="off"
                      spellCheck={false}
                    />
                  </label>
                  <div className="llm-models-list" role="listbox">
                    {filteredModels.length === 0 ? (
                      <p className="llm-models-empty">{t('llm.conn.modelsNoMatch')}</p>
                    ) : (
                      filteredModels.map((id) => {
                        const picked = id === trimmedModel
                        return (
                          <button
                            key={id}
                            type="button"
                            role="option"
                            aria-selected={picked}
                            className={'llm-model-opt' + (picked ? ' is-picked' : '')}
                            onClick={() => {
                              setModel(id)
                              setModelsOpen(false)
                              invalidateTest()
                              setFormError('')
                            }}
                          >
                            <span className="mono">{id}</span>
                            {picked && <Check size={14} aria-hidden="true" />}
                          </button>
                        )
                      })
                    )}
                  </div>
                </div>
              )}

              {modelsError && (
                <p className="llm-models-note" role="status">
                  {modelsError}
                </p>
              )}
            </div>
            {locks?.model && (
              <p className="llm-conn-lock" role="note">
                <Lock size={13} aria-hidden="true" />
                <span>{locks.model}</span>
              </p>
            )}
          </Field>

          {/* Connection test result / validation error */}
          {testState && (
            <div
              className={'llm-conn-status' + (testState.ok ? ' is-ok' : ' is-err')}
              role={testState.ok ? 'status' : 'alert'}
              title={testState.ok ? testState.sample : testState.error}
            >
              {testState.ok
                ? t('llm.conn.testOk', { ms: testState.latency ?? 0 })
                : testState.error}
            </div>
          )}

          {formError && (
            <p className="llm-conn-status is-err" role="alert">
              {formError}
            </p>
          )}
          {immediateNote && (
            <p className="hint llm-conn-immediate-note">{immediateNote}</p>
          )}
        </div>

        <div className="dlg-foot llm-conn-foot">
          <button
            type="button"
            className="btn"
            disabled={!canTest}
            onClick={() => void handleTest()}
          >
            {t(testing ? 'llm.conn.testing' : 'llm.conn.test')}
          </button>
          <span className="llm-conn-spacer" />
          <button type="button" className="btn" disabled={saving} onClick={close}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={!canSave}>
            {saving ? t('common.saving') : (saveLabel ?? t('common.save'))}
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
