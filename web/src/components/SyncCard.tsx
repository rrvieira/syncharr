import { Ban, ChevronDown, ChevronUp, CircleAlert, LoaderCircle, RotateCcw } from 'lucide-react'
import { useEffect, useState } from 'react'
import { ApiError, cancelSync, fetchSync, retrySync, type Sync, type Syncing } from '../api'
import {
  describePhase,
  describeResult,
  formatDuration,
  formatLanguage,
  formatTimestamp,
  formatWhen,
  runTime,
} from '../format'

interface Props {
  sync: Sync
  /** Set when the sync is the one running. */
  syncing?: Syncing
  /** Called with a sync changed or queued by an action. */
  onChanged: (sync: Sync, notice: string) => void
  onError: (message: string) => void
}

/** A sync: what it syncs, how it went, and what can be done with it. */
export function SyncCard({ sync, syncing, onChanged, onError }: Props) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const status = syncing ? 'running' : sync.status
  const language = formatLanguage(sync.language)

  const act = async (action: () => Promise<Sync>, notice: (s: Sync) => string) => {
    setBusy(true)
    try {
      const s = await action()
      onChanged(s, notice(s))
    } catch (err) {
      const e = err as ApiError
      onError(e.problems ? Object.values(e.problems).join(' ') : e.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <article className="card" data-status={status}>
      <div className="card-head">
        <StatusIcon sync={sync} running={status === 'running'} />
        <div className="card-title">
          <h3 title={sync.video}>{sync.title}</h3>
          {language && <span className="badge">{language}</span>}
        </div>
      </div>

      <p className="card-line">
        <Outcome sync={sync} syncing={syncing} />
      </p>

      <div className="card-actions">
        {(status === 'queued' || status === 'running') && (
          <button
            type="button"
            className="btn small"
            disabled={busy}
            onClick={() => act(() => cancelSync(sync.id), () => `Canceled the sync of “${sync.title}”.`)}
          >
            <Ban size={14} aria-hidden /> {busy ? 'Canceling…' : 'Cancel'}
          </button>
        )}
        {(status === 'done' || status === 'failed' || status === 'canceled') && (
          <button
            type="button"
            className="btn small"
            disabled={busy}
            onClick={() => act(() => retrySync(sync.id), () => `Queued “${sync.title}” to sync again.`)}
          >
            <RotateCcw size={14} aria-hidden /> Sync again
          </button>
        )}
        <button type="button" className="btn small link" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? <ChevronUp size={14} aria-hidden /> : <ChevronDown size={14} aria-hidden />} Details
        </button>
      </div>

      {open && <Details sync={sync} running={status === 'running'} />}
    </article>
  )
}

function StatusIcon({ sync, running }: { sync: Sync; running: boolean }) {
  if (running) return <LoaderCircle className="status-icon running spin" size={18} aria-label="Syncing" />
  switch (sync.status) {
    case 'done':
      return <span className="status-icon done" aria-label={sync.result?.changed ? 'Synced' : 'Already in sync'} />
    case 'failed':
      return <CircleAlert className="status-icon failed" size={18} aria-label="Failed" />
    case 'canceled':
      return <Ban className="status-icon canceled" size={18} aria-label="Canceled" />
    default:
      return <span className="status-icon queued" aria-label="Queued" />
  }
}

/** One line on how the sync went, or where it stands. */
function Outcome({ sync, syncing }: { sync: Sync; syncing?: Syncing }) {
  if (syncing) {
    return (
      <>
        <strong>{describePhase(syncing.phase, syncing.percent)}</strong>
        {syncing.startedAt && <span className="muted"> · since {formatWhen(syncing.startedAt)}</span>}
        {syncing.phase === 'audio' && syncing.percent >= 0 && (
          <span className="meter" aria-hidden>
            <span style={{ width: `${syncing.percent}%` }} />
          </span>
        )}
      </>
    )
  }
  const took = runTime(sync)
  const when = sync.finishedAt ?? sync.createdAt
  switch (sync.status) {
    case 'done': {
      const r = sync.result!
      const parts = r.changed ? describeResult(r) : describeResult(r).slice(-1)
      if (took !== null) parts.push(`took ${formatDuration(took)}`)
      return (
        <>
          <strong className="ok">{r.changed ? 'Synced' : 'Already in sync'}</strong>
          <span className="muted">
            {' '}
            · {parts.join(' · ')} · {formatWhen(when)}
          </span>
        </>
      )
    }
    case 'failed':
      return (
        <>
          <strong className="failed">{sync.error}</strong>
          <span className="muted"> · {formatWhen(when)}</span>
        </>
      )
    case 'canceled':
      return <span className="muted">Canceled {formatWhen(when)}</span>
    default:
      return <span className="muted">Queued {formatWhen(sync.createdAt)}</span>
  }
}

/** The paths, times and log of a sync. */
function Details({ sync, running }: { sync: Sync; running: boolean }) {
  const [log, setLog] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (running) return
    const ctrl = new AbortController()
    fetchSync(sync.id, ctrl.signal)
      .then((s) => setLog(s.log ?? ''))
      .catch((err: Error) => {
        if (!ctrl.signal.aborted) setError(err.message)
      })
    return () => ctrl.abort()
    // The log is read again once the sync moves on.
  }, [sync.id, sync.status, running])

  return (
    <div className="details">
      <dl>
        <dt>Subtitles</dt>
        <dd>
          <code>{sync.subtitles}</code>
        </dd>
        <dt>Video</dt>
        <dd>
          <code>{sync.video}</code>
        </dd>
        <dt>Asked</dt>
        <dd>{formatTimestamp(sync.createdAt)}</dd>
        {sync.startedAt && (
          <>
            <dt>Started</dt>
            <dd>
              {formatTimestamp(sync.startedAt)}
              {sync.attempts > 1 && ` (attempt ${sync.attempts}: syncharr stopped during the others)`}
            </dd>
          </>
        )}
        {sync.finishedAt && (
          <>
            <dt>Finished</dt>
            <dd>{formatTimestamp(sync.finishedAt)}</dd>
          </>
        )}
        {sync.result && (
          <>
            <dt>Score</dt>
            <dd>{sync.result.score.toLocaleString('en', { maximumFractionDigits: 1 })}</dd>
          </>
        )}
      </dl>
      <h4>ffsubsync's log</h4>
      {running ? (
        <p className="muted">Kept once the sync ends.</p>
      ) : error ? (
        <p className="failed">{error}</p>
      ) : log === null ? (
        <p className="muted">Loading…</p>
      ) : log === '' ? (
        <p className="muted">{sync.status === 'queued' ? 'Not run yet.' : 'Nothing logged.'}</p>
      ) : (
        <pre className="log">{log}</pre>
      )}
    </div>
  )
}
