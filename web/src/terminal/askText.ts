import { getLang, t } from '../i18n'
import askTextData from './askTextData.json'

// The words of an agent's permission prompt as the person reads them.
// The translation rules live in askTextData.json and are shared with the
// gateway notifier (internal/web) so browser dialogs and push alerts agree.

interface Rule {
  re: RegExp
  zh: string
}

function compile(list: { pattern: string; zh: string }[]): Rule[] {
  return list.map((r) => ({ re: new RegExp(r.pattern, 'i'), zh: r.zh }))
}

function applyTemplate(tpl: string, m: RegExpExecArray): string {
  return tpl.replace(/\$(\d+)/g, (_, idx) => m[Number(idx)] ?? '')
}

const zhChoices: Rule[] = compile(askTextData.choices)
const zhQuestions: Rule[] = compile(askTextData.questions)

// What a choice does beyond this once, by Claude Code's or Devin's words
// (whatever the language shown): a rule kept (not asked again), the session's
// permission mode changed, or a high-risk bypass mode.
export function lasting(label: string): 'rule' | 'mode' | 'danger' | undefined {
  const l = label.trim()
  if (/^Bypass mode$/i.test(l)) return 'danger'
  if (/^Accept edits mode$/i.test(l)) return 'mode'
  if (/^Yes,? and (?:switch to|use) (?:accept edits|auto mode)\b|^Yes,? allow all edits (?:during|in) this session\b/i.test(l)) return 'mode'
  if (/^Yes,? and (?:don['’]t ask again|always allow)\b/i.test(l)) return 'rule'
  return undefined
}

export function choiceText(label: string): { text: string; original?: string } {
  if (getLang() !== 'zh-CN') return { text: label }
  const trimmed = label.trim()
  for (const r of zhChoices) {
    const m = r.re.exec(trimmed)
    if (m) return { text: applyTemplate(r.zh, m), original: label }
  }
  return { text: label }
}

export function questionText(q: string): string {
  if (getLang() !== 'zh-CN') return q
  const trimmed = q.trim()
  for (const r of zhQuestions) {
    const m = r.re.exec(trimmed)
    if (m) return applyTemplate(r.zh, m)
  }
  return q
}

// An agent's name as the person reads it (claude, codex…: its process's).
export function agentName(agent?: string): string {
  switch (agent) {
    case 'claude':
      return 'Claude'
    case 'codex':
      return 'Codex'
    case 'opencode':
      return 'OpenCode'
    case 'gemini':
      return 'Gemini'
    case 'agy':
    case 'antigravity':
      return 'Antigravity'
    case 'devin':
      return 'Devin'
  }
  return t('convo.agentAny')
}
