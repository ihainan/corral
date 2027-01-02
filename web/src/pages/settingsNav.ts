import { t, type I18nKey } from '../i18n'

export type SettingsCatId =
  | 'general'
  | 'chat'
  | 'notifications'
  | 'terminal'
  | 'touch'
  | 'account'
  | 'subscriptions'
  | 'sysconf'

export type SystemSettingsSubId = 'aux_llm' | 'speech' | 'storage' | 'sessions' | 'security' | 'features'

export type SettingsSubId =
  | 'shortcuts'
  | 'advanced'
  | 'about'
  | 'sidebar'
  | 'speech'
  | 'translate'
  | 'webhook'
  | 'deliveries'
  | 'keybar'
  | 'tokens'
  | SystemSettingsSubId

export type SettingsLinkId = 'recordings' | 'users' | 'audit'
export type SettingsGroupId = 'general' | 'terminal' | 'account' | 'admin'
export type SettingsIconKey =
  | 'sliders'
  | 'bot'
  | 'bell'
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
  group: SettingsGroupId
  labelKey: I18nKey
  keywords: string
  iconKey: SettingsIconKey
  requiresAdmin?: boolean
}

export interface SettingsSubDef {
  cat: SettingsCatId
  id: SettingsSubId
  labelKey: I18nKey
  keywords: string
}

export interface SettingsItemDef {
  id: string
  cat: SettingsCatId
  sub?: SettingsSubId
  labelKey: I18nKey
  keywords: string
}

export interface SettingsVisibility {
  isMac: boolean
  oidcEnabled: boolean
  chimeOn?: boolean
  notifySubagentsOn?: boolean
  keybarOn?: boolean
  pushEnabled?: boolean
}

const DEFAULT_VISIBILITY: Required<SettingsVisibility> = {
  isMac: true,
  oidcEnabled: true,
  chimeOn: true,
  notifySubagentsOn: true,
  keybarOn: true,
  pushEnabled: true,
}

/**
 * Single source of truth for whether a personal setting item is rendered AND
 * searchable under the current platform / server / preference state.
 *
 * Note: Keyboard settings (optionIsMeta, shortcuts, keysFirst, composerEnter)
 * are NOT gated by pointer: coarse because iPad + external keyboard users still
 * report pointer: coarse while actively using these settings.
 */
export function isSettingItemVisible(itemId: string, vis?: Partial<SettingsVisibility>): boolean {
  const v = { ...DEFAULT_VISIBILITY, ...vis }
  switch (itemId) {
    case 'optionIsMeta':
      return v.isMac
    case 'sso':
      return v.oidcEnabled
    case 'chimeTone':
      return v.chimeOn
    case 'notifySubagentDelay':
      return v.notifySubagentsOn
    case 'tapKeyboard':
      return v.keybarOn
    case 'pushDevice':
    case 'notifyNeeds':
    case 'notifyFailed':
    case 'notifyDone':
    case 'notifyDoneSound':
    case 'notifyTitleOnly':
      return v.pushEnabled
    default:
      return true
  }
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
    keywords: 'appearance theme dark light system language default home landing page agents hosts shortcuts hotkeys confirm leave close tab cmd+w ctrl+w about version commit notices third party 中文 english 外观 主题 深色 浅色 语言 默认首页 首页 智能体工作台 主机列表 快捷键 终端获得焦点 关闭 离开 确认 误关 关于 版本 版本号 提交号 第三方声明',
    iconKey: 'sliders',
  },
  {
    id: 'chat',
    group: 'general',
    labelKey: 'settings.cat.chat',
    keywords: 'chat mode agents composer enter send newline subagent permission approval hold wait terminal sidebar group sort nested pinned thought thinking translate summarize model api key speech voice dictation microphone terms 对话 智能体 输入框 回车 换行 子智能体 审批 等待 终端 侧栏 分组 排序 子代理 置顶 思考 翻译 总结 模型 密钥 语音 输入 听写 麦克风 术语',
    iconKey: 'bot',
  },
  {
    id: 'notifications',
    group: 'general',
    labelKey: 'settings.cat.notifications',
    keywords: 'notification push alert sound chime bell tone subagent delay webhook bark dingtalk wecom feishu telegram ntfy slack discord delivery log hide details title only privacy failed done helper daemon corrald install hint herdr tmux 通知 推送 提醒 声音 提示音 铃声 音色 子智能体 延迟 钉钉 企业微信 飞书 群机器人 投递记录 隐私 隐藏具体内容 只推标题 出错 完成 终端 响铃 辅助进程 安装建议',
    iconKey: 'bell',
  },
  {
    id: 'terminal',
    group: 'terminal',
    labelKey: 'settings.cat.terminal',
    keywords: 'terminal theme scheme color font size webgl gpu screen reader clipboard 终端 配色 字号 字体 渲染 剪贴板 读屏',
    iconKey: 'terminal',
  },
  {
    id: 'touch',
    group: 'terminal',
    labelKey: 'settings.cat.touch',
    keywords: 'touch keybar keyboard custom keys macro preset tmux 触控 键栏 按键栏 按键 自定义 预设 宏',
    iconKey: 'keyboard',
  },
  {
    id: 'account',
    group: 'account',
    labelKey: 'settings.cat.account',
    keywords: 'account profile avatar display name password 2fa totp two step sign out logout token pat api cli corralctl 账户 账号 头像 个人资料 显示名称 密码 登录 两步验证 退出 访问令牌 个人访问令牌 令牌 脚本',
    iconKey: 'user',
  },
  {
    id: 'subscriptions',
    group: 'account',
    labelKey: 'settings.cat.subscriptions',
    keywords: 'subscriptions quota usage limit plan claude codex antigravity gemini weekly five hour reset 订阅 额度 用量 套餐 重置',
    iconKey: 'gauge',
  },
  {
    id: 'sysconf',
    group: 'admin',
    labelKey: 'nav.systemSettings',
    keywords: 'admin administration system settings config server upload recording timeout language code-server corrald aux llm speech security policy totp 2fa webhook 管理 系统设置 系统 配置 服务端 上传 录像 超时 语言 辅助模型 语音 安全策略 两步验证',
    iconKey: 'serverCog',
    requiresAdmin: true,
  },
]

export const SETTINGS_SUBPAGES: SettingsSubDef[] = [
  {
    cat: 'general',
    id: 'shortcuts',
    labelKey: 'settings.sub.shortcuts',
    keywords: 'shortcuts hotkeys keyboard palette search sidebar switch rail 快捷键 热键 命令面板 筛选 切换',
  },
  {
    cat: 'general',
    id: 'advanced',
    labelKey: 'settings.sub.advanced',
    keywords: 'advanced keys first focus terminal confirm leave close refresh 高级 终端获得焦点 终端优先 应用优先 关闭 刷新 确认',
  },
  {
    cat: 'general',
    id: 'about',
    labelKey: 'settings.sub.about',
    keywords: 'about version commit build release notices license third party open source 关于 版本 版本号 提交号 声明 第三方声明 开源 许可',
  },
  {
    cat: 'chat',
    id: 'sidebar',
    labelKey: 'settings.sub.sidebar',
    keywords: 'sidebar group sort status project session nest children subagent pin fixed order unpin 侧栏 分组 排序 状态 项目 会话 子代理 归属 置顶 取消置顶',
  },
  {
    cat: 'chat',
    id: 'speech',
    labelKey: 'settings.sub.speech',
    keywords: 'speech voice dictation microphone asr stt bailian openai openrouter groq siliconflow language terms glossary 语音 输入 听写 麦克风 识别 语言 常用术语 百炼',
  },
  {
    cat: 'chat',
    id: 'translate',
    labelKey: 'settings.translate',
    keywords: 'translate thinking thought summarize model api key aux llm 思考 翻译 总结 摘要 辅助模型 密钥',
  },
  {
    cat: 'notifications',
    id: 'advanced',
    labelKey: 'settings.sub.advanced',
    keywords: 'advanced subagent terminal bells osc chime helper daemon corrald install hint herdr tmux 高级 子智能体 终端程序 提醒 响铃 辅助进程 提示 安装建议',
  },
  {
    cat: 'notifications',
    id: 'webhook',
    labelKey: 'settings.sub.webhook',
    keywords: 'webhook bark dingtalk wecom feishu telegram ntfy slack discord prefix url push post json api.day.app 回调 通知渠道 钉钉 企业微信 飞书 群机器人 签名密钥 访问令牌 前缀 推送 预设',
  },
  {
    cat: 'notifications',
    id: 'deliveries',
    labelKey: 'settings.sub.deliveries',
    keywords: 'delivery log history sent suppressed failed test push 投递记录 历史 送达 抑制 失败 测试 推送',
  },
  {
    cat: 'terminal',
    id: 'advanced',
    labelKey: 'settings.sub.advanced',
    keywords: 'advanced webgl gpu render screen reader clipboard 高级 渲染 读屏 剪贴板',
  },
  {
    cat: 'touch',
    id: 'keybar',
    labelKey: 'keybar.customizeTitle',
    keywords: 'custom keys keybar layout macro preset tmux long press builtin 自定义 按键栏 按键 布局 宏 预设 长按 内置',
  },
  {
    cat: 'account',
    id: 'tokens',
    labelKey: 'settings.sub.tokens',
    keywords: 'token personal access token pat api v1 cli corralctl bearer script revoke 访问令牌 个人访问令牌 令牌 脚本 吊销',
  },
  {
    cat: 'sysconf',
    id: 'aux_llm',
    labelKey: 'admin.sysSettings.group.aux_llm',
    keywords: 'aux llm model api key base url thinking translate summarize rate limit rpm daily chars 辅助模型 模型 密钥 接口 地址 思考 翻译 总结 频率 限流 额度',
  },
  {
    cat: 'sysconf',
    id: 'speech',
    labelKey: 'admin.sysSettings.group.speech',
    keywords: 'speech voice asr stt bailian openai groq siliconflow api key daily minutes 语音 输入 识别 百炼 密钥 每日 时长',
  },
  {
    cat: 'sysconf',
    id: 'storage',
    labelKey: 'admin.sysSettings.group.storage',
    keywords: 'storage recording cast retention days max mb upload file size 存储 录像 会话录像 保留天数 大小 上限 上传 文件',
  },
  {
    cat: 'sysconf',
    id: 'sessions',
    labelKey: 'admin.sysSettings.group.sessions',
    keywords: 'sessions connection ssh max sessions detach timeout idle 会话 连接 单用户 单主机 超时 保留时长',
  },
  {
    cat: 'sysconf',
    id: 'security',
    labelKey: 'admin.sysSettings.group.security',
    keywords: 'security login idle timeout max age personal access tokens pat 2fa totp mfa saved password 安全 登录 空闲 超时 有效期 个人访问令牌 强制两步验证 禁止保存主机密码',
  },
  {
    cat: 'sysconf',
    id: 'features',
    labelKey: 'admin.sysSettings.group.features',
    keywords: 'features defaults code-server vscode corrald helper daemon default language webhook prefixes 功能 默认项 网页代码编辑器 辅助进程 默认界面语言 回调 前缀',
  },
]

export const SETTINGS_ITEMS: SettingsItemDef[] = [
  // General
  { id: 'theme', cat: 'general', labelKey: 'settings.theme', keywords: 'theme dark light system appearance 主题 深色 浅色 跟随系统 外观' },
  { id: 'language', cat: 'general', labelKey: 'settings.language', keywords: 'language chinese english 中文 英文 语言' },
  { id: 'defaultHome', cat: 'general', labelKey: 'settings.defaultHome', keywords: 'default home landing page root agents workbench hosts 默认打开首页 默认首页 首页 智能体工作台 主机列表' },
  { id: 'shortcuts', cat: 'general', sub: 'shortcuts', labelKey: 'settings.sub.shortcuts', keywords: 'shortcuts hotkeys cmd ctrl alt palette sidebar switch rail 快捷键 命令面板 筛选 切换 侧栏' },
  { id: 'keysFirst', cat: 'general', sub: 'advanced', labelKey: 'settings.general.keysFirst', keywords: 'keys first focus terminal corral alt ctrl+p 终端获得焦点 终端优先 应用优先' },
  { id: 'confirmLeave', cat: 'general', sub: 'advanced', labelKey: 'settings.confirmLeave', keywords: 'confirm leave close refresh tab cmd+w ctrl+w 关闭 刷新 确认 离开 误关' },
  { id: 'version', cat: 'general', sub: 'about', labelKey: 'settings.about.version', keywords: 'version commit build release about info 版本 版本号 提交号 构建 关于' },
  { id: 'notices', cat: 'general', sub: 'about', labelKey: 'settings.notices', keywords: 'third party notices license open source about 第三方声明 关于 开源 许可' },
  { id: 'onboardingGuide', cat: 'general', sub: 'about', labelKey: 'onboarding.reopen', keywords: 'getting started onboarding guide checklist help 开始使用 清单 引导 帮助' },

  // Chat
  { id: 'composerEnter', cat: 'chat', labelKey: 'settings.composerEnter', keywords: 'composer enter send newline shift+enter 输入框 回车 发送 换行' },
  { id: 'subagentPermHold', cat: 'chat', labelKey: 'settings.subagentPermHold', keywords: 'subagent permission approval hold wait timeout terminal 子智能体 审批 等待 终端 网页' },
  { id: 'translate', cat: 'chat', sub: 'translate', labelKey: 'settings.translate', keywords: 'translate thinking thought summarize model api key aux llm 思考 翻译 总结 摘要 辅助模型 密钥' },
  { id: 'sidebarGroup', cat: 'chat', sub: 'sidebar', labelKey: 'convo.order.groupBy', keywords: 'sidebar group status project session 侧栏 分组 状态 项目 会话' },
  { id: 'sidebarSort', cat: 'chat', sub: 'sidebar', labelKey: 'convo.order.sortBy', keywords: 'sidebar sort recent smart name 侧栏 排序 最近 智能 名称' },
  { id: 'sidebarNestChildren', cat: 'chat', sub: 'sidebar', labelKey: 'convo.order.nestChildren', keywords: 'nest children subagent sidebar 侧栏 子代理 归属 嵌套' },
  { id: 'pinFixedOrder', cat: 'chat', sub: 'sidebar', labelKey: 'convo.order.pinFixed', keywords: 'pin fixed manual order sidebar 侧栏 置顶 手动 顺序' },
  { id: 'pinnedAgents', cat: 'chat', sub: 'sidebar', labelKey: 'settings.pinned', keywords: 'pinned agents unpin all sidebar 侧栏 置顶 取消置顶' },
  { id: 'speechSource', cat: 'chat', sub: 'speech', labelKey: 'settings.speech.source', keywords: 'speech voice dictation connection source org user api key 语音 输入 听写 连接 来源 组织 个人 密钥' },
  { id: 'speechLanguage', cat: 'chat', sub: 'speech', labelKey: 'settings.speech.language', keywords: 'speech voice dictation language auto chinese english 语音 输入 识别 语言 自动 中文 英文' },
  { id: 'speechTerms', cat: 'chat', sub: 'speech', labelKey: 'settings.speech.terms', keywords: 'speech voice dictation terms glossary keywords hotwords 语音 输入 常用术语 词表 热词' },

  // Notifications & Sound
  { id: 'chime', cat: 'notifications', labelKey: 'settings.chimeWhen', keywords: 'chime sound when done all off 提示音 声音 什么时候响 不响 完成' },
  { id: 'chimeTone', cat: 'notifications', labelKey: 'settings.chimeTone', keywords: 'chime tone bell soft ping try 音色 铃声 柔和 短促 试听' },
  { id: 'pushDevice', cat: 'notifications', labelKey: 'push.thisDevice', keywords: 'push notification browser device test 浏览器 推送 通知 设备 测试' },
  { id: 'notifyNeeds', cat: 'notifications', labelKey: 'push.notifyNeeds', keywords: 'notify needs approval input alert 需要操作 审批 通知' },
  { id: 'notifyFailed', cat: 'notifications', labelKey: 'push.notifyFailed', keywords: 'notify failed error limit stop 出错 停止 限流 通知' },
  { id: 'notifyDone', cat: 'notifications', labelKey: 'push.notifyDone', keywords: 'notify done finished 完成 通知' },
  { id: 'notifyDoneSound', cat: 'notifications', labelKey: 'push.notifyDoneSound', keywords: 'notify done sound mute quiet system notification 完成 通知 声音 出声 静音 系统通知' },
  { id: 'notifyTitleOnly', cat: 'notifications', labelKey: 'push.notifyTitleOnly', keywords: 'hide details title only privacy command code path 隐藏具体内容 只推标题 隐私 隐藏 命令 代码 路径' },
  { id: 'notifySubagents', cat: 'notifications', sub: 'advanced', labelKey: 'push.subagents', keywords: 'subagent notification badge 子智能体 通知 角标' },
  { id: 'notifySubagentDelay', cat: 'notifications', sub: 'advanced', labelKey: 'push.subagentDelay', keywords: 'subagent delay seconds minutes 子智能体 延迟' },
  { id: 'notifyBells', cat: 'notifications', sub: 'advanced', labelKey: 'push.notifyBells', keywords: 'terminal program alerts osc bell 终端程序 提醒 响铃' },
  { id: 'chimeBells', cat: 'notifications', sub: 'advanced', labelKey: 'settings.chimeBells', keywords: 'terminal bell chime ring sound 终端 响铃 提示音' },
  { id: 'corraldHints', cat: 'notifications', sub: 'advanced', labelKey: 'settings.corraldHints', keywords: 'corrald helper daemon hints suggestions 辅助进程 提示 建议' },
  { id: 'installHints', cat: 'notifications', sub: 'advanced', labelKey: 'settings.installHints', keywords: 'install hints suggestions herdr tmux 安装建议 提示' },
  { id: 'webhook', cat: 'notifications', sub: 'webhook', labelKey: 'push.webhook', keywords: 'webhook bark dingtalk wecom feishu telegram ntfy slack discord url prefix api.day.app post json 回调 通知渠道 钉钉 企业微信 飞书 群机器人 签名密钥 访问令牌 前缀 预设' },
  { id: 'deliveries', cat: 'notifications', sub: 'deliveries', labelKey: 'settings.sub.deliveries', keywords: 'delivery log history sent suppressed failed test push 投递记录 历史 送达 抑制 失败 测试 推送' },

  // Terminal
  { id: 'termTheme', cat: 'terminal', labelKey: 'settings.termTheme', keywords: 'terminal theme scheme color palette 终端 配色 主题' },
  { id: 'fontSize', cat: 'terminal', labelKey: 'settings.fontSize', keywords: 'font size px pt 12 13 14 16 18 字号 字体 大小' },
  { id: 'optionIsMeta', cat: 'terminal', sub: 'advanced', labelKey: 'settings.optionIsMeta', keywords: 'option meta alt mac keyboard 键' },
  { id: 'webgl', cat: 'terminal', sub: 'advanced', labelKey: 'settings.webgl', keywords: 'webgl gpu render terminal 渲染 加速' },
  { id: 'remoteClipboard', cat: 'terminal', sub: 'advanced', labelKey: 'settings.remoteClipboard', keywords: 'remote clipboard osc52 copy tmux 剪贴板 复制' },
  { id: 'screenReader', cat: 'terminal', sub: 'advanced', labelKey: 'settings.screenReader', keywords: 'screen reader accessibility a11y 读屏 朗读 无障碍' },

  // Touch & Key Bar
  { id: 'keybar', cat: 'touch', labelKey: 'settings.keybar', keywords: 'keybar show bar touch 按键栏 键栏 触控' },
  { id: 'tapKeyboard', cat: 'touch', labelKey: 'settings.tapKeyboard', keywords: 'tap terminal keyboard soft ime 轻点 键盘 弹出' },
  { id: 'customKeys', cat: 'touch', sub: 'keybar', labelKey: 'keybar.customizeTitle', keywords: 'custom keys keybar macro preset tmux long press 自定义 按键栏 按键 宏 预设 长按' },

  // Account & Security
  { id: 'avatar', cat: 'account', labelKey: 'settings.avatar', keywords: 'avatar photo picture upload 头像 图片 上传' },
  { id: 'displayName', cat: 'account', labelKey: 'settings.displayName', keywords: 'display name profile username 显示名称 昵称 资料' },
  { id: 'password', cat: 'account', labelKey: 'settings.passwordRow', keywords: 'password change 修改密码 密码' },
  { id: 'sso', cat: 'account', labelKey: 'sso.row', keywords: 'sso oidc single sign on link unlink 单点登录 绑定' },
  { id: 'twoStep', cat: 'account', labelKey: 'totp.title', keywords: 'two step 2fa totp authenticator recovery 两步验证 验证码 恢复码' },
  { id: 'accessTokens', cat: 'account', sub: 'tokens', labelKey: 'settings.sub.tokens', keywords: 'token personal access token pat api cli corralctl bearer script 访问令牌 个人访问令牌 令牌 脚本' },
  { id: 'signOut', cat: 'account', labelKey: 'nav.signOut', keywords: 'sign out logout log out exit session account 退出登录 退出 登出 注销 登录状态' },

  // Subscriptions
  { id: 'subscriptions', cat: 'subscriptions', labelKey: 'settings.cat.subscriptions', keywords: 'subscriptions quota usage plan claude codex antigravity gemini 订阅 额度 用量 套餐' },

  // System Settings (Admin)
  { id: 'aux_llm_conn', cat: 'sysconf', sub: 'aux_llm', labelKey: 'admin.sysSettings.auxConn.label', keywords: 'aux llm model connection api key base url openai deepseek 辅助模型 模型 接口 连接 密钥 地址' },
  { id: 'aux_llm_allow_user', cat: 'sysconf', sub: 'aux_llm', labelKey: 'admin.sysSettings.item.aux_llm_allow_user.label', keywords: 'aux llm allow user own api key 辅助模型 允许用户 自定义 模型 密钥' },
  { id: 'aux_llm_thought_defaults', cat: 'sysconf', sub: 'aux_llm', labelKey: 'admin.sysSettings.auxDefaults.label', keywords: 'thinking thought translate summarize default new user 思考 翻译 总结 新用户 默认' },
  { id: 'aux_llm_rate_limit_rpm', cat: 'sysconf', sub: 'aux_llm', labelKey: 'admin.sysSettings.item.aux_llm_rate_limit_rpm.label', keywords: 'aux llm rate limit rpm requests per minute 辅助模型 频率 上限 限流' },
  { id: 'aux_llm_daily_chars', cat: 'sysconf', sub: 'aux_llm', labelKey: 'admin.sysSettings.item.aux_llm_daily_chars.label', keywords: 'aux llm daily chars quota limit 辅助模型 每日 字符 额度 上限' },
  { id: 'speech_conn', cat: 'sysconf', sub: 'speech', labelKey: 'admin.sysSettings.speechConn.label', keywords: 'speech voice asr stt connection bailian api key model 语音 识别 接口 连接 百炼 密钥 模型' },
  { id: 'speech_allow_user', cat: 'sysconf', sub: 'speech', labelKey: 'admin.sysSettings.item.speech_allow_user.label', keywords: 'speech allow user own api key 语音 允许用户 自定义 密钥' },
  { id: 'speech_daily_minutes', cat: 'sysconf', sub: 'speech', labelKey: 'admin.sysSettings.item.speech_daily_minutes.label', keywords: 'speech daily minutes quota limit 语音 每日 时长 分钟 上限' },
  { id: 'recording', cat: 'sysconf', sub: 'storage', labelKey: 'admin.sysSettings.item.recording.label', keywords: 'session recording enable cast asciicast unencrypted 启用会话录像 会话录像 录像 录制 明文' },
  { id: 'recording_days', cat: 'sysconf', sub: 'storage', labelKey: 'admin.sysSettings.item.recording_days.label', keywords: 'recording retention days cleanup 录像保留天数 录像 保留 天数 清理' },
  { id: 'recording_max_mb', cat: 'sysconf', sub: 'storage', labelKey: 'admin.sysSettings.item.recording_max_mb.label', keywords: 'recording max mb size limit 单个录像大小上限 录像 大小 上限' },
  { id: 'upload_max_mb', cat: 'sysconf', sub: 'storage', labelKey: 'admin.sysSettings.item.upload_max_mb.label', keywords: 'upload max mb file size limit 上传文件大小上限 上传 文件 大小' },
  { id: 'max_sessions_per_user', cat: 'sysconf', sub: 'sessions', labelKey: 'admin.sysSettings.item.max_sessions_per_user.label', keywords: 'max sessions per user limit 单用户最大同时会话数 会话 上限' },
  { id: 'ssh_max_sessions', cat: 'sysconf', sub: 'sessions', labelKey: 'admin.sysSettings.item.ssh_max_sessions.label', keywords: 'ssh max sessions per host sshd 单主机最大 SSH 会话数' },
  { id: 'detach_timeout', cat: 'sysconf', sub: 'sessions', labelKey: 'admin.sysSettings.item.detach_timeout.label', keywords: 'detach timeout session keep idle close 关闭页面后会话保留时长 会话 保留 超时' },
  { id: 'login_idle_timeout', cat: 'sysconf', sub: 'security', labelKey: 'admin.sysSettings.item.login_idle_timeout.label', keywords: 'login idle timeout session expire 登录空闲超时 登录 超时' },
  { id: 'login_max_age', cat: 'sysconf', sub: 'security', labelKey: 'admin.sysSettings.item.login_max_age.label', keywords: 'login max age lifetime 登录最长有效期 登录 有效期' },
  { id: 'personal_access_tokens', cat: 'sysconf', sub: 'security', labelKey: 'admin.sysSettings.item.personal_access_tokens.label', keywords: 'personal access tokens pat api cli 允许个人访问令牌 个人访问令牌 令牌' },
  { id: 'security_require_totp', cat: 'sysconf', sub: 'security', labelKey: 'admin.security.requireTotp', keywords: 'require two step 2fa totp mfa security policy 强制两步验证 两步验证 安全策略' },
  { id: 'security_forbid_saved_password', cat: 'sysconf', sub: 'security', labelKey: 'admin.security.forbidPw', keywords: 'forbid saved host passwords ssh key security policy 禁止保存主机密码 主机密码 安全策略' },
  { id: 'code_server', cat: 'sysconf', sub: 'features', labelKey: 'admin.sysSettings.item.code_server.label', keywords: 'code-server vscode editor web 网页代码编辑器 编辑器' },
  { id: 'corrald_enabled', cat: 'sysconf', sub: 'features', labelKey: 'admin.sysSettings.item.corrald_enabled.label', keywords: 'corrald helper daemon toggle 辅助进程总开关 辅助进程' },
  { id: 'default_language', cat: 'sysconf', sub: 'features', labelKey: 'admin.sysSettings.item.default_language.label', keywords: 'default language ui zh en 默认界面语言 语言' },
  { id: 'webhook_prefixes', cat: 'sysconf', sub: 'features', labelKey: 'admin.sysSettings.item.webhook_prefixes.label', keywords: 'webhook prefixes bark dingtalk wecom feishu telegram ntfy slack discord 允许的地址前缀 回调 推送 前缀' },
  { id: 'reply_refusal_notify', cat: 'sysconf', sub: 'features', labelKey: 'admin.sysSettings.item.reply_refusal_notify.label', keywords: 'reply refusal screen fallback terminal unparsed notify alert admin card 回答卡片 被拒 退回终端 无法识别 对话视图 通知 告警 推送 管理员' },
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
    keywords: 'admin administration users member role invite security policy totp 2fa corrald 管理 用户 用户管理 成员 角色 邀请 安全策略 两步验证',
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
]

const CAT_IDS = new Set<string>(SETTINGS_CATS.map((c) => c.id))
const SYS_SUB_IDS = new Set<string>(['aux_llm', 'speech', 'storage', 'sessions', 'security', 'features'])

export function isSettingsCatId(v: string | null | undefined): v is SettingsCatId {
  return !!v && CAT_IDS.has(v)
}

export function isSystemSettingsSubId(v: string | null | undefined): v is SystemSettingsSubId {
  return !!v && SYS_SUB_IDS.has(v)
}

const LEGACY_SYS_FIELD_ALIAS: Record<string, { sub: SystemSettingsSubId; focusItem: string }> = {
  aux_llm_base_url: { sub: 'aux_llm', focusItem: 'aux_llm_conn' },
  aux_llm_model: { sub: 'aux_llm', focusItem: 'aux_llm_conn' },
  aux_llm_api_key: { sub: 'aux_llm', focusItem: 'aux_llm_conn' },
  aux_llm_thought_default_enabled: { sub: 'aux_llm', focusItem: 'aux_llm_thought_defaults' },
  aux_llm_thought_default_mode: { sub: 'aux_llm', focusItem: 'aux_llm_thought_defaults' },
  aux_llm_thought_default_lang: { sub: 'aux_llm', focusItem: 'aux_llm_thought_defaults' },
  speech_base_url: { sub: 'speech', focusItem: 'speech_conn' },
  speech_model: { sub: 'speech', focusItem: 'speech_conn' },
  speech_api_key: { sub: 'speech', focusItem: 'speech_conn' },
}

const SYS_ITEM_SUB_MAP = new Map<string, SystemSettingsSubId>(
  SETTINGS_ITEMS.filter((it) => it.cat === 'sysconf' && isSystemSettingsSubId(it.sub)).map((it) => [
    it.id,
    it.sub as SystemSettingsSubId,
  ]),
)

export function parseLegacyAdminSettingsTarget(hash: string): {
  sub: SystemSettingsSubId | null
  focusItem: string | null
} {
  const trimmed = hash.replace(/^#/, '').trim()
  if (!trimmed) return { sub: null, focusItem: null }
  const groupKey = trimmed.replace(/^sys-(?:section|group)-/, '')
  if (isSystemSettingsSubId(groupKey)) {
    return { sub: groupKey, focusItem: null }
  }
  const fieldKey = trimmed.replace(/^sys-setting-/, '').replace(/-(?:label|unit|err)$/, '')
  const alias = LEGACY_SYS_FIELD_ALIAS[fieldKey]
  if (alias) return alias
  const directSub = SYS_ITEM_SUB_MAP.get(fieldKey)
  if (directSub) return { sub: directSub, focusItem: fieldKey }
  return { sub: null, focusItem: null }
}

export function parseLegacyAdminSettingsHash(hash: string): SystemSettingsSubId | null {
  return parseLegacyAdminSettingsTarget(hash).sub
}

export function visibleSettingsCats(opts: { isAdmin: boolean }): SettingsCatDef[] {
  return SETTINGS_CATS.filter((c) => !c.requiresAdmin || opts.isAdmin)
}

export function getCatDef(cat: SettingsCatId): SettingsCatDef {
  return SETTINGS_CATS.find((c) => c.id === cat) ?? SETTINGS_CATS[0]
}

export function getSubpageDef(cat: SettingsCatId, sub: string | null | undefined): SettingsSubDef | null {
  if (!sub) return null
  return SETTINGS_SUBPAGES.find((s) => s.cat === cat && s.id === sub) ?? null
}

export function parseSettingsPath(pathname: string): { cat: SettingsCatId | null; sub: SettingsSubId | null } {
  const segs = pathname.split('/').filter(Boolean)
  if (segs[0] !== 'settings') return { cat: null, sub: null }
  const rawCat = segs[1]
  if (!isSettingsCatId(rawCat)) return { cat: null, sub: null }
  const subDef = getSubpageDef(rawCat, segs[2])
  return { cat: rawCat, sub: subDef ? subDef.id : null }
}

export function buildSettingsPath(cat: SettingsCatId | null, sub?: SettingsSubId | null): string {
  if (!cat) return '/settings'
  if (sub && getSubpageDef(cat, sub)) return `/settings/${cat}/${sub}`
  return `/settings/${cat}`
}

export function visibleSettingsLinks(opts: { isAdmin: boolean; hasRecordings: boolean }): SettingsLinkDef[] {
  return SETTINGS_LINKS.filter(
    (link) => (!link.requiresAdmin || opts.isAdmin) && (!link.requiresRecordings || opts.hasRecordings),
  )
}

export interface FullPageSettingsSection {
  id: 'admin' | 'more'
  labelKey: I18nKey
  links: SettingsLinkDef[]
  cats: SettingsCatDef[]
}

// Sections shown on full-page /settings home (phones and touch tablets) at the
// bottom, below the personal category list. Desktop SettingsWorkbench surfaces
// these in its left nav.
export function fullPageSettingsSections(opts: {
  isAdmin: boolean
  hasRecordings: boolean
}): FullPageSettingsSection[] {
  const visible = visibleSettingsLinks(opts)
  const adminLinks = visible.filter((l) => l.group === 'admin')
  const adminCats = visibleSettingsCats(opts).filter((c) => c.group === 'admin')
  const moreLinks = visible.filter((l) => l.id === 'recordings')
  const sections: FullPageSettingsSection[] = []
  if (adminLinks.length > 0 || adminCats.length > 0) {
    sections.push({ id: 'admin', labelKey: 'settings.group.admin', links: adminLinks, cats: adminCats })
  }
  if (moreLinks.length > 0) {
    sections.push({ id: 'more', labelKey: 'settings.more', links: moreLinks, cats: [] })
  }
  return sections
}

export interface FilteredSettingsGroup extends SettingsGroupDef {
  cats: SettingsCatDef[]
  links: SettingsLinkDef[]
}

export function filterSettingsNav(opts: {
  query: string
  isAdmin: boolean
  hasRecordings: boolean
  visibility?: Partial<SettingsVisibility>
}): {
  cats: SettingsCatDef[]
  unmatchedCats: SettingsCatDef[]
  links: SettingsLinkDef[]
  groups: FilteredSettingsGroup[]
  items: SettingsItemDef[]
} {
  const q = opts.query.trim().toLowerCase()
  const visibleCats = visibleSettingsCats(opts)
  const visibleCatIds = new Set<SettingsCatId>(visibleCats.map((c) => c.id))
  const visibleLinks = visibleSettingsLinks(opts)
  const groupLabel = new Map<SettingsGroupId, string>(
    SETTINGS_GROUPS.map((g) => [g.id, t(g.labelKey).toLowerCase()]),
  )
  const catLabel = new Map<SettingsCatId, string>(
    visibleCats.map((c) => [c.id, t(c.labelKey).toLowerCase()]),
  )
  const matches = (group: SettingsGroupId, labelKey: I18nKey, keywords: string) => {
    if (!q) return true
    return (
      t(labelKey).toLowerCase().includes(q) ||
      (groupLabel.get(group) ?? '').includes(q) ||
      keywords.toLowerCase().includes(q)
    )
  }

  const rankedItems: { item: SettingsItemDef; rank: number; idx: number }[] = []
  if (q) {
    SETTINGS_ITEMS.forEach((item, idx) => {
      if (!visibleCatIds.has(item.cat)) return
      if (!isSettingItemVisible(item.id, opts.visibility)) return
      const label = t(item.labelKey).toLowerCase()
      const subDef = item.sub ? getSubpageDef(item.cat, item.sub) : null
      let rank = -1
      if (label === q) {
        rank = 0
      } else if (label.includes(q)) {
        rank = 1
      } else if (item.keywords.toLowerCase().includes(q)) {
        rank = 2
      } else if (
        (subDef && (t(subDef.labelKey).toLowerCase().includes(q) || subDef.keywords.toLowerCase().includes(q))) ||
        (catLabel.get(item.cat) ?? '').includes(q)
      ) {
        rank = 3
      }
      if (rank >= 0) rankedItems.push({ item, rank, idx })
    })
    rankedItems.sort((a, b) => a.rank - b.rank || a.idx - b.idx)
  }
  const items = rankedItems.map((r) => r.item)

  const matchedItemCats = new Set<SettingsCatId>(items.map((it) => it.cat))
  const cats = visibleCats.filter(
    (c) => matches(c.group, c.labelKey, c.keywords) || matchedItemCats.has(c.id),
  )
  // Categories that matched via category-level keywords even though no
  // individual item matched, so the results pane never contradicts the sidebar.
  const unmatchedCats = q ? cats.filter((c) => !matchedItemCats.has(c.id)) : []
  const links = visibleLinks.filter((l) => matches(l.group, l.labelKey, l.keywords))
  const groups: FilteredSettingsGroup[] = SETTINGS_GROUPS.map((g) => ({
    ...g,
    cats: cats.filter((c) => c.group === g.id),
    links: links.filter((l) => l.group === g.id),
  })).filter((g) => g.cats.length > 0 || g.links.length > 0)

  return { cats, unmatchedCats, links, groups, items }
}

// Ctrl/⌘+F shortcut policy in Settings:
// - Never intercept in full-page mode so browser find-in-page always works.
// - In modal mode, only intercept when focus is inside the settings modal AND
//   NOT already in the search input (so a second Ctrl/⌘+F passes through to the
//   browser's native find-in-page).
export function shouldInterceptSettingsSearchShortcut(opts: {
  modal: boolean
  key: string
  metaKey: boolean
  ctrlKey: boolean
  shiftKey?: boolean
  altKey?: boolean
  focusInModal: boolean
  focusInSearch: boolean
}): boolean {
  if (!opts.modal) return false
  if (!(opts.metaKey || opts.ctrlKey) || opts.shiftKey || opts.altKey) return false
  if (opts.key.toLowerCase() !== 'f') return false
  if (!opts.focusInModal || opts.focusInSearch) return false
  return true
}
