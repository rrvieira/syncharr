import { Check, CircleAlert, Copy, Send, Undo2 } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { ApiError, fetchSettings, saveSettings, testTelegram, type Problems, type Settings, type SettingsState } from '../api'
import { Checkbox, SecretField, TextField } from './fields'

type Telegram = Settings['telegram']

/** The settings as edited: numbers stay text until saved. */
interface Draft {
  telegram: Telegram
  maxOffsetSeconds: string
}

const toDraft = (s: Settings): Draft => ({ telegram: s.telegram, maxOffsetSeconds: String(s.maxOffsetSeconds) })

/** The draft as sent: a number that isn't one is sent as -1, which the
 *  server refuses with a problem. */
const fromDraft = (d: Draft): Settings => ({
  telegram: d.telegram,
  maxOffsetSeconds: /^\s*\d+\s*$/.test(d.maxOffsetSeconds) ? Number(d.maxOffsetSeconds) : -1,
})

const sameURL = (a: string, b: string) => a.trim().replace(/\/+$/, '') === b

interface Props {
  /** Called once the settings are saved. */
  onSaved: (state: SettingsState) => void
  /** Called with whether there are changes not saved yet. */
  onDirtyChange: (dirty: boolean) => void
}

/** Where the reports go, how far subtitles may be shifted, and how Bazarr
 *  asks for syncs. */
export function SettingsPage({ onSaved, onDirtyChange }: Props) {
  const [saved, setSaved] = useState<SettingsState | null>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [problems, setProblems] = useState<Problems>({})
  const [loadError, setLoadError] = useState<string | null>(null)
  const [loads, setLoads] = useState(0)
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState<string | null>(null)

  useEffect(() => {
    const ctrl = new AbortController()
    fetchSettings(ctrl.signal)
      .then((state) => {
        setSaved(state)
        setDraft(toDraft(state.settings))
        setProblems(state.problems)
        setLoadError(null)
      })
      .catch((err: Error) => {
        if (!ctrl.signal.aborted) setLoadError(err.message)
      })
    return () => ctrl.abort()
  }, [loads])

  const dirty = saved !== null && draft !== null && JSON.stringify(draft) !== JSON.stringify(toDraft(saved.settings))
  useEffect(() => onDirtyChange(dirty), [dirty, onDirtyChange])
  useEffect(() => () => onDirtyChange(false), [onDirtyChange])
  useEffect(() => {
    if (!dirty) return
    const onBeforeUnload = (ev: BeforeUnloadEvent) => ev.preventDefault()
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [dirty])

  if (!saved || !draft) {
    return loadError ? (
      <div className="state">
        <CircleAlert size={40} />
        <h2>Couldn't load the settings</h2>
        <p>{loadError}</p>
        <div className="state-actions">
          <button type="button" className="btn" onClick={() => setLoads((n) => n + 1)}>
            Retry
          </button>
        </div>
      </div>
    ) : null
  }

  const forget = (...fields: string[]) =>
    setProblems((p) => {
      const rest = { ...p }
      for (const f of fields) delete rest[f]
      return rest
    })

  const setTelegram = (change: Partial<Telegram>) => {
    setDraft((d) => d && { ...d, telegram: { ...d.telegram, ...change } })
    forget(...Object.keys(change).map((k) => `telegram.${k}`))
  }

  /** The props of the text field of a Telegram setting. */
  const field = (key: 'token' | 'chatId' | 'topicId' | 'pageUrl' | 'summaryTime') => ({
    value: draft.telegram[key],
    problem: problems[`telegram.${key}`],
    onChange: (value: string) => setTelegram({ [key]: value }),
  })

  const save = async (ev: FormEvent) => {
    ev.preventDefault()
    setSaveError(null)
    setSaving(true)
    try {
      const state = await saveSettings(fromDraft(draft))
      setSaved(state)
      setDraft(toDraft(state.settings))
      setProblems(state.problems)
      onSaved(state)
    } catch (err) {
      const e = err as ApiError
      if (e.problems) {
        setProblems(e.problems)
        setSaveError(`${e.message}.`)
      } else {
        setSaveError(`Couldn't save: ${e.message}`)
      }
    } finally {
      setSaving(false)
    }
  }

  const discard = () => {
    setDraft(toDraft(saved.settings))
    setProblems(saved.problems)
    setSaveError(null)
  }

  const origin = window.location.origin
  const tokenSaved = saved.secrets['telegram.token']

  return (
    <form className="settings" onSubmit={save} noValidate>
      {Object.keys(saved.problems).length > 0 && (
        <div className="notice error" role="status">
          <span>Until the settings marked below are fixed, syncs take the defaults and are told nowhere.</span>
        </div>
      )}

      <section className="settings-section" aria-labelledby="settings-bazarr">
        <h2 id="settings-bazarr">Bazarr</h2>
        <BazarrCommand />
      </section>

      <section className="settings-section" aria-labelledby="settings-telegram">
        <h2 id="settings-telegram">Telegram</h2>
        <p className="section-hint">
          How each sync went is told by a bot of yours:{' '}
          <a href="https://t.me/BotFather" target="_blank" rel="noreferrer">
            @BotFather
          </a>{' '}
          creates it and gives its token. Leave the token and the chat empty to be told nothing.
        </p>
        <div className="fields">
          <SecretField label="Bot token" saved={tokenSaved} {...field('token')} />
          <div className="columns">
            <TextField
              label="Chat ID"
              inputMode="numeric"
              placeholder="123456789"
              hint="Numeric. A group's starts with -100."
              {...field('chatId')}
            />
            <TextField
              label="Topic ID"
              inputMode="numeric"
              placeholder="None"
              hint="For a group with topics, to be told in one."
              {...field('topicId')}
            />
          </div>
          <TextField
            label="Address of this page"
            type="url"
            placeholder={origin}
            hint="The reports link to it, so it must work where you read them."
            action={
              !sameURL(draft.telegram.pageUrl, origin) && (
                <button type="button" className="link-btn" onClick={() => setTelegram({ pageUrl: origin })}>
                  Use {origin}
                </button>
              )
            }
            {...field('pageUrl')}
          />
          <Checkbox
            label="Only tell about the syncs that fail"
            checked={draft.telegram.onlyFailures}
            onChange={(onlyFailures) => setTelegram({ onlyFailures })}
          />
          <Checkbox
            label="One silent summary a day"
            hint="Instead of a message as each sync ends. None on a day with nothing to tell."
            checked={draft.telegram.dailySummary}
            onChange={(dailySummary) => setTelegram({ dailySummary })}
          />
          {draft.telegram.dailySummary && (
            <TextField label="Time of the summary" type="time" className="short" {...field('summaryTime')} />
          )}
          <TestMessage telegram={draft.telegram} onProblems={(p) => setProblems((cur) => ({ ...cur, ...p }))} />
        </div>
      </section>

      <section className="settings-section" aria-labelledby="settings-sync">
        <h2 id="settings-sync">Syncing</h2>
        <p className="section-hint">
          Subtitles are synced against those of the video when it has text ones, which is the most exact, or else
          against the speech in its audio.
        </p>
        <div className="fields">
          <TextField
            label="Shift subtitles by at most"
            className="short"
            inputMode="numeric"
            value={draft.maxOffsetSeconds}
            problem={problems.maxOffsetSeconds}
            hint="Seconds, either way: further shifts are not even looked for. 60 is ffsubsync's own default."
            onChange={(maxOffsetSeconds) => {
              setDraft({ ...draft, maxOffsetSeconds })
              forget('maxOffsetSeconds')
            }}
          />
        </div>
      </section>

      <div className="save-bar">
        <span className={`save-status${saveError ? ' failed' : ''}`} role="status">
          {saveError ?? (dirty ? 'Unsaved changes' : '')}
        </span>
        <button type="button" className="btn" disabled={!dirty || saving} onClick={discard}>
          <Undo2 size={16} aria-hidden /> Discard
        </button>
        <button type="submit" className="btn primary" disabled={!dirty || saving}>
          {saving ? 'Saving…' : 'Save'}
        </button>
      </div>
    </form>
  )
}

/** Bazarr's post-processing command, as it must be since its 1.6.2: the
 *  placeholders as arguments of their own, which sh hands to curl. */
const command = (address: string) =>
  `sh -c 'curl -sS --fail-with-body --max-time 60 --retry 5 --retry-connrefused --data-urlencode "subtitles=$1" --data-urlencode "video=$2" ${address}/api/syncs' sh {{subtitles}} {{episode}}`

/** Copies text, and resolves with whether it could. The clipboard API only
 *  exists on secure pages, which syncharr's, on plain HTTP, is not. */
async function copy(text: string): Promise<boolean> {
  if (navigator.clipboard) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // Denied: the old way may still work.
    }
  }
  const area = document.createElement('textarea')
  area.value = text
  area.setAttribute('readonly', '')
  area.style.position = 'fixed'
  area.style.opacity = '0'
  document.body.append(area)
  area.select()
  try {
    // Deprecated, but the only way on a page that isn't secure.
    return document.execCommand('copy')
  } finally {
    area.remove()
  }
}

/** How to have Bazarr ask for a sync after each download. */
function BazarrCommand() {
  const [copied, setCopied] = useState(false)
  const [address, setAddress] = useState('http://syncharr:6766')
  const text = command(address.trim().replace(/\/+$/, '') || 'http://syncharr:6766')

  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), 2000)
    return () => clearTimeout(timer)
  }, [copied])

  return (
    <>
      <p className="section-hint">
        Bazarr asks for a sync after downloading subtitles. In Bazarr's <em>Settings › Subtitles</em>, turn on{' '}
        <em>Custom Post-Processing</em>, and set its command to the one below. Bazarr and syncharr must see the media
        at the same paths.
      </p>
      <div className="fields">
        <TextField
          label="Bazarr reaches syncharr at"
          type="url"
          value={address}
          onChange={setAddress}
          hint={
            <>
              Its container name, on the same Docker network as Bazarr, or else {window.location.origin}. Not saved:
              it only writes the command.
            </>
          }
        />
        <div className="command">
          <code>{text}</code>
          <button
            type="button"
            className="icon-btn"
            aria-label="Copy the command"
            title="Copy"
            onClick={() => copy(text).then(setCopied)}
          >
            {copied ? <Check size={16} /> : <Copy size={16} />}
          </button>
        </div>
        <p className="field-note">
          Bazarr only replaces placeholders that are arguments of their own, as here, and runs the command without a
          shell: <code>sh</code> puts them in the request.
        </p>
      </div>
    </>
  )
}

/** Sends a test message as the settings typed say. */
function TestMessage({ telegram, onProblems }: { telegram: Telegram; onProblems: (p: Problems) => void }) {
  const [sending, setSending] = useState(false)
  const [result, setResult] = useState<{ ok: boolean; text: string; for: string } | null>(null)
  const key = JSON.stringify(telegram)

  const send = async () => {
    setSending(true)
    setResult(null)
    try {
      await testTelegram(telegram)
      setResult({ ok: true, text: 'Sent: check the chat.', for: key })
    } catch (err) {
      const e = err as ApiError
      if (e.problems) onProblems(e.problems)
      setResult({ ok: false, text: e.problems ? Object.values(e.problems).join(' ') : e.message, for: key })
    } finally {
      setSending(false)
    }
  }

  // A change of the settings makes the last test moot.
  const shown = result?.for === key ? result : null
  return (
    <div className="connection">
      <button type="button" className="btn small" disabled={sending} onClick={send}>
        <Send size={14} aria-hidden /> {sending ? 'Sending…' : 'Send a test message'}
      </button>
      {shown && (
        <span className={shown.ok ? 'connection-ok' : 'connection-failed'} role="status">
          {shown.text}
        </span>
      )}
    </div>
  )
}
