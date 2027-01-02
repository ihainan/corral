import { useEffect, useRef, useState, type ComponentProps, type CSSProperties } from 'react'
import { hasActiveUploads } from '../api'
import { t } from '../i18n'
import { activeReloadBlocker, hasTrackedDrafts, reloadPage } from '../leaveGuard'
import { hasActiveDownloads } from '../saveFile'
import { termScheme, usePrefs } from '../prefs'
import { Confirm, Dialog } from '../components/ui'
import { chromeVars } from '../terminal/themes'

// Non-primary routes and heavy pages (terminal emulator, recordings, settings,
// admin, hosts, keys, auth, two-step) are loaded on demand rather than bundled
// into the initial entry chunk. Each loader caches its resolved module so once
// loaded (or preloaded on idle / matching URL), subsequent renders draw
// synchronously with zero fallback flash.

type TerminalModule = typeof import('./Terminal')
type RecordingsModule = typeof import('./Recordings')
type AdminModule = typeof import('./Admin')
type SettingsModule = typeof import('./Settings')
type SubscriptionsModule = typeof import('./Subscriptions')
type KeysModule = typeof import('./Keys')
type HostEditModule = typeof import('./HostEdit')
type HostDiagnosticsModule = typeof import('./HostDiagnostics')
type HostsModule = typeof import('./Hosts')
type TwoStepModule = typeof import('./TwoStep')
type AuthModule = typeof import('./Auth')
type MobileTerminalsModule = typeof import('./MobileTerminalsPage')

function createLazyLoader<M>(importer: () => Promise<M>) {
  let cached: M | null = null
  let loading: Promise<M> | null = null
  const load = (): Promise<M> => {
    if (cached) return Promise.resolve(cached)
    // (Failed, as offline: asked again next time, not kept as failed.)
    loading ??= importer().then(
      (m) => (cached = m),
      (e) => {
        loading = null
        throw e
      },
    )
    return loading
  }
  return { get: () => cached, load }
}

const terminalLoader = createLazyLoader<TerminalModule>(() => import('./Terminal'))
const recordingsLoader = createLazyLoader<RecordingsModule>(() => import('./Recordings'))
const adminLoader = createLazyLoader<AdminModule>(() => import('./Admin'))
const settingsLoader = createLazyLoader<SettingsModule>(() => import('./Settings'))
const subscriptionsLoader = createLazyLoader<SubscriptionsModule>(() => import('./Subscriptions'))
const keysLoader = createLazyLoader<KeysModule>(() => import('./Keys'))
const hostEditLoader = createLazyLoader<HostEditModule>(() => import('./HostEdit'))
const hostDiagnosticsLoader = createLazyLoader<HostDiagnosticsModule>(() => import('./HostDiagnostics'))
const hostsLoader = createLazyLoader<HostsModule>(() => import('./Hosts'))
const twoStepLoader = createLazyLoader<TwoStepModule>(() => import('./TwoStep'))
const authLoader = createLazyLoader<AuthModule>(() => import('./Auth'))
const mobileTerminalsLoader = createLazyLoader<MobileTerminalsModule>(() => import('./MobileTerminalsPage'))

export const preloadTerminal = terminalLoader.load
export const preloadAdmin = adminLoader.load
export const preloadSettings = settingsLoader.load
export const preloadSubscriptions = subscriptionsLoader.load
export const preloadKeys = keysLoader.load
export const preloadHostEdit = hostEditLoader.load
export const preloadHostDiagnostics = hostDiagnosticsLoader.load
export const preloadHosts = hostsLoader.load
export const preloadTwoStep = twoStepLoader.load
export const preloadAuth = authLoader.load

// useModule: the module once loaded (at once, if it is), loading it if not;
// failed: said so (a browser keeps a module's failure for the page: only a
// reload asks for it again).
function useModule<M>(now: M | null, load: () => Promise<M>): { mod: M | null; failed: boolean } {
  const [mod, setMod] = useState(now)
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    if (mod) return
    let live = true
    load().then(
      (m) => live && setMod(() => m),
      () => live && setFailed(true),
    )
    return () => {
      live = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  return { mod: mod ?? now, failed }
}

export function LoadFailed() {
  const [confirmReason, setConfirmReason] = useState<'draft' | 'active' | null>(null)
  const requestReload = () => {
    if (hasTrackedDrafts()) {
      setConfirmReason('draft')
      return
    }
    if (activeReloadBlocker() || hasActiveUploads() || hasActiveDownloads()) {
      setConfirmReason('active')
      return
    }
    // Reload without calling allowLeave() so installLeaveGuard's beforeunload
    // still protects open terminals when confirmLeave is enabled.
    location.reload()
  }
  return (
    <div className="lazy-failed" role="alert">
      <p>{t('app.partFailed')}</p>
      <button type="button" className="btn" onClick={requestReload}>
        {t('app.reload')}
      </button>
      {confirmReason && (
        <Confirm
          title={t(confirmReason === 'draft' ? 'settings.unsavedTitle' : 'app.reloadActiveTitle')}
          body={t(confirmReason === 'draft' ? 'settings.unsavedBody' : 'app.reloadActiveBody')}
          confirm={t('app.reload')}
          danger
          onClose={() => setConfirmReason(null)}
          onConfirm={() => {
            setConfirmReason(null)
            reloadPage()
          }}
        />
      )}
    </div>
  )
}

export function TerminalPage(props: ComponentProps<TerminalModule['TerminalPage']>) {
  const prefs = usePrefs() // (its colours, should they change meanwhile)
  const { mod: m, failed } = useModule(terminalLoader.get(), terminalLoader.load)
  // (Outer shell follows app theme; inner terminal stage holds the terminal palette while loading.)
  if (m) return <m.TerminalPage {...props} />
  const scheme = termScheme()
  const uiDark =
    prefs.theme === 'dark' ||
    (prefs.theme !== 'light' &&
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-color-scheme: dark)').matches)
  return (
    <div className={'term-root ' + (uiDark ? 'dark' : 'light') + (props.active === false ? ' inactive' : '')} aria-busy={!failed}>
      <div
        className={'term-body' + ' term-stage term-vars ' + (scheme.dark ? 'dark' : 'light')}
        style={{ background: scheme.theme?.background, ...chromeVars(scheme) } as CSSProperties}
      >
        {failed && <LoadFailed />}
      </div>
    </div>
  )
}

export function RecordingsPage() {
  const { mod: m, failed } = useModule(recordingsLoader.get(), recordingsLoader.load)
  return m ? <m.RecordingsPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function RecordingPlayerPage(props: ComponentProps<RecordingsModule['RecordingPlayerPage']>) {
  const { mod: m, failed } = useModule(recordingsLoader.get(), recordingsLoader.load)
  return m ? <m.RecordingPlayerPage {...props} /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function AdminUsersPage() {
  const { mod: m, failed } = useModule(adminLoader.get(), adminLoader.load)
  return m ? <m.AdminUsersPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function AdminUserDetailPage(props: ComponentProps<AdminModule['AdminUserDetailPage']>) {
  const { mod: m, failed } = useModule(adminLoader.get(), adminLoader.load)
  return m ? <m.AdminUserDetailPage {...props} /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function AdminAuditPage() {
  const { mod: m, failed } = useModule(adminLoader.get(), adminLoader.load)
  return m ? <m.AdminAuditPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function SettingsPage() {
  const { mod: m, failed } = useModule(settingsLoader.get(), settingsLoader.load)
  return m ? <m.SettingsPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function SettingsDialog(props: ComponentProps<SettingsModule['SettingsDialog']>) {
  const { mod: m, failed } = useModule(settingsLoader.get(), settingsLoader.load)
  const seenCloseNonce = useRef(props.closeRequestNonce ?? 0)
  const innerMountedRef = useRef(Boolean(m))
  const onCloseRef = useRef(props.onClose)
  onCloseRef.current = props.onClose
  useEffect(() => {
    const wasInnerMounted = innerMountedRef.current
    innerMountedRef.current = Boolean(m)
    const next = props.closeRequestNonce ?? 0
    if (next === seenCloseNonce.current) return
    seenCloseNonce.current = next
    // Handle closeRequestNonce in the outer wrapper whenever the inner dialog
    // was not yet committed before this render (loading, failed, or the exact
    // handoff render where inner mounts for the first time and initializes its
    // own handledCloseNonce to `next`).
    if (!wasInnerMounted) onCloseRef.current()
  }, [props.closeRequestNonce, m])
  if (m) return <m.SettingsDialog {...props} />
  return (
    <Dialog title={t('nav.settings')} onClose={props.onClose}>
      {failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>}
    </Dialog>
  )
}

export function SubscriptionsPage() {
  const { mod: m, failed } = useModule(subscriptionsLoader.get(), subscriptionsLoader.load)
  return m ? <m.SubscriptionsPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function KeysPage() {
  const { mod: m, failed } = useModule(keysLoader.get(), keysLoader.load)
  return m ? <m.KeysPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function HostEditPage(props: ComponentProps<HostEditModule['HostEditPage']>) {
  const { mod: m, failed } = useModule(hostEditLoader.get(), hostEditLoader.load)
  return m ? <m.HostEditPage {...props} /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function HostDiagnosticsPage(props: ComponentProps<HostDiagnosticsModule['HostDiagnosticsPage']>) {
  const { mod: m, failed } = useModule(hostDiagnosticsLoader.get(), hostDiagnosticsLoader.load)
  return m ? <m.HostDiagnosticsPage {...props} /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function HostsPage(props: ComponentProps<HostsModule['HostsPage']>) {
  const { mod: m, failed } = useModule(hostsLoader.get(), hostsLoader.load)
  return m ? <m.HostsPage {...props} /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function RequireTwoStepPage() {
  const { mod: m, failed } = useModule(twoStepLoader.get(), twoStepLoader.load)
  return m ? <m.RequireTwoStepPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function LoginPage() {
  const { mod: m, failed } = useModule(authLoader.get(), authLoader.load)
  return m ? <m.LoginPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function NewPasswordPage() {
  const { mod: m, failed } = useModule(authLoader.get(), authLoader.load)
  return m ? <m.NewPasswordPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function SetupPage() {
  const { mod: m, failed } = useModule(authLoader.get(), authLoader.load)
  return m ? <m.SetupPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function InvitePage(props: ComponentProps<AuthModule['InvitePage']>) {
  const { mod: m, failed } = useModule(authLoader.get(), authLoader.load)
  return m ? <m.InvitePage {...props} /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}

export function MobileTerminalsPage() {
  const { mod: m, failed } = useModule(mobileTerminalsLoader.get(), mobileTerminalsLoader.load)
  return m ? <m.MobileTerminalsPage /> : failed ? <LoadFailed /> : <p className="loading">{t('common.loading')}</p>
}
