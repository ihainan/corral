import { useCallback, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown, ChevronLeft, ChevronRight, Copy, Plus, RefreshCw, RotateCw, Search, Sparkles, X } from 'lucide-react'
import { t } from '../i18n'
import { isDark } from '../prefs'
import { isCoarse, keysInUse } from '../components/ui'
import { AgentGlyph, ModelGlyph, modelMark } from './agentIcons'
import {
  AGENT_INSTALL_GUIDES,
  formatClaudeModelDisplay,
  isValidStartupModel,
  matchHostConfigModel,
  openCodeDisplayModelName,
  openCodeGroupInfo,
  resolveClaudeAliasModel,
  shouldShowDualModelGlyph,
  STARTABLE_AGENT_KINDS,
  type AgentCapMap,
  type AgentLaunchInfoResponse,
  type AgentModelChoice,
  type AgyTransportMode,
  type StartableAgentKind,
} from './newAgentPolicy'

export const CUSTOM_MODEL_VALUE = '__custom__'

export interface HarnessModelCatalogEntry {
  models: AgentModelChoice[]
  source: 'detected' | 'fallback' | 'none'
  canRefresh: boolean
  loading: boolean
  refreshing: boolean
  failed: boolean
  notice: string
}

export interface NewAgentHarnessModelPickerProps {
  kind: StartableAgentKind
  installedCount?: number
  modelChoice: string
  customModel: string
  disabled?: boolean
  inSession?: boolean
  parent?: boolean
  effectiveHostAgents?: AgentCapMap
  unknownKindSet: ReadonlySet<StartableAgentKind>
  launchInfo?: AgentLaunchInfoResponse | null
  catalogs: Partial<Record<StartableAgentKind, HarnessModelCatalogEntry>>
  agyTransport: AgyTransportMode
  acpAvailability: { available: boolean; reason?: string }
  otherHostHasAcp: boolean
  acpSetupAction: string | null
  canOpenCorraldSetup: boolean
  recheckingAgents: boolean
  recheckErr: string
  activeHostId: number
  copiedGuide: string | null
  triggerTitle?: string
  closedModelText: string
  closedEffortText?: string
  effortVisible?: boolean
  effortDisabled?: boolean
  effortDisabledReason?: string
  effortChoice?: string
  effortOptions?: readonly { value: string; label: string }[]
  onSelectEffort?: (val: string) => void
  agySandbox?: boolean
  onToggleAgySandbox?: (next: boolean) => void
  acpUnavailableText?: string
  acpSetupBtnLabel?: string
  iconModelStr?: string
  iconDescStr?: string
  fetchingCurrentModels?: boolean
  onCopyGuide: (kindKey: string, cmd: string) => void
  onRecheckAgents: () => void
  onPreviewKind: (k: StartableAgentKind) => void
  onSearchAllHarnesses: () => void
  onRefreshKind: (k: StartableAgentKind) => void
  onSelectAgyTransport: (mode: AgyTransportMode) => void
  onOpenCorraldSetup: () => void
  onCommit: (next: { kind: StartableAgentKind; modelChoice: string; customModel?: string }) => void
  onOpenChange?: (open: boolean) => void
}

type PopoverPos = {
  left: number
  top?: number
  bottom?: number
  width: number
  maxHeight: number
  compact: boolean
}

const EMPTY_CATALOG: HarnessModelCatalogEntry = {
  models: [],
  source: 'none',
  canRefresh: false,
  loading: false,
  refreshing: false,
  failed: false,
  notice: '',
}

function isNarrowSheetViewport(): boolean {
  if (typeof window === 'undefined') return false
  if (
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(max-width: 599.98px), (max-height: 500px)').matches
  ) {
    return true
  }
  const vv = window.visualViewport
  const vh = vv && Number.isFinite(vv.height) && vv.height > 0 ? vv.height : window.innerHeight
  return window.innerWidth < 600 || vh <= 500
}

function resolvePreviewHostModel(
  previewKind: StartableAgentKind,
  launchInfo: AgentLaunchInfoResponse | null | undefined,
  models: readonly AgentModelChoice[],
): { display: string; iconArg: string } {
  const info = launchInfo?.models?.[previewKind]
  const raw = (info?.model ?? '').trim()
  const isValid = !!raw && raw.toLowerCase() !== 'default' && raw.toLowerCase() !== 'auto'
  const matched = isValid ? matchHostConfigModel(models, raw)?.choice ?? null : null
  const display =
    previewKind === 'claude'
      ? isValid
        ? (() => {
            const fmt = formatClaudeModelDisplay(raw)
            if (fmt !== raw) return fmt
            return matched ? matched.label || matched.value : raw
          })()
        : ''
      : matched
        ? previewKind === 'opencode'
          ? openCodeDisplayModelName(matched)
          : matched.label || matched.value
        : isValid
          ? raw
          : ''
  const iconArg = previewKind === 'claude' ? raw : matched ? matched.value : raw
  return { display, iconArg }
}

interface SearchHit {
  kind: StartableAgentKind
  value: string
  label: string
  slugHint: string
  iconArg: string
  iconDesc: string
  metaNote: string
}

export function NewAgentHarnessModelPicker({
  kind,
  installedCount,
  modelChoice,
  customModel,
  disabled,
  inSession,
  parent,
  effectiveHostAgents,
  unknownKindSet,
  launchInfo,
  catalogs,
  agyTransport,
  acpAvailability,
  otherHostHasAcp,
  acpSetupAction,
  canOpenCorraldSetup,
  recheckingAgents,
  recheckErr,
  activeHostId,
  copiedGuide,
  triggerTitle,
  closedModelText,
  closedEffortText,
  effortVisible,
  effortDisabled,
  effortDisabledReason,
  effortChoice = '',
  effortOptions,
  onSelectEffort,
  agySandbox = true,
  onToggleAgySandbox,
  acpUnavailableText,
  acpSetupBtnLabel,
  iconModelStr,
  iconDescStr,
  fetchingCurrentModels,
  onCopyGuide,
  onRecheckAgents,
  onPreviewKind,
  onSearchAllHarnesses,
  onRefreshKind,
  onSelectAgyTransport,
  onOpenCorraldSetup,
  onCommit,
  onOpenChange,
}: NewAgentHarnessModelPickerProps) {
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, '')
  const popId = `hm-pop-${uid}`

  const [open, setOpen] = useState(false)
  const [sheetMode, setSheetMode] = useState(false)
  const [mobileStep, setMobileStep] = useState<'models' | 'harnesses'>('models')
  const [previewKind, setPreviewKind] = useState<StartableAgentKind>(kind)
  const [searchQuery, setSearchQuery] = useState('')
  const [customOpen, setCustomOpen] = useState(false)
  const [customDraft, setCustomDraft] = useState('')
  const [popPos, setPopPos] = useState<PopoverPos | null>(null)

  const triggerRef = useRef<HTMLButtonElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLInputElement>(null)
  const customInputRef = useRef<HTMLInputElement>(null)
  const railRefs = useRef<Partial<Record<StartableAgentKind, HTMLButtonElement | null>>>({})
  const modelsListRef = useRef<HTMLDivElement>(null)
  const hoverTimerRef = useRef<number | null>(null)
  const lastRailPtrRef = useRef<{ x: number; y: number; t: number } | null>(null)
  const movingRightRef = useRef(false)
  const searchFetchedRef = useRef(false)

  const clearHoverTimer = useCallback(() => {
    if (hoverTimerRef.current !== null) {
      window.clearTimeout(hoverTimerRef.current)
      hoverTimerRef.current = null
    }
  }, [])

  useEffect(() => () => clearHoverTimer(), [clearHoverTimer])

  const closePicker = useCallback(
    (refocus = false) => {
      clearHoverTimer()
      setOpen(false)
      setPopPos(null)
      setSearchQuery('')
      setCustomOpen(false)
      searchFetchedRef.current = false
      onOpenChange?.(false)
      if (refocus) {
        const closingPop = popRef.current
        const trig = triggerRef.current
        if (trig && trig.isConnected) {
          trig.focus()
        }
        queueMicrotask(() => {
          const nextTrig = triggerRef.current
          if (!nextTrig || !nextTrig.isConnected) return
          const active = typeof document !== 'undefined' ? document.activeElement : null
          const insideClosingPop = !!(active && closingPop && closingPop.contains(active))
          if (
            !active ||
            !active.isConnected ||
            active === document.body ||
            active === document.documentElement ||
            insideClosingPop
          ) {
            nextTrig.focus()
          }
        })
      }
    },
    [clearHoverTimer, onOpenChange],
  )

  const openPicker = useCallback(() => {
    if (disabled) return
    const narrow = isNarrowSheetViewport()
    setSheetMode(narrow)
    setMobileStep('models')
    setPreviewKind(kind)
    setSearchQuery('')
    setCustomOpen(modelChoice === CUSTOM_MODEL_VALUE)
    setCustomDraft(customModel)
    searchFetchedRef.current = false
    setOpen(true)
    onOpenChange?.(true)
    onPreviewKind(kind)
  }, [disabled, kind, modelChoice, customModel, onOpenChange, onPreviewKind])

  const selectPreviewKind = useCallback(
    (nextK: StartableAgentKind) => {
      clearHoverTimer()
      setPreviewKind(nextK)
      setCustomOpen(nextK === kind && modelChoice === CUSTOM_MODEL_VALUE)
      setCustomDraft(nextK === kind ? customModel : '')
      onPreviewKind(nextK)
    },
    [clearHoverTimer, kind, modelChoice, customModel, onPreviewKind],
  )

  const commitSelection = useCallback(
    (targetKind: StartableAgentKind, nextModel: string, nextCustom?: string) => {
      closePicker(true)
      onCommit({
        kind: targetKind,
        modelChoice: nextModel,
        ...(nextCustom !== undefined ? { customModel: nextCustom } : {}),
      })
    },
    [closePicker, onCommit],
  )

  // Focus search input when opening on desktop or with hardware keyboard (never force-pop iPad soft keyboard on touch tap)
  useEffect(() => {
    if (!open || sheetMode) return
    if (!keysInUse() && isCoarse()) return
    const frame = requestAnimationFrame(() => {
      if (modelChoice === CUSTOM_MODEL_VALUE && customOpen) {
        customInputRef.current?.focus({ preventScroll: true })
      } else {
        searchRef.current?.focus({ preventScroll: true })
      }
    })
    return () => cancelAnimationFrame(frame)
  }, [open, sheetMode]) // eslint-disable-line react-hooks/exhaustive-deps

  // Trigger cross-harness model fetch once the user starts searching
  useEffect(() => {
    if (!open) return
    if (searchQuery.trim() !== '' && !searchFetchedRef.current) {
      searchFetchedRef.current = true
      onSearchAllHarnesses()
    }
  }, [open, searchQuery, onSearchAllHarnesses])

  // Position desktop/tablet popover, clamp to visualViewport, auto-flip above/below, listen to visualViewport & passive ancestor scrollParents
  useEffect(() => {
    if (!open) return
    const updatePos = () => {
      if (sheetMode) return
      const trig = triggerRef.current
      if (!trig) return
      const rect = trig.getBoundingClientRect()
      const vv = window.visualViewport
      const vl = vv && Number.isFinite(vv.offsetLeft) ? vv.offsetLeft : 0
      const vt = vv && Number.isFinite(vv.offsetTop) ? vv.offsetTop : 0
      const vw = vv && Number.isFinite(vv.width) && vv.width > 0 ? vv.width : window.innerWidth
      const vh = vv && Number.isFinite(vv.height) && vv.height > 0 ? vv.height : window.innerHeight
      const vr = vl + vw
      const vb = Math.min(vt + vh, window.innerHeight - 32)
      // Stay strictly within enclosing draft split-pane so the popover never crosses a split divider.
      const paneEl = trig.closest('.new-agent-draft-pane') as HTMLElement | null
      const paneRect = paneEl ? paneEl.getBoundingClientRect() : null
      const boundLeft = paneRect ? Math.max(vl, paneRect.left) : vl
      const boundRight = paneRect ? Math.min(vr, paneRect.right) : vr
      const boundW = Math.max(260, boundRight - boundLeft)
      const compact = Boolean(paneRect && boundW < 440)
      const width = Math.min(512, Math.max(260, boundW - 24))
      const left = Math.max(boundLeft + 12, Math.min(rect.left, boundRight - width - 12))
      const rawAbove = Math.max(0, rect.top - vt - 12)
      const rawBelow = Math.max(0, vb - rect.bottom - 12)
      if (rawBelow >= 360 || rawBelow >= rawAbove) {
        const maxHeight = Math.max(140, Math.min(480, rawBelow - 6))
        const top = Math.max(vt + 12, Math.min(vb - Math.min(maxHeight, 140) - 12, rect.bottom + 6))
        setPopPos({
          left,
          top,
          width,
          maxHeight,
          compact,
        })
      } else {
        const maxHeight = Math.max(140, Math.min(480, rawAbove - 6))
        const bottom = Math.max(window.innerHeight - vb + 12, window.innerHeight - rect.top + 6)
        setPopPos({
          left,
          bottom,
          width,
          maxHeight,
          compact,
        })
      }
    }
    updatePos()
    const onPointerDown = (ev: PointerEvent) => {
      const target = ev.target as Node | null
      if (!target) return
      if (triggerRef.current?.contains(target)) return
      if (popRef.current?.contains(target)) return
      closePicker(false)
    }
    const onWinKeyDown = (ev: globalThis.KeyboardEvent) => {
      if (ev.isComposing || ev.keyCode === 229) return
      if (ev.key === 'Escape') {
        ev.preventDefault()
        ev.stopPropagation()
        if (customOpen) {
          setCustomOpen(false)
          return
        }
        closePicker(true)
      }
    }
    const scrollParents: HTMLElement[] = []
    let curEl: HTMLElement | null = triggerRef.current?.parentElement ?? null
    while (curEl) {
      scrollParents.push(curEl)
      curEl = curEl.parentElement
    }
    const vv = window.visualViewport
    window.addEventListener('resize', updatePos)
    window.addEventListener('scroll', updatePos)
    vv?.addEventListener('resize', updatePos)
    vv?.addEventListener('scroll', updatePos)
    for (const sp of scrollParents) sp.addEventListener('scroll', updatePos, { passive: true })
    document.addEventListener('pointerdown', onPointerDown, true)
    window.addEventListener('keydown', onWinKeyDown, true)
    return () => {
      window.removeEventListener('resize', updatePos)
      window.removeEventListener('scroll', updatePos)
      vv?.removeEventListener('resize', updatePos)
      vv?.removeEventListener('scroll', updatePos)
      for (const sp of scrollParents) sp.removeEventListener('scroll', updatePos)
      document.removeEventListener('pointerdown', onPointerDown, true)
      window.removeEventListener('keydown', onWinKeyDown, true)
    }
  }, [open, sheetMode, customOpen, closePicker])

  const closedFamily = modelMark(iconModelStr, iconDescStr)?.id
  const showDualModelIcon = shouldShowDualModelGlyph(kind, closedFamily)

  const previewCatalog = catalogs[previewKind] ?? EMPTY_CATALOG
  const previewLaunchModel = launchInfo?.models?.[previewKind]
  const previewHostModel = useMemo(
    () => resolvePreviewHostModel(previewKind, launchInfo, previewCatalog.models),
    [previewKind, launchInfo, previewCatalog.models],
  )
  const previewHostFamily = previewHostModel.display
    ? modelMark(previewHostModel.iconArg, previewHostModel.display)?.id
    : undefined
  const previewMissing =
    effectiveHostAgents?.[previewKind] === 'missing' || effectiveHostAgents?.[previewKind] === 'broken'
  const previewInstallGuide = AGENT_INSTALL_GUIDES.find((g) => g.kind === previewKind)

  const trimmedQuery = searchQuery.trim()
  const isSearching = trimmedQuery.length > 0

  const searchGroups = useMemo(() => {
    if (!isSearching) return []
    const toks = trimmedQuery.toLowerCase().split(/\s+/).filter(Boolean)
    const groups: { kind: StartableAgentKind; missing: boolean; hits: SearchHit[] }[] = []
    for (const k of STARTABLE_AGENT_KINDS) {
      const missing = effectiveHostAgents?.[k] === 'missing' || effectiveHostAgents?.[k] === 'broken'
      const harnessName = t(`newAgent.kind.${k}`)
      const cat = catalogs[k] ?? EMPTY_CATALOG
      const kLaunchModel = launchInfo?.models?.[k]
      const hits: SearchHit[] = []
      for (const m of cat.models) {
        const display = k === 'opencode' ? openCodeDisplayModelName(m) : m.label || m.value
        const aliasMap =
          k === 'claude'
            ? resolveClaudeAliasModel(m.value, kLaunchModel?.alias_models, kLaunchModel?.alias_targets)
            : null
        const isMapped = !!aliasMap?.mappedByEnv
        const actualDisp = isMapped ? formatClaudeModelDisplay(aliasMap!.actualModel) : ''
        const iconArg = isMapped ? aliasMap!.actualModel : k === 'opencode' ? m.value : display
        const iconDesc = isMapped ? actualDisp : k === 'opencode' ? display : m.value
        const familyName = modelMark(iconArg, iconDesc)?.name ?? ''
        const ocGroup = k === 'opencode' ? openCodeGroupInfo(m.value)?.title ?? '' : ''
        const hay = `${harnessName} ${k} ${display} ${m.value} ${m.desc ?? ''} ${(m.aliases ?? []).join(' ')} ${familyName} ${ocGroup} ${actualDisp}`.toLowerCase()
        if (toks.every((tok) => hay.includes(tok))) {
          hits.push({
            kind: k,
            value: m.value,
            label: display,
            slugHint: m.value !== display ? m.value : '',
            iconArg,
            iconDesc,
            metaNote: isMapped ? t('newAgent.modelRunsActual', { model: actualDisp }) : '',
          })
        }
      }
      // Also match the harness itself (host default) if the query matches the harness name
      const harnessHay = `${harnessName} ${k} ${t('newAgent.hmFollowHost')} ${t('newAgent.hmDefaultTag')}`.toLowerCase()
      if (hits.length === 0 && !missing && toks.every((tok) => harnessHay.includes(tok))) {
        const hm = resolvePreviewHostModel(k, launchInfo, cat.models)
        hits.push({
          kind: k,
          value: '',
          label: hm.display || t('newAgent.hmFollowHost'),
          slugHint: hm.display ? t('newAgent.hmDefaultTag') : '',
          iconArg: hm.iconArg,
          iconDesc: hm.display,
          metaNote: t('newAgent.hmDefaultTag'),
        })
      }
      if (hits.length > 0) {
        groups.push({ kind: k, missing, hits })
      }
    }
    return groups
  }, [isSearching, trimmedQuery, effectiveHostAgents, catalogs, launchInfo])

  const customDraftTrimmed = customDraft.trim()
  const customDraftInvalid = customDraftTrimmed !== '' && !isValidStartupModel(customDraftTrimmed)
  const canUseSearchAsCustom = isSearching && !previewMissing && isValidStartupModel(trimmedQuery)

  const focusModelRow = (mode: 'active' | 'first' | 'delta', delta = 0, fromEl?: HTMLElement | null) => {
    const list = modelsListRef.current
    if (!list) return false
    const rows = Array.from(list.querySelectorAll<HTMLButtonElement>('button.new-agent-hm-model-row:not(:disabled)'))
    if (rows.length === 0) return false
    if (mode === 'first') {
      rows[0].focus()
      return true
    }
    if (mode === 'active') {
      const act = rows.find((r) => r.classList.contains('is-active')) ?? rows[0]
      act.focus()
      return true
    }
    const idx = fromEl ? rows.indexOf(fromEl as HTMLButtonElement) : -1
    const nextIdx =
      idx < 0
        ? delta >= 0
          ? 0
          : rows.length - 1
        : Math.max(0, Math.min(rows.length - 1, idx + delta))
    rows[nextIdx]?.focus()
    return true
  }

  const handleRailPointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const now = Date.now()
    const prev = lastRailPtrRef.current
    if (prev && now - prev.t < 140) {
      const dx = e.clientX - prev.x
      const dy = e.clientY - prev.y
      movingRightRef.current = dx > 4 && Math.abs(dx) > Math.abs(dy)
    } else {
      movingRightRef.current = false
    }
    lastRailPtrRef.current = { x: e.clientX, y: e.clientY, t: now }
  }

  const handleRailItemPointerEnter = (k: StartableAgentKind) => {
    if (k === previewKind) return
    clearHoverTimer()
    const delay = movingRightRef.current ? 180 : 140
    hoverTimerRef.current = window.setTimeout(() => {
      hoverTimerRef.current = null
      selectPreviewKind(k)
    }, delay)
  }

  const handleRailKeyDown = (e: ReactKeyboardEvent<HTMLButtonElement>, idx: number) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return
    if (e.key === 'Enter') {
      e.preventDefault()
      e.stopPropagation()
      selectPreviewKind(STARTABLE_AGENT_KINDS[idx])
      focusModelRow('active')
      return
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      e.stopPropagation()
      let nextIdx = idx
      if (e.key === 'ArrowDown') nextIdx = (idx + 1) % STARTABLE_AGENT_KINDS.length
      else if (e.key === 'ArrowUp') nextIdx = (idx - 1 + STARTABLE_AGENT_KINDS.length) % STARTABLE_AGENT_KINDS.length
      else if (e.key === 'Home') nextIdx = 0
      else if (e.key === 'End') nextIdx = STARTABLE_AGENT_KINDS.length - 1
      const nextK = STARTABLE_AGENT_KINDS[nextIdx]
      selectPreviewKind(nextK)
      railRefs.current[nextK]?.focus()
      return
    }
    if (e.key === 'ArrowRight' || (e.key === 'Tab' && !e.shiftKey)) {
      if (focusModelRow('active')) {
        e.preventDefault()
        e.stopPropagation()
      }
    }
  }

  const handleModelRowKeyDown = (e: ReactKeyboardEvent<HTMLButtonElement>) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      e.stopPropagation()
      focusModelRow('delta', 1, e.currentTarget)
      return
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault()
      e.stopPropagation()
      focusModelRow('delta', -1, e.currentTarget)
      return
    }
    if (e.key === 'ArrowLeft' && !sheetMode && !isSearching) {
      e.preventDefault()
      e.stopPropagation()
      railRefs.current[previewKind]?.focus()
      return
    }
    if (e.key === 'Enter') {
      e.stopPropagation()
    }
  }

  const handlePopoverKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return
    if (e.key === 'Enter') {
      // Never allow Enter or Ctrl/Cmd+Enter inside the open picker to bubble up and submit the outer form
      e.stopPropagation()
      if (e.ctrlKey || e.metaKey) {
        e.preventDefault()
      }
    }
  }

  const applyCustomModel = () => {
    if (!customDraftTrimmed || customDraftInvalid) return
    commitSelection(previewKind, CUSTOM_MODEL_VALUE, customDraftTrimmed)
  }

  const renderRefreshButton = () => {
    const canRef = previewCatalog.canRefresh || previewCatalog.failed
    const spinning = previewCatalog.refreshing || previewCatalog.loading
    const label = t(
      spinning
        ? 'newAgent.modelRefreshing'
        : previewCatalog.failed
          ? 'newAgent.modelRetry'
          : 'newAgent.modelRefresh',
    )
    return (
      <button
        type="button"
        className="new-agent-model-refresh new-agent-hm-refresh"
        aria-label={label}
        title={label}
        disabled={spinning || disabled || (!canRef && previewCatalog.models.length === 0 && !activeHostId)}
        onClick={() => onRefreshKind(previewKind)}
      >
        <RotateCw size={13.5} className={spinning ? 'spin' : undefined} aria-hidden="true" />
      </button>
    )
  }

  const renderSearchHeader = () => (
    <div className="new-agent-hm-search">
      <Search size={14} className="new-agent-hm-search-ic" aria-hidden="true" />
      <input
        ref={searchRef}
        type="text"
        className="new-agent-hm-search-input"
        value={searchQuery}
        placeholder={t('newAgent.hmSearchPlaceholder')}
        aria-label={t('newAgent.hmSearchPlaceholder')}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        onChange={(e) => setSearchQuery(e.target.value)}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing || e.keyCode === 229) return
          if (e.key === 'ArrowDown') {
            e.preventDefault()
            e.stopPropagation()
            focusModelRow('first')
            return
          }
          if (e.key === 'Enter') {
            e.preventDefault()
            e.stopPropagation()
            if (isSearching) {
              const firstHit = searchGroups.find((g) => !g.missing)?.hits[0]
              if (firstHit) {
                commitSelection(firstHit.kind, firstHit.value)
              } else if (canUseSearchAsCustom) {
                commitSelection(previewKind, CUSTOM_MODEL_VALUE, trimmedQuery)
              }
            }
          }
        }}
      />
      {searchQuery && (
        <button
          type="button"
          className="icon-btn new-agent-hm-search-clear"
          aria-label={t('common.close')}
          onClick={() => {
            setSearchQuery('')
            searchRef.current?.focus()
          }}
        >
          <X size={13} aria-hidden="true" />
        </button>
      )}
      {!sheetMode && renderRefreshButton()}
    </div>
  )

  const renderSearchResults = () => {
    const searchMaxH = !sheetMode && popPos && popPos.maxHeight < 402 ? Math.max(100, popPos.maxHeight - 42) : undefined
    return (
    <div ref={modelsListRef} className="new-agent-hm-search-results" style={searchMaxH !== undefined ? { maxHeight: searchMaxH } : undefined}>
      {searchGroups.length === 0 && !canUseSearchAsCustom ? (
        <p className="new-agent-hm-empty">{t('newAgent.hmNoResults')}</p>
      ) : (
        <>
          {searchGroups.map((g) => (
            <div key={g.kind} className="new-agent-hm-search-group">
              <div className="new-agent-hm-search-group-head">
                <AgentGlyph program={g.kind} size={13.5} />
                <span>{t(`newAgent.kind.${g.kind}`)}</span>
                {g.missing && <span className="new-agent-hm-tag">{t('newAgent.hmNotInstalledTag')}</span>}
              </div>
              {g.hits.map((hit) => {
                const isActive = kind === hit.kind && modelChoice === hit.value
                return (
                  <button
                    key={`${hit.kind}:${hit.value}`}
                    type="button"
                    className={'new-agent-hm-model-row' + (isActive ? ' is-active' : '')}
                    disabled={g.missing}
                    onKeyDown={handleModelRowKeyDown}
                    onClick={() => commitSelection(hit.kind, hit.value)}
                  >
                    <span className="new-agent-hm-model-row-left">
                      <ModelGlyph model={hit.iconArg} desc={hit.iconDesc} size={14.5} className="convo-model-ic new-agent-hm-row-ic" />
                      <span className="new-agent-hm-model-row-main">
                        <span className="new-agent-hm-model-row-name">{hit.label}</span>
                        {hit.slugHint && <span className="new-agent-hm-model-sub">{hit.slugHint}</span>}
                      </span>
                    </span>
                    <span className="new-agent-hm-model-row-trail">
                      {hit.metaNote && <span className="new-agent-hm-tag">{hit.metaNote}</span>}
                      {isActive && <Check size={14} className="new-agent-hm-check" aria-hidden="true" />}
                    </span>
                  </button>
                )
              })}
            </div>
          ))}
          {canUseSearchAsCustom && (
            <div className="new-agent-hm-search-custom">
              <button
                type="button"
                className="new-agent-hm-model-row is-custom-search"
                onKeyDown={handleModelRowKeyDown}
                onClick={() => commitSelection(previewKind, CUSTOM_MODEL_VALUE, trimmedQuery)}
              >
                <span className="new-agent-hm-model-row-left">
                  <Plus size={14} className="new-agent-hm-row-ic" aria-hidden="true" />
                  <span className="new-agent-hm-model-row-name">
                    {t('newAgent.hmUseCustomSearch', {
                      model: trimmedQuery,
                      agent: t(`newAgent.kind.${previewKind}`),
                    })}
                  </span>
                </span>
              </button>
            </div>
          )}
        </>
      )}
    </div>
    )
  }

  const renderModelsColumn = () => {
    if (previewMissing) {
      return (
        <div className="new-agent-hm-models">
          <div className="new-agent-hm-missing-card" role="status">
            <div className="new-agent-hm-missing-head">
              <AgentGlyph program={previewKind} size={18} />
              <span className="new-agent-hm-missing-title">
                {t('newAgent.hmNotInstalled', { agent: t(`newAgent.kind.${previewKind}`) })}
              </span>
            </div>
            <p className="hint">{t('newAgent.installOnServerHint')}</p>
            {previewInstallGuide && (
              <div className="access-tier-cmd-box">
                <code>{previewInstallGuide.cmd}</code>
                <button
                  type="button"
                  className="btn access-tier-copy"
                  aria-label={copiedGuide === previewKind ? t('common.copied') : t('common.copy')}
                  onClick={() => onCopyGuide(previewKind, previewInstallGuide.cmd)}
                >
                  {copiedGuide === previewKind ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                </button>
              </div>
            )}
            {recheckErr && (
              <p className="err" role="alert">
                {recheckErr}
              </p>
            )}
            <div className="new-agent-hm-missing-acts">
              <button
                type="button"
                className="btn btn-sm"
                disabled={!activeHostId || recheckingAgents}
                onClick={onRecheckAgents}
              >
                <RefreshCw size={13} className={recheckingAgents ? 'herdr-install-spin' : undefined} aria-hidden="true" />
                <span>{recheckingAgents ? t('hostCaps.checking') : t('newAgent.recheck')}</span>
              </button>
            </div>
          </div>
        </div>
      )
    }

    const followActive = kind === previewKind && modelChoice === ''
    const showAgyRuntimeFooter = previewKind === 'agy' && !parent && !inSession

    const renderModelButton = (m: AgentModelChoice) => {
      const display = previewKind === 'opencode' ? openCodeDisplayModelName(m) : m.label || m.value
      const autoNote = previewKind === 'devin' && m.value.toLowerCase() === 'adaptive' ? t('newAgent.modelAutoSelect') : ''
      const aliasMap =
        previewKind === 'claude'
          ? resolveClaudeAliasModel(m.value, previewLaunchModel?.alias_models, previewLaunchModel?.alias_targets)
          : null
      const isMapped = !!aliasMap?.mappedByEnv
      const actualDisp = isMapped ? formatClaudeModelDisplay(aliasMap!.actualModel) : ''
      const runsNote = isMapped ? t('newAgent.modelRunsActual', { model: actualDisp }) : ''
      const metaNote = runsNote || autoNote
      const isActive = kind === previewKind && modelChoice === m.value
      const rowIconArg = isMapped ? aliasMap!.actualModel : previewKind === 'opencode' ? m.value : display
      const rowIconDesc = isMapped ? actualDisp : previewKind === 'opencode' ? display : m.value
      const rowTitle = isMapped
        ? `${display} — ${t('newAgent.modelRunsActual', { model: aliasMap!.actualModel })} (${aliasMap!.envVar})`
        : m.label && m.label !== m.value
          ? `${display} (${m.value})`
          : display
      return (
        <button
          key={m.value}
          type="button"
          className={'new-agent-hm-model-row' + (isActive ? ' is-active' : '')}
          title={rowTitle}
          onKeyDown={handleModelRowKeyDown}
          onClick={() => commitSelection(previewKind, m.value)}
        >
          <span className="new-agent-hm-model-row-left">
            <ModelGlyph model={rowIconArg} desc={rowIconDesc} size={14.5} className="convo-model-ic new-agent-hm-row-ic" />
            <span className="new-agent-hm-model-row-name">{display}</span>
          </span>
          <span className="new-agent-hm-model-row-trail">
            {metaNote && <span className="new-agent-hm-tag">{metaNote}</span>}
            {isActive && <Check size={14} className="new-agent-hm-check" aria-hidden="true" />}
          </span>
        </button>
      )
    }

    const renderModelsBody = () => {
      if (previewCatalog.loading && previewCatalog.models.length === 0) {
        return (
          <div className="new-agent-hm-loading">
            <RotateCw size={14} className="spin" aria-hidden="true" />
            <span>{t('newAgent.modelFetching')}</span>
          </div>
        )
      }
      if (previewCatalog.models.length === 0) return null
      if (previewKind === 'opencode') {
        const grouped: { key: string; title: string; items: AgentModelChoice[] }[] = []
        const byKey = new Map<string, { key: string; title: string; items: AgentModelChoice[] }>()
        const ungrouped: AgentModelChoice[] = []
        for (const m of previewCatalog.models) {
          const info = openCodeGroupInfo(m.value)
          if (!info) {
            ungrouped.push(m)
            continue
          }
          let g = byKey.get(info.key)
          if (!g) {
            g = { key: info.key, title: info.title, items: [] }
            byKey.set(info.key, g)
            grouped.push(g)
          }
          g.items.push(m)
        }
        return (
          <>
            {grouped.map((g) => (
              <div key={g.key} className="new-agent-hm-group">
                <div className="new-agent-hm-sec-label">{g.title}</div>
                {g.items.map(renderModelButton)}
              </div>
            ))}
            {ungrouped.length > 0 && ungrouped.map(renderModelButton)}
          </>
        )
      }
      return (
        <>
          {previewCatalog.source === 'fallback' && (
            <div className="new-agent-hm-sec-label">{t('newAgent.modelSourceFallback')}</div>
          )}
          {previewCatalog.models.map(renderModelButton)}
        </>
      )
    }

    return (
      <div className="new-agent-hm-models" onPointerEnter={clearHoverTimer}>
        <div ref={modelsListRef} className="new-agent-hm-models-list">
          {!sheetMode && (
            <div className="new-agent-hm-sec-label">
              {t('newAgent.hmModelsHeading', { agent: t(`newAgent.kind.${previewKind}`) })}
            </div>
          )}
          <button
            type="button"
            className={'new-agent-hm-model-row is-follow' + (followActive ? ' is-active' : '')}
            onKeyDown={handleModelRowKeyDown}
            onClick={() => commitSelection(previewKind, '')}
          >
            <span className="new-agent-hm-model-row-left">
              {previewHostFamily ? (
                <ModelGlyph
                  model={previewHostModel.iconArg}
                  desc={previewHostModel.display}
                  size={14.5}
                  className="convo-model-ic new-agent-hm-row-ic"
                />
              ) : (
                <Sparkles size={14} className="new-agent-hm-sparkles" aria-hidden="true" />
              )}
              <span className="new-agent-hm-model-row-main">
                <span className="new-agent-hm-model-row-name">{t('newAgent.hmFollowHost')}</span>
                {previewHostModel.display && (
                  <span className="new-agent-hm-model-sub">
                    {t('newAgent.hmFollowHostSub', { model: previewHostModel.display })}
                  </span>
                )}
              </span>
            </span>
            <span className="new-agent-hm-model-row-trail">
              <span className="new-agent-hm-tag">{t('newAgent.hmDefaultTag')}</span>
              {followActive && <Check size={14} className="new-agent-hm-check" aria-hidden="true" />}
            </span>
          </button>

          <div className="new-agent-hm-divider" role="separator" />
          {renderModelsBody()}
          {previewCatalog.notice && (
            <p className="new-agent-hm-notice" role="status">
              {previewCatalog.notice}
            </p>
          )}
        </div>

        <div className="new-agent-hm-footer">
          {previewKind === kind && effortVisible && (
            <div className="new-agent-hm-effort-row" data-effort-disabled={effortDisabled ? '1' : undefined}>
              <span className="new-agent-hm-runtime-label">{t('newAgent.thinkingPrefix')}</span>
              {effortDisabled ? (
                <span className="new-agent-hm-effort-disabled">{effortDisabledReason || t('newAgent.effortUnsupported')}</span>
              ) : (
                <div className="new-agent-hm-seg-mini" role="radiogroup" aria-label={t('newAgent.effort')}>
                  {(effortOptions ?? []).map((opt) => (
                    <button
                      key={opt.value || '__default__'}
                      type="button"
                      role="radio"
                      aria-checked={effortChoice === opt.value}
                      data-effort-val={opt.value}
                      className={'new-agent-hm-seg-btn' + (effortChoice === opt.value ? ' is-on' : '')}
                      disabled={disabled || effortDisabled}
                      onClick={() => onSelectEffort?.(opt.value)}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              )}
            </div>
          )}
          {showAgyRuntimeFooter && (
            <>
              <div className="new-agent-hm-runtime-row">
                <span className="new-agent-hm-runtime-label">{t('newAgent.runtimePrefix')}</span>
                <div className="new-agent-hm-seg-mini" role="radiogroup" aria-label={t('newAgent.runtimePrefix')}>
                  <button
                    type="button"
                    role="radio"
                    aria-checked={agyTransport === 'terminal'}
                    className={'new-agent-hm-seg-btn' + (agyTransport === 'terminal' ? ' is-on' : '')}
                    disabled={disabled}
                    onClick={() => onSelectAgyTransport('terminal')}
                  >
                    {t('newAgent.runtimeVal.terminal')}
                  </button>
                  <button
                    type="button"
                    role="radio"
                    aria-checked={agyTransport === 'acp'}
                    className={'new-agent-hm-seg-btn' + (agyTransport === 'acp' ? ' is-on' : '')}
                    disabled={disabled || (!acpAvailability.available && !otherHostHasAcp && !(acpSetupAction && canOpenCorraldSetup))}
                    onClick={() => {
                      if (acpAvailability.available || otherHostHasAcp) {
                        onSelectAgyTransport('acp')
                      } else if (acpSetupAction && canOpenCorraldSetup) {
                        closePicker(false)
                        onOpenCorraldSetup()
                      }
                    }}
                  >
                    {t('newAgent.runtimeVal.acp')}
                  </button>
                </div>
              </div>
              {onToggleAgySandbox && (
                <label className="check new-agent-hm-sandbox-row">
                  <input
                    type="checkbox"
                    checked={agySandbox}
                    disabled={disabled}
                    onChange={(e) => onToggleAgySandbox(e.target.checked)}
                  />
                  <span>{t(agyTransport === 'acp' ? 'newAgent.agyAcpSandbox' : 'newAgent.agySandbox')}</span>
                </label>
              )}
              {!acpAvailability.available && acpUnavailableText && (
                <div className="new-agent-hm-acp-note" role="status">
                  <span>{acpUnavailableText}</span>
                  {acpSetupAction && canOpenCorraldSetup && acpSetupBtnLabel && (
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={disabled}
                      onClick={() => {
                        closePicker(false)
                        onOpenCorraldSetup()
                      }}
                    >
                      {acpSetupBtnLabel}
                    </button>
                  )}
                </div>
              )}
            </>
          )}

          {customOpen ? (
            <div className="new-agent-hm-custom-editor">
              <input
                ref={customInputRef}
                type="text"
                className="input new-agent-model-custom"
                value={customDraft}
                maxLength={128}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                aria-invalid={customDraftInvalid || undefined}
                aria-describedby={customDraftInvalid ? 'new-agent-model-error' : undefined}
                placeholder={t('newAgent.modelInputPlaceholder')}
                onChange={(e) => setCustomDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.nativeEvent.isComposing || e.keyCode === 229) return
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    e.stopPropagation()
                    applyCustomModel()
                  } else if (e.key === 'Escape') {
                    e.preventDefault()
                    e.stopPropagation()
                    setCustomOpen(false)
                  }
                }}
              />
              {customDraftInvalid && (
                <p id="new-agent-model-error" className="err new-agent-field-err" role="alert">
                  {t('newAgent.invalidModelHint')}
                </p>
              )}
              <div className="new-agent-hm-custom-acts">
                <button type="button" className="btn btn-sm" onClick={() => setCustomOpen(false)}>
                  {t('common.cancel')}
                </button>
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={!customDraftTrimmed || customDraftInvalid}
                  onClick={applyCustomModel}
                >
                  {t('newAgent.hmApplyCustom')}
                </button>
              </div>
            </div>
          ) : (
            <button
              type="button"
              className="new-agent-hm-custom-btn"
              onClick={() => {
                setCustomOpen(true)
                requestAnimationFrame(() => customInputRef.current?.focus())
              }}
            >
              <Plus size={13} aria-hidden="true" />
              <span>{t('newAgent.hmCustomModel')}</span>
            </button>
          )}
        </div>
      </div>
    )
  }

  const renderDesktopPopover = () => {
    if (!popPos) return null
    const compact = popPos.compact
    const colMaxH = popPos.maxHeight < 380 ? Math.max(100, popPos.maxHeight - (compact ? 84 : 42)) : undefined
    return createPortal(
      <div
        ref={popRef}
        id={popId}
        role="dialog"
        aria-label={t('newAgent.hmPickerLabel')}
        className={'new-agent-hm-pop term-vars ' + (isDark() ? 'dark' : 'light') + (compact ? ' is-compact' : '')}
        style={{
          left: popPos.left,
          width: popPos.width,
          maxHeight: popPos.maxHeight,
          ...(popPos.top !== undefined ? { top: popPos.top } : {}),
          ...(popPos.bottom !== undefined ? { bottom: popPos.bottom } : {}),
        }}
        onKeyDown={handlePopoverKeyDown}
      >
        {compact && (
          <div className="new-agent-hm-compact-head">
            {mobileStep === 'models' ? (
              <button
                type="button"
                className="new-agent-hm-sheet-back"
                onClick={() => {
                  setSearchQuery('')
                  setMobileStep('harnesses')
                }}
              >
                <ChevronLeft size={15} aria-hidden="true" />
                <AgentGlyph program={previewKind} size={14} />
                <span>{t(`newAgent.kind.${previewKind}`)}</span>
              </button>
            ) : (
              <span className="new-agent-hm-sheet-title">{t('newAgent.hmChooseHarness')}</span>
            )}
          </div>
        )}
        {renderSearchHeader()}
        {isSearching ? (
          renderSearchResults()
        ) : compact ? (
          mobileStep === 'harnesses' ? (
            <div className="new-agent-hm-sheet-harnesses" style={colMaxH !== undefined ? { maxHeight: colMaxH } : undefined}>
              {STARTABLE_AGENT_KINDS.map((k) => {
                const isCommitted = k === kind
                const isMissing = effectiveHostAgents?.[k] === 'missing' || effectiveHostAgents?.[k] === 'broken'
                return (
                  <button
                    key={k}
                    type="button"
                    className={
                      'new-agent-hm-sheet-harness-row' +
                      (isCommitted ? ' is-committed' : '') +
                      (isMissing ? ' is-missing' : '')
                    }
                    onClick={() => {
                      selectPreviewKind(k)
                      setMobileStep('models')
                    }}
                  >
                    <AgentGlyph program={k} size={15} />
                    <span className="new-agent-hm-sheet-harness-name">{t(`newAgent.kind.${k}`)}</span>
                    {isMissing && <span className="new-agent-hm-tag">{t('newAgent.hmNotInstalledTag')}</span>}
                    {isCommitted && <Check size={14} className="new-agent-hm-check" aria-hidden="true" />}
                    <ChevronRight size={14} className="new-agent-hm-sheet-chev" aria-hidden="true" />
                  </button>
                )
              })}
            </div>
          ) : (
            <div className="new-agent-hm-compact-body" style={colMaxH !== undefined ? { maxHeight: colMaxH } : undefined}>
              {renderModelsColumn()}
            </div>
          )
        ) : (
          <div
            className="new-agent-hm-columns"
            style={colMaxH !== undefined ? { height: colMaxH, maxHeight: colMaxH } : undefined}
          >
            <div
              className="new-agent-hm-rail"
              role="tablist"
              aria-orientation="vertical"
              aria-label={t('newAgent.hmHarnessHeading')}
              onPointerMove={handleRailPointerMove}
            >
              <div className="new-agent-hm-sec-label">{t('newAgent.hmHarnessHeading')}</div>
              {STARTABLE_AGENT_KINDS.map((k, idx) => {
                const isCommitted = k === kind
                const isPreview = k === previewKind
                const isMissing = effectiveHostAgents?.[k] === 'missing' || effectiveHostAgents?.[k] === 'broken'
                const isUnchecked = unknownKindSet.has(k)
                const kLabel = t(`newAgent.kind.${k}`)
                return (
                  <button
                    key={k}
                    ref={(el) => {
                      railRefs.current[k] = el
                    }}
                    type="button"
                    role="tab"
                    aria-selected={isPreview}
                    tabIndex={isPreview ? 0 : -1}
                    title={isUnchecked ? `${kLabel} · ${t('newAgent.kindUnchecked')}` : kLabel}
                    className={
                      'new-agent-hm-rail-item' +
                      (isPreview ? ' is-selected' : '') +
                      (isMissing ? ' is-missing' : '')
                    }
                    onPointerEnter={() => handleRailItemPointerEnter(k)}
                    onPointerLeave={clearHoverTimer}
                    onClick={() => selectPreviewKind(k)}
                    onKeyDown={(e) => handleRailKeyDown(e, idx)}
                  >
                    <AgentGlyph program={k} size={15} />
                    <span className="new-agent-hm-rail-name">{kLabel}</span>
                    {isCommitted && <Check size={13} className="new-agent-hm-rail-check" aria-hidden="true" />}
                  </button>
                )
              })}
            </div>
            {renderModelsColumn()}
          </div>
        )}
      </div>,
      document.body,
    )
  }

  const renderMobileSheet = () =>
    createPortal(
      <div
        className={'new-agent-hm-sheet-backdrop term-vars ' + (isDark() ? 'dark' : 'light')}
        onClick={(e) => {
          if (e.target === e.currentTarget) closePicker(true)
        }}
      >
        <div
          ref={popRef}
          id={popId}
          role="dialog"
          aria-modal="true"
          aria-label={t('newAgent.hmPickerLabel')}
          className="new-agent-hm-sheet"
          onKeyDown={handlePopoverKeyDown}
        >
          <div className="new-agent-hm-sheet-head">
            {mobileStep === 'models' ? (
              <button
                type="button"
                className="new-agent-hm-sheet-back"
                onClick={() => {
                  setSearchQuery('')
                  setMobileStep('harnesses')
                }}
              >
                <ChevronLeft size={16} aria-hidden="true" />
                <AgentGlyph program={previewKind} size={15} />
                <span>{t(`newAgent.kind.${previewKind}`)}</span>
              </button>
            ) : (
              <span className="new-agent-hm-sheet-title">{t('newAgent.hmChooseHarness')}</span>
            )}
            <div className="new-agent-hm-sheet-head-acts">
              {mobileStep === 'models' && renderRefreshButton()}
              <button
                type="button"
                className="icon-btn new-agent-hm-sheet-close"
                aria-label={t('common.close')}
                onClick={() => closePicker(true)}
              >
                <X size={16} aria-hidden="true" />
              </button>
            </div>
          </div>

          {renderSearchHeader()}

          {isSearching ? (
            renderSearchResults()
          ) : mobileStep === 'harnesses' ? (
            <div className="new-agent-hm-sheet-harnesses">
              {STARTABLE_AGENT_KINDS.map((k) => {
                const isCommitted = k === kind
                const isMissing = effectiveHostAgents?.[k] === 'missing' || effectiveHostAgents?.[k] === 'broken'
                return (
                  <button
                    key={k}
                    type="button"
                    className={
                      'new-agent-hm-sheet-harness-row' +
                      (isCommitted ? ' is-committed' : '') +
                      (isMissing ? ' is-missing' : '')
                    }
                    onClick={() => {
                      selectPreviewKind(k)
                      setMobileStep('models')
                    }}
                  >
                    <AgentGlyph program={k} size={16} />
                    <span className="new-agent-hm-sheet-harness-name">{t(`newAgent.kind.${k}`)}</span>
                    {isMissing && <span className="new-agent-hm-tag">{t('newAgent.hmNotInstalledTag')}</span>}
                    {isCommitted && <Check size={15} className="new-agent-hm-check" aria-hidden="true" />}
                    <ChevronRight size={15} className="new-agent-hm-sheet-chev" aria-hidden="true" />
                  </button>
                )
              })}
            </div>
          ) : (
            renderModelsColumn()
          )}
        </div>
      </div>,
      document.body,
    )

  const showAcpPillTag = kind === 'agy' && agyTransport === 'acp' && !parent && !inSession
  return (
    <>
      <button
        ref={triggerRef}
        id="new-agent-model-select"
        type="button"
        className={'new-agent-hm-trigger new-agent-model-trigger' + (open ? ' is-open' : '') + (showAcpPillTag ? ' is-acp' : '')}
        data-harness={kind}
        data-installed-count={installedCount}
        data-effort-visible={effortVisible ? '1' : '0'}
        data-effort-disabled={effortDisabled ? '1' : '0'}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? popId : undefined}
        aria-label={t('newAgent.hmPickerLabel')}
        title={triggerTitle}
        disabled={disabled}
        onClick={() => (open ? closePicker(false) : openPicker())}
      >
        <span className="new-agent-hm-ic" aria-hidden="true">
          <AgentGlyph program={kind} size={14.5} />
        </span>
        <span className="new-agent-hm-harness">{t(`newAgent.kind.${kind}`)}</span>
        {fetchingCurrentModels ? (
          <>
            <RotateCw size={13} className="spin new-agent-model-spin" aria-hidden="true" />
            <span className="new-agent-hm-model">{t('newAgent.modelFetching')}</span>
          </>
        ) : (
          <>
            {showDualModelIcon && (
              <ModelGlyph
                model={iconModelStr}
                desc={iconDescStr}
                size={14}
                className="convo-model-ic new-agent-hm-model-ic"
              />
            )}
            <span className="new-agent-hm-model">{closedModelText}</span>
            {closedEffortText && (
              <>
                <span className="new-agent-hm-sep" aria-hidden="true">·</span>
                <span className="new-agent-hm-effort">{closedEffortText}</span>
              </>
            )}
            {showAcpPillTag && (
              <>
                <span className="new-agent-hm-sep" aria-hidden="true">·</span>
                <span className="new-agent-hm-acp-tag">ACP</span>
                {!acpAvailability.available && <span className="new-agent-acp-warn-dot" aria-hidden="true" />}
                {acpAvailability.available && !agySandbox && (
                  <span
                    className="new-agent-acp-nosb-badge"
                    title={t('newAgent.agyAcpNoSandboxHint')}
                    aria-label={t('newAgent.agyAcpNoSandboxHint')}
                  >
                    !
                  </span>
                )}
              </>
            )}
          </>
        )}
        <ChevronDown size={12} className="new-agent-hm-chev" aria-hidden="true" />
      </button>
      {open && typeof document !== 'undefined' && (sheetMode ? renderMobileSheet() : renderDesktopPopover())}
    </>
  )
}
