import type { Phase, Sync, SyncResult } from './api'

const languageNames = new Intl.DisplayNames(['en'], { type: 'language' })

/** Bazarr's tags besides the language, e.g. the "hi" of "pt-BR.hi". */
const FLAGS: Record<string, string> = { hi: 'HI', cc: 'CC', sdh: 'SDH', forced: 'forced' }

/** "pt-BR.hi" → "Portuguese (Brazil) · HI". Unknown codes stay as they are. */
export function formatLanguage(tags: string): string {
  if (!tags) return ''
  const [code, ...rest] = tags.split('.')
  let name = code
  try {
    name = languageNames.of(code) ?? code
  } catch {
    // Not a language code: shown as it is.
  }
  const flags = rest.map((f) => FLAGS[f.toLowerCase()] ?? f)
  return [name, ...flags].join(' · ')
}

/** "3.16 s earlier", or "" when not shifted. Mirrors telegram.Shift. */
export function formatShift(seconds: number): string {
  if (seconds === 0) return ''
  const s = Math.abs(seconds)
    .toFixed(3)
    .replace(/\.?0+$/, '')
  return `${s} s ${seconds < 0 ? 'earlier' : 'later'}`
}

/** "under a second", "38 s", "4 min 5 s" or "1 h 2 min". Mirrors
 *  telegram.Duration. */
export function formatDuration(ms: number): string {
  const s = Math.round(ms / 1000)
  if (s < 1) return 'under a second'
  if (s < 60) return `${s} s`
  if (s < 3600) return s % 60 === 0 ? `${s / 60} min` : `${Math.floor(s / 60)} min ${s % 60} s`
  return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`
}

/** How long the last run of a sync took, or null. */
export function runTime(s: Sync): number | null {
  if (!s.startedAt || !s.finishedAt) return null
  const ms = new Date(s.finishedAt).getTime() - new Date(s.startedAt).getTime()
  return ms >= 0 ? ms : null
}

/** What a sync that is done found, as the Telegram reports tell it. */
export function describeResult(r: SyncResult): string[] {
  const parts: string[] = []
  const shift = formatShift(r.offsetSeconds)
  if (shift) parts.push(shift)
  if (r.scale !== 1) parts.push(`timing stretched ×${r.scale.toFixed(3)}`)
  parts.push(r.reference === 'subtitles' ? "against the video's subtitles" : 'against the audio')
  return parts
}

/** What a running sync is doing. */
export function describePhase(phase: Phase, percent: number): string {
  switch (phase) {
    case 'starting':
      return 'Starting'
    case 'subtitles':
      return "Reading the video's subtitles"
    case 'audio':
      return percent >= 0 ? `Listening to the audio, ${percent}%` : 'Listening to the audio'
    case 'aligning':
      return 'Aligning'
  }
}

const sameYear = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short' })
const otherYear = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })
const timeOfDay = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit' })
const fullDate = new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeStyle: 'medium' })

/** "18 Nov", or "18 Nov 2025" when not this year. */
export function formatDate(iso: string): string {
  const date = new Date(iso)
  return (date.getFullYear() === new Date().getFullYear() ? sameYear : otherYear).format(date)
}

/** "today at 09:00", "yesterday at 21:00" or "18 Nov at 09:00". */
export function formatWhen(iso: string): string {
  const date = new Date(iso)
  const days = Math.round((startOfDay(date) - startOfDay(new Date())) / 86_400_000)
  const day = days === 0 ? 'today' : days === -1 ? 'yesterday' : formatDate(iso)
  return `${day} at ${timeOfDay.format(date)}`
}

/** "30 Nov 2026, 10:00:38", for details. */
export const formatTimestamp = (iso: string) => fullDate.format(new Date(iso))

function startOfDay(date: Date): number {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate()).getTime()
}

export function plural(count: number, word: string, pluralWord = `${word}s`): string {
  return `${count.toLocaleString('en')} ${count === 1 ? word : pluralWord}`
}
