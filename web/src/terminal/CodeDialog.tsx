import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { useWhenGone } from '../shown'
import { api, ApiError, errorText } from '../api'
import { t } from '../i18n'
import { useToast } from '../components/ui'

// VS Code in the browser (code-server on the host). Heavy progress dialog &
// polling loop live in codeDialogModal.tsx and load on demand when opened.

export interface CodeStatus {
  state: 'stopped' | 'checking' | 'downloading' | 'uploading' | 'extracting' | 'starting' | 'ready' | 'failed' | 'stopping' | 'cleanup'
  error?: string
  message?: string
  url?: string
}

export interface CodeJob {
  hostId: number
  name: string
  status: CodeStatus
  failure?: string
  readyUrl?: string
}

type CodeModalMod = typeof import('./codeDialogModal')
let cachedModal: CodeModalMod | null = null
let modalPromise: Promise<CodeModalMod> | null = null

function loadCodeModal(): Promise<CodeModalMod> {
  if (cachedModal) return Promise.resolve(cachedModal)
  if (!modalPromise) {
    modalPromise = import('./codeDialogModal').then(
      (m) => {
        cachedModal = m
        return m
      },
      (err) => {
        modalPromise = null
        throw err
      },
    )
  }
  return modalPromise
}

const REQUEST_TIMEOUT = 15000

export function useCode() {
  const toast = useToast()
  const [job, setJob] = useState<CodeJob | null>(null)
  const [modalMod, setModalMod] = useState<CodeModalMod | null>(() => cachedModal)
  const [running, setRunning] = useState<Record<number, boolean>>({})
  const task = useRef<{ ctl: AbortController; win: Window | null } | null>(null)

  const endTask = (closeTab: boolean) => {
    const cur = task.current
    task.current = null
    cur?.ctl.abort()
    if (closeTab) cur?.win?.close()
  }
  const kept = useWhenGone()
  useEffect(() => {
    kept.back()
    return () => kept.gone(() => endTask(true))
  }, [])

  const markRunning = (hostId: number, on: boolean) => setRunning((r) => ({ ...r, [hostId]: on }))

  const refresh = useCallback((hostIds: number[]) => {
    for (const id of hostIds) {
      api<CodeStatus>('GET', `/api/hosts/${id}/code`, undefined, { timeoutMs: REQUEST_TIMEOUT })
        .then((st) => markRunning(id, st.state === 'ready'))
        .catch(() => {})
    }
  }, [])

  const open = (hostId: number, name: string) => {
    endTask(true)
    const win = window.open('about:blank', '_blank')
    if (win) win.opener = null
    const mine = { ctl: new AbortController(), win }
    task.current = mine
    const isCurrent = () => task.current === mine
    setJob({ hostId, name, status: { state: 'checking' } })
    void loadCodeModal().then(
      (mod) => {
        setModalMod(() => mod)
        if (!isCurrent()) return
        void mod.runCodeStart({
          hostId,
          name,
          win,
          signal: mine.ctl.signal,
          isCurrent,
          onClearTask: () => {
            if (task.current === mine) task.current = null
          },
          onJob: setJob,
          onMarkRunning: markRunning,
        })
      },
      (e) => {
        if (!isCurrent()) return
        win?.close()
        task.current = null
        setJob(null)
        toast(errorText(e), true)
      },
    )
  }

  const stopping = useRef(new Set<number>())
  const stopCode = async (hostId: number) => {
    if (stopping.current.has(hostId)) return
    stopping.current.add(hostId)
    try {
      await api('POST', `/api/hosts/${hostId}/code/stop`)
      markRunning(hostId, false)
      toast(t('code.stopped'))
    } catch (e) {
      toast(e instanceof ApiError ? e.human : t('code.stopFailed'), true)
    } finally {
      stopping.current.delete(hostId)
    }
  }

  const close = () => {
    endTask(true)
    setJob(null)
  }

  const dialog: ReactNode =
    job && modalMod ? (
      <modalMod.CodeProgressDialog
        job={job}
        onRetry={() => open(job.hostId, job.name)}
        onClose={close}
        onOpened={() => setJob(null)}
      />
    ) : null

  return { open, stop: stopCode, running, refresh, dialog }
}
