import type { ToolCatalog } from './friendlyTool'

/** True when a tool.result should show the Chat login actions (browser / skill). */
export function isLoginRequiredContent(result: unknown): boolean {
  if (result == null || typeof result !== 'object') return false
  const r = result as Record<string, unknown>
  if (r.code === 'login_required') return true

  // Fallback: raw 401/403 tool errors (before server remaps to login_required).
  const status = r.http_status
  if (status === 401 || status === 403 || status === '401' || status === '403') {
    return true
  }
  if (r.code === 401 || r.code === 403 || r.code === '401' || r.code === '403') {
    return true
  }
  const msg = typeof r.message === 'string' ? r.message.toLowerCase() : ''
  if (!msg) return false
  return (
    msg.includes('unauthorized') ||
    msg.includes('authentication is required') ||
    msg.includes('未登录') ||
    msg.includes('token已经过期') ||
    msg.includes('token已过期') ||
    msg.includes('登录已过期')
  )
}

/** Non-empty trimmed connector id, or undefined. */
export function resolveConnectorId(raw: string | undefined | null): string | undefined {
  const id = typeof raw === 'string' ? raw.trim() : ''
  return id || undefined
}

/**
 * Match backend loginmanage.NormalizeConnectorID: keep only [a-zA-Z0-9_-].
 */
export function normalizeConnectorID(id: string): string {
  return id.replace(/[^a-zA-Z0-9_-]+/g, '')
}

/**
 * Match backend loginmanage.SkillID: `login-<normalized>`, or undefined if empty.
 */
export function loginSkillID(connectorId: string): string | undefined {
  const n = normalizeConnectorID(connectorId.trim())
  if (!n) return undefined
  return `login-${n}`
}

/** Prefer connector_id stamped on the tool result; else catalog lookup. */
export function connectorIdFromLoginResult(
  result: unknown,
  toolName: string | undefined,
  catalog: ToolCatalog,
): string | undefined {
  if (result != null && typeof result === 'object') {
    const fromResult = resolveConnectorId(
      typeof (result as { connector_id?: unknown }).connector_id === 'string'
        ? (result as { connector_id: string }).connector_id
        : undefined,
    )
    if (fromResult) return fromResult
  }
  if (!toolName) return undefined
  return resolveConnectorId(catalog.find((t) => t.name === toolName)?.connector_id)
}

/** First connector id that needs browser/chat login among tool-like blocks. */
export function findLoginRequiredConnector(
  blocks: ReadonlyArray<{ kind: string; name?: string; result?: unknown }>,
  catalog: ToolCatalog,
): string | undefined {
  for (const b of blocks) {
    if (b.kind !== 'tool' || !b.name) continue
    if (!isLoginRequiredContent(b.result)) continue
    const id = connectorIdFromLoginResult(b.result, b.name, catalog)
    if (id) return id
  }
  return undefined
}

export type PendingLoginWait = {
  /** True when the run is paused for login (tool result and/or hitl.waiting). */
  active: boolean
  connectorId?: string
  /** Workflow step waiting on login; workflow logins allow continue/abort only. */
  workflowStep?: string
  /**
   * hitl: engine paused on login (continue/skip/abort apply).
   * skill: @login-* pinned / soft prompt — browser login only.
   */
  source?: 'hitl' | 'skill'
}

/** Inverse of loginSkillID: `login-anxu` → `anxu`. */
export function connectorIdFromLoginSkillID(skillId: string): string | undefined {
  const id = skillId.trim()
  if (!id.startsWith('login-')) return undefined
  const rest = id.slice('login-'.length)
  return rest || undefined
}

/** First connector id implied by a pinned `login-<connector>` skill. */
export function findLoginSkillConnector(
  pinnedSkills: ReadonlyArray<string> | undefined | null,
): string | undefined {
  if (!pinnedSkills?.length) return undefined
  for (const s of pinnedSkills) {
    const id = connectorIdFromLoginSkillID(s)
    if (id) return id
  }
  return undefined
}

/**
 * Skills that should drive the footer login banner: prefer the live run's
 * user message; else the latest user message that pins a login-* skill.
 */
export function pinnedSkillsForLoginBanner(
  messages: ReadonlyArray<{
    role?: string
    run_id?: string
    pinned_skills?: string[]
  }>,
  liveRunId: string | null | undefined,
): string[] | undefined {
  if (liveRunId) {
    for (let i = messages.length - 1; i >= 0; i--) {
      const m = messages[i]
      if (m.role === 'user' && m.run_id === liveRunId && m.pinned_skills?.length) {
        return m.pinned_skills
      }
    }
  }
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i]
    if (m.role !== 'user') continue
    if (!m.pinned_skills?.length) return undefined
    return findLoginSkillConnector(m.pinned_skills) ? m.pinned_skills : undefined
  }
  return undefined
}

function isLoginHitlResumed(data: Record<string, unknown> | undefined): boolean {
  if (!data) return false
  if (data.kind === 'login') return true
  return data.decision === 'skip_login' || data.decision === 'skip_step'
}

/**
 * Detect a live login wait: prefer hitl.waiting kind=login (engine pause),
 * else fall back to login_required tool results + catalog connector_id.
 * A later login hitl.resumed (continue / skip) clears the wait even if the
 * earlier tool.result still says login_required.
 */
export function findPendingLoginWait(
  blocks: ReadonlyArray<{ kind: string; name?: string; result?: unknown; workflowStep?: string }>,
  catalog: ToolCatalog,
  events?: ReadonlyArray<{ type: string; data?: Record<string, unknown> }>,
): PendingLoginWait {
  if (events?.length) {
    for (let i = events.length - 1; i >= 0; i--) {
      const ev = events[i]
      if (ev.type === 'hitl.resumed' && isLoginHitlResumed(ev.data)) {
        return { active: false }
      }
      if (ev.type === 'hitl.waiting' && ev.data?.kind === 'login') {
        const workflowStep =
          typeof ev.data.workflow_step === 'string' && ev.data.workflow_step.trim()
            ? ev.data.workflow_step.trim()
            : undefined
        return {
          active: true,
          connectorId: resolveConnectorId(
            typeof ev.data.connector_id === 'string' ? ev.data.connector_id : undefined,
          ),
          workflowStep,
        }
      }
    }
  }
  const fromBlocks = findLoginRequiredConnector(blocks, catalog)
  if (fromBlocks) {
    return {
      active: true,
      connectorId: fromBlocks,
      workflowStep: blocks.find((b) => b.kind === 'tool' && b.workflowStep)?.workflowStep,
    }
  }
  for (const b of blocks) {
    if (b.kind !== 'tool' || !isLoginRequiredContent(b.result)) continue
    return {
      active: true,
      workflowStep: b.workflowStep,
    }
  }
  return { active: false }
}

/**
 * Chat footer login banner:
 * 1) live HITL / login_required wait (continue/skip apply)
 * 2) else proactive when a login-* skill is pinned (browser login only)
 *
 * History login_required without a live wait must NOT reopen HITL controls;
 * skill soft banner is separate and keyed off pinned_skills.
 */
export function resolveChatLoginBanner(
  liveRunId: string | null | undefined,
  liveBlocks: ReadonlyArray<{ kind: string; name?: string; result?: unknown }>,
  catalog: ToolCatalog,
  liveEvents?: ReadonlyArray<{ type: string; data?: Record<string, unknown> }>,
  pinnedSkills?: ReadonlyArray<string> | null,
): PendingLoginWait {
  if (liveRunId) {
    const wait = findPendingLoginWait(liveBlocks, catalog, liveEvents)
    if (wait.active) return { ...wait, source: 'hitl' }
  }
  const fromSkill = findLoginSkillConnector(pinnedSkills)
  if (fromSkill) {
    return { active: true, connectorId: fromSkill, source: 'skill' }
  }
  return { active: false }
}
