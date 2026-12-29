import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { Download, Eye, FileCode2, BookOpen, Quote, RotateCw, WrapText } from 'lucide-react'
import { api, ApiError, errorText } from '../api'
import { t } from '../i18n'
import { Dialog, DialogHead, HeadTool } from '../components/ui'
import { isDark, usePrefs } from '../prefs'
import { local } from '../storage'
import { PreviewCodeBody } from './Code'
import { Markdown, type PreviewImgProps } from './markdown'
import { resolvePreviewImageApiUrl } from './htmlSanitize'
import { createPreviewImageToken, FileTools, fileWhere, QueuedPreviewImg, useDownload } from './picture'
import { FileTypeIcon } from './fileIcons'
import { formatSize } from './fileSize'
import { formatCodeSelectionQuote, resolvePreviewSelectionQuote, type PreviewSelectionQuote } from './textQuote'
import type { LineSpan } from './paths'
export { isDockImagePath, isHtmlPath, isRasterImagePath, isSvgPath } from './filePreviewMeta'

// A text file of the host looked at in the page (GET …/files/text: its
// words as JSON, up to a megabyte — a longer one's beginning, said so, with
// a jump to its end via tail=1). Code coloured by its language where it is
// known; Markdown drawn, its source a tap away; anything else as it is. HTML
// opens as source by default with an opt-in sandboxed iframe preview
// (sandbox="allow-scripts", no allow-same-origin, served from …/files/html
// under a strict CSP); SVG opens as its graphic preview by default via
// <img src="…/files/svg"> served under a scriptless opaque-origin sandbox CSP
// so opening it in a new tab cannot run scripts under the gateway origin.

export const IMAGE_EXT = /\.(png|jpe?g|gif|webp)$/i
export const HTML_EXT = /\.html?$/i
export const SVG_EXT = /\.svg$/i
export const HTML_PREVIEW_MAX = 2 << 20 // 2 MB, matches gateway htmlMaxBytes
// (What is surely no text: offered for download, not for a look.)
const NOT_TEXT = /\.(zip|gz|tgz|tar|bz2|xz|7z|rar|zst|jar|war|whl|deb|rpm|dmg|iso|img|exe|dll|so|dylib|a|o|class|pyc|wasm|bin|dat|db|sqlite3?|pdf|docx?|xlsx?|pptx?|odt|ods|key|numbers|pages|ico|bmp|tiff?|psd|heic|avif|mp[34]|m4a|wav|flac|ogg|mov|avi|mkv|webm|ttf|otf|woff2?|eot|pt|pth|safetensors|onnx|gguf|parquet|npy|npz|pkl)$/i

const baseName = (p: string) => p.slice(p.lastIndexOf('/') + 1)

// Whether an HTML document contains src=/href= attributes referencing relative
// or external resources (not data:, blob:, #, mailto:, tel:, javascript:, about:).
// Under the preview sandbox CSP (default-src 'none'), those resources will not load.
export function htmlHasExternalRefs(html: string): boolean {
  const cleaned = html
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/(<(?:script|style)\b[^>]*>)[\s\S]*?(<\/(?:script|style)\s*>)/gi, '$1$2')
  const tagRe = /<[a-zA-Z](?:[^>"']|"[^"]*"|'[^']*')*>/g
  const attrRe = /\s(?:src|href)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+))/gi
  let tag: RegExpExecArray | null
  while ((tag = tagRe.exec(cleaned))) {
    attrRe.lastIndex = 0
    let attr: RegExpExecArray | null
    while ((attr = attrRe.exec(tag[0]))) {
      const val = (attr[1] ?? attr[2] ?? attr[3] ?? '').trim()
      if (!val || val.startsWith('#')) continue
      if (/^(?:data|blob|javascript|mailto|tel|about):/i.test(val)) continue
      return true
    }
  }
  return false
}

// Whether a file of this name is looked at in the page: a picture, or what
// may be text (the host says for sure).
export const previewable = (path: string) => IMAGE_EXT.test(path) || !NOT_TEXT.test(baseName(path))

// The language its words are coloured as, by its name (highlight.ts's grammars).
const LANG: Record<string, string> = {
  ts: 'typescript', tsx: 'typescript', mts: 'typescript', cts: 'typescript', js: 'javascript', jsx: 'javascript', mjs: 'javascript', cjs: 'javascript',
  py: 'python', pyi: 'python', go: 'go', rs: 'rust', json: 'json', jsonc: 'json', jsonl: 'json', json5: 'json', yaml: 'yaml', yml: 'yaml',
  md: 'markdown', markdown: 'markdown', css: 'css', scss: 'css', less: 'css', html: 'xml', htm: 'xml', xml: 'xml', svg: 'xml', vue: 'xml',
  sh: 'bash', bash: 'bash', zsh: 'bash', sql: 'sql', toml: 'ini', ini: 'ini', cfg: 'ini', conf: 'ini', env: 'bash',
  c: 'c', h: 'c', cpp: 'cpp', hpp: 'cpp', cc: 'cpp', java: 'java', kt: 'java', diff: 'diff', patch: 'diff', mk: 'makefile',
}
const NAMED: Record<string, string> = { dockerfile: 'dockerfile', containerfile: 'dockerfile', makefile: 'makefile', gnumakefile: 'makefile', '.bashrc': 'bash', '.zshrc': 'bash', '.profile': 'bash', '.bash_profile': 'bash', '.env': 'bash' }
// (Own keys only: a file named "constructor" is no language — review.)
const own = (o: Record<string, string>, k: string) => (Object.hasOwn(o, k) ? o[k] : undefined)
export function langOf(path: string): string | undefined {
  const n = baseName(path).toLowerCase()
  const named = own(NAMED, n)
  if (named) return named
  if (n.startsWith('.env.')) return 'bash'
  const dot = n.lastIndexOf('.')
  return dot > 0 ? own(LANG, n.slice(dot + 1)) : undefined
}

type Read = { text: string; size: number; cut: boolean; tail?: boolean }

export const HTML_ERR_MSG = 'corral-html-preview-error'

export function readError(e: unknown): string {
  switch (e instanceof ApiError ? e.code : '') {
    case 'not_text':
      return t('preview.notText')
    case 'file_not_found':
      return t('preview.gone')
    case 'not_a_file':
      return t('preview.notFile')
    case 'busy':
      return t('picture.busy')
    case 'session_ended':
      return t('preview.ended')
  }
  return errorText(e)
}

export function htmlPreviewError(status: number, code: string): string {
  switch (code) {
    case 'too_large':
      return t('preview.htmlTooLarge')
    case 'not_html':
      return t('preview.notHtml')
    default:
      return readError(new ApiError(status, code, ''))
  }
}

const MD_DRAWN_MAX = 300_000
const WRAP_KEY = 'corral.preview.wrap'

function initialPreviewWrap(): boolean {
  const saved = local.get(WRAP_KEY)
  if (saved === '1') return true
  if (saved === '0') return false
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(max-width: 520px)').matches
}

function countLines(text: string): number {
  if (!text) return 0
  let n = 1
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) === 10) n++
  }
  return text.charCodeAt(text.length - 1) === 10 ? n - 1 : n
}

// tail: its end (a command's output, a log: the newest), read again on asking,
// shown scrolled to the bottom. lines: those a reference named ("a.go:12",
// "paradigm.md:82-103"), shown scrolled to and marked — a Markdown/SVG file then
// as its source, where its lines are (not with tail: its lines are not counted).
// docked: in the dock's Files tab, its frame the tab's (its close: back to the folder).
// (asked: each ask of it, counted — the same lines asked again are scrolled to again.)
export function TextPreview({ sid, path, size, tail = false, lines: at0, onClose, onReveal, onQuoteSelection, docked = false, asked = 0, initialRaw = false }: { sid: string; path: string; size?: number; tail?: boolean; lines?: LineSpan; onClose: () => void; onReveal?: () => void; onQuoteSelection?: (formattedQuote: string) => void; docked?: boolean; asked?: number; initialRaw?: boolean }) {
  usePrefs() // (its colours follow the theme)
  const download = useDownload()
  const [read, setRead] = useState<Read | null>(null)
  const [error, setError] = useState('')
  const [errorCode, setErrorCode] = useState('')
  const [errorSize, setErrorSize] = useState<number | undefined>(undefined)
  const [again, setAgain] = useState(0)
  const [wrap, setWrap] = useState<boolean>(initialPreviewWrap)
  const toggleWrap = () => {
    setWrap((w) => {
      const next = !w
      local.set(WRAP_KEY, next ? '1' : '0')
      return next
    })
  }
  const lang = langOf(path)
  const name0 = baseName(path)
  const tailKey = [sid, path, tail ? '1' : '0', at0?.from ?? '', at0?.to ?? '', asked].join('\0')
  const [tailState, setTailState] = useState<{ key: string; tail: boolean }>(() => ({ key: tailKey, tail }))
  const effectiveTail = tailState.key === tailKey ? tailState.tail : tail
  const setTailMode = (next: boolean) => setTailState({ key: tailKey, tail: next })
  // Keep the displayed banner, line-number mode, and preview mode aligned with
  // the currently rendered payload until a head<->tail switch finishes loading.
  const shownTail = read ? Boolean(read.tail) : effectiveTail
  const switchingTail = !!read && !error && shownTail !== effectiveTail
  const at = shownTail ? undefined : at0
  const isHtml = !shownTail && HTML_EXT.test(name0)
  const isSvg = !shownTail && SVG_EXT.test(name0)
  const atFrom = at?.from
  const atTo = at?.to
  // (Another file, refresh, or lines asked for in the same view: reset immediately on
  // render so an HTML preview iframe never flashes for the new path; returning from a
  // background tab keeps the same key and preserves the user's mode — review 6.)
  const modeKey = [sid, path, atFrom ?? '', atTo ?? '', asked, again, initialRaw ? '1' : '0'].join('\0')
  const defaultSource = Boolean(initialRaw) || at !== undefined || isHtml
  const [mode, setMode] = useState<{ key: string; source: boolean }>(() => ({ key: modeKey, source: defaultSource }))
  const source = mode.key === modeKey ? mode.source : defaultSource
  const [htmlTry, setHtmlTry] = useState(0)
  const htmlErrKey = [sid, path, again, htmlTry].join('\0')
  const [htmlFailed, setHtmlFailed] = useState<{ key: string; text: string } | null>(null)
  const htmlErr = htmlFailed?.key === htmlErrKey ? htmlFailed.text : ''
  const [svgTry, setSvgTry] = useState(0)
  const svgKey = [sid, path, again, svgTry].join('\0')
  const [svgFailed, setSvgFailed] = useState<{ read: Read; key: string } | null>(null)
  const setSource = (next: boolean) => {
    setMode({ key: modeKey, source: next })
    setHtmlFailed(null)
    setSvgFailed(null)
  }
  const htmlFrame = useRef<HTMLIFrameElement>(null)
  const readFileRef = useRef('')
  useEffect(() => {
    const ctl = new AbortController()
    // Switching files clears the old content immediately; refreshing or toggling
    // head<->tail on the same file keeps the previous content and its matching
    // banner on screen until the new response arrives.
    const fileKey = `${sid}\0${path}`
    const sameFile = fileKey === readFileRef.current
    if (!sameFile) setRead(null)
    readFileRef.current = fileKey
    setError('')
    setErrorCode('')
    setErrorSize(undefined)
    const reqTail = effectiveTail
    api<Read>('GET', `/api/sessions/${sid}/files/text?path=` + encodeURIComponent(path) + (reqTail ? '&tail=1' : ''), undefined, { signal: ctl.signal }).then(
      (r) => !ctl.signal.aborted && setRead({ ...r, tail: r.tail ?? reqTail }),
      (e) => {
        if (ctl.signal.aborted) return
        setError(readError(e))
        setErrorCode(e instanceof ApiError ? e.code : '')
        setErrorSize(e instanceof ApiError && typeof e.extra?.size === 'number' ? e.extra.size : undefined)
      },
    )
    return () => ctl.abort()
  }, [sid, path, again, effectiveTail])
  // Returning from tail to head scrolls back to top once the head payload arrives.
  const box = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!read || !box.current) return
    if (!shownTail && !at) box.current.scrollTop = 0
  }, [shownTail, read, at])
  const name = name0
  const Frame = docked ? DockedFrame : Dialog
  // (Markdown drawn up to so long; a longer one shown as its source: drawing it would hold the page.)
  const md = !shownTail && lang === 'markdown' && (!read || read.text.length <= MD_DRAWN_MAX)
  const canToggle = md || isHtml || isSvg
  const htmlPreview = isHtml && !source && !!read && read.text !== '' && read.size <= HTML_PREVIEW_MAX
  const htmlFrameActive = htmlPreview && !htmlErr
  const htmlTooLarge = isHtml && !source && !!read && read.size > HTML_PREVIEW_MAX
  const svgPreview = isSvg && !source && !!read && read.text !== '' && !read.cut
  const svgTooLarge = isSvg && !source && !!read && read.cut
  const htmlExternalRefs = useMemo(() => (htmlFrameActive && read ? htmlHasExternalRefs(read.text) : false), [htmlFrameActive, read])
  // (Tied to the read object and retry key: when the file is re-read with new
  // content, retried, or toggled back into preview, the stale error clears.)
  const svgErr = !!svgPreview && !!read && svgFailed?.read === read && svgFailed.key === svgKey
  const svgSrc = svgPreview ? `/api/sessions/${encodeURIComponent(sid)}/files/svg?path=${encodeURIComponent(path)}` : ''
  useEffect(() => {
    if (!htmlFrameActive) return
    const onMsg = (e: MessageEvent) => {
      const win = htmlFrame.current?.contentWindow
      if (!win || e.source !== win) return
      const d = e.data
      if (!d || typeof d !== 'object' || d.type !== HTML_ERR_MSG || typeof d.code !== 'string') return
      const status = typeof d.status === 'number' ? d.status : 0
      setHtmlFailed({ key: htmlErrKey, text: htmlPreviewError(status, d.code) })
    }
    window.addEventListener('message', onMsg)
    return () => window.removeEventListener('message', onMsg)
  }, [htmlFrameActive, htmlErrKey])
  // (Its lines' numbers, beside them: as many as it has.)
  const lines = useMemo(() => (read ? countLines(read.text) : 0), [read])
  // The lines asked for that it has (a file changed since, or cut at a
  // megabyte, may have fewer); marked, and scrolled to with a few above.
  const marked = at && at.from <= lines ? { from: at.from, to: Math.min(at.to, lines) } : null
  const previewing = (md && !source) || htmlPreview || htmlTooLarge || svgPreview || svgTooLarge
  const asSource = !!read && read.text !== '' && !previewing
  const codeRef = useRef<HTMLDivElement>(null)
  const [selQuote, setSelQuote] = useState<PreviewSelectionQuote | null>(null)
  useEffect(() => {
    setSelQuote(null)
  }, [sid, path, asSource, read])
  useEffect(() => {
    if (!onQuoteSelection || !asSource || !read || typeof document === 'undefined') return
    const syncSel = () => {
      const next = resolvePreviewSelectionQuote(codeRef.current, read.text)
      setSelQuote((prev) =>
        prev?.fromLine === next?.fromLine && prev?.toLine === next?.toLine && prev?.text === next?.text ? prev : next,
      )
    }
    document.addEventListener('selectionchange', syncSel)
    return () => document.removeEventListener('selectionchange', syncSel)
  }, [onQuoteSelection, asSource, read])
  const handleQuoteSelection = () => {
    if (!onQuoteSelection || !selQuote) return
    const formatted = formatCodeSelectionQuote({
      path,
      fromLine: selQuote.fromLine,
      toLine: selQuote.toLine,
      text: selQuote.text,
      lang,
    })
    onQuoteSelection(formatted)
    setSelQuote(null)
    if (typeof window !== 'undefined' && typeof window.getSelection === 'function') {
      try {
        window.getSelection()?.removeAllRanges()
      } catch {
        /* ignore selection clear error */
      }
    }
  }
  const knownSize = read?.size ?? errorSize ?? size
  const bodyDark = docked ? isDark() : isDark() || (typeof document !== 'undefined' && document.documentElement.classList.contains('term-dark'))
  const resolvePreviewImage = useCallback((rel: string) => resolvePreviewImageApiUrl(sid, path, rel), [sid, path])
  const previewImageToken = useMemo(() => createPreviewImageToken(), [sid, path, again])
  const PreviewImg = useMemo(
    () => (props: PreviewImgProps) => <QueuedPreviewImg {...props} freshToken={previewImageToken} />,
    [previewImageToken],
  )
  const band = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const b = box.current
    if (!b || !at || !asSource) return
    const m = band.current
    // (Past what is shown of a cut file: its end, where that is said.)
    if (!m) {
      if (read?.cut && at.from > lines) b.scrollTop = b.scrollHeight
      return
    }
    const room = b.clientHeight
    const h = m.offsetHeight
    const lh = h / (marked ? marked.to - marked.from + 1 : 1)
    // (A short range a third down; a long one from its first line, three lines above it in sight.)
    const above = h < room * 0.6 ? (room - h) / 3 : 3 * lh
    b.scrollTop += m.getBoundingClientRect().top - b.getBoundingClientRect().top - above
  }, [read, asSource, atFrom, atTo, asked, wrap])
  // (In the dock, each ask of it: the focus to it, for its Esc — back to the folder.)
  useEffect(() => {
    if (docked) box.current?.closest<HTMLElement>('.text-preview-docked')?.focus()
  }, [docked, asked])
  return (
    <Frame title={name} onClose={onClose} wide hideTitle className={'dlg text-preview-dialog' + (docked ? ' is-docked' : '') + (htmlFrameActive ? ' is-html-preview' : '')}>
      <DialogHead
        icon={<FileTypeIcon name={name} />}
        title={name}
        titleText={path}
        oneLine
        sub={fileWhere(
          path,
          knownSize !== undefined ? formatSize(knownSize) : undefined,
          // (Lines it does not have — changed since they were named: how many it has, not lines not shown.)
          at && (read && !read.cut && at.from > lines ? t('preview.onlyLines', { n: lines }) : at.to > at.from ? t('preview.lines', { from: at.from, to: at.to }) : t('preview.line', { n: at.from })),
        )}
        subText={path}
        tools={
          <FileTools
            sid={sid}
            path={path}
            onReveal={onReveal}
            extra={
              <>
                {onQuoteSelection && asSource && selQuote && (
                  <button
                    type="button"
                    className="btn btn-primary text-preview-quote-btn"
                    onMouseDown={(e) => e.preventDefault()}
                    onClick={handleQuoteSelection}
                  >
                    <Quote size={13} aria-hidden="true" />
                    <span>{t('preview.quoteSelection', { range: selQuote.rangeLabel })}</span>
                  </button>
                )}
                {shownTail && (
                  <HeadTool label={t('preview.reload')} onClick={() => setAgain((n) => n + 1)}>
                    <RotateCw size={16} />
                  </HeadTool>
                )}
                {asSource && (
                  <HeadTool label={t('preview.wrap')} pressed={wrap} onClick={toggleWrap}>
                    <WrapText size={16} />
                  </HeadTool>
                )}
                {/* (Drawn/preview or its source: words, not an icon — a touch screen shows no hint.) */}
                {canToggle && read && (
                  <button type="button" className="btn btn-ghost text-preview-mode" aria-pressed={md || isSvg ? source : !source} onClick={() => setSource(!source)}>
                    {source ? (md ? <BookOpen size={15} /> : <Eye size={15} />) : <FileCode2 size={15} />} {t(source ? (md ? 'preview.drawn' : 'preview.view') : 'preview.source')}
                  </button>
                )}
              </>
            }
          />
        }
        onClose={onClose}
      />
      <div className={'text-preview term-vars ' + (bodyDark ? 'dark' : 'light') + (htmlFrameActive ? ' is-html-preview' : '')} ref={box}>
        {/* (Its end shown: what is left out is above.) */}
        {shownTail && !error && read?.cut && (
          <p className="text-preview-cut">
            <span>{t('preview.cutTail', { all: formatSize(read.size) })}</span>
            <button
              type="button"
              className="link-btn text-preview-cut-act"
              disabled={switchingTail}
              aria-busy={switchingTail || undefined}
              onClick={() => setTailMode(false)}
            >
              {switchingTail ? t('common.loading') : t('preview.jumpStart')}
            </button>
          </p>
        )}
        {error ? (
          <div className="picture-note" role="alert">
            <p>{error}</p>
            {errorCode === 'not_text' && knownSize !== undefined && <p className="picture-meta">{formatSize(knownSize)}</p>}
            <span className="picture-acts">
              {errorCode !== 'not_text' && (
                <button type="button" className="btn" onClick={() => setAgain((n) => n + 1)}>{t('common.retry')}</button>
              )}
              <button type="button" className="btn" onClick={() => download(sid, path)}><Download size={15} /> {t('convo.path.download')}</button>
            </span>
          </div>
        ) : !read ? (
          <p className="picture-note hint">{t('common.loading')}</p>
        ) : read.text === '' ? (
          <p className="picture-note hint">{t('preview.empty')}</p>
        ) : md && !source ? (
          <div className="text-preview-md convo-md">
            <Markdown
              text={read.text}
              soft
              allowHtml
              dark={bodyDark}
              resolveImageSrc={resolvePreviewImage}
              ImageComponent={PreviewImg}
              scrollRef={box}
            />
          </div>
        ) : htmlTooLarge ? (
          <div className="picture-note" role="alert">
            <p>{t('preview.htmlTooLarge')}</p>
            <span className="picture-acts">
              <button type="button" className="btn" onClick={() => setSource(true)}><FileCode2 size={15} /> {t('preview.source')}</button>
              <button type="button" className="btn" onClick={() => download(sid, path)}><Download size={15} /> {t('convo.path.download')}</button>
            </span>
          </div>
        ) : htmlPreview && htmlErr ? (
          <div className="picture-note" role="alert">
            <p>{htmlErr}</p>
            <span className="picture-acts">
              <button type="button" className="btn" onClick={() => setHtmlTry((n) => n + 1)}>{t('common.retry')}</button>
              <button type="button" className="btn" onClick={() => setSource(true)}><FileCode2 size={15} /> {t('preview.source')}</button>
              <button type="button" className="btn" onClick={() => download(sid, path)}><Download size={15} /> {t('convo.path.download')}</button>
            </span>
          </div>
        ) : htmlPreview ? (
          <>
            {htmlExternalRefs && <p className="text-preview-html-note">{t('preview.htmlRefs')}</p>}
            <iframe
              ref={htmlFrame}
              key={`${sid}\0${path}\0${again}\0${htmlTry}`}
              className="text-preview-html-frame"
              title={name}
              sandbox="allow-scripts"
              referrerPolicy="no-referrer"
              src={`/api/sessions/${sid}/files/html?path=${encodeURIComponent(path)}`}
            />
          </>
        ) : svgTooLarge ? (
          <div className="picture-note" role="alert">
            <p>{t('preview.svgTooLarge')}</p>
            <span className="picture-acts">
              <button type="button" className="btn" onClick={() => setSource(true)}><FileCode2 size={15} /> {t('preview.source')}</button>
              <button type="button" className="btn" onClick={() => download(sid, path)}><Download size={15} /> {t('convo.path.download')}</button>
            </span>
          </div>
        ) : svgPreview ? (
          svgErr ? (
            <div className="picture-note" role="alert">
              <p>{t('preview.svgInvalid')}</p>
              <span className="picture-acts">
                <button type="button" className="btn" onClick={() => { setSvgFailed(null); setSvgTry((n) => n + 1) }}>{t('common.retry')}</button>
                <button type="button" className="btn" onClick={() => setSource(true)}><FileCode2 size={15} /> {t('preview.source')}</button>
              </span>
            </div>
          ) : (
            <div className="text-preview-svg">
              <img
                key={svgKey}
                className="text-preview-svg-img"
                src={svgSrc}
                alt={name}
                referrerPolicy="no-referrer"
                onError={() => read && setSvgFailed({ read, key: svgKey })}
              />
            </div>
          )
        ) : (
          <div
            ref={codeRef}
            className={'text-preview-code' + (wrap ? ' is-wrap' : '')}
            style={{ '--num-ch': String(Math.max(1, lines)).length } as CSSProperties}
          >
            {/* (Lines counted from a cut-off start would not be the file's: none then.) */}
            <PreviewCodeBody
              text={read.text}
              lang={lang}
              wrap={wrap}
              showNums={!(shownTail && read.cut)}
              marked={marked}
              markRef={band}
              scrollRef={box}
              scrollToEnd={shownTail}
            />
          </div>
        )}
        {!shownTail && !error && read?.cut && !htmlPreview && !htmlTooLarge && !svgTooLarge && (
          <p className="text-preview-cut is-end">
            <span>{t('preview.cut', { all: formatSize(read.size) })}</span>
            <button
              type="button"
              className="link-btn text-preview-cut-act"
              disabled={switchingTail}
              aria-busy={switchingTail || undefined}
              onClick={() => setTailMode(true)}
            >
              {switchingTail ? t('common.loading') : t('preview.jumpEnd')}
            </button>
          </p>
        )}
      </div>
    </Frame>
  )
}

// The dock's frame for it, in place of the dialog: the same head and body, in
// the tab; focused as it opens, its Esc back to the folder (the dock's own
// Esc, from the folder, shuts the dock).
function DockedFrame({ children, className, onClose }: { title: string; onClose: () => void; wide?: boolean; hideTitle?: boolean; className?: string; children: ReactNode }) {
  const el = useRef<HTMLDivElement>(null)
  useEffect(() => el.current?.focus(), [])
  return (
    <div
      ref={el}
      tabIndex={-1}
      className={className + ' text-preview-docked'}
      onKeyDown={(e) => {
        if (e.key !== 'Escape' || e.defaultPrevented) return
        e.preventDefault()
        e.stopPropagation()
        onClose()
      }}
    >
      {children}
    </div>
  )
}
