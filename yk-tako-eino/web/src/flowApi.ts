// flowApi.ts — doc/92 §12 / doc/93 §5 的前端契约镜像。
// request 统一拆 {code,message,data}；这里只声明 data，不另造响应信封。
import { request } from './api'

export type FlowID = string

export type FlowStatus =
  | 'queued'
  | 'running'
  | 'settling'
  | 'waiting_user'
  | 'handed_off'
  | 'succeeded'
  | 'stopping'
  | 'stopped'

export type FlowTerminalStatus = 'handed_off' | 'succeeded' | 'stopped'
export type FlowActiveStatus = Exclude<FlowStatus, FlowTerminalStatus>
export type FlowStopIntent = '' | 'recover' | 'abandon'
export type FlowHealth = 'normal' | 'unresponsive' | 'cleaning'
export type FlowPublishStatus = '' | 'pending' | 'publishing' | 'published' | 'blocked'

export type FlowCounts = {
  total: number
  queued: number
  running: number
  succeeded: number
  failed: number
  interrupted: number
  cancelled: number
  attention: number
}

export type FlowListItem = {
  flowId: FlowID
  goal: string
  status: FlowStatus
  currentPhase: string
  counts: FlowCounts
  sourceSessionId: string
  sourceRunId: string
  recoveryOf: string
  recoveryDepth: number
  chainProcessCount: number
  resultPath: string
  resultPublishStatus: FlowPublishStatus
  createdAt: string
  updatedAt: string
}

export type FlowListResponse = { flows: FlowListItem[]; nextCursor: string }

export type FlowErrorCode =
  | 'script_error'
  | 'host_protocol'
  | 'agent_unavailable'
  | 'agent_error'
  | 'quota_exceeded'
  | 'quota_unavailable'
  | 'storage_limit'
  | 'recovery_process_limit'
  | 'process_limit'
  | 'resource_memory'
  | 'resource_pids'
  | 'driver_down'
  | 'drain_timeout'
  | 'output_schema_invalid'
  | 'result_missing'
  | 'result_too_large'
  | 'result_invalid'
  | 'cancelled'
  | 'upstream_failure'

export type FlowError = { code: FlowErrorCode; message: string }

export type FlowResource = {
  memoryBytes: number
  cpuPercent: number
  pids: number
  limit: { memoryBytes: number; pids: number }
  source: 'hard' | 'soft'
}

type FlowCallBase = {
  callId: string
  callSeq: number
  executionId: string
  attemptNo: number
  key: string
  label: string
  phase: string
  agent: string
  prompt: string
  outputSchema: unknown
  modelRounds: number
  inputTokens: number
  outputTokens: number
  lastProgress: string
  activeCommand: string
  activeCommandCount: number
  activeCommandStartedAt: string | null
  activeCommandOutputPath: string
  resource: FlowResource | null
  resultPath: string
  error: FlowError | null
  createdAt: string
  startedAt: string | null
  finishedAt: string | null
}

export type FlowCall = FlowCallBase & (
  | { status: 'queued' | 'running' }
  | { status: 'succeeded' | 'failed' | 'interrupted' | 'cancelled' }
)

type FlowExecutionBase = {
  executionId: string
  attemptNo: number
  binaryBuildId: string
  driverInstanceId: string
  health: FlowHealth
  resource: FlowResource | null
  error: FlowError | null
  startedAt: string | null
  finishedAt: string | null
}

export type FlowExecution = FlowExecutionBase & (
  | { status: 'queued' | 'running' }
  | { status: 'succeeded' | 'failed' | 'interrupted' | 'stopped' }
)

type FlowDetailBase = {
  flowId: FlowID
  workspaceId: string
  sourceSessionId: string
  sourceRunId: string
  goal: string
  health: FlowHealth
  currentPhase: string
  script: string
  args: unknown
  allowAgents: string[]
  calls: FlowCall[]
  executions: FlowExecution[]
  hasResult: boolean
  result: unknown
  error: FlowError | null
  settleError: FlowError | null
  recoveryOf: string
  recoveryDepth: number
  chainProcessCount: number
  chainProcessReserved: number
  linkedTaskIds: string[]
  handoffFlowId: string
  lastHeartbeatAt: string | null
  createdAt: string
  startedAt: string | null
  finishedAt: string | null
  updatedAt: string
  resultPath: string
  resultPublishStatus: FlowPublishStatus
  resultPublishError: string
}

// status 是操作集合的判别字段：只有执行中可停止，只有 waiting_user 可去会话/放弃，
// handed_off 只留接手指针，stopped 只能重新发起独立 Flow。
export type FlowDetail = FlowDetailBase & (
  | { status: 'queued' | 'running' | 'settling'; stopIntent: '' | 'recover' }
  | { status: 'waiting_user'; stopIntent: '' }
  | { status: 'handed_off'; stopIntent: '' }
  | { status: 'succeeded'; stopIntent: '' }
  | { status: 'stopping'; stopIntent: 'recover' | 'abandon' }
  | { status: 'stopped'; stopIntent: '' }
)

export type FlowEventKind =
  | 'flow_created'
  | 'execution_started'
  | 'execution_finished'
  | 'call_started'
  | 'call_finished'
  | 'call_progress'
  | 'call_tool'
  | 'phase_changed'
  | 'log'
  | 'stop_requested'
  | 'abandon_requested'
  | 'handed_off'
  | 'driver_dead_reported'
  | 'host_clearance_attested'
  | 'result_publish_started'
  | 'result_published'
  | 'result_publish_blocked'

export type FlowEvent = {
  eventSeq: number
  kind: FlowEventKind
  executionId: string
  callId: string
  text: string
  payload: unknown
  createdAt: string
}

export type FlowHistoryResponse = { events: FlowEvent[]; nextCursor: string }

export type FlowControlResponse =
  | { flowId: FlowID; status: 'stopped' }
  | { flowId: FlowID; status: 'stopping' }

export type FlowRepublishResponse = { flowId: FlowID; resultPublishStatus: 'pending' }

export type FlowNotificationKind = 'flow_waiting' | 'flow_succeeded'
export type FlowNotificationStatus = 'pending' | 'resolved' | 'dismissed'

type FlowNotificationBase = {
  notificationId: string
  flowId: FlowID
  relatedFlowId: string
  taskId: string
  executionId: string
  title: string
  createdAt: string
  updatedAt: string
  resolvedAt: string | null
}

export type FlowNotification = FlowNotificationBase & (
  | { kind: 'flow_waiting'; status: Extract<FlowNotificationStatus, 'pending' | 'resolved' | 'dismissed'> }
  | { kind: 'flow_succeeded'; status: Extract<FlowNotificationStatus, 'pending' | 'dismissed'> }
)

export type FlowNotificationListResponse = {
  items: FlowNotification[]
  nextCursor: string
  pendingCount: number
}

export type FlowNotificationDismissResponse = {
  notificationId: string
  status: 'dismissed'
}

function cursorQuery(cursor?: string, limit?: number): string {
  const q = new URLSearchParams()
  if (cursor) q.set('cursor', cursor)
  if (limit) q.set('limit', String(limit))
  const value = q.toString()
  return value ? `?${value}` : ''
}

export function listWorkspaceFlows(
  workspaceId: string,
  sessionId?: string,
  cursor?: string,
  limit?: number,
): Promise<FlowListResponse> {
  const q = new URLSearchParams()
  if (sessionId) q.set('sessionId', sessionId)
  if (cursor) q.set('cursor', cursor)
  if (limit) q.set('limit', String(limit))
  const value = q.toString()
  return request<FlowListResponse>(`/api/workspaces/${encodeURIComponent(workspaceId)}/flows${value ? `?${value}` : ''}`)
}

export function getFlow(id: FlowID): Promise<FlowDetail> {
  return request<FlowDetail>(`/api/flows/${encodeURIComponent(id)}`)
}

export function getFlowHistory(id: FlowID, cursor?: string, limit?: number): Promise<FlowHistoryResponse> {
  return request<FlowHistoryResponse>(`/api/flows/${encodeURIComponent(id)}/history${cursorQuery(cursor, limit)}`)
}

export function stopFlow(id: FlowID): Promise<FlowControlResponse> {
  return request<FlowControlResponse>(`/api/flows/${encodeURIComponent(id)}/stop`, { method: 'POST' })
}

export function abandonFlow(id: FlowID): Promise<FlowControlResponse> {
  return request<FlowControlResponse>(`/api/flows/${encodeURIComponent(id)}/abandon`, { method: 'POST' })
}

export function republishFlow(id: FlowID): Promise<FlowRepublishResponse> {
  return request<FlowRepublishResponse>(`/api/flows/${encodeURIComponent(id)}/republish`, { method: 'POST' })
}

export function listFlowNotifications(cursor?: string, limit?: number): Promise<FlowNotificationListResponse> {
  return request<FlowNotificationListResponse>(`/api/flow-notifications${cursorQuery(cursor, limit)}`)
}

export function dismissFlowNotification(notificationId: string): Promise<FlowNotificationDismissResponse> {
  return request<FlowNotificationDismissResponse>(
    `/api/flow-notifications/${encodeURIComponent(notificationId)}/dismiss`,
    { method: 'POST' },
  )
}

// —— 联网审批（95-flow-net-hitl §4.4）——

export type FlowNetApprovalStatus = 'pending' | 'approved' | 'denied'

export type FlowNetApprovalItem = {
  approvalId: string
  sessionId: string
  flowId: string
  callId: string
  agentName: string
  policy: string
  status: FlowNetApprovalStatus
  createdAt: string
  decidedAt: string | null
}

export type FlowNetApprovalListResponse = {
  approvals: FlowNetApprovalItem[]
}

export type FlowNetApprovalDecideResponse = {
  status: 'approved' | 'denied'
}

export function listFlowNetApprovals(sessionId: string): Promise<FlowNetApprovalListResponse> {
  return request<FlowNetApprovalListResponse>(
    `/api/flows/net-approval?sessionId=${encodeURIComponent(sessionId)}`,
  )
}

export function decideFlowNetApproval(
  approvalId: string,
  decision: 'allow' | 'deny',
): Promise<FlowNetApprovalDecideResponse> {
  return request<FlowNetApprovalDecideResponse>('/api/flows/net-approval', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ approvalId, decision }),
  })
}
