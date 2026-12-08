import { describe, expect, it } from 'vitest'
import { DEFAULT_WORKSPACE_ID, resolveWorkspaceId } from './workspaceResolve'

describe('resolveWorkspaceId', () => {
  it('keeps current when still listed', () => {
    expect(resolveWorkspaceId([{ id: 'ws_a' }, { id: 'default' }], 'ws_a')).toBe('ws_a')
  })

  it('falls back to default when current is missing', () => {
    expect(resolveWorkspaceId([{ id: 'default' }, { id: 'ws_b' }], 'ws_gone')).toBe(
      DEFAULT_WORKSPACE_ID,
    )
  })

  it('falls back to first when default is also missing', () => {
    expect(resolveWorkspaceId([{ id: 'ws_only' }], 'ws_gone')).toBe('ws_only')
  })

  it('returns default when list is empty', () => {
    expect(resolveWorkspaceId([], 'ws_gone')).toBe(DEFAULT_WORKSPACE_ID)
  })
})
