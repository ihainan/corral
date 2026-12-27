import { useEffect, useState } from 'react'

export type MascotVariant = 'bust' | 'resting' | 'sitting' | 'watermark'
type PosesMod = typeof import('./corralMascotPoses')

const BUST = {
  s: 'M 90 446 C 94 396 116 361 148 326 L 153 310 Q 131 316 107 329 Q 116 263 173 200 C 140 162 190 65 213 54 Q 220 50 224 59 Q 242 94 254 147 L 262 140 Q 291 107 330 107 C 351 107 369 129 379 149 C 389 170 372 173 342 162 C 363 195 356 207 416 218 Q 446 223 433 250 C 414 291 402 297 353 297 Q 316 297 314 327 Q 390 359 396 446 Z',
  c: 'M 90 446 C 94 396 116 361 148 326 L 153 310 Q 131 316 107 329 Q 116 263 173 200 C 140 162 190 65 213 54 Q 220 50 224 59 Q 242 94 254 147 C 298 152 332 183 332 220 Q 332 245 300 253 C 247 265 251 284 203 303 L 215 286 Q 188 303 164 341 Q 146 372 134 446 Z M 262 140 Q 291 107 330 107 C 351 107 369 129 379 149 C 389 170 372 173 342 162 C 363 195 356 207 416 218 Q 446 223 433 250 C 414 291 402 297 353 297 Q 316 297 314 327 C 305 297 320 285 353 285 C 392 285 405 280 415 258 C 395 254 389 237 401 224 C 359 216 352 214 342 196 Q 319 149 262 140 Z M 314 207 a 10 10 0 1 0 -20 0 a 10 10 0 1 0 20 0 Z M 197 446 Q 292 399 314 327 Q 390 359 396 446 Z',
  td: 'M 149 325 C 108 320 94 386 46 394 Q 65 400 78 397 L 74 411 C 121 401 134 363 157 348 Z',
  tl: 'M 143 320 C 106 301 76 362 23 332 L 39 357 L 27 371 C 80 390 108 342 146 351 Z',
  b: 'M 150 311 C 194 329 263 343 311 312 Q 319 307 324 317 Q 330 332 330 343 C 314 376 214 387 139 347 Z',
  k: 'M 132 309 C 123 318 119 337 124 345 Q 130 354 147 357 Q 157 359 161 347 L 168 325 Q 170 318 161 312 Q 142 303 132 309 Z',
}

const META = {
  bust: ['28 40 440 420', 440, 420],
  resting: ['0 0 512 430', 512, 430],
  sitting: ['0 0 340 512', 340, 512],
  watermark: ['0 0 512 430', 512, 430],
} as const

const tok = (k: string, fb: string) => `var(--mascot-${k}, ${fb})`
const FILL = { w: tok('white', '#ffffff'), r: tok('rim', 'transparent'), c: tok('coat', '#16181d'), s: tok('scarf', '#2e60bc'), d: tok('scarf-dark', '#204588'), sw: 11 }
const WM = { w: tok('wm-white', '#ffffff'), r: tok('wm-rim', '#d0d6e0'), c: tok('wm-coat', '#aeb6c3'), s: tok('wm-scarf', '#7d9be0'), d: tok('wm-scarf-dark', '#6785cc'), sw: 6 }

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

export function CorralMascot({ variant, height = 56, className, _poses }: { variant: MascotVariant; height?: number; className?: string; _poses?: PosesMod }) {
  const [poses, setPoses] = useState<PosesMod | null>(() => _poses ?? cachedPoses)

  useEffect(() => {
    if (variant === 'bust' || _poses || cachedPoses) return
    let alive = true
    loadPoses().then((m) => { if (alive) setPoses(m) }).catch(() => {})
    return () => { alive = false }
  }, [variant, _poses])

  const [viewBox, vw, vh] = META[variant]
  const width = Math.round((height * vw) / vh)
  const cls = ['corral-mascot', `is-${variant}`, className].filter(Boolean).join(' ')
  const active = _poses ?? poses ?? cachedPoses
  const art = active ? (variant === 'sitting' ? active.SITTING_PATHS : active.RESTING_PATHS) : null
  const p = variant === 'watermark' ? WM : FILL

  return (
    <svg xmlns="http://www.w3.org/2000/svg" viewBox={viewBox} width={width} height={height} className={cls} aria-hidden="true" focusable="false" data-mascot={variant}>
      {variant === 'bust' ? (
        <g transform="translate(17 2)">
          <path fill={FILL.w} stroke={FILL.r} strokeWidth={12} strokeLinejoin="round" d={BUST.s} />
          <path fill={FILL.c} fillRule="evenodd" d={BUST.c} />
          <path fill={FILL.d} d={BUST.td} />
          <path fill={FILL.s} d={BUST.tl} />
          <path fill={FILL.s} d={BUST.b} />
          <path fill={FILL.d} d={BUST.k} />
        </g>
      ) : art ? (
        <>
          <path fill={p.w} stroke={p.r} strokeWidth={p.sw} strokeLinejoin="round" d={art.silhouette} />
          <path fill={p.c} fillRule="evenodd" d={art.coat} />
          <path fill={p.s} fillRule="evenodd" d={art.scarf} />
          <path fill={p.d} fillRule="evenodd" d={art.scarfDark} />
        </>
      ) : null}
    </svg>
  )
}
