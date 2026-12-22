import { Fragment, useCallback, useEffect, useState } from 'react'
import { ChevronRight, ExternalLink, Sparkles } from 'lucide-react'
import { api, ApiError } from '../api'
import { getLang, subscribeLang, t } from '../i18n'
import { corralChangelogUrl } from '../lib/docLinks'
import { AppLink } from './AppLink'
import { Dialog, DialogHead, LoadError } from './ui'

export const APP_CHANGELOG_OPEN_EVENT = 'corral:open-changelog'

export interface AppChangelogOpenDetail {
  fromUpdateNotice?: boolean
}

export function openAppChangelog(opts?: AppChangelogOpenDetail): void {
  if (typeof window === 'undefined') return
  window.dispatchEvent(new CustomEvent<AppChangelogOpenDetail>(APP_CHANGELOG_OPEN_EVENT, { detail: opts ?? {} }))
}

export interface AppChangelogEntry {
  id: string
  title_en: string
  title_zh: string
  latest?: boolean
  en: string[]
  zh: string[]
}

export interface AppChangelogResponse {
  current_version: string
  current_commit?: string
  entries: AppChangelogEntry[]
}

export interface InlineCodeSegment {
  code: boolean
  text: string
}

// Splits a plain changelog bullet on paired inline backticks (`...`) without
// HTML parsing so callers can render `<code>` React elements safely.
export function splitInlineCode(text: string): InlineCodeSegment[] {
  if (!text) return []
  if (!text.includes('`')) return [{ code: false, text }]
  const out: InlineCodeSegment[] = []
  let plain = ''
  let i = 0
  while (i < text.length) {
    if (text[i] === '`') {
      const close = text.indexOf('`', i + 1)
      if (close > i + 1) {
        if (plain) {
          out.push({ code: false, text: plain })
          plain = ''
        }
        out.push({ code: true, text: text.slice(i + 1, close) })
        i = close + 1
        continue
      }
      if (close === i + 1) {
        plain += '``'
        i = close + 1
        continue
      }
    }
    plain += text[i]
    i++
  }
  if (plain) out.push({ code: false, text: plain })
  return out
}

export function formatChangelogVersion(version?: string, commit?: string): string | undefined {
  const v = version?.trim()
  if (!v) return undefined
  const c = commit?.trim()
  if (!c) return v
  const short = c.slice(0, 7)
  if (short && !v.includes(short)) return `${v} (${short})`
  return v
}

function renderBulletLine(line: string) {
  const segs = splitInlineCode(line)
  return segs.map((seg, idx) => (seg.code ? <code key={idx}>{seg.text}</code> : <Fragment key={idx}>{seg.text}</Fragment>))
}

export function ChangelogDialog({
  fromUpdateNotice = false,
  onReload,
  onClose,
}: {
  fromUpdateNotice?: boolean
  onReload?: () => void
  onClose: () => void
}) {
  const [data, setData] = useState<AppChangelogResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [failed, setFailed] = useState(false)
  const [lang, setLangState] = useState(getLang)

  useEffect(() => subscribeLang(() => setLangState(getLang())), [])

  const load = useCallback((signal?: AbortSignal) => {
    setLoading(true)
    setFailed(false)
    api<AppChangelogResponse>('GET', '/api/changelog', undefined, { signal })
      .then((res) => {
        setData(res)
        setLoading(false)
      })
      .catch((e) => {
        if (e instanceof ApiError && e.code === 'aborted') return
        setFailed(true)
        setLoading(false)
      })
  }, [])

  useEffect(() => {
    const ctl = new AbortController()
    load(ctl.signal)
    return () => ctl.abort()
  }, [load])

  const isZh = lang.toLowerCase().startsWith('zh')
  const titleOf = (entry: AppChangelogEntry) =>
    isZh ? entry.title_zh || entry.title_en || entry.id : entry.title_en || entry.title_zh || entry.id
  const linesOf = (entry: AppChangelogEntry) =>
    isZh ? (entry.zh?.length ? entry.zh : entry.en ?? []) : entry.en?.length ? entry.en : entry.zh ?? []

  const entries = (data?.entries ?? []).filter((entry) => {
    const lines = linesOf(entry)
    return Array.isArray(lines) && lines.length > 0
  })
  const latest = entries[0]
  const older = entries.slice(1)
  const versionLabel = formatChangelogVersion(data?.current_version, data?.current_commit)
  const countLabel = (n: number) => (n === 1 ? t('app.changelogCountOne') : t('app.changelogCount', { n }))

  return (
    <Dialog title={t('app.changelogTitle')} onClose={onClose} wide hideTitle className="dlg corrald-changelog-dialog">
      <DialogHead
        title={t('app.changelogTitle')}
        sub={versionLabel ? t('app.changelogSub', { version: versionLabel }) : undefined}
        icon={<Sparkles size={18} />}
        tile
        onClose={onClose}
      />
      <div className="dlg-body">
        {loading ? (
          <p className="loading">{t('common.loading')}</p>
        ) : failed ? (
          <LoadError onRetry={() => load()} />
        ) : !latest ? (
          <p className="hint">{t('app.changelogEmpty')}</p>
        ) : (
          <div className="corrald-changelog">
            <section className="corrald-changelog-ver is-latest" key={latest.id}>
              <div className="corrald-changelog-ver-head">
                <div className="corrald-changelog-ver-id">
                  <h3 className="corrald-changelog-ver-num">{titleOf(latest)}</h3>
                  <span className="corrald-changelog-tag">{t('app.changelogLatest')}</span>
                </div>
                <span className="corrald-changelog-count">{countLabel(linesOf(latest).length)}</span>
              </div>
              <ul className="corrald-changelog-list">
                {linesOf(latest).map((line, i) => (
                  <li key={i}>
                    <span className="corrald-changelog-dot" aria-hidden="true" />
                    <span className="corrald-changelog-item-text">{renderBulletLine(line)}</span>
                  </li>
                ))}
              </ul>
            </section>
            {older.length > 0 && (
              <div className="corrald-changelog-older">
                <p className="corrald-changelog-older-label">{t('app.changelogOlder')}</p>
                {older.map((entry) => {
                  const lines = linesOf(entry)
                  return (
                    <details className="corrald-changelog-ver is-older" key={entry.id}>
                      <summary className="corrald-changelog-summary">
                        <ChevronRight size={16} className="corrald-changelog-chev" aria-hidden="true" />
                        <span className="corrald-changelog-ver-num">{titleOf(entry)}</span>
                        <span className="corrald-changelog-count">{countLabel(lines.length)}</span>
                      </summary>
                      <ul className="corrald-changelog-list is-older">
                        {lines.map((line, i) => (
                          <li key={i}>
                            <span className="corrald-changelog-dot" aria-hidden="true" />
                            <span className="corrald-changelog-item-text">{renderBulletLine(line)}</span>
                          </li>
                        ))}
                      </ul>
                    </details>
                  )
                })}
              </div>
            )}
          </div>
        )}
      </div>
      <div className="dlg-foot">
        <AppLink className="btn" href={corralChangelogUrl(lang)} newTab>
          {t('app.changelogFullGithub')}
          <ExternalLink size={14} aria-hidden="true" />
        </AppLink>
        {fromUpdateNotice && onReload ? (
          <>
            <button type="button" className="btn" onClick={onClose}>
              {t('common.close')}
            </button>
            <button type="button" className="btn btn-primary" onClick={onReload}>
              {t('app.reload')}
            </button>
          </>
        ) : (
          <button type="button" className="btn btn-primary" onClick={onClose}>
            {t('common.close')}
          </button>
        )}
      </div>
    </Dialog>
  )
}
