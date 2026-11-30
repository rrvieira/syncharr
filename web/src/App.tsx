import { Captions, CircleAlert, ListVideo, RotateCw, Search, SettingsIcon, X, type LucideIcon } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import { fetchStatus, fetchSyncs, type Status, type Sync } from './api'
import { SettingsPage } from './components/SettingsPage'
import { SyncCard } from './components/SyncCard'
import { describePhase, formatLanguage, plural } from './format'

type Tab = 'syncs' | 'settings'

/** The browser URL is the tab shown; Telegram links to the syncs. */
const TABS: { tab: Tab; path: string; label: string; icon: LucideIcon }[] = [
  { tab: 'syncs', path: '/', label: 'Syncs', icon: ListVideo },
  { tab: 'settings', path: '/settings', label: 'Settings', icon: SettingsIcon },
]

function readTab(): Tab {
  const path = window.location.pathname.replace(/\/+$/, '') || '/'
  return TABS.find((t) => t.path === path)?.tab ?? 'syncs'
}

type Filter = 'all' | 'failed'

interface Notice {
  text: string
  failed?: boolean
}

const NOTICE_MS = 8000
/** How often the status is read while syncing, to show the progress. */
const BUSY_MS = 2000
/** How often it is read otherwise: Bazarr asks for syncs on its own. */
const IDLE_MS = 30_000
const PAGE = 50

/** True for a click the app should handle itself, rather than letting the
 *  browser open the link in a new tab or window. */
const isPlainClick = (ev: MouseEvent) => ev.button === 0 && !ev.metaKey && !ev.ctrlKey && !ev.shiftKey && !ev.altKey

const visible = () => document.visibilityState === 'visible'

export default function App() {
  const [tab, setTab] = useState(readTab)
  const [status, setStatus] = useState<Status | null>(null)
  const [notice, setNotice] = useState<Notice | null>(null)
  // Whether the settings shown have changes not saved yet.
  const settingsDirty = useRef(false)
  const onSettingsDirty = useCallback((dirty: boolean) => {
    settingsDirty.current = dirty
  }, [])

  const open = useCallback((next: Tab) => {
    if (next !== 'settings' && settingsDirty.current && !window.confirm('Discard the changes to the settings?')) return
    const path = TABS.find((t) => t.tab === next)!.path
    if (window.location.pathname !== path) history.pushState(null, '', path)
    setTab(next)
    window.scrollTo(0, 0)
  }, [])

  useEffect(() => {
    const onPopState = () => setTab(readTab())
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  // The status is read often while syncing, and seldom otherwise.
  const busy = !!status && (!!status.syncing || status.queued > 0)
  const [statusReads, setStatusReads] = useState(0)
  const readStatus = useCallback(() => setStatusReads((n) => n + 1), [])
  useEffect(() => {
    const ctrl = new AbortController()
    fetchStatus(ctrl.signal)
      .then(setStatus)
      .catch(() => {
        // The list failing too says what went wrong.
      })
    return () => ctrl.abort()
  }, [statusReads])
  useEffect(() => {
    const timer = setInterval(() => visible() && readStatus(), busy ? BUSY_MS : IDLE_MS)
    const onVisible = () => visible() && readStatus()
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [busy, readStatus])

  useEffect(() => {
    if (!notice) return
    const timer = setTimeout(() => setNotice(null), NOTICE_MS)
    return () => clearTimeout(timer)
  }, [notice])

  const active = (status?.syncing ? 1 : 0) + (status?.queued ?? 0)
  useEffect(() => {
    document.title = active > 0 ? `(${active}) Syncharr` : 'Syncharr'
  }, [active])

  return (
    <div className="app">
      <header className="topbar">
        <a
          className="brand"
          href="/"
          onClick={(ev) => {
            if (isPlainClick(ev)) {
              ev.preventDefault()
              open('syncs')
            }
          }}
        >
          <Captions size={22} aria-hidden />
          <span>Syncharr</span>
        </a>
        <nav className="tabs" aria-label="Pages">
          {TABS.map(({ tab: t, path, label, icon: Icon }) => (
            <a
              key={t}
              href={path}
              className="tab"
              aria-current={tab === t ? 'page' : undefined}
              onClick={(ev) => {
                if (isPlainClick(ev)) {
                  ev.preventDefault()
                  open(t)
                }
              }}
            >
              <Icon size={16} aria-hidden />
              <span className="tab-label">{label}</span>
              {t === 'syncs' && active > 0 && <span className="count">{active}</span>}
            </a>
          ))}
        </nav>
      </header>

      <StatusBar status={status} onSettings={tab === 'settings' ? undefined : () => open('settings')} />

      {notice && (
        <div className={`notice${notice.failed ? ' error' : ''}`} role="status">
          <span>{notice.text}</span>
          <button type="button" className="icon-btn" aria-label="Dismiss" onClick={() => setNotice(null)}>
            <X size={16} />
          </button>
        </div>
      )}

      <main>
        {tab === 'settings' ? (
          <SettingsPage
            onDirtyChange={onSettingsDirty}
            onSaved={() => {
              setNotice({ text: 'Settings saved.' })
              readStatus()
            }}
          />
        ) : (
          <SyncsPage status={status} onStatusChange={readStatus} onNotice={setNotice} />
        )}
      </main>

      {status?.ffsubsync.version && <footer className="footer">ffsubsync {status.ffsubsync.version}</footer>}
    </div>
  )
}

interface SyncsPageProps {
  status: Status | null
  /** Asks for the status to be read again. */
  onStatusChange: () => void
  onNotice: (notice: Notice) => void
}

/** The syncs, newest first, with the queued and running ones on top. */
function SyncsPage({ status, onStatusChange, onNotice }: SyncsPageProps) {
  const [syncs, setSyncs] = useState<Sync[] | null>(null)
  const [more, setMore] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [filter, setFilter] = useState<Filter>('all')
  const [search, setSearch] = useState('')
  const [query, setQuery] = useState('')
  const [loadingMore, setLoadingMore] = useState(false)
  const [reloads, setReloads] = useState(0)
  const reload = useCallback(() => setReloads((n) => n + 1), [])
  // How many syncs are shown, to keep them all on a reload.
  const shown = useRef(PAGE)
  const syncingId = status?.syncing?.id
  const queued = status?.queued

  useEffect(() => {
    const timer = setTimeout(() => setQuery(search.trim()), 300)
    return () => clearTimeout(timer)
  }, [search])

  useEffect(() => {
    const ctrl = new AbortController()
    fetchSyncs(
      { status: filter === 'failed' ? 'failed' : undefined, q: query, limit: Math.min(200, Math.max(PAGE, shown.current)) },
      ctrl.signal,
    )
      .then((r) => {
        setSyncs(r.syncs)
        setMore(r.more)
        setError(null)
      })
      .catch((err: Error) => {
        if (!ctrl.signal.aborted) setError(err)
      })
    return () => ctrl.abort()
    // A sync starting or ending, or one more queued, changes the list.
  }, [filter, query, reloads, syncingId, queued])

  useEffect(() => {
    shown.current = syncs?.length ?? PAGE
  }, [syncs])

  // Bazarr asks for syncs on its own: catch up on return, and now and then.
  useEffect(() => {
    const onVisible = () => visible() && reload()
    const timer = setInterval(onVisible, IDLE_MS)
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [reload])

  const loadMore = async () => {
    if (!syncs?.length) return
    setLoadingMore(true)
    try {
      const r = await fetchSyncs({
        status: filter === 'failed' ? 'failed' : undefined,
        q: query,
        before: syncs[syncs.length - 1].id,
        limit: PAGE,
      })
      setSyncs([...syncs, ...r.syncs])
      setMore(r.more)
    } catch (err) {
      onNotice({ text: `Couldn't load more: ${(err as Error).message}`, failed: true })
    } finally {
      setLoadingMore(false)
    }
  }

  const changed = (s: Sync, text: string) => {
    setSyncs((cur) => cur?.map((c) => (c.id === s.id ? s : c)) ?? null)
    if (text) onNotice({ text })
    onStatusChange()
    reload()
  }

  let list: ReactNode
  if (!syncs && error) {
    list = (
      <State icon={<CircleAlert size={40} />} title="Couldn't load the syncs">
        <p>{error.message}</p>
        <div className="state-actions">
          <button type="button" className="btn" onClick={reload}>
            <RotateCw size={16} aria-hidden /> Retry
          </button>
        </div>
      </State>
    )
  } else if (syncs && syncs.length === 0) {
    list =
      filter === 'all' && !query ? (
        <State icon={<Captions size={40} />} title="No syncs yet">
          <p>Bazarr asks for one after downloading subtitles, once its post-processing command calls syncharr: see the settings.</p>
        </State>
      ) : (
        <State icon={<Search size={40} />} title="No syncs found">
          <p>{query ? `None of the videos or subtitles is named with “${query}”.` : 'None failed.'}</p>
        </State>
      )
  } else if (syncs) {
    list = (
      <div className="cards">
        {syncs.map((s) => (
          <SyncCard
            key={s.id}
            sync={s}
            syncing={status?.syncing?.id === s.id ? status.syncing : undefined}
            onChanged={changed}
            onError={(text) => onNotice({ text, failed: true })}
          />
        ))}
        {more && (
          <button type="button" className="btn more" disabled={loadingMore} onClick={loadMore}>
            {loadingMore ? 'Loading…' : 'Show older syncs'}
          </button>
        )}
      </div>
    )
  }

  return (
    <>
      <div className="toolbar">
        <div className="segmented" role="group" aria-label="Show">
          {(['all', 'failed'] as const).map((f) => (
            <button key={f} type="button" aria-pressed={filter === f} onClick={() => setFilter(f)}>
              {f === 'all' ? 'All' : 'Failed'}
            </button>
          ))}
        </div>
        <label className="search">
          <Search size={15} aria-hidden />
          <input
            type="search"
            placeholder="Search videos and subtitles"
            aria-label="Search videos and subtitles"
            value={search}
            onChange={(ev) => setSearch(ev.target.value)}
          />
        </label>
      </div>
      {syncs && error && (
        <div className="notice error inline" role="status">
          <span>Couldn't refresh: {error.message}</span>
        </div>
      )}
      {list}
    </>
  )
}

interface StatusBarProps {
  status: Status | null
  /** Opens the settings, unless they are shown. */
  onSettings?: () => void
}

/** What syncharr is up to, and what keeps it from working. */
function StatusBar({ status, onSettings }: StatusBarProps) {
  if (!status) return null
  const { syncing, queued, ffsubsync } = status
  let text: ReactNode
  if (syncing) {
    const lang = formatLanguage(syncing.language)
    text = (
      <>
        Syncing <strong>{syncing.title}</strong>
        {lang && ` (${lang})`}: {describePhase(syncing.phase, syncing.percent).toLowerCase()}
        {queued > 0 && ` · ${queued} more queued`}
      </>
    )
  } else {
    text = queued > 0 ? `${plural(queued, 'sync')} queued` : 'Waiting for Bazarr to ask for syncs'
  }
  return (
    <div className="statusbar">
      {ffsubsync.error ? (
        <span className="status-text failed">ffsubsync can't be run, so every sync fails: {ffsubsync.error}</span>
      ) : (
        <span className="status-text">
          {text}
          {ffsubsync.warning && <span className="warn"> · {ffsubsync.warning}</span>}
        </span>
      )}
      {!status.notifications && onSettings && (
        <button type="button" className="btn small link" onClick={onSettings}>
          Not told on Telegram: set it up
        </button>
      )}
    </div>
  )
}

function State({ icon, title, children }: { icon: ReactNode; title: string; children?: ReactNode }) {
  return (
    <div className="state">
      {icon}
      <h2>{title}</h2>
      {children}
    </div>
  )
}
