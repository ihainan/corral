// Monochrome inline SVG icons for persistent session multiplexers (herdr and
// tmux), following currentColor and matching the visual style of agentIcons.tsx.
// Neither uses a third-party trademark: herdr is drawn as a workspace-rail +
// prompt terminal, tmux as a classic three-pane split with a bottom status bar.
import { sessionOptionParts, type MuxKind, type SessionLabelInput } from './sessionName'

export function MuxIcon({
  kind,
  size = 16,
  className,
}: {
  kind: MuxKind
  size?: number
  className?: string
}) {
  const cls = className ? `mux-icon is-${kind} ${className}` : `mux-icon is-${kind}`
  if (kind === 'herdr') {
    return (
      <svg
        className={cls}
        viewBox="0 0 16 16"
        width={size}
        height={size}
        fill="none"
        stroke="currentColor"
        strokeWidth="1.4"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <rect x="1.5" y="2" width="13" height="12" rx="2.2" />
        <path d="M5.5 2v12" />
        <circle cx="3.5" cy="5.5" r="0.85" fill="currentColor" stroke="none" />
        <circle cx="3.5" cy="8.5" r="0.85" fill="currentColor" stroke="none" />
        <path d="M8 6.2L9.8 8 8 9.8" />
        <path d="M10.6 9.8h1.7" />
      </svg>
    )
  }
  return (
    <svg
      className={cls}
      viewBox="0 0 16 16"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth="1.4"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <rect x="1.5" y="2" width="13" height="12" rx="1.8" />
      <path d="M1.5 11.2h13" />
      <rect x="2.1" y="11.6" width="11.8" height="1.8" rx="0.4" fill="currentColor" fillOpacity="0.28" stroke="none" />
      <path d="M8 2v9.2" />
      <path d="M8 6.6h6.5" />
    </svg>
  )
}

// Inline pill carrying both the multiplexer icon and its text label ("herdr" /
// "tmux") so meaning never depends on the icon alone.
export function MuxBadge({
  kind,
  size = 12,
  className = 'mux-badge',
}: {
  kind: MuxKind
  size?: number
  className?: string
}) {
  return (
    <span className={className} data-mux={kind}>
      <MuxIcon kind={kind} size={size} className="mux-badge-ic" />
      <span className="mux-badge-text">{kind}</span>
    </span>
  )
}

// Unified single-line session row content: mux icon + host + session name +
// explicit mux type text (never truncated even for long session names).
// Includes visually hidden ", " separators so screen readers announce host,
// session name, and multiplexer type distinctly instead of concatenating them.
export function SessionOptionRow({
  session,
  hostOnly,
  iconSize = 16,
}: {
  session: SessionLabelInput
  hostOnly?: boolean
  iconSize?: number
}) {
  const parts = sessionOptionParts(session, { hostOnly })
  return (
    <span className="session-opt" data-mux={parts.mux}>
      {parts.mux && <MuxIcon kind={parts.mux} size={iconSize} className="session-opt-ic" />}
      <span className="session-opt-main mux-name" title={parts.fullText}>
        <span className="session-opt-host">{parts.host}</span>
        {parts.name && (
          <>
            <span className="session-opt-sep" aria-hidden="true"> · </span>
            <span className="sr-only">, </span>
            <span className="session-opt-name">{parts.name}</span>
          </>
        )}
      </span>
      {parts.mux && (
        <>
          <span className="sr-only">, </span>
          <span className="session-opt-kind">{parts.mux}</span>
        </>
      )}
    </span>
  )
}
