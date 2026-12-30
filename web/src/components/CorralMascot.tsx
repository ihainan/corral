import { useEffect, useState } from 'react'

export type MascotVariant = 'perch' | 'chibi'
export type MascotMood = 'alert' | 'cover' | 'peek' | 'resting' | 'petted'
type PosesMod = typeof import('./corralMascotPoses')
type Eye = { readonly cx: number; readonly cy: number; readonly r: number }

const M = { perch: [512, 498], chibi: [414, 512] } as const
const T = {
  w: 'var(--mascot-white, #fff)',
  r: 'var(--mascot-rim, transparent)',
  c: 'var(--mascot-coat, #16181d)',
  s: 'var(--mascot-scarf, #2e60bc)',
  d: 'var(--mascot-scarf-dark, #204588)',
}
const o = (x: number, y: number) => ({ transformOrigin: `${x}px ${y}px` })
const O = { ear: o(278, 146), rib: o(350, 326), sRib: o(364, 330), tail: o(292, 442), cEar: o(152, 142), cRib: o(124, 292) }
const R = { className: 'corral-mascot-rims', fill: 'none', stroke: T.r, strokeWidth: 11, strokeLinejoin: 'round' } as const
const C = { e: 'cm-ear-up', r: 'cm-ribbon-tails', t: 'cm-chibi-tail', p: 'cm-paw-down' }
const f = (n: number) => n.toFixed(1)
const eyeArc = ({ cx, cy, r }: Eye) => `M${f(cx - r * 1.15)} ${f(cy + 2)} Q${f(cx)} ${f(cy - r * 1.2)} ${f(cx + r * 1.15)} ${f(cy + 2)}`

let cached: PosesMod | null = null
let pending: Promise<PosesMod> | null = null
const loadPoses = () => cached ? Promise.resolve(cached) : (pending ??= import('./corralMascotPoses').then((m) => (cached = m), (e) => { pending = null; throw e }))

export function primeMascotPosesForTest(mod: PosesMod | null): void {
  cached = mod
  pending = mod ? Promise.resolve(mod) : null
}

const ev = (fill: string, d: string) => <path fill={fill} fillRule="evenodd" d={d} />
const coat = (a: string, b: string) => <><path fill={T.w} d={a} />{ev(T.c, b)}</>
const scarf = (a: string, b: string) => <>{ev(T.s, a)}{ev(T.d, b)}</>
const ribG = (st: ReturnType<typeof o>, a: string, b: string) => <g className={C.r} style={st}>{scarf(a, b)}</g>
const eye = (e: Eye) => <><circle className="cm-eye-open" style={o(e.cx, e.cy)} cx={e.cx} cy={e.cy} r={e.r} fill={T.w} /><path className="cm-eye-arc" d={eyeArc(e)} fill="none" stroke={T.w} strokeWidth={5.5} strokeLinecap="round" /></>

export function CorralMascot({ variant, mood = 'alert', height = 54, className, _poses }: { variant: MascotVariant; mood?: MascotMood; height?: number; className?: string; _poses?: PosesMod }) {
  const [poses, setPoses] = useState<PosesMod | null>(() => _poses ?? cached)
  useEffect(() => {
    if (_poses || cached) return
    let alive = true
    loadPoses().then((m) => { if (alive) setPoses(m) }).catch(() => {})
    return () => { alive = false }
  }, [_poses])

  const [vw, vh] = M[variant]
  const width = Math.round((height * vw) / vh)
  const cls = ['corral-mascot', `is-${variant}`, `mood-${mood}`, className].filter(Boolean).join(' ')
  const a = _poses ?? poses ?? cached
  const shy = variant === 'perch' && (mood === 'cover' || mood === 'peek')
  const s = shy ? (mood === 'cover' ? a?.COVER_RIG : a?.PEEK_RIG) : null
  const p = variant === 'perch' && !shy ? a?.PERCH_RIG : null
  const c = variant === 'chibi' ? a?.CHIBI_RIG : null

  return (
    <svg xmlns="http://www.w3.org/2000/svg" viewBox={`0 0 ${vw} ${vh}`} width={width} height={height} className={cls} aria-hidden="true" focusable="false" data-mascot={variant} data-mood={mood}>
      {s ? <>
        <g {...R}><path className={C.r} style={O.sRib} d={s.tails} /><path d={s.bodySil} /></g>
        {ribG(O.sRib, s.tails, s.tailsDark)}
        {coat(s.bodySil, s.bodyCoat)}
        {s.eye ? <circle className="cm-peek-eye" cx={s.eye.cx} cy={s.eye.cy} r={s.eye.r} fill={T.w} /> : null}
        {scarf(s.collar, s.collarDark)}
      </> : p ? <>
        <g {...R}><path className={C.e} style={O.ear} d={p.earUp} /><path className={C.r} style={O.rib} d={p.tails} /><path d={p.bodySil} /><path className={C.p} d={p.pawDownSil} /></g>
        <path className={C.e} style={O.ear} fill={T.c} d={p.earUp} />
        {ribG(O.rib, p.tails, p.tailsDark)}
        {coat(p.bodySil, p.bodyCoat)}
        {eye(p.eye)}
        {scarf(p.collar, p.collarDark)}
        <g className={C.p}>{coat(p.pawDownSil, p.pawDownCoat)}</g>
      </> : c ? <>
        <g {...R}><path className={C.e} style={O.cEar} d={c.earUp} /><path className={C.t} style={O.tail} d={c.tailSil} /><path className={C.r} style={O.cRib} d={c.tails} /><path d={c.bodySil} /></g>
        <g className={C.t} style={O.tail}>{coat(c.tailSil, c.tailCoat)}</g>
        {coat(c.bodySil, c.bodyCoat)}
        <path className={C.e} style={O.cEar} fill={T.c} d={c.earUp} />
        {eye(c.eye)}
        {ev(T.s, c.collar)}
        {ribG(O.cRib, c.tails, c.tailsDark)}
      </> : null}
    </svg>
  )
}
