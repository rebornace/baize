import { useCallback, useEffect, useRef, useState, type MutableRefObject } from 'react'
import {
  batchArchiveConversations,
  batchDeleteConversations,
  batchMoveConversations,
  deleteConversation,
  forkConversation,
  listConversations,
  listWorkspaces,
  markAllConversationsRead,
  markConversationRead,
  createWorkspace,
  listEvents,
  moveConversation,
  renameConversation,
  rollbackMessages,
  setConversationPinned,
  setConversationArchived,
  setConversationTags,
  type ChatMessage,
  type ConversationScope,
  type ConversationSummary,
  type Workspace,
} from '../../api'
import { extractAnalysisPagesFromEvents } from '../../analysisPage'
import { extractBlobURLs } from '../../localAttachments'
import {
  foldToolBlocks,
  runUsageFromEvents,
  type ToolOrWorkflowBlock,
} from '../../historyBlocks'
import type { UsageMeta } from '../../foldEvents'
import { runDurationMsFromEvents } from '../../runDuration'
import { useLocale } from '../../locale/LocaleContext'
import { CHAT } from '../../strings'
import { uuid } from '../../uuid'
import { DEFAULT_WORKSPACE_ID, resolveWorkspaceId } from './workspaceResolve'

export const CONV_KEY = 'baize.conversation_id'
export const SCOPE_KEY = 'baize.conversation_scope'
export const WORKSPACE_KEY = 'baize.workspace_id'
export { DEFAULT_WORKSPACE_ID }

function newConversationId(): string {
  return `conv_${uuid()}`
}

function loadConversationId(): string {
  const existing = localStorage.getItem(CONV_KEY)?.trim()
  if (existing) return existing
  const id = newConversationId()
  localStorage.setItem(CONV_KEY, id)
  return id
}

function loadWorkspaceId(): string {
  return localStorage.getItem(WORKSPACE_KEY)?.trim() || DEFAULT_WORKSPACE_ID
}

function loadConversationScope(isAdmin: boolean): ConversationScope {
  if (!isAdmin) return 'mine'
  const raw = localStorage.getItem(SCOPE_KEY)?.trim()
  return raw === 'mine' ? 'mine' : 'all'
}

/** Live-run controls owned by useChatRun; session reads via ref to avoid cycles. */
export type ChatLiveControls = {
  busy: boolean
  liveRunId: string | null
  setBusy: (v: boolean) => void
  stopStream: () => void
  stopPoll: () => void
  resetLive: () => void
  attachRun: (runId: string, forConversationId: string, status: string) => void
}

export type UseChatSessionArgs = {
  role: string
  reportError: (e: unknown) => void
  pushToast: (t: { tone: 'success' | 'error' | 'info'; title: string; detail?: string }) => void
  liveRef: MutableRefObject<ChatLiveControls>
  agentId: string
}

export function useChatSession({
  role,
  reportError,
  pushToast,
  liveRef,
  agentId,
}: UseChatSessionArgs) {
  const { locale } = useLocale()
  const [conversationId, setConversationIdState] = useState(loadConversationId)
  const [workspaceId, setWorkspaceIdState] = useState(loadWorkspaceId)
  const [workspaces, setWorkspaces] = useState<Workspace[]>([])
  const [conversationScope, setConversationScopeState] = useState<ConversationScope>(() =>
    loadConversationScope(role === 'admin'),
  )
  const [archivedView, setArchivedView] = useState(false)
  const [conversations, setConversations] = useState<ConversationSummary[]>([])
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const [historyMutating, setHistoryMutating] = useState(false)
  const [composerDraft, setComposerDraft] = useState<string | undefined>(undefined)
  /** run_id → analysis page artifact URLs (kept after live run ends / on reload). */
  const [historyPages, setHistoryPages] = useState<Record<string, string[]>>({})
  /** run_id → folded historical tool/workflow blocks (read-only replay). */
  const [historyBlocks, setHistoryBlocks] = useState<Record<string, ToolOrWorkflowBlock[]>>({})
  /** run_id → aggregated token usage / savings for the historical assistant row. */
  const [historyUsage, setHistoryUsage] = useState<Record<string, UsageMeta>>({})
  const [historyDurationMs, setHistoryDurationMs] = useState<Record<string, number>>({})
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null)

  /** runIds whose events have already been fetched once (drives both pages and blocks). */
  const fetchedRunsRef = useRef<Set<string>>(new Set())
  const conversationIdRef = useRef(conversationId)
  conversationIdRef.current = conversationId
  const workspaceIdRef = useRef(workspaceId)
  workspaceIdRef.current = workspaceId
  const conversationScopeRef = useRef(conversationScope)
  conversationScopeRef.current = conversationScope
  const archivedViewRef = useRef(archivedView)
  archivedViewRef.current = archivedView

  // Transient blob: object URLs backing optimistic attachment previews. They
  // are revoked as soon as no message references them (the optimistic bubble
  // is replaced by the server version on run end / refresh / switch / delete).
  const liveBlobURLsRef = useRef<Set<string>>(new Set())
  useEffect(() => {
    const referenced = new Set(extractBlobURLs(messages.map((m) => m.content)))
    for (const url of liveBlobURLsRef.current) {
      if (!referenced.has(url)) URL.revokeObjectURL(url)
    }
    liveBlobURLsRef.current = referenced
  }, [messages])
  // Revoke every preview object URL on unmount (e.g. leaving the chat page).
  useEffect(() => {
    const tracked = liveBlobURLsRef
    return () => {
      for (const url of tracked.current) URL.revokeObjectURL(url)
      tracked.current = new Set()
    }
  }, [])

  const setConversationId = useCallback((id: string) => {
    setConversationIdState(id)
    localStorage.setItem(CONV_KEY, id)
  }, [])

  const setWorkspaceId = useCallback((id: string) => {
    setWorkspaceIdState(id)
    localStorage.setItem(WORKSPACE_KEY, id)
  }, [])

  const setConversationScope = useCallback((scope: ConversationScope) => {
    setConversationScopeState(scope)
    localStorage.setItem(SCOPE_KEY, scope)
  }, [])

  const refreshConversations = useCallback(async () => {
    try {
      const scope = role === 'admin' ? conversationScopeRef.current : undefined
      const list = await listConversations(
        scope,
        workspaceIdRef.current,
        archivedViewRef.current ? 'only' : undefined,
      )
      const current = conversationIdRef.current
      let markRead = ''
      for (const c of list) {
        if (c.id === current && c.unread) {
          c.unread = false
          markRead = current
        }
      }
      setConversations(list)
      if (
        markRead &&
        (typeof document === 'undefined' || document.visibilityState === 'visible')
      ) {
        void markConversationRead(markRead).catch(() => undefined)
      }
    } catch {
      // Background list refresh (also runs on idle sync when channels are on): stay silent,
      // the next tick retries. Never toast here to avoid notification spam.
    }
  }, [role])

  const refreshWorkspaces = useCallback(async () => {
    try {
      const list = await listWorkspaces()
      setWorkspaces(list)
      const next = resolveWorkspaceId(list, workspaceIdRef.current)
      if (next !== workspaceIdRef.current) {
        setWorkspaceId(next)
      }
    } catch {
      // same as conversation list: retry on the next tick
    }
  }, [setWorkspaceId])

  const mergeHistoryPages = useCallback((runId: string, urls: string[]) => {
    if (!runId || urls.length === 0) return
    setHistoryPages((prev) => {
      const existing = prev[runId] ?? []
      const merged = [...existing]
      for (const u of urls) {
        if (!merged.includes(u)) merged.push(u)
      }
      if (merged.length === existing.length) return prev
      return { ...prev, [runId]: merged }
    })
  }, [])

  useEffect(() => {
    void refreshConversations()
  }, [conversationScope, workspaceId, archivedView, refreshConversations])

  useEffect(() => {
    void refreshWorkspaces()
  }, [refreshWorkspaces])

  // Load historical artifacts for completed turns (refresh / reopen):
  // for each not-yet-fetched run we list events ONCE and derive both analysis
  // page previews and read-only tool/workflow blocks. A run with events but no
  // analysis page must still produce tool blocks (M2: no early return on pages).
  useEffect(() => {
    const runIds = [
      ...new Set(
        messages
          .filter((m) => m.role === 'assistant' && m.run_id)
          .map((m) => m.run_id as string),
      ),
    ]
    const pending = runIds.filter((runId) => !fetchedRunsRef.current.has(runId))
    if (pending.length === 0) return
    let cancelled = false
    // Runs still in flight when the effect re-runs (also covers StrictMode's
    // mount/cleanup/mount double invoke) must lose their fetched marker so the
    // next effect run fetches them again; completed runs keep theirs.
    const inFlight = new Set(pending)
    void (async () => {
      await Promise.all(
        pending.map(async (runId) => {
          // Mark first so concurrent effect re-runs never double-fetch.
          fetchedRunsRef.current.add(runId)
          try {
            const events = await listEvents(runId)
            if (cancelled) return
            const pages = extractAnalysisPagesFromEvents(events)
            if (pages.length > 0) {
              mergeHistoryPages(
                runId,
                pages.map((p) => p.artifactUrl),
              )
            }
            const blocks = foldToolBlocks(runId, events)
            if (blocks.length > 0) {
              setHistoryBlocks((prev) =>
                prev[runId] ? prev : { ...prev, [runId]: blocks },
              )
            }
            const usage = runUsageFromEvents(runId, events)
            if (usage) {
              setHistoryUsage((prev) => ({ ...prev, [runId]: usage }))
            }
            const durationMs = runDurationMsFromEvents(events)
            if (durationMs != null) {
              setHistoryDurationMs((prev) => ({ ...prev, [runId]: durationMs }))
            }
            inFlight.delete(runId)
          } catch {
            inFlight.delete(runId)
            // A run that cannot be listed (deleted, transient error) may become
            // fetchable later; drop the marker so a future effect retries once.
            if (!cancelled) fetchedRunsRef.current.delete(runId)
          }
        }),
      )
    })()
    return () => {
      cancelled = true
      inFlight.forEach((runId) => fetchedRunsRef.current.delete(runId))
    }
  }, [messages, mergeHistoryPages])

  const clearHistoryState = useCallback(() => {
    setHistoryPages({})
    setHistoryBlocks({})
    setHistoryUsage({})
    setHistoryDurationMs({})
    fetchedRunsRef.current = new Set()
    setMessages([])
    setComposerDraft(undefined)
  }, [])

  const onNewChat = useCallback(() => {
    const live = liveRef.current
    live.stopStream()
    live.stopPoll()
    live.resetLive()
    clearHistoryState()
    setConversationId(newConversationId())
  }, [clearHistoryState, liveRef, setConversationId])

  const onSwitchWorkspace = useCallback(
    async (id: string, preferredConversationID?: string) => {
      if (!id || id === workspaceIdRef.current) return
      const live = liveRef.current
      live.stopStream()
      live.stopPoll()
      live.resetLive()
      clearHistoryState()
      setWorkspaceId(id)
      try {
        const scope = role === 'admin' ? conversationScopeRef.current : undefined
        const list = await listConversations(
          scope,
          id,
          archivedViewRef.current ? 'only' : undefined,
        )
        setConversations(list)
        if (preferredConversationID && list.some((c) => c.id === preferredConversationID)) {
          setConversationId(preferredConversationID)
        } else if (list.length > 0) {
          setConversationId(list[0].id)
        } else {
          setConversationId(newConversationId())
        }
      } catch (e) {
        reportError(e)
        setConversationId(newConversationId())
      }
    },
    [clearHistoryState, liveRef, reportError, role, setConversationId, setWorkspaceId],
  )

  const onMoveConversation = useCallback(
    async (id: string, targetWorkspaceID: string) => {
      await moveConversation(id, targetWorkspaceID)
      pushToast({ tone: 'success', title: CHAT.moveConversationSuccess })
      await onSwitchWorkspace(targetWorkspaceID, id)
    },
    [onSwitchWorkspace, pushToast],
  )

  const onMoveConversations = useCallback(
    async (ids: string[], targetWorkspaceID: string) => {
      try {
        const res = await batchMoveConversations(ids, targetWorkspaceID)
        pushToast({
          tone: 'success',
          title: CHAT.batchMoved(res.moved, res.skipped.length),
        })
        const current = conversationIdRef.current
        const currentSkipped = res.skipped.some((s) => s.id === current)
        if (ids.includes(current) && !currentSkipped) {
          await onSwitchWorkspace(targetWorkspaceID, current)
        } else {
          await refreshConversations()
        }
      } catch (e) {
        reportError(e)
      }
    },
    [onSwitchWorkspace, pushToast, refreshConversations, reportError],
  )

  const onDeleteConversations = useCallback(
    async (ids: string[]) => {
      try {
        const res = await batchDeleteConversations(ids)
        pushToast({
          tone: 'success',
          title: CHAT.batchDeleted(res.deleted, res.skipped.length),
        })
        const current = conversationIdRef.current
        if (ids.includes(current) && !res.skipped.some((s) => s.id === current)) {
          const live = liveRef.current
          live.stopStream()
          live.stopPoll()
          live.resetLive()
          clearHistoryState()
          setConversationId(newConversationId())
        }
        await refreshConversations()
      } catch (e) {
        reportError(e)
      }
    },
    [
      clearHistoryState,
      liveRef,
      pushToast,
      refreshConversations,
      reportError,
      setConversationId,
    ],
  )

  const onRenameConversation = useCallback(
    async (id: string, title: string) => {
      await renameConversation(id, title)
      await refreshConversations()
    },
    [refreshConversations],
  )

  const onToggleConversationPin = useCallback(
    async (id: string, pinned: boolean) => {
      try {
        await setConversationPinned(id, pinned)
        await refreshConversations()
      } catch (e) {
        reportError(e)
      }
    },
    [refreshConversations, reportError],
  )

  const onSetConversationArchived = useCallback(
    async (id: string, archived: boolean) => {
      try {
        await setConversationArchived(id, archived)
        await refreshConversations()
      } catch (e) {
        reportError(e)
      }
    },
    [refreshConversations, reportError],
  )

  const onSetConversationTags = useCallback(
    async (id: string, tags: string[]) => {
      try {
        await setConversationTags(id, tags)
        await refreshConversations()
      } catch (e) {
        reportError(e)
      }
    },
    [refreshConversations, reportError],
  )

  const onToggleArchivedView = useCallback(() => {
    setArchivedView((v) => !v)
  }, [])

  const onMarkAllRead = useCallback(async () => {
    try {
      await markAllConversationsRead()
      setConversations((prev) => prev.map((c) => (c.unread ? { ...c, unread: false } : c)))
    } catch (e) {
      reportError(e)
    }
  }, [reportError])

  const onArchiveConversations = useCallback(
    async (ids: string[], archived: boolean) => {
      try {
        const res = await batchArchiveConversations(ids, archived)
        pushToast({
          tone: 'success',
          title: archived
            ? CHAT.batchArchived(res.updated, res.skipped.length)
            : CHAT.batchUnarchived(res.updated, res.skipped.length),
        })
        await refreshConversations()
      } catch (e) {
        reportError(e)
      }
    },
    [pushToast, refreshConversations, reportError],
  )

  const onCreateWorkspace = useCallback(
    async (name: string) => {
      const ws = await createWorkspace(name)
      await refreshWorkspaces()
      await onSwitchWorkspace(ws.id)
      return ws
    },
    [onSwitchWorkspace, refreshWorkspaces],
  )

  const onSelectConversation = useCallback(
    (id: string) => {
      if (id === conversationIdRef.current) return
      setConversationId(id)
      setConversations((prev) =>
        prev.map((c) => (c.id === id && c.unread ? { ...c, unread: false } : c)),
      )
      void markConversationRead(id).catch(() => undefined)
    },
    [setConversationId],
  )

  // The sidebar ✕ (and any future entry point) only opens the confirm dialog;
  // the actual deletion happens in performDelete after explicit confirmation.
  const onDeleteConversation = useCallback((id: string) => {
    setConfirmDelete(id)
  }, [])

  const performDelete = useCallback(async () => {
    const id = confirmDelete
    if (!id) return
    setConfirmDelete(null)
    try {
      await deleteConversation(id)
    } catch (e) {
      // friendlyError maps conversation_busy etc. to a human message.
      reportError(e)
      return
    }
    pushToast({ tone: 'success', title: CHAT.deleteSuccess })
    // If the deleted conversation is the one open, reset to a fresh chat.
    if (id === conversationIdRef.current) {
      const live = liveRef.current
      live.stopStream()
      live.stopPoll()
      live.resetLive()
      clearHistoryState()
      setConversationId(newConversationId())
    }
    await refreshConversations()
  }, [
    clearHistoryState,
    confirmDelete,
    liveRef,
    pushToast,
    refreshConversations,
    reportError,
    setConversationId,
  ])

  const onRollbackUser = useCallback(
    async (m: ChatMessage) => {
      const live = liveRef.current
      if (live.busy || live.liveRunId || historyMutating) return
      setHistoryMutating(true)
      try {
        const res = await rollbackMessages(conversationIdRef.current, m.id)
        setMessages(res.messages)
        setComposerDraft(m.content)
        await refreshConversations()
      } catch (e) {
        reportError(e)
      } finally {
        setHistoryMutating(false)
      }
    },
    [historyMutating, liveRef, refreshConversations, reportError],
  )

  const onRegenerate = useCallback(
    async (m: ChatMessage) => {
      const live = liveRef.current
      if (live.busy || live.liveRunId || historyMutating) return
      live.setBusy(true)
      setHistoryMutating(true)
      try {
        const res = await rollbackMessages(conversationIdRef.current, m.id, {
          regenerate: true,
          agentId,
          locale,
        })
        setMessages(res.messages)
        setComposerDraft(undefined)
        await refreshConversations()
        if (!res.regenerated_run) {
          liveRef.current.setBusy(false)
          return
        }
        const runId = res.regenerated_run.run_id
        liveRef.current.attachRun(runId, conversationIdRef.current, res.regenerated_run.status)
      } catch (e) {
        liveRef.current.setBusy(false)
        reportError(e)
      } finally {
        setHistoryMutating(false)
      }
    },
    [agentId, historyMutating, liveRef, locale, refreshConversations, reportError],
  )

  const onRollbackTo = useCallback(
    async (m: ChatMessage) => {
      const live = liveRef.current
      if (live.busy || live.liveRunId || historyMutating) return
      setHistoryMutating(true)
      try {
        const res = await rollbackMessages(conversationIdRef.current, m.id)
        setMessages(res.messages)
        setComposerDraft(undefined)
        await refreshConversations()
      } catch (e) {
        reportError(e)
      } finally {
        setHistoryMutating(false)
      }
    },
    [historyMutating, liveRef, refreshConversations, reportError],
  )

  const onFork = useCallback(
    async (m: ChatMessage) => {
      const live = liveRef.current
      if (live.busy || live.liveRunId || historyMutating) return
      setHistoryMutating(true)
      try {
        const res = await forkConversation(conversationIdRef.current, m.id)
        setConversationId(res.conversation_id)
        setMessages(res.messages)
        setComposerDraft(undefined)
        await refreshConversations()
      } catch (e) {
        reportError(e)
      } finally {
        setHistoryMutating(false)
      }
    },
    [historyMutating, liveRef, refreshConversations, reportError, setConversationId],
  )

  return {
    conversationId,
    setConversationId,
    workspaceId,
    workspaces,
    conversationScope,
    setConversationScope,
    archivedView,
    onToggleArchivedView,
    onMarkAllRead,
    onArchiveConversations,
    conversations,
    messages,
    setMessages,
    historyMutating,
    composerDraft,
    setComposerDraft,
    historyPages,
    setHistoryPages,
    historyBlocks,
    setHistoryBlocks,
    historyUsage,
    setHistoryUsage,
    historyDurationMs,
    setHistoryDurationMs,
    confirmDelete,
    setConfirmDelete,
    fetchedRunsRef,
    conversationIdRef,
    conversationScopeRef,
    refreshConversations,
    mergeHistoryPages,
    clearHistoryState,
    onNewChat,
    onSwitchWorkspace,
    onCreateWorkspace,
    onSelectConversation,
    onDeleteConversation,
    onMoveConversation,
    onMoveConversations,
    onDeleteConversations,
    onRenameConversation,
    onToggleConversationPin,
    onSetConversationArchived,
    onSetConversationTags,
    performDelete,
    onRollbackUser,
    onRegenerate,
    onRollbackTo,
    onFork,
  }
}
