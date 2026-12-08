import { authInit, parseJSON } from '../../api/http'
import { getInboxChannels } from '../../api/settings/inbox'

/** Whether Chat should poll for external inbound (IM / inbox) updates. */
export function channelIdleSyncNeeded(input: {
  weixin?: { enabled?: boolean; running?: boolean } | null
  inboxCount?: number
}): boolean {
  if (input.weixin?.enabled || input.weixin?.running) return true
  if ((input.inboxCount ?? 0) > 0) return true
  return false
}

/**
 * What one idle-sync tick should do.
 * Live-run recovery (listMessages + restoreLiveRun) must stay on even when
 * there are no channels — otherwise a dropped SSE leaves waiting_human /
 * login banner permanently gone. Conversation/message inbound refresh is
 * optional and only needed when an external channel can append quietly.
 */
export function idleSyncTickPlan(input: {
  hasLiveRun: boolean
  syncInbound: boolean
}): { refreshConversations: boolean; listAndRestore: boolean } {
  if (input.hasLiveRun) {
    return { refreshConversations: input.syncInbound, listAndRestore: false }
  }
  return { refreshConversations: input.syncInbound, listAndRestore: true }
}

/** Probe runtime once; failures mean "no external channel" → skip inbound refresh. */
export async function probeExternalIdleSync(): Promise<boolean> {
  let weixin: { enabled?: boolean; running?: boolean } | null = null
  try {
    const res = await fetch('/v0/settings/channels/weixin', { headers: authInit() })
    if (res.ok) {
      weixin = await parseJSON<{ enabled?: boolean; running?: boolean }>(res)
    }
  } catch {
    weixin = null
  }
  let inboxCount = 0
  try {
    inboxCount = (await getInboxChannels()).filter((c) => c.enabled).length
  } catch {
    inboxCount = 0
  }
  return channelIdleSyncNeeded({ weixin, inboxCount })
}
