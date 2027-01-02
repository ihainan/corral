import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { Copy, KeyRound, Plus, Trash2 } from 'lucide-react'
import {
  api,
  authGen,
  errorText,
  onAuthChange,
  type CreatedPersonalAccessToken,
  type PersonalAccessToken,
  type TokenScope,
} from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { useSession } from '../app'
import { Confirm, CopyButton, Dialog, EmptyState, Field, LoadError, MenuLayer, copyText, useToast, type MenuItem } from '../components/ui'
import { formatDateTime, t } from '../i18n'
import { shortDateTime, whenText } from './pageText'
import {
  TOKEN_EXPIRY_OPTIONS,
  canCreateToken,
  countActiveTokens,
  tokenExpiryOptionKey,
  tokenScopeLabelKey,
  tokenStatusLabelKey,
  validateTokenName,
  type TokenExpiryDays,
} from './tokensLogic'

function CreateTokenDialog({
  onClose,
  onCreated,
}: {
  onClose: () => void
  onCreated: (created: CreatedPersonalAccessToken) => void
}) {
  const [name, setName] = useState('')
  const [scope, setScope] = useState<TokenScope>('read')
  const [expiry, setExpiry] = useState<TokenExpiryDays>(90)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const check = validateTokenName(name)
    if (!check.ok) {
      setErr(t(check.errorKey))
      return
    }
    setBusy(true)
    setErr('')
    try {
      const created = await api<CreatedPersonalAccessToken>('POST', '/api/me/tokens', {
        name: check.value,
        scope,
        expires_in_days: expiry,
      })
      onCreated(created)
    } catch (ex) {
      setErr(errorText(ex))
      setBusy(false)
    }
  }

  return (
    <Dialog title={t('tokens.createTitle')} onClose={onClose} busy={busy}>
      <form className="form" onSubmit={submit}>
        <Field label={t('tokens.nameLabel')} htmlFor="pat-name">
          <input
            id="pat-name"
            className="input"
            type="text"
            maxLength={64}
            autoFocus
            value={name}
            placeholder={t('tokens.namePlaceholder')}
            onChange={(e) => {
              setName(e.target.value)
              if (err) setErr('')
            }}
          />
        </Field>
        <Field label={t('tokens.scopeLabel')} htmlFor="pat-scope">
          <select
            id="pat-scope"
            className="select"
            value={scope}
            onChange={(e) => setScope(e.target.value as TokenScope)}
          >
            <option value="read">{t('tokens.scope.read')}</option>
            <option value="write">{t('tokens.scope.write')}</option>
          </select>
        </Field>
        <Field label={t('tokens.expiryLabel')} htmlFor="pat-expiry">
          <select
            id="pat-expiry"
            className="select"
            value={String(expiry)}
            onChange={(e) => setExpiry(Number(e.target.value) as TokenExpiryDays)}
          >
            {TOKEN_EXPIRY_OPTIONS.map((days) => (
              <option key={days} value={String(days)}>
                {t(tokenExpiryOptionKey(days))}
              </option>
            ))}
          </select>
        </Field>
        {err && <p className="err">{err}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? t('tokens.creating') : t('tokens.create')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

function TokenCreatedDialog({
  created,
  onClose,
}: {
  created: CreatedPersonalAccessToken
  onClose: () => void
}) {
  return (
    <Dialog title={t('tokens.createdTitle')} onClose={onClose}>
      <p className="tokens-once-warn">{t('tokens.createdOnceWarning')}</p>
      <div className="tokens-secret-box">
        <code className="tokens-secret-code">{created.token}</code>
        <CopyButton text={created.token} label={t('tokens.copyToken')} />
      </div>
      <div className="dialog-actions">
        <button type="button" className="btn btn-primary" onClick={onClose}>
          {t('tokens.done')}
        </button>
      </div>
    </Dialog>
  )
}

export function AccessTokensSubpage() {
  const { boot } = useSession()
  const toast = useToast()
  const enabled = boot?.personal_access_tokens !== false

  const [tokens, setTokens] = useState<PersonalAccessToken[] | null>(null)
  const tokensRef = useRef<PersonalAccessToken[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [createOpen, setCreateOpen] = useState(false)
  const [justCreated, setJustCreated] = useState<CreatedPersonalAccessToken | null>(null)
  const [revoking, setRevoking] = useState<PersonalAccessToken | null>(null)
  const [ctxMenu, setCtxMenu] = useState<{ token: PersonalAccessToken; anchor: DOMRect; trigger: HTMLElement | null } | null>(null)
  const ctlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    ctlRef.current?.retryNow()
  }, [])
  const reload = useCallback(() => {
    setFailed(false)
    ctlRef.current?.reload()
  }, [])

  useEffect(() => {
    const ctl = createLoadRetryController<PersonalAccessToken[]>({
      load: (signal) => api<PersonalAccessToken[]>('GET', '/api/me/tokens', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => tokensRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid tokens payload')
        tokensRef.current = list
        setTokens(list)
        setFailed(false)
      },
      onError: () => setFailed(true),
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [])

  const gate = canCreateToken(tokens, enabled)
  const activeCount = tokens ? countActiveTokens(tokens) : 0

  return (
    <section className="section" data-setting-item="accessTokens">
      <div className="tokens-head">
        {tokens && <span className="desk-n tnum">{t('tokens.activeCount', { n: activeCount })}</span>}
        <div className="spacer" />
        <button
          type="button"
          className="btn btn-primary"
          disabled={!gate.ok}
          onClick={() => setCreateOpen(true)}
        >
          <Plus size={15} aria-hidden="true" />
          <span>{t('tokens.create')}</span>
        </button>
      </div>

      {!enabled && <p className="tokens-notice">{t('tokens.disabledNotice')}</p>}
      {enabled && gate.reasonKey && <p className="tokens-notice">{t(gate.reasonKey)}</p>}

      {failed && tokens !== null && <LoadError onRetry={load} />}
      {failed && tokens === null ? (
        <LoadError onRetry={load} />
      ) : tokens === null ? (
        <p className="loading">{t('common.loading')}</p>
      ) : tokens.length === 0 ? (
        <EmptyState
          icon={<KeyRound size={22} />}
          title={t('tokens.empty')}
        />
      ) : (
        <ul className="tokens-list" aria-label={t('tokens.title')}>
          {tokens.map((tok) => (
            <li
              key={tok.id}
              className="tokens-item"
              onContextMenu={(e) => {
                if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                e.preventDefault()
                setCtxMenu({
                  token: tok,
                  anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                  trigger: e.currentTarget,
                })
              }}
            >
              <div className="tokens-item-top">
                <div className="tokens-item-title">
                  <span className="tokens-item-name">{tok.name}</span>
                  <span className="tokens-badge">{t(tokenScopeLabelKey(tok.scope))}</span>
                  <span className={`tokens-status is-${tok.status}`}>{t(tokenStatusLabelKey(tok.status))}</span>
                </div>
                {tok.status === 'active' && (
                  <button
                    type="button"
                    className="btn btn-danger-ghost tokens-revoke-btn"
                    onClick={() => setRevoking(tok)}
                  >
                    {t('tokens.revoke')}
                  </button>
                )}
              </div>
              <dl className="tokens-meta">
                <div className="tokens-meta-cell">
                  <dt>{t('tokens.col.prefix')}</dt>
                  <dd className="mono">{tok.prefix}…</dd>
                </div>
                <div className="tokens-meta-cell">
                  <dt>{t('tokens.col.created')}</dt>
                  <dd className="tnum" title={formatDateTime(tok.created_at * 1000)}>
                    {whenText(tok.created_at)}
                  </dd>
                </div>
                <div className="tokens-meta-cell">
                  <dt>{t('tokens.col.lastUsed')}</dt>
                  <dd className="tnum" title={tok.last_used_at ? formatDateTime(tok.last_used_at * 1000) : undefined}>
                    {tok.last_used_at ? whenText(tok.last_used_at) : t('tokens.neverUsed')}
                  </dd>
                </div>
                <div className="tokens-meta-cell">
                  <dt>{t('tokens.col.expires')}</dt>
                  <dd className="tnum" title={tok.expires_at ? formatDateTime(tok.expires_at * 1000) : undefined}>
                    {tok.expires_at ? shortDateTime(tok.expires_at) : t('tokens.neverExpires')}
                  </dd>
                </div>
              </dl>
            </li>
          ))}
        </ul>
      )}

      {createOpen && (
        <CreateTokenDialog
          onClose={() => setCreateOpen(false)}
          onCreated={(created) => {
            setCreateOpen(false)
            setJustCreated(created)
            reload()
          }}
        />
      )}

      {justCreated && (
        <TokenCreatedDialog
          created={justCreated}
          onClose={() => setJustCreated(null)}
        />
      )}

      {ctxMenu && (
        <MenuLayer
          label={ctxMenu.token.name}
          heading={ctxMenu.token.name}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.trigger}
          items={[
            {
              label: `${t('common.copy')} (${t('tokens.col.prefix')})`,
              icon: <Copy size={16} />,
              onSelect: () => {
                void copyText(ctxMenu.token.prefix).then((ok) => {
                  if (ok) toast(t('common.copied'))
                })
              },
            },
            ctxMenu.token.status === 'active'
              ? {
                  label: t('tokens.revoke'),
                  icon: <Trash2 size={16} />,
                  danger: true,
                  separator: true,
                  onSelect: () => setRevoking(ctxMenu.token),
                }
              : null,
          ].filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}

      {revoking && (
        <Confirm
          title={t('tokens.revokeTitle')}
          body={t('tokens.revokeBody', { name: revoking.name })}
          confirm={t('tokens.revoke')}
          danger
          onClose={() => setRevoking(null)}
          onConfirm={async () => {
            await api('DELETE', '/api/me/tokens/' + revoking.id)
            toast(t('tokens.revokeDone'))
            reload()
          }}
        />
      )}
    </section>
  )
}
