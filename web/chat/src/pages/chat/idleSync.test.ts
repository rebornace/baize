import { describe, expect, it } from 'vitest'
import { channelIdleSyncNeeded, idleSyncTickPlan } from './idleSync'

describe('channelIdleSyncNeeded', () => {
  it('is false with no channels', () => {
    expect(channelIdleSyncNeeded({})).toBe(false)
    expect(channelIdleSyncNeeded({ weixin: null, inboxCount: 0 })).toBe(false)
    expect(channelIdleSyncNeeded({ weixin: { enabled: false, running: false }, inboxCount: 0 })).toBe(
      false,
    )
  })

  it('is true when weixin is enabled or running', () => {
    expect(channelIdleSyncNeeded({ weixin: { enabled: true } })).toBe(true)
    expect(channelIdleSyncNeeded({ weixin: { running: true } })).toBe(true)
  })

  it('is true when inbox channels exist', () => {
    expect(channelIdleSyncNeeded({ inboxCount: 1 })).toBe(true)
  })
})

describe('idleSyncTickPlan', () => {
  it('always restores live runs when none are attached, even without inbound channels', () => {
    expect(idleSyncTickPlan({ hasLiveRun: false, syncInbound: false })).toEqual({
      refreshConversations: false,
      listAndRestore: true,
    })
  })

  it('skips list/restore while a live run is attached', () => {
    expect(idleSyncTickPlan({ hasLiveRun: true, syncInbound: false })).toEqual({
      refreshConversations: false,
      listAndRestore: false,
    })
    expect(idleSyncTickPlan({ hasLiveRun: true, syncInbound: true })).toEqual({
      refreshConversations: true,
      listAndRestore: false,
    })
  })

  it('refreshes conversations when inbound sync is on and no live run', () => {
    expect(idleSyncTickPlan({ hasLiveRun: false, syncInbound: true })).toEqual({
      refreshConversations: true,
      listAndRestore: true,
    })
  })
})
