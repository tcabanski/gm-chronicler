export type Severity = 'suggestion' | 'minor' | 'major'
export type Finding = {severity: Severity; code: string; description: string}
export type Highest = 'clean' | Severity
export type Document = {kind: string; text: string; revision: number; state: string; used: number; max: number; continuation?: boolean; findings: string[] | null; review?: {verdict: string; findings?: (Finding & {verified:boolean})[] | null}; history?: {revision:number; text:string; state:string}[]}
export type Receipt = {destination: string; state: string; detail: string}
export type Run = {id: string; campaign: string; slot: string; date: string; number: number; status: string; reason: string; version: number; source: {format?: string; recording: string; voices: string[] | null; tracks: {name: string; id: string}[] | null; cues?: unknown; cueCount?: number}; private?: boolean; standalone?: boolean; destination?: string; mapping: Record<string, string> | null; documents: Document[] | null; receipts: Receipt[] | null; modelRevision: string; approved: boolean; attempt?: number; canRetryEvidence?: boolean}
export type Event = {sequence: number; run: string; at: string; stage: string; detail: string; review?: {kind: string; revision: number; state: string; highest: Highest; findings: Finding[]}}
export type Snapshot = {runs: Run[] | null; events: Event[] | null; sequence: number; nextScan: string; csrf: string; modelsRevision: string; testMode?: boolean; automation?: boolean; scanConfigured?: boolean; scanning?: boolean}
export type Campaign = {id: string; name: string; obsidianFolder: string; roster: string; guildId: string; notesChannelId: string; notesDelivery: boolean; foundryWorld: string; foundryPosting: boolean; revision: number}
export type Campaigns = {local: Campaign[] | null; linked: Pick<Campaign, 'id' | 'name'>[] | null; scheduler: 'disconnected' | 'unavailable' | 'connected'}
export type LinkedSession = {id: string; number: number; date: string; title: string}
export type TierName = 'premium' | 'standard' | 'economy'
export type RoleName = 'writing' | 'analysisReview'
export type ReasoningEffort = '' | 'low' | 'medium' | 'high'
export type TierSetting = {connection: string; model: string; reasoningEffort: ReasoningEffort}
export type RoleSetting = TierSetting
export type RoleSettings = Record<RoleName, RoleSetting>
export type ModelOverride = {scope: string; tier: string; fields: string[]}
export type ModelChange = {scope: string; field: string; from?: string; to?: string; action: string}
export type MigrationPreview = {revision?: string; required: boolean; convertible: boolean; reason?: string; changes?: ModelChange[] | null; overrides?: ModelOverride[]}
export type Models = {revision: string; format: 'models' | 'tiers' | 'legacy'; connection?: string; tiers?: Partial<Record<TierName, TierSetting>>; models?: RoleSettings; connections: string[]; overrides?: ModelOverride[]; conversion?: MigrationPreview}
export type ModelSaveResponse = {revision: string; converted: boolean; changes: ModelChange[]; overrides?: ModelOverride[]}
export type ConnectionTestResponse = {ok: boolean; mode: string; inference: boolean; connection?: string; connections?: string[]; message: string}
export type WritingPreferences = {revision: string; format: 'models' | 'tiers' | 'legacy'; writable: boolean; preferences: Record<string, string>; inherited: Record<string, string>; message?: string}
export type NextField = {action: string; current: string; proposed: string}
export type NextPreview = {state: string; message?: string; number?: number; startsAt?: string; title: NextField; teaser: NextField; token: string}
export type Action = {action: string; version: number; actionId: string; kind?: string; revision?: number; text?: string; reason?: string; mapping?: Record<string,string>; nextToken?: string}
export type WorkflowRoute = {endpoint?: string; model: string; reasoningEffort?: string; maxTokens: number; contextTokens: number | null; promptCustomized?: boolean}
export type WorkflowStep = {id: string; name: string; role?: string; route?: WorkflowRoute; promptVersion?: string; enabled: boolean; conditional?: boolean; condition?: string; description?: string}
export type WorkflowEscalation = {fromRewrite: number; route: WorkflowRoute; writerPromptVersion: string}
export type WorkflowDocument = {kind: string; label: string; required: boolean; conditional?: boolean; condition?: string; writer: WorkflowRoute; reviewer: WorkflowRoute; writerPromptVersion: string; reviewerPromptVersion: string; rewriteLimit: number; acceptancePolicy: string; stylePreference?: boolean; writerEscalations?: WorkflowEscalation[]}
export type WorkflowStage = {id: string; label: string; order: number; description?: string; enabled: boolean; conditional?: boolean; condition?: string; steps?: WorkflowStep[]; documents?: WorkflowDocument[]}
export type WorkflowLimits = {timeoutSeconds: number; maxResponseBytes: number; wholeInputBytes: number; defaultMaxRewrites: number; chronicleContextWords: number}
export type WorkflowResponse = {scope: string; revision: string; format: string; notice: string; usageNotice: string; limits: WorkflowLimits; stages: WorkflowStage[]; fileOnlyOverrides: ModelOverride[]; administratorStylePreferences?: Record<string,string>; omittedStylePreferences?: string[]}
export type ProcessingUsage = {role: string; operation?: string; configuredModel?: string; providerReportedModel?: string; reasoningEffort?: string; promptVersion?: string; promptTokens: number | null; outputTokens: number | null; totalTokens: number | null; httpStatus?: number; elapsedMs: number; documentKind?: string; documentRevision?: number; rewriteAttempt?: number}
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
export const actionId = () => crypto.randomUUID?.() ?? Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('')
export const label = (value: string) => value.replaceAll(/[_-]/g, ' ').replace(/^./, c => c.toUpperCase())
export const stamp = (value: string) => !value || value.startsWith('0001-') ? 'Not scheduled' : new Date(value).toISOString().replace(/^(.{10})T(.{5}).*/, '$1 · $2 UTC')
export const localTime = (value?: string) => {
  if (!value) return ''
  const date = new Date(value)
  return Number.isFinite(date.getTime()) ? date.toLocaleString() : ''
}
