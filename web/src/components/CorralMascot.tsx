import { useEffect, useState } from 'react'

export type MascotVariant = 'perch' | 'chibi'
export type MascotMood = 'alert' | 'cover' | 'peek' | 'resting' | 'petted'
type PosesMod = typeof import('./corralMascotPoses')
type Eye = { readonly cx: number; readonly cy: number; readonly r: number }

const META = { perch: ['0 0 512 498', 512, 498], chibi: ['0 0 414 512', 414, 512] } as const
const tok = (k: string, fb: string) => `var(--mascot-${k}, ${fb})`
const T = { w: tok('white', '#ffffff'), r: tok('rim', 'transparent'), c: tok('coat', '#16181d'), s: tok('scarf', '#2e60bc'), d: tok('scarf-dark', '#204588') }
const O = { ear: { transformOrigin: '278px 146px' }, rib: { transformOrigin: '350px 326px' }, arm: { transformOrigin: '146px 330px' }, tail: { transformOrigin: '284px 432px' } }
const eyeArc = (e: Eye) => `M${(e.cx - e.r * 1.15).toFixed(1)} ${(e.cy + 2).toFixed(1)} Q${e.cx.toFixed(1)} ${(e.cy - e.r * 1.2).toFixed(1)} ${(e.cx + e.r * 1.15).toFixed(1)} ${(e.cy + 2).toFixed(1)}`

let cachedPoses: PosesMod | null = null
let posesPromise: Promise<PosesMod> | null = null

const loadPoses = () =>
  cachedPoses
    ? Promise.resolve(cachedPoses)
    : (posesPromise ??= import('./corralMascotPoses').then(
        (m) => (cachedPoses = m),
        (e) => { posesPromise = null; throw e },
      ))

export function primeMascotPosesForTest(mod: PosesMod | null): void {
  cachedPoses = mod
  posesPromise = mod ? Promise.resolve(mod) : null
}

const coatPair = (sil: string, coat: string) => (
  <>
    <path fill={T.w} d={sil} />
    <path fill={T.c} fillRule="evenodd" d={coat} />
  </>
)

const scarfPair = (a: string, b: string) => (
  <>
    <path fill={T.s} fillRule="evenodd" d={a} />
    <path fill={T.d} fillRule="evenodd" d={b} />
  </>
)

const renderEye = (e: Eye) => (
  <>
    <circle className="cm-eye-open" cx={e.cx} cy={e.cy} r={e.r} fill={T.w} />
    <path className="cm-eye-arc" d={eyeArc(e)} fill="none" stroke={T.w} strokeWidth={5.5} strokeLinecap="round" />
  </>
)

export function CorralMascot({ variant, mood = 'alert', height = 54, className, _poses }: { variant: MascotVariant; mood?: MascotMood; height?: number; className?: string; _poses?: PosesMod }) {
  const [poses, setPoses] = useState<PosesMod | null>(() => _poses ?? cachedPoses)

  useEffect(() => {
    if (_poses || cachedPoses) return
    let alive = true
    loadPoses().then((m) => { if (alive) setPoses(m) }).catch(() => {})
    return () => { alive = false }
  }, [_poses])

  const [viewBox, vw, vh] = META[variant]
  const width = Math.round((height * vw) / vh)
  const cls = ['corral-mascot', `is-${variant}`, `mood-${mood}`, className].filter(Boolean).join(' ')
  const active = _poses ?? poses ?? cachedPoses
  const p = active?.PERCH_RIG
  const c = active?.CHIBI_RIG

  return (
    <svg xmlns="http://www.w3.org/2000/svg" viewBox={viewBox} width={width} height={height} className={cls} aria-hidden="true" focusable="false" data-mascot={variant} data-mood={mood}>
      {p && variant === 'perch' ? (
        <>
          <g className="corral-mascot-rims" fill="none" stroke={T.r} strokeWidth={11} strokeLinejoin="round">
            <path className="cm-ear-up" style={O.ear} d={p.earUp} />
            <path className="cm-ribbon-tails" style={O.rib} d={p.tails} />
            <path d={p.bodySil} />
            <path className="cm-paw-down" d={p.pawDownSil} />
          </g>
          <path className="cm-ear-up" style={O.ear} fill={T.c} d={p.earUp} />
          <g className="cm-ribbon-tails" style={O.rib}>{scarfPair(p.tails, p.tailsDark)}</g>
          {coatPair(p.bodySil, p.bodyCoat)}
          {renderEye(p.eye)}
          <g className="cm-arm-up" style={O.arm}>{coatPair(p.armUpSil, p.armUpCoat)}</g>
          {scarfPair(p.collar, p.collarDark)}
          <g className="cm-paw-down">{coatPair(p.pawDownSil, p.pawDownCoat)}</g>
        </>
      ) : c ? (
        <>
          <g className="corral-mascot-rims" fill="none" stroke={T.r} strokeWidth={11} strokeLinejoin="round">
            <path className="cm-chibi-tail" style={O.tail} d={c.tailSil} />
            <path d={c.bodySil} />
          </g>
          <g className="cm-chibi-tail" style={O.tail}>{coatPair(c.tailSil, c.tailCoat)}</g>
          {coatPair(c.bodySil, c.bodyCoat)}
          {renderEye(c.eye)}
          {scarfPair(c.scarf, c.scarfDark)}
        </>
      ) : null}
    </svg>
  )
}
