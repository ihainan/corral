import { t, type I18nKey } from '../i18n'

export type SettingsCatId = 'general' | 'chat' | 'terminal' | 'touch' | 'account' | 'subscriptions'
export type SettingsLinkId = 'recordings' | 'users' | 'audit' | 'sysconf'
export type SettingsGroupId = 'general' | 'terminal' | 'account' | 'admin'
export type SettingsIconKey =
  | 'sliders'
  | 'bot'
  | 'terminal'
  | 'keyboard'
  | 'film'
  | 'user'
  | 'gauge'
  | 'users'
  | 'scroll'
  | 'serverCog'

export interface SettingsCatDef {
  id: SettingsCatId
  group: Exclude<SettingsGroupId, 'admin'>
  labelKey: I18nKey
  keywords: string
  iconKey: SettingsIconKey
}

export interface SettingsLinkDef {
  id: SettingsLinkId
  group: SettingsGroupId
  href: string
  labelKey: I18nKey
  keywords: string
  iconKey: SettingsIconKey
  requiresAdmin?: boolean
  requiresRecordings?: boolean
}

export interface SettingsGroupDef {
  id: SettingsGroupId
  labelKey: I18nKey
}

export const SETTINGS_GROUPS: SettingsGroupDef[] = [
  { id: 'general', labelKey: 'settings.group.general' },
  { id: 'terminal', labelKey: 'settings.group.terminal' },
  { id: 'account', labelKey: 'settings.group.account' },
  { id: 'admin', labelKey: 'settings.group.admin' },
]

export const SETTINGS_CATS: SettingsCatDef[] = [
  {
    id: 'general',
    group: 'general',
    labelKey: 'settings.cat.general',
    keywords: 'appearance theme dark light system language confirm leave close tab cmd+w ctrl+w 中文 english 外观 主题 深色 浅色 语言 关闭 离开 确认 误关',
    iconKey: 'sliders',
  },
  {
    id: 'chat',
    group: 'general',
    labelKey: 'settings.cat.chat',
    keywords: 'chat mode agents composer enter send newline pinned thought thinking translate summarize model api key chime sound bell tone notification push alert subagent delay webhook failed done 对话 智能体 回车 换行 置顶 思考 翻译 总结 模型 密钥 提示音 铃声 推送 通知 子智能体 延迟 出错 完成 终端 响铃',
    iconKey: 'bot',
  },
  {
    id: 'terminal',
    group: 'terminal',
    labelKey: 'settings.cat.terminal',
    keywords: 'terminal theme scheme color font size webgl screen reader clipboard option meta alt 终端 配色 字体 剪贴板 读屏',
    iconKey: 'terminal',
  },
  {
    id: 'touch',
    group: 'terminal',
    labelKey: 'settings.cat.touch',
    keywords: 'touch keybar keyboard custom keys macro 触控 键栏 按键 自定义 快捷键',
    iconKey: 'keyboard',
  },
  {
    id: 'account',
    group: 'account',
    labelKey: 'settings.cat.account',
    keywords: 'account profile display name password sso oidc 2fa totp two step sign out logout notices helper daemon corrald hint 账户 密码 登录 两步验证 退出 声明 辅助进程 提示',
    iconKey: 'user',
  },
  {
    id: 'subscriptions',
    group: 'account',
    labelKey: 'settings.cat.subscriptions',
    keywords: 'subscriptions quota usage limit plan claude codex antigravity gemini weekly five hour reset 订阅 额度 用量 套餐 重置',
    iconKey: 'gauge',
  },
]

export const SETTINGS_LINKS: SettingsLinkDef[] = [
  {
    id: 'recordings',
    group: 'terminal',
    href: '/recordings',
    labelKey: 'nav.recordings',
    keywords: 'recordings cast replay session playback 录像 回放 录制',
    iconKey: 'film',
    requiresRecordings: true,
  },
  {
    id: 'users',
    group: 'admin',
    href: '/admin/users',
    labelKey: 'nav.users',
    keywords: 'admin administration users member role invite security policy totp 2fa corrald 管理 用户 成员 角色 邀请 安全策略 两步验证',
    iconKey: 'users',
    requiresAdmin: true,
  },
  {
    id: 'audit',
    group: 'admin',
    href: '/admin/audit',
    labelKey: 'nav.audit',
    keywords: 'admin administration audit log events history export 管理 审计 日志 记录 导出',
    iconKey: 'scroll',
    requiresAdmin: true,
  },
  {
    id: 'sysconf',
    group: 'admin',
    href: '/admin/settings',
    labelKey: 'nav.systemSettings',
    keywords: 'admin administration system settings config server upload recording timeout language code-server corrald 管理 系统设置 系统 配置 服务端 上传 录像 超时 语言',
    iconKey: 'serverCog',
    requiresAdmin: true,
  },
]

export function visibleSettingsLinks(opts: { isAdmin: boolean; hasRecordings: boolean }): SettingsLinkDef[] {
  return SETTINGS_LINKS.filter(
    (link) => (!link.requiresAdmin || opts.isAdmin) && (!link.requiresRecordings || opts.hasRecordings),
  )
}

export interface FullPageSettingsSection {
  id: 'admin' | 'more'
  labelKey: I18nKey
  links: SettingsLinkDef[]
}

// Sections shown at the top of full-page /settings (phones and touch tablets).
// Desktop SettingsDialog / SettingsWorkbench already surfaces these in its left nav.
export function fullPageSettingsSections(opts: {
  isAdmin: boolean
  hasRecordings: boolean
}): FullPageSettingsSection[] {
  const visible = visibleSettingsLinks(opts)
  const adminLinks = visible.filter((l) => l.group === 'admin')
  const moreLinks = visible.filter((l) => l.id === 'recordings')
  const sections: FullPageSettingsSection[] = []
  if (adminLinks.length > 0) {
    sections.push({ id: 'admin', labelKey: 'settings.group.admin', links: adminLinks })
  }
  if (moreLinks.length > 0) {
    sections.push({ id: 'more', labelKey: 'settings.more', links: moreLinks })
  }
  return sections
}

export interface FilteredSettingsGroup extends SettingsGroupDef {
  cats: SettingsCatDef[]
  links: SettingsLinkDef[]
}

export function filterSettingsNav(opts: { query: string; isAdmin: boolean; hasRecordings: boolean }): {
  cats: SettingsCatDef[]
  links: SettingsLinkDef[]
  groups: FilteredSettingsGroup[]
} {
  const q = opts.query.trim().toLowerCase()
  const visibleLinks = visibleSettingsLinks(opts)
  const groupLabel = new Map<SettingsGroupId, string>(
    SETTINGS_GROUPS.map((g) => [g.id, t(g.labelKey).toLowerCase()]),
  )
  const matches = (group: SettingsGroupId, labelKey: I18nKey, keywords: string) => {
    if (!q) return true
    return (
      t(labelKey).toLowerCase().includes(q) ||
      (groupLabel.get(group) ?? '').includes(q) ||
      keywords.toLowerCase().includes(q)
    )
  }

  const cats = SETTINGS_CATS.filter((c) => matches(c.group, c.labelKey, c.keywords))
  const links = visibleLinks.filter((l) => matches(l.group, l.labelKey, l.keywords))
  const groups: FilteredSettingsGroup[] = SETTINGS_GROUPS.map((g) => ({
    ...g,
    cats: cats.filter((c) => c.group === g.id),
    links: links.filter((l) => l.group === g.id),
  })).filter((g) => g.cats.length > 0 || g.links.length > 0)

  return { cats, links, groups }
}
