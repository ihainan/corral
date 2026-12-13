export const CORRAL_REPO_URL = 'https://github.com/ihainan/corral'
export const CORRAL_CHANGELOG_URL = `${CORRAL_REPO_URL}/blob/main/CHANGELOG.md`
export const CORRAL_CHANGELOG_ZH_URL = `${CORRAL_REPO_URL}/blob/main/CHANGELOG.zh-CN.md`

export interface CorralDocLinks {
  quickStart: string
  hostRequirements: string
  faq: string
  changelog: string
}

export function corralChangelogUrl(lang: string): string {
  return lang.toLowerCase().startsWith('zh') ? CORRAL_CHANGELOG_ZH_URL : CORRAL_CHANGELOG_URL
}

export function corralDocLinks(lang: string): CorralDocLinks {
  const zh = lang.toLowerCase().startsWith('zh')
  if (zh) {
    return {
      quickStart: `${CORRAL_REPO_URL}/blob/main/README.zh-CN.md#%E5%BF%AB%E9%80%9F%E5%BC%80%E5%A7%8B`,
      hostRequirements: `${CORRAL_REPO_URL}/blob/main/docs/zh-CN/hosts.md`,
      faq: `${CORRAL_REPO_URL}/blob/main/docs/zh-CN/operations.md`,
      changelog: CORRAL_CHANGELOG_ZH_URL,
    }
  }
  return {
    quickStart: `${CORRAL_REPO_URL}/blob/main/README.md#getting-started`,
    hostRequirements: `${CORRAL_REPO_URL}/blob/main/docs/hosts.md`,
    faq: `${CORRAL_REPO_URL}/blob/main/docs/operations.md`,
    changelog: CORRAL_CHANGELOG_URL,
  }
}
