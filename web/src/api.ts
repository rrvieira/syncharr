/** Mirrors job.Status in the Go code. */
export type SyncStatus = 'queued' | 'running' | 'done' | 'failed' | 'canceled'

/** What the subtitles were synced against: a text subtitle stream of the
 *  video, or the speech in its audio. Mirrors job.Reference. */
export type Reference = 'subtitles' | 'audio'

/** Mirrors ffsubsync.Phase. */
export type Phase = 'starting' | 'subtitles' | 'audio' | 'aligning'

export interface SyncResult {
  reference: Reference
  /** How far the subtitles were shifted, later when positive. */
  offsetSeconds: number
  /** How much their timing was stretched, for another frame rate: 1 for
   *  none. */
  scale: number
  /** How well they fit, as ffsubsync scores it: not comparable across
   *  videos. */
  score: number
  /** False when they were in sync already, and left as they were. */
  changed: boolean
}

/** A request to sync subtitles with their video. */
export interface Sync {
  id: number
  subtitles: string
  video: string
  /** The video's name, without the tags Radarr and Sonarr add. */
  title: string
  /** What the subtitles' name adds to the video's, e.g. "pt-BR.hi", or "". */
  language: string
  status: SyncStatus
  createdAt: string
  startedAt?: string
  finishedAt?: string
  /** Runs started: a run is cut short, and runs again, when syncharr stops. */
  attempts: number
  /** When done. */
  result?: SyncResult
  /** When failed. */
  error?: string
  /** What ffsubsync logged, only when a single sync is fetched. */
  log?: string
}

/** The sync running, and how far it got. */
export interface Syncing extends Sync {
  phase: Phase
  /** How much of the audio was read, or -1. */
  percent: number
}

export interface Status {
  syncing?: Syncing
  queued: number
  /** Whether the syncs are told on Telegram. */
  notifications: boolean
  /** The version of ffsubsync, or why it can't be run, and what keeps it
   *  from working its best. */
  ffsubsync: { version?: string; error?: string; warning?: string }
}

/** Mirrors settings.Settings in the Go code. */
export interface Settings {
  telegram: {
    /** Always empty from the server: secrets says whether it is set. */
    token: string
    chatId: string
    topicId: string
    pageUrl: string
    onlyFailures: boolean
    /** Whether they are told once a day, at summaryTime, e.g. "09:00". */
    dailySummary: boolean
    summaryTime: string
  }
  maxOffsetSeconds: number
}

/** Messages by field, e.g. "telegram.chatId". */
export type Problems = Record<string, string>

export interface SettingsState {
  settings: Settings
  /** Which credentials are set, by field. */
  secrets: Record<string, boolean>
  /** What keeps the saved settings from being used. */
  problems: Problems
}

export class ApiError extends Error {
  status: number
  problems?: Problems

  constructor(status: number, message: string, problems?: Problems) {
    super(message)
    this.status = status
    this.problems = problems
  }
}

interface RequestOptions {
  signal?: AbortSignal
  /** Sent as JSON. */
  body?: unknown
}

async function request<T>(method: string, url: string, { signal, body }: RequestOptions = {}): Promise<T> {
  const init: RequestInit = { method, signal }
  if (body !== undefined) {
    init.headers = { 'Content-Type': 'application/json' }
    init.body = JSON.stringify(body)
  }
  const res = await fetch(url, init)
  if (!res.ok) {
    const text = await res.text()
    let message = text.trim() || res.statusText
    let problems: Problems | undefined
    try {
      const data = JSON.parse(text) as { error?: string; problems?: Problems }
      message = data.error ?? message
      problems = data.problems
    } catch {
      // Not a JSON error, e.g. from a proxy: keep the text.
    }
    throw new ApiError(res.status, message, problems)
  }
  return (res.status === 204 ? undefined : await res.json()) as T
}

export const fetchStatus = (signal?: AbortSignal) => request<Status>('GET', '/api/status', { signal })

export interface SyncQuery {
  /** Only those with this status. */
  status?: SyncStatus
  /** Only those whose video or subtitles path contains it. */
  q?: string
  /** Only those older than the sync with this ID. */
  before?: number
  limit?: number
}

/** Lists syncs, newest first. */
export function fetchSyncs(query: SyncQuery, signal?: AbortSignal) {
  const params = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== '') params.set(k, String(v))
  }
  return request<{ syncs: Sync[]; more: boolean }>('GET', `/api/syncs?${params}`, { signal })
}

/** A sync with its log. */
export const fetchSync = (id: number, signal?: AbortSignal) => request<Sync>('GET', `/api/syncs/${id}`, { signal })

/** Queues a finished sync again, or resolves with the one queued already
 *  for the same subtitles. */
export const retrySync = (id: number) => request<Sync>('POST', `/api/syncs/${id}/retry`)

/** Cancels a sync, stopping it if it runs. */
export const cancelSync = (id: number) => request<Sync>('POST', `/api/syncs/${id}/cancel`)

export const fetchSettings = (signal?: AbortSignal) => request<SettingsState>('GET', '/api/settings', { signal })

/** Saves the settings. Fails with problems when some are missing or
 *  invalid. */
export const saveSettings = (settings: Settings) => request<SettingsState>('PUT', '/api/settings', { body: settings })

/** Sends a test message as telegram says; an empty token stands for the
 *  saved one. */
export const testTelegram = (telegram: Settings['telegram']) =>
  request<void>('POST', '/api/settings/telegram/test', { body: telegram })
