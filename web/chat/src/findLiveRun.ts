import type { ChatMessage, RunStatus } from './api'
import { isTerminal } from './api'

/**
 * Optimistic rows from live handoff (`local_asst_*`) must not count as a
 * settled assistant — otherwise restoreLiveRun never reattaches a
 * waiting_human run and the login banner stays gone.
 */
export function isSyntheticChatMessageId(id: string | undefined): boolean {
  if (!id) return false
  return id.startsWith('local_asst_') || id.startsWith('local_')
}

/**
 * Pick the newest run_id that appears on messages but has no non-user
 * (assistant / system_note) message yet — typical of an in-flight or
 * waiting_human run whose terminal assistant row is not written.
 */
export function findLiveRunCandidate(messages: ChatMessage[]): string | null {
  const settled = new Set<string>()
  for (const m of messages) {
    if (!m.run_id || m.role === 'user') continue
    if (isSyntheticChatMessageId(m.id)) continue
    settled.add(m.run_id)
  }
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i]
    if (m.run_id && !settled.has(m.run_id)) {
      return m.run_id
    }
  }
  return null
}

export function isActiveRunStatus(status: RunStatus): boolean {
  return !isTerminal(status)
}
