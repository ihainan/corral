// Pure shared display sanitizer and terse follow-up detector for agent titles,
// sidebar subtitles, Focus Inbox cards, and conversation glance snippets.
// Zero runtime imports so standalone Node tests can transpile/import it cleanly.

const SPINNER_PREFIX_RE = /^[\s·✢✳✶✻✽*⠀-⣿◐◑◒◓○●◌]+/u

const BARE_BRAND_OR_GREETING = new Set([
  'claude',
  'claude code',
  'antigravity',
  'antigravity cli',
  'agy',
  'codex',
  'openai codex',
  'opencode',
  'oc',
  'devin',
  'pi',
  'greeting',
  'new chat',
  'untitled',
  '新对话',
])

const BRAND_PREFIX_PATTERNS: readonly RegExp[] = [
  /^antigravity(?:\s+cli)?\s*[·|]\s*/i,
  /^(?:opencode|oc)\s*[·|]\s*/i,
  /^claude\s+code\s*[·|]\s*/i,
  /^codex\s*[·|]\s*/i,
]

const LAUNCH_CMD_RE =
  /^(?:(?:claude|codex|opencode|gemini|agy|antigravity|devin|pi)(?:\s+(?:resume|continue|run|-\S+)(?:\s+\S+)*)?|aswap\s+run(?:\s+\S+)*)$/i

const SHELL_CD_WRAPPER_RE = /^\s*cd\s+(?:['"][^'"]+['"]|\S+)\s*(?:&&|;)/
const SHELL_CHAIN_EXEC_RE = /&&\s*(?:env\s+|(?:[A-Za-z_][A-Za-z0-9_]*=\S+\s+)*)*exec\s+\S+/
const SHELL_EXEC_AGENT_RE =
  /^\s*(?:env\s+(?:[A-Za-z_][A-Za-z0-9_]*=\S+\s+)*|(?:[A-Za-z_][A-Za-z0-9_]*=\S+\s+)+)*exec\s+(?:\/\S+\/)?(?:antigravity|antigravit|antigravi|antigrav|antigra|antigr|antig|agy|ag|claude|claud|clau|codex|opencode|opencod|openco|openc|devin|devi|pi)(?:\s|$)/i
const SHELL_DASH_C_RE = /^\s*(?:\/\S+\/)?(?:sh|bash|zsh|dash|fish|ksh)\s+-[A-Za-z]*c(?:\s|$)/i
const SHELL_BARE_RE = /^\s*(?:\/\S+\/(?:sh|bash|zsh|dash|fish|ksh)|-(?:sh|bash|zsh|dash|fish|ksh))$/i
const HOME_ROOT_DIR_RE = /^\/(?:home|Users)\/[^/]+$/i

const AUTO_SLUG_SUFFIX_RE = /^[a-z0-9]{5}$/
const AUTO_SLUG_COMMON_DEV_WORDS = new Set([
  'fixes',
  'tests',
  'build',
  'debug',
  'clean',
  'patch',
  'draft',
  'setup',
  'check',
  'tools',
  'agent',
  'admin',
  'proxy',
  'panel',
  'modal',
  'inbox',
  'theme',
  'types',
  'utils',
  'hooks',
  'store',
  'views',
  'pages',
  'model',
  'bench',
  'probe',
  'audit',
  'guard',
  'merge',
  'split',
  'shell',
  'local',
  'cloud',
  'infra',
  'webui',
  'stage',
  'alpha',
  'smoke',
  'login',
  'oauth',
  'token',
  'cache',
  'queue',
  'route',
  'style',
  'table',
  'chart',
  'image',
  'video',
  'audio',
  'voice',
  'files',
  'hosts',
  'users',
  'roles',
  'certs',
  'ports',
  'locks',
  'tasks',
  'notes',
  'phase',
])

export function extractProjectDirName(cwd: string | undefined | null): string {
  const trimmed = (cwd ?? '').trim().replace(/\/+$/, '')
  if (!trimmed || trimmed === '/' || trimmed === '~' || HOME_ROOT_DIR_RE.test(trimmed)) {
    return ''
  }
  const parts = trimmed.split('/').filter(Boolean)
  const last = parts[parts.length - 1] ?? ''
  if (!last || last === '~') return ''
  return last
}

export function isAutoWorkspaceSlugTitle(
  rawTitle: string | undefined | null,
  cwd?: string | null,
): boolean {
  const title = (rawTitle ?? '').trim()
  const base = extractProjectDirName(cwd)
  if (!title || !base) return false
  const prefix = `${base.toLowerCase()}-`
  if (!title.toLowerCase().startsWith(prefix)) return false
  const suffix = title.slice(prefix.length)
  if (!AUTO_SLUG_SUFFIX_RE.test(suffix)) return false
  return !AUTO_SLUG_COMMON_DEV_WORDS.has(suffix)
}

export function isShellLaunchCommandTitle(raw: string | undefined | null): boolean {
  const s = (raw ?? '').trim()
  if (!s) return false
  return (
    SHELL_CD_WRAPPER_RE.test(s) ||
    SHELL_CHAIN_EXEC_RE.test(s) ||
    SHELL_EXEC_AGENT_RE.test(s) ||
    SHELL_DASH_C_RE.test(s) ||
    SHELL_BARE_RE.test(s)
  )
}

export function cleanNonCommandTitle(rawTitle: string | undefined | null): string {
  const trimmed = (rawTitle ?? '').replace(/\s+/g, ' ').trim()
  if (!trimmed || isShellLaunchCommandTitle(trimmed)) return ''
  return trimmed
}

export function sanitizeAgentDisplayTitle(
  rawTitle: string | undefined | null,
  cwd?: string | null,
): string {
  const clean = cleanNonCommandTitle(rawTitle)
  if (clean && !isAutoWorkspaceSlugTitle(clean, cwd)) return clean
  return extractProjectDirName(cwd) || clean
}

const FALLBACK_DIR_AGENT_RE =
  /^.+ · (?:Claude Code|Codex|OpenCode|Antigravity|Devin|pi)$/

const STRIP_XML_BLOCK_NAMES = [
  'ADDITIONAL_METADATA',
  'CONTEXT_SUMMARY',
  'system-reminder',
  'local-command-caveat',
  'command-message',
  'command-name',
  'command-args',
  'lead-report',
  'user_info',
  'environment_context',
]

const STRIP_XML_BLOCK_RES = STRIP_XML_BLOCK_NAMES.map(
  (name) => new RegExp(`<${name}\\b[^>]*>[\\s\\S]*?(?:<\\/${name}>|$)`, 'gi'),
)

const USER_REQUEST_BLOCK_RE = /<USER_REQUEST\b[^>]*>([\s\S]*?)(?:<\/USER_REQUEST>|$)/i
const XML_TAG_RE = /<\/?[A-Za-z][A-Za-z0-9_:-]*(?:\s[^>]*)?>/g
const DANGLING_XML_TAG_RE = /<\/?[A-Za-z][A-Za-z0-9_:-]*(?:\s[^>]*)?$/

const CORRAL_UPLOAD_PATH_RE = /(?:file:\/\/)?(?:\/[^\s"'<>]+)?\/\.cache\/corral\/uploads\/\S+/gi
const IMAGE_PATH_RE = /(?:file:\/\/)?\/(?:home|Users|tmp|var|private\/tmp)\/\S+\.(?:png|jpe?g|webp|gif|bmp|svg|pdf|bin)\b/gi
const ATTACHMENT_PLACEHOLDER_RE = /\[(?:Image(?:\s*#\d+)?|Attachment:[^\]]*|Pasted text[^\]]*)\]/gi

const HANDOFF_TEMPLATE_RE =
  /^请接手\s+[a-z0-9_-]+:[a-z0-9_-]+(?:\s*[（(]([^）)]+)[）)])?(.*)$/i

const CODE_FENCE_LINE_RE = /^\s*```.*$/

export function isGenericAgentBrandOrGreeting(raw: string): boolean {
  const s = (raw ?? '').replace(SPINNER_PREFIX_RE, '').trim()
  if (!s) return true
  if (LAUNCH_CMD_RE.test(s)) return true
  if (BARE_BRAND_OR_GREETING.has(s.toLowerCase())) return true
  for (const rx of BRAND_PREFIX_PATTERNS) {
    if (rx.test(s)) {
      const rest = s.replace(rx, '').trim()
      if (!rest || BARE_BRAND_OR_GREETING.has(rest.toLowerCase())) return true
    }
  }
  return false
}

export function isFallbackDirAgentTitle(raw: string): boolean {
  return FALLBACK_DIR_AGENT_RE.test((raw ?? '').trim())
}

// Strip terminal brand prefixes ("Antigravity CLI · ", "OC | ", leading spinner)
// while keeping any real topic after the separator; returns "" for bare brand,
// greeting, or CLI launch strings.
export function stripTerminalBrandPrefix(raw: string): string {
  let s = (raw ?? '').replace(SPINNER_PREFIX_RE, '').trim()
  if (!s) return ''
  if (LAUNCH_CMD_RE.test(s)) return ''
  for (const rx of BRAND_PREFIX_PATTERNS) {
    if (rx.test(s)) {
      s = s.replace(rx, '').trim()
      break
    }
  }
  if (!s || LAUNCH_CMD_RE.test(s) || BARE_BRAND_OR_GREETING.has(s.toLowerCase())) {
    return ''
  }
  return s
}

// Sanitize raw prompt/title/subtitle snippets for display across sidebar, tabs,
// inbox cards, and conversation glance lines.
export function sanitizeDisplaySnippet(raw: string): string {
  let s = (raw ?? '').replace(/\r\n?/g, '\n').trim()
  if (!s) return ''

  // Extract <USER_REQUEST> inner content when wrapped in prompt envelope.
  const userReq = USER_REQUEST_BLOCK_RE.exec(s)
  if (userReq) {
    s = userReq[1].trim()
  }

  // Strip injected metadata/system XML blocks (both complete and truncated).
  for (const rx of STRIP_XML_BLOCK_RES) {
    s = s.replace(rx, ' ')
  }
  s = s.replace(XML_TAG_RE, ' ')
  s = s.replace(DANGLING_XML_TAG_RE, ' ')

  // Drop markdown code-fence header/closing lines (```ts, ```, etc.).
  const lines = s
    .split('\n')
    .filter((line) => !CODE_FENCE_LINE_RE.test(line))
    .map((line) => line.trim())
    .filter(Boolean)
  s = lines.join(' ').trim()
  if (!s) return ''

  // Strip Corral upload paths, local image file paths, and attachment placeholders.
  s = s.replace(CORRAL_UPLOAD_PATH_RE, ' ')
  s = s.replace(IMAGE_PATH_RE, ' ')
  s = s.replace(ATTACHMENT_PLACEHOLDER_RE, ' ')
  s = s.replace(/\s+/g, ' ').trim()
  s = s.replace(/^[,，;；:：·\-—–]+\s*/, '').trim()
  if (!s) return ''

  // Unwrap handoff templates: "请接手 <src>:<id>（<task>）..." -> "<task>".
  const handoff = HANDOFF_TEMPLATE_RE.exec(s)
  if (handoff) {
    const inside = (handoff[1] ?? '').trim()
    if (inside) {
      s = inside
    } else {
      const rest = (handoff[2] ?? '')
        .replace(/^[，,。:：\s]+/, '')
        .replace(/^(?:的任务|的工作|继续|继续工作|继续处理|的上下文)[，,。！!？?\s]*/u, '')
        .trim()
      s = rest && !isTerseFollowUpText(rest) ? rest : ''
    }
    if (!s) return ''
  }

  // Strip terminal brand prefixes and reject bare brand/greeting/launch strings.
  s = stripTerminalBrandPrefix(s)
  if (!s) return ''

  return s.replace(/\s+/g, ' ').trim()
}

// ---------------------------------------------------------------------------
// Terse follow-up / imperative detector (Alma `isFollowUpAsk` / Orca parity)
// ---------------------------------------------------------------------------

const SLASH_CMD_RE = /^\/[a-z0-9:_-]+(?:\s+\S{0,32})?$/i
const PURE_PATH_OR_URL_RE = /^(?:https?:\/\/\S+|(?:file:\/\/)?(?:~\/|\/|\.\.?\/)\S+)$/i
const OPTION_PICK_RE =
  /^(?:[A-F]|\d{1,2}|(?:选|选择|方案|option|choice)\s*[A-F0-9]+|[A-F]\s*[.、:：])$/i

// Keep short technical names, acronyms, and version tags strictly safe.
const SHORT_TECH_TOKEN_RE = /^(?:[A-Z]{2,5}|[A-Z][a-z]|[A-Z]\d+|\d+[A-Z]+|K8s|Go|UI|PR|DB|V\d+|P\d+|CI|CD|QA|AI|ML|OS|IP|VM|IO)$/

const EN_TERSE_CLAUSES = new Set([
  'yes',
  'yeah',
  'yep',
  'yup',
  'no',
  'nope',
  'ok',
  'okay',
  'k',
  'kk',
  'sure',
  'fine',
  'good',
  'great',
  'nice',
  'thanks',
  'thank you',
  'thx',
  'ty',
  'lgtm',
  'ship it',
  'do it',
  'do all',
  'do both',
  'go ahead',
  'go for it',
  'proceed',
  'continue',
  'keep going',
  'resume',
  'carry on',
  'sounds good',
  'looks good',
  'all good',
  'approved',
  'approve',
  'confirm',
  'confirmed',
  'agree',
  'agreed',
  'commit',
  'push',
  'commit and push',
  'commit + push',
  'commit & push',
  'merge',
  'merge it',
  'deploy',
  'deploy it',
  'deploy to prod',
  'deploy to production',
  'deploy to test',
  'delete',
  'delete it',
  'remove',
  'remove it',
  'cancel',
  'stop',
  'abort',
  'retry',
  'try again',
  'run it',
  'test it',
  'fix it',
  'fix',
  'update',
  'status',
  'progress',
  'any update',
  'any updates',
  'done',
  'next',
  'all of them',
  'both',
  'either',
  'please proceed',
  'please continue',
  'please commit',
  'please push',
  'please deploy',
  'please fix',
  'please retry',
  'report progress',
  'check status',
])

const CJK_TERSE_EXACT = new Set([
  '好',
  '好的',
  '行',
  '行的',
  '可以',
  '嗯',
  '嗯嗯',
  '是',
  '是的',
  '对',
  '对的',
  '没问题',
  '收到',
  '明白',
  '知道了',
  '了解',
  '同意',
  '批准',
  '确认',
  '通过',
  '可',
  '中',
  '妥',
  '做',
  '做吧',
  '全部做',
  '全部做吧',
  '都做',
  '都做吧',
  '全做',
  '全做吧',
  '开始',
  '开始吧',
  '开始做',
  '开始做吧',
  '动手',
  '动手吧',
  '执行',
  '执行吧',
  '继续',
  '继续吧',
  '继续做',
  '继续做吧',
  '继续工作',
  '继续你的工作',
  '继续干活',
  '继续推进',
  '接着做',
  '接着来',
  '修改',
  '修改吧',
  '改',
  '改吧',
  '修',
  '修吧',
  '修复',
  '修复吧',
  '提交',
  '提交吧',
  '提交代码',
  '提交并推送',
  '推送',
  '推送吧',
  '合并',
  '合并吧',
  '部署',
  '部署吧',
  '部署到测试环境',
  '部署到测试集群',
  '部署到生产',
  '部署到生产环境',
  '上线',
  '上线吧',
  '发布',
  '发布吧',
  '重启',
  '重启吧',
  '删除',
  '删除吧',
  '删掉',
  '删掉吧',
  '清理',
  '清理吧',
  '取消',
  '停止',
  '停下',
  '重试',
  '再试一次',
  '再跑一次',
  '跑一下',
  '测一下',
  '看看',
  '查一下',
  '检查一下',
  '汇报进度',
  '汇报一下进度',
  '汇报当前进度',
  '汇报一下当前的进度',
  '汇报下进度',
  '汇报下当前进度',
  '进度如何',
  '现在什么进度',
  '什么进度',
  '怎么样了',
  '好了吗',
  '完了吗',
  '搞定了吗',
  '你来整理',
  '你来整理和设计方案',
  '你来设计方案',
  '整理和设计方案',
  '设计方案',
  '你来处理',
  '你处理吧',
  '你决定',
  '你决定吧',
  '你看着办',
  '按你说的做',
  '按方案做',
  '就按这个做',
  '按这个方案做',
  '你被kill了',
  '你被杀了',
  '你挂了',
  '醒醒',
  '还在吗',
])

const CJK_TERSE_CLAUSE_RE =
  /^(?:(?:请|麻烦|帮我|那|那就|直接|先|再|然后|你|你来|你可以|咱们|全部|都|就)?(?:好的|可以|行|没问题|同意|确认|收到|明白|继续|开始|动手|执行|处理|整理|设计|修改|修复|改动|改|修|做|提交|推送|合并|部署|上线|发布|重启|删除|删掉|清理|取消|停止|重试|跑|测|查|看|检查|汇报)(?:一下|下)?(?:当前的?|你的?|这个|全部|所有|到测试环境|到测试集群|到生产环境|到生产|代码|方案|进度|工作|状态|和设计方案|并推送)?(?:吧|呀|啊|呢|吗|了)?|你被\s*kill\s*了)$/i

function isTerseClause(clause: string): boolean {
  const trimmed = clause.trim()
  if (!trimmed) return true
  if (SHORT_TECH_TOKEN_RE.test(trimmed)) return false
  if (OPTION_PICK_RE.test(trimmed)) return true
  const stripped = trimmed.replace(/[.!?,;~…？！。，；、]+$/g, '').trim()
  if (!stripped) return true
  if (SHORT_TECH_TOKEN_RE.test(stripped)) return false

  const enNorm = stripped.toLowerCase().replace(/\s+/g, ' ')
  if (EN_TERSE_CLAUSES.has(enNorm)) return true

  const cjkNorm = stripped.replace(/\s+/g, '')
  if (CJK_TERSE_EXACT.has(cjkNorm)) return true
  if (cjkNorm.length <= 16 && CJK_TERSE_CLAUSE_RE.test(stripped)) return true
  return false
}

export function isTerseFollowUpText(raw: string): boolean {
  const s = (raw ?? '').replace(/\s+/g, ' ').trim()
  if (!s) return true
  // Never flag short technical tokens ("UI", "PR", "Go", "DB", "V2", "P0", "KVM")
  // or multi-word capitalized titles like "Corral Dev", "Model Hub".
  if (SHORT_TECH_TOKEN_RE.test(s)) return false
  if (SLASH_CMD_RE.test(s)) return true
  if (PURE_PATH_OR_URL_RE.test(s)) return true
  if (OPTION_PICK_RE.test(s)) return true

  const stripped = s.replace(/[.!?,;~…？！。，；、]+$/g, '').trim()
  if (!stripped) return true
  if (SHORT_TECH_TOKEN_RE.test(stripped)) return false

  if (EN_TERSE_CLAUSES.has(stripped.toLowerCase())) return true
  if (CJK_TERSE_EXACT.has(stripped.replace(/\s+/g, ''))) return true

  // Clause-level composition check for short conversational nudges
  // (e.g. "可以，做吧", "好的，你来整理和设计方案", "ok, go ahead").
  if (stripped.length <= 32) {
    const clauses = stripped
      .split(/[，,。！!？?；;、]+/)
      .map((c) => c.trim())
      .filter(Boolean)
    if (clauses.length > 0 && clauses.every(isTerseClause)) {
      return true
    }
  }
  return false
}
