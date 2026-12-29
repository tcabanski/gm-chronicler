export type Severity = 'suggestion' | 'minor' | 'major'
export type Finding = {severity: Severity; code: string; description: string}
export type Highest = 'clean' | Severity
export type Document = {kind: string; text: string; revision: number; state: string; used: number; max: number; continuation?: boolean; findings: string[] | null; review?: {verdict: string; findings?: (Finding & {verified:boolean})[] | null}; history?: {revision:number; text:string; state:string}[]}
export type Receipt = {destination: string; state: string; detail: string}
export type VariantProgress = {kind: string; state: string; action?: string; attempt: number; limit: number}
export type Run = {id: string; campaign: string; slot: string; date: string; number: number; status: string; reason: string; version: number; source: {format?: string; recording: string; voices: string[] | null; tracks: {name: string; id: string}[] | null; cues?: unknown; cueCount?: number}; private?: boolean; standalone?: boolean; destination?: string; mapping: Record<string, string> | null; documents: Document[] | null; receipts: Receipt[] | null; modelRevision: string; approved: boolean; attempt?: number; updated?: string; canRetryEvidence?: boolean; canStop?: boolean; canResume?: boolean; resumeBlocked?: boolean; variantProgress?: VariantProgress[]}
export type Event = {sequence: number; run: string; at: string; stage: string; detail: string; review?: {kind: string; revision: number; state: string; highest: Highest; findings: Finding[]}}
export type Snapshot = {runs: Run[] | null; events: Event[] | null; sequence: number; nextScan: string; csrf: string; modelsRevision: string; testMode?: boolean; testModeBlocked?: string; automation?: boolean; scanConfigured?: boolean; scanning?: boolean}
export type Campaign = {id: string; name: string; obsidianFolder: string; roster: string; guildId: string; notesChannelId: string; notesDelivery: boolean; foundryWorld: string; foundryPosting: boolean; revision: number}
export type Campaigns = {local: Campaign[] | null; linked: Pick<Campaign, 'id' | 'name'>[] | null; scheduler: 'disconnected' | 'unavailable' | 'connected'}
export type LinkedSession = {id: string; number: number; date: string; title: string}
export type RoleName = 'writing' | 'analysisReview'
export type ReasoningEffort = '' | 'low' | 'medium' | 'high'
export type RoleSetting = {connection: string; model: string; reasoningEffort: ReasoningEffort}
export type RoleSettings = Record<RoleName, RoleSetting>
export type CreativeDrafting = {reasoningEffort: ReasoningEffort; temperature: number | null}
export type ModelOverride = {scope: string; tier: string; fields: string[]}
export type Models = {revision: string; format: 'models' | 'tiers' | 'legacy'; models?: RoleSettings; creativeDrafting?: CreativeDrafting; connections: string[]; overrides?: ModelOverride[]}
export type ModelSaveResponse = {revision: string; overrides?: ModelOverride[]; creativeDrafting?: CreativeDrafting}
export type WritingPreferences = {revision: string; format: 'models' | 'tiers' | 'legacy'; writable: boolean; preferences: Record<string, string>; inherited: Record<string, string>; message?: string}
export type NextField = {action: string; current: string; proposed: string}
export type NextPreview = {state: string; message?: string; number?: number; startsAt?: string; title: NextField; teaser: NextField; token: string}
export type Action = {action: string; version: number; actionId: string; kind?: string; revision?: number; text?: string; reason?: string; mapping?: Record<string,string>; nextToken?: string}
export type WorkflowRoute = {endpoint?: string; model: string; reasoningEffort?: string; temperature?: number | null; maxTokens: number; contextTokens: number | null; promptCustomized?: boolean}
export type WorkflowStep = {id: string; name: string; role?: string; route?: WorkflowRoute; promptVersion?: string; enabled: boolean; conditional?: boolean; condition?: string; description?: string}
export type WorkflowEscalation = {fromRewrite: number; route: WorkflowRoute; writerPromptVersion: string}
export type WorkflowDocument = {kind: string; label: string; required: boolean; conditional?: boolean; condition?: string; writer: WorkflowRoute; reviewer: WorkflowRoute; writerPromptVersion: string; reviewerPromptVersion: string; rewriteLimit: number; acceptancePolicy: string; stylePreference?: boolean; writerEscalations?: WorkflowEscalation[]}
export type WorkflowStage = {id: string; label: string; order: number; description?: string; enabled: boolean; conditional?: boolean; condition?: string; steps?: WorkflowStep[]; documents?: WorkflowDocument[]}
export type WorkflowLimits = {timeoutSeconds: number; maxResponseBytes: number; wholeInputBytes: number; defaultMaxRewrites: number; chronicleContextWords: number}
export type WorkflowResponse = {scope: string; revision: string; format: string; notice: string; usageNotice: string; limits: WorkflowLimits; stages: WorkflowStage[]; fileOnlyOverrides: ModelOverride[]; administratorStylePreferences?: Record<string,string>; omittedStylePreferences?: string[]}
export type ProcessingUsage = {role: string; operation?: string; configuredModel?: string; providerReportedModel?: string; reasoningEffort?: string; temperature?: number | null; promptVersion?: string; promptTokens: number | null; outputTokens: number | null; totalTokens: number | null; httpStatus?: number; elapsedMs: number; documentKind?: string; documentRevision?: number; rewriteAttempt?: number}
export type ProcessingEventType = {sequence: number; at: string; stage: string; category: string; label: string; outcome?: string; detail?: string; operation?: string; documentKind?: string; documentRevision?: number; rewriteAttempt?: number; promptVersion?: string; usage?: ProcessingUsage; review?: Event['review']; legacyReceipt?: boolean; unavailable?: string[]}
export type ProcessingConfiguration = {scope: string; revision: string; currentRevision?: string; currentUnavailable?: boolean; matchesCurrent: boolean; status: string; unavailableReason?: string; workflow?: WorkflowResponse}
export type ProcessingDocument = {kind: string; state: string; revision: number; usedRewrites: number; maxRewrites: number; findings?: string[]}
export type ProcessingRun = {id: string; campaign: string; number: number; date: string; status: string; reason: string; approved: boolean; modelRevision: string; documents: ProcessingDocument[]}
export type ProcessingTimeline = {events: ProcessingEventType[]; after: number; limit: number; nextAfter?: number; hasMore: boolean; truncated: boolean}
export type ProcessingResponse = {run: ProcessingRun; configuration: ProcessingConfiguration; timeline: ProcessingTimeline}

export class AuthError extends Error {
  constructor(message = 'Sign in required.') {
    super(message)
    this.name = 'AuthError'
  }
}

const unauthorizedListeners = new Set<() => void>()

export function onUnauthorized(listener: () => void) {
  unauthorizedListeners.add(listener)
  return () => { unauthorizedListeners.delete(listener) }
}

export async function request<T>(path: string, options?: RequestInit): Promise<T> {
  const response = await fetch(`/api${path}`, {cache: 'no-store', credentials: 'same-origin', ...options})
  const payload = await response.json().catch(() => null)
  if (response.status === 401) {
    const error = new AuthError(payload?.error || 'Sign in required.')
    for (const listener of unauthorizedListeners) listener()
    throw error
  }
  if (!response.ok) throw new Error(payload?.error || `Request failed (${response.status}).`)
  return payload as T
}
export function json(method: string, csrf: string, data: unknown): RequestInit {
  return {method, headers: {'Content-Type': 'application/json', 'X-CSRF-Token': csrf}, body: JSON.stringify(data)}
}
export type UploadProgress = {loaded: number; total: number; complete: boolean}
export function upload<T>(path: string, csrf: string, body: FormData, onProgress?: (progress: UploadProgress) => void): Promise<T> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', `/api${path}`)
    xhr.withCredentials = true
    xhr.setRequestHeader('X-CSRF-Token', csrf)
    xhr.upload.onprogress = (event: ProgressEvent) => onProgress?.({loaded: event.loaded, total: event.lengthComputable ? event.total : 0, complete: false})
    xhr.upload.onload = (event: ProgressEvent) => onProgress?.({loaded: event.loaded, total: event.lengthComputable ? event.total : 0, complete: true})
    xhr.onerror = () => reject(new Error('Upload failed. Check your connection and try again.'))
    xhr.onabort = () => reject(new Error('Upload cancelled.'))
    xhr.onload = () => {
      let payload: any = null
      try { payload = xhr.responseText ? JSON.parse(xhr.responseText) : null } catch {}
      if (xhr.status === 401) {
        const error = new AuthError(payload?.error || 'Sign in required.')
        for (const listener of unauthorizedListeners) listener()
        reject(error)
        return
      }
      if (xhr.status < 200 || xhr.status >= 300) {
        reject(new Error(payload?.error || `Request failed (${xhr.status}).`))
        return
      }
      resolve(payload as T)
    }
    xhr.send(body)
  })
}
export const actionId = () => crypto.randomUUID?.() ?? Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('')
export const label = (value: string) => value.replaceAll(/[_-]/g, ' ').replace(/^./, c => c.toUpperCase())
export const stamp = (value: string) => !value || value.startsWith('0001-') ? 'Not scheduled' : new Date(value).toISOString().replace(/^(.{10})T(.{5}).*/, '$1 · $2 UTC')
export const localTime = (value?: string) => {
  if (!value) return ''
  const date = new Date(value)
  return Number.isFinite(date.getTime()) ? date.toLocaleString() : ''
}
