import { useState, type ReactNode } from 'react'
import { Copy, SquareTerminal, Wrench } from 'lucide-react'
import { t } from '../i18n'
import type { ConvoShell } from './conversation'
import { buildFailureFixDraft, buildShellOutputView } from './shellCard'

export interface ShellCommandCardProps {
  cmd: string
  shell?: ConvoShell
  running?: boolean
  time?: string
  mid?: boolean
  truncated?: boolean
  pending?: boolean
  sending?: boolean
  initialExpanded?: boolean
  onCopy?: (s: string) => void
  onDraftFix?: (draftText: string) => void
  meta?: ReactNode
  after?: ReactNode
}

// A Claude Code "!" shell command card: right-aligned on the person's side,
// pairing the command with its output (stdout, stderr, no-output, or running)
// under a hairline divider.
export function ShellCommandCard({
  cmd,
  shell,
  running = false,
  time,
  mid = false,
  truncated = false,
  pending = false,
  sending = false,
  initialExpanded = false,
  onCopy,
  onDraftFix,
  meta,
  after,
}: ShellCommandCardProps) {
  const [expanded, setExpanded] = useState(initialExpanded)
  const view = buildShellOutputView(shell, expanded, {
    omitted: t('convo.omitted'),
    omittedLines: (n) => t('convo.omittedLines', { n }),
    cut: t('convo.cut'),
  })
  const showDraftFix = !running && view.exitCode !== undefined && view.exitCode !== 0 && !!onDraftFix
  const handleDraftFix = () => {
    if (!onDraftFix || view.exitCode === undefined) return
    const stdout = [shell?.out, shell?.out_tail].filter(Boolean).join('\n')
    onDraftFix(buildFailureFixDraft({ cmd, exitCode: view.exitCode, stdout, stderr: shell?.err }))
  }

  const rootClass =
    'convo-user is-shell-card' +
    (mid ? ' is-mid' : '') +
    (pending ? ' convo-pending' + (sending ? ' is-sending' : '') : '')

  return (
    <div className={rootClass}>
      <div className="convo-shell-card">
        <div className="convo-shell-card-head">
          <span className="convo-shell-card-title">
            <SquareTerminal size={14} aria-hidden="true" />
            <span>{t('convo.shell.label')}</span>
          </span>
          {time && <span className="convo-shell-card-time">{time}</span>}
        </div>
        <div className="convo-shell-card-cmd">
          <div className="convo-shell-card-cmd-body">
            <span className="convo-shell-card-prompt" aria-hidden="true">{'$ '}</span>
            <code className="convo-shell-card-cmd-text">{cmd}</code>
            {truncated && <p className="convo-cut">{t('convo.cut')}</p>}
          </div>
          {onCopy && (
            <button
              type="button"
              className="convo-shell-card-copy"
              aria-label={t('convo.shell.copyCmd')}
              title={t('convo.shell.copyCmd')}
              onClick={() => onCopy(cmd)}
            >
              <Copy size={14} aria-hidden="true" />
            </button>
          )}
        </div>
        <div className="convo-shell-card-out">
          {running && !shell ? (
            <p className="convo-shell-card-empty" role="status">
              {t('convo.shell.running')}
            </p>
          ) : view.isEmpty ? (
            <>
              <p className="convo-shell-card-empty">{t('convo.noOutput')}</p>
              {view.exitCode !== undefined && view.exitCode !== 0 && (
                <p className="convo-shell-code">
                  <span className="convo-failed">{t('convo.exitCode', { n: String(view.exitCode) })}</span>
                  {showDraftFix && (
                    <button
                      type="button"
                      className="link-btn convo-shell-fix-btn"
                      title={t('convo.shell.draftFixTitle')}
                      onClick={handleDraftFix}
                    >
                      <Wrench size={12} aria-hidden="true" />
                      <span>{t('convo.shell.draftFix')}</span>
                    </button>
                  )}
                </p>
              )}
            </>
          ) : (
            <>
              <div className="convo-shell-card-out-row">
                <div className="convo-shell-card-streams">
                  {view.showStdout && (
                    <pre className="convo-shell-card-pre">
                      {view.stdoutHead}
                      {view.stdoutGap && (
                        <>
                          {view.stdoutHead ? '\n' : ''}
                          <span className="convo-omitted">{view.stdoutGap}</span>
                          {view.stdoutTail ? '\n' : ''}
                        </>
                      )}
                      {view.stdoutTail}
                      {view.stdoutCut && <span className="convo-omitted">{'\n' + view.stdoutCut}</span>}
                    </pre>
                  )}
                  {view.showStderr && (
                    <div className="convo-shell-card-err-block">
                      <div className="convo-shell-card-err-label">{t('convo.shell.stderr')}</div>
                      <pre className="convo-shell-card-pre is-err">
                        {view.stderrText}
                        {view.stderrCut && <span className="convo-omitted">{'\n' + view.stderrCut}</span>}
                      </pre>
                    </div>
                  )}
                  {view.exitCode !== undefined && view.exitCode !== 0 && (
                    <p className="convo-shell-code">
                      <span className="convo-failed">{t('convo.exitCode', { n: String(view.exitCode) })}</span>
                      {showDraftFix && (
                        <button
                          type="button"
                          className="link-btn convo-shell-fix-btn"
                          title={t('convo.shell.draftFixTitle')}
                          onClick={handleDraftFix}
                        >
                          <Wrench size={12} aria-hidden="true" />
                          <span>{t('convo.shell.draftFix')}</span>
                        </button>
                      )}
                    </p>
                  )}
                </div>
                {onCopy && view.copyText && (
                  <button
                    type="button"
                    className="convo-shell-card-copy"
                    aria-label={t('convo.shell.copyOut')}
                    title={t('convo.shell.copyOut')}
                    onClick={() => onCopy(view.copyText)}
                  >
                    <Copy size={14} aria-hidden="true" />
                  </button>
                )}
              </div>
              {view.canCollapse && (
                <button
                  type="button"
                  className="link-btn convo-shell-card-toggle"
                  aria-expanded={expanded}
                  onClick={() => setExpanded((v) => !v)}
                >
                  {expanded ? t('convo.shell.collapse') : t('convo.shell.expandLines', { n: view.totalLines })}
                </button>
              )}
            </>
          )}
        </div>
      </div>
      {meta}
      {after}
    </div>
  )
}
