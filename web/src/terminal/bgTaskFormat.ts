import type { I18nKey } from '../i18n'

export type BgTaskState = 'live' | 'done' | 'failed'

export interface BgTaskTimeLike {
  live?: boolean
  since?: number
  endedAt?: number
  status?: 'done' | 'failed' | 'stopped'
  code?: number
}

export type BgTaskTranslator = (key: I18nKey, params?: Record<string, string | number>) => string

export interface BgTaskTimeFormat {
  state: BgTaskState
  /** Primary display text: running duration when live, "ended Nm ago" / "failed Nm ago" when ended. */
  text: string
  /** Narrow-column text for ended tasks ("Nm ago" / "ended now"), paired with the ended/failed icon badge. */
  compactText: string
  /** Optional non-zero exit code label (e.g. "退出码 2" / "exit 2"). */
  exitCodeText?: string
}

const DEFAULT_MAX_FUTURE_SKEW_MS = 60_000

/** Classifies a background task child row into live, done (normal/stopped), or failed. */
export function bgTaskState(task: Pick<BgTaskTimeLike, 'live' | 'status' | 'code'>): BgTaskState {
  if (task.live !== false) return 'live'
  if (task.status === 'failed' || (task.code !== undefined && task.code !== 0)) return 'failed'
  return 'done'
}

function taskAgeMs(stamp: number | undefined, now: number, maxFutureSkewMs = DEFAULT_MAX_FUTURE_SKEW_MS): number | null {
  if (!stamp || stamp <= 0) return null
  const age = now - stamp
  if (age < -maxFutureSkewMs) return null
  return Math.max(0, age)
}

/** Formats a running duration (unchanged from existing shortFor behavior). */
export function formatRunningDuration(ms: number, tr: BgTaskTranslator): string {
  const m = Math.floor(Math.max(ms, 0) / 60000)
  if (m < 1) return tr('convo.bgTasks.dur.now')
  if (m < 60) return tr('convo.bgTasks.dur.m', { m })
  if (m < 48 * 60) return tr('convo.bgTasks.dur.hm', { h: Math.floor(m / 60), m: m % 60 })
  return tr('convo.bgTasks.dur.d', { d: Math.floor(m / 1440) })
}

/**
 * Shared time/state formatter for background task child rows across desktop sidebar,
 * phone list, tablet picker/drawer, background task lists, and hover cards.
 */
export function formatBgTaskTime(task: BgTaskTimeLike, now: number, tr: BgTaskTranslator): BgTaskTimeFormat {
  const state = bgTaskState(task)
  const exitCodeText =
    state === 'failed' && task.code !== undefined && task.code !== 0
      ? tr('convo.exitCode', { n: String(task.code) })
      : undefined

  if (state === 'live') {
    const age = taskAgeMs(task.since, now)
    const text = age !== null ? formatRunningDuration(age, tr) : ''
    return { state, text, compactText: text }
  }

  const age = taskAgeMs(task.endedAt, now)
  if (age === null) {
    const fallback = tr(state === 'failed' ? 'convo.bgStatusFailed' : 'convo.bgStatusEnded')
    return { state, text: fallback, compactText: fallback, exitCodeText }
  }

  const m = Math.floor(age / 60000)
  const prefix = state === 'failed' ? 'failed' : 'ended'
  if (m < 1) {
    return {
      state,
      text: tr(`convo.bgTasks.${prefix}.now` as I18nKey),
      compactText: tr(`convo.bgTasks.${prefix}Short.now` as I18nKey),
      exitCodeText,
    }
  }
  if (m < 60) {
    return {
      state,
      text: tr(`convo.bgTasks.${prefix}.m` as I18nKey, { n: m }),
      compactText: tr('convo.bgTasks.endedShort.m', { n: m }),
      exitCodeText,
    }
  }
  if (m < 24 * 60) {
    const h = Math.floor(m / 60)
    return {
      state,
      text: tr(`convo.bgTasks.${prefix}.h` as I18nKey, { n: h }),
      compactText: tr('convo.bgTasks.endedShort.h', { n: h }),
      exitCodeText,
    }
  }
  const d = Math.floor(m / 1440)
  return {
    state,
    text: tr(`convo.bgTasks.${prefix}.d` as I18nKey, { n: d }),
    compactText: tr('convo.bgTasks.endedShort.d', { n: d }),
    exitCodeText,
  }
}

/**
 * Formats the hover-tooltip timing/status summary for a background task row:
 * - live: "已运行 32 分" / "running for 32m"
 * - done: "32 分钟前结束 · 用时 12 秒" / "ended 32m ago · took 12s"
 * - failed: "32 分钟前失败 · 退出码 2 · 用时 12 秒" / "failed 32m ago · exit 2 · took 12s"
 */
export function formatBgTaskTipTime(
  task: BgTaskTimeLike,
  now: number,
  tr: BgTaskTranslator,
  formatDur: (ms: number) => string,
): string {
  const tf = formatBgTaskTime(task, now, tr)
  if (tf.state === 'live') {
    const age = taskAgeMs(task.since, now)
    return age !== null ? tr('convo.bgCmdFor', { for: formatDur(age) }) : ''
  }
  const parts: string[] = [tf.text]
  if (tf.exitCodeText) parts.push(tf.exitCodeText)
  if (taskAgeMs(task.endedAt, now) !== null && task.endedAt && task.since && task.endedAt >= task.since) {
    parts.push(tr('convo.bgTook', { for: formatDur(task.endedAt - task.since) }))
  }
  return parts.join(' · ')
}

export interface RunningWorkLike {
  kind: string
}

/**
 * Formats the composer-above running background work header so subagents and
 * background commands are counted separately and never contradict the expanded list.
 */
export function formatRunningWorkSummary(
  items: readonly RunningWorkLike[],
  waiting: number | undefined,
  nestedCount: number,
  tr: BgTaskTranslator,
): string {
  const agentCount = items.filter((r) => r.kind === 'agent').length
  const cmdCount = items.filter((r) => r.kind === 'cmd').length
  let base: string
  if (waiting && waiting > 0) {
    if (cmdCount > 0) {
      const agents = waiting === 1 ? tr('convo.bgSubagentCountOne') : tr('convo.bgSubagentCount', { n: waiting })
      const cmds = cmdCount === 1 ? tr('convo.bgCmdCountOne') : tr('convo.bgCmdCount', { n: cmdCount })
      base = tr('convo.bgWaitingWithCmds', { agents, cmds })
    } else {
      base = tr(waiting === 1 ? 'convo.bgWaiting1' : 'convo.bgWaiting', { n: waiting })
    }
  } else if (agentCount > 0 && cmdCount > 0) {
    const agents = agentCount === 1 ? tr('convo.bgSubagentCountOne') : tr('convo.bgSubagentCount', { n: agentCount })
    const cmds = cmdCount === 1 ? tr('convo.bgCmdCountOne') : tr('convo.bgCmdCount', { n: cmdCount })
    base = tr('convo.bgRunningMixed', { agents, cmds })
  } else if (agentCount > 0) {
    base = tr(agentCount === 1 ? 'convo.bgRunningAgents1' : 'convo.bgRunningAgents', { n: agentCount })
  } else if (cmdCount > 0) {
    base = tr(cmdCount === 1 ? 'convo.bgRunningCmds1' : 'convo.bgRunningCmds', { n: cmdCount })
  } else {
    base = tr(items.length === 1 ? 'convo.bg1' : 'convo.bg', { n: items.length })
  }
  return nestedCount > 0 ? base + tr('convo.bgNested', { n: nestedCount }) : base
}

/**
 * Formats the background panel header eyebrow with position counter.
 * When `mixed` is true (both subagents and background commands exist in the nav list),
 * labels the counter as total background items rather than implying N subagents.
 */
export function formatWorkPanelKindLabel(
  what: string,
  nav: { i: number; n: number; mixed?: boolean } | undefined,
  tr: BgTaskTranslator,
): string {
  if (!nav) return what
  return tr(nav.mixed ? 'convo.workOfMixed' : 'convo.workOf', {
    what,
    i: nav.i + 1,
    n: nav.n,
  })
}

export interface TaskLike {
  subject: string
  status: string
}

/**
 * Formats the collapsed/expanded task progress header so "1/3" is unmistakably
 * "1/3 done" and identifies the 1-based index of the current/next task item.
 */
export function formatTasksSummary(
  tasks: readonly TaskLike[],
  open: boolean,
  tr: BgTaskTranslator,
  activeWorking = true,
): { head: string; detail: string } {
  const done = tasks.filter((x) => x.status === 'completed').length
  const head = tr('convo.tasks', { done, n: tasks.length })
  if (open) return { head, detail: '' }
  const nowIdx = tasks.findIndex((x) => x.status === 'in_progress')
  if (nowIdx >= 0) {
    return {
      head,
      detail: tr(activeWorking ? 'convo.taskNowAt' : 'convo.taskPausedAt', { i: nowIdx + 1, s: tasks[nowIdx].subject }),
    }
  }
  const nextIdx = tasks.findIndex((x) => x.status !== 'completed')
  if (nextIdx >= 0) {
    return { head, detail: tr('convo.taskNextAt', { i: nextIdx + 1, s: tasks[nextIdx].subject }) }
  }
  return { head, detail: '' }
}
