// flowApi.ts — Dynamic Workflow / Flow 的前端 API 面（doc/85 §12；施工包 §5.3–§5.7）。
// 类型覆盖全部 Flow 响应；键序由服务端定，这里只消费。
import { request } from "./api"

export type FlowID = string

export type FlowCounts = {
  total: number
  queued: number
  running: number
  succeeded: number
  failed: number
  attention: number
}

export type FlowListItem = {
  flowId: FlowID
  goal: string
  status: string // running / pausing / paused / stopping / stopped / needs_review / failed / succeeded / interrupted
  currentPhase: string
  counts: FlowCounts
  createdAt: string
  updatedAt: string
  // 结果发布（doc/89）：published 时 resultPath 为相对 content 根的逻辑路径（可点开预览）。
  resultPath: string
  resultPublishStatus: string // '' / pending / publishing / published / blocked
}

export type FlowListResponse = {
  flows: FlowListItem[]
  nextCursor: string
}

export type FlowIncidentItem = {
  incidentId: string
  status: 'pending' | 'accepted' | 'abandoned'
  runId: string
  journalSeq: number
  toolCallId: string
  toolName: string
  args: unknown
  decision: string
  verification: { kind: string; verifiedAt: string; verifiedBy: string; sha256?: string } | null
  evidence: unknown
}

export type FlowIncident = {
  version: number
  pendingCount: number
  items: FlowIncidentItem[]
}

export type FlowCall = {
  callId: string
  callSeq: number
  key: string
  label: string
  phase: string
  agent: string
  prompt: string
  outputSchema: unknown
  status: 'queued' | 'running' | 'succeeded' | 'failed' | 'outcome_unknown' | 'cancelled'
  runId: string
  hasResult: boolean
  result: unknown
  error: { code: string; message: string } | null
  incident: FlowIncident | null
  createdAt: string
  startedAt: string | null
  finishedAt: string | null
}

export type FlowDetail = {
  flowId: FlowID
  workspaceId: string
  sourceSessionId: string
  sourceRunId: string
  goal: string
  status: string
  health: 'normal' | 'unresponsive'
  currentPhase: string
  script: string
  args: unknown
  allowAgents: string[]
  calls: FlowCall[]
  hasResult: boolean
  result: unknown
  error: { code: string; message: string } | null
  driverEpoch: number
  lastHeartbeatAt: string | null
  createdAt: string
  startedAt: string | null
  finishedAt: string | null
  updatedAt: string
  // 结果发布（doc/89）：resultPath 为相对 content 根的逻辑路径；blocked 时
  // resultPublishError 带机器原因（单行），详情页据此显示「重新发布」。
  resultPath: string
  resultPublishStatus: string
  resultPublishError: string
}

export type FlowStep = {
  stepSeq: number
  status: 'evaluating' | 'accepted'
  agentOutput: unknown
  agentInput: unknown[] | null
  state: 'waiting' | 'returned' | 'thrown' | null
  value: unknown
  error: unknown
  pendingCount: number | null
  createdAt: string
  acceptedAt: string | null
}

export type FlowStepsResponse = { steps: FlowStep[]; nextCursor: string }

export type FlowEvent = {
  eventSeq: number
  kind: string
  callSeq: number | null
  stepSeq: number | null
  text: string
  payload: unknown
  createdAt: string
}

export type FlowHistoryResponse = { events: FlowEvent[]; nextCursor: string }

export type FlowControlResponse = { flowId: FlowID; status: string }

export type FlowResolveResponse = {
  flowId: FlowID
  callId: string
  status: string
  incidentVersion: number
}

export function listWorkspaceFlows(workspaceId: string, sessionId?: string, cursor?: string): Promise<FlowListResponse> {
  const q = new URLSearchParams()
  if (sessionId) q.set('sessionId', sessionId)
  if (cursor) q.set('cursor', cursor)
  const qs = q.toString()
  return request<FlowListResponse>(`/api/workspaces/${encodeURIComponent(workspaceId)}/flows${qs ? `?${qs}` : ''}`)
}

export function getFlow(id: FlowID): Promise<FlowDetail> {
  return request<FlowDetail>(`/api/flows/${encodeURIComponent(id)}`)
}

export function getFlowSteps(id: FlowID, cursor?: string): Promise<FlowStepsResponse> {
  return request<FlowStepsResponse>(`/api/flows/${encodeURIComponent(id)}/steps${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ''}`)
}

export function getFlowHistory(id: FlowID, cursor?: string): Promise<FlowHistoryResponse> {
  return request<FlowHistoryResponse>(`/api/flows/${encodeURIComponent(id)}/history${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ''}`)
}

export function pauseFlow(id: FlowID): Promise<FlowControlResponse> {
  return request<FlowControlResponse>(`/api/flows/${encodeURIComponent(id)}/pause`, { method: 'POST' })
}

export function resumeFlow(id: FlowID): Promise<FlowControlResponse> {
  return request<FlowControlResponse>(`/api/flows/${encodeURIComponent(id)}/resume`, { method: 'POST' })
}

export function stopFlow(id: FlowID): Promise<FlowControlResponse> {
  return request<FlowControlResponse>(`/api/flows/${encodeURIComponent(id)}/stop`, { method: 'POST' })
}

// republishFlow（doc/89 §2.4）：仅 blocked 可重发，成功回置 pending（data.resultPublishStatus），
// 实际发布由下一轮 reconcile 领走；其他状态回 400 120106。
export type FlowRepublishResponse = { flowId: FlowID; resultPublishStatus: string }

export function republishFlow(id: FlowID): Promise<FlowRepublishResponse> {
  return request<FlowRepublishResponse>(`/api/flows/${encodeURIComponent(id)}/republish`, { method: 'POST' })
}

export type ResolveBody =
  | { incidentVersion: number; incidentId: string; decision: 'accept_evidence'; evidence: { kind: 'file'; path: string; sha256: string } | { kind: 'journal_result'; journalSeq: number } }
  | { incidentVersion: number; incidentId: ''; decision: 'abandon'; evidence: null }

export function resolveFlowCall(flowId: FlowID, callId: string, body: ResolveBody): Promise<FlowResolveResponse> {
  return request<FlowResolveResponse>(
    `/api/flows/${encodeURIComponent(flowId)}/calls/${encodeURIComponent(callId)}/resolve`,
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) },
  )
}
