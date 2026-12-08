import { describe, expect, it } from 'vitest'
import {
  connectorIdFromLoginSkillID,
  findLoginRequiredConnector,
  findLoginSkillConnector,
  findPendingLoginWait,
  isLoginRequiredContent,
  loginSkillID,
  normalizeConnectorID,
  pinnedSkillsForLoginBanner,
  resolveChatLoginBanner,
  resolveConnectorId,
} from './loginEntry'

describe('isLoginRequiredContent', () => {
  it('detects login_required code on tool result content', () => {
    expect(isLoginRequiredContent({ code: 'login_required', message: '此工具需要先登录' })).toBe(
      true,
    )
    expect(isLoginRequiredContent({ code: 'other' })).toBe(false)
    expect(isLoginRequiredContent(null)).toBe(false)
    expect(isLoginRequiredContent('login_required')).toBe(false)
  })

  it('detects raw 401/expired auth payloads', () => {
    expect(isLoginRequiredContent({ http_status: 401, message: 'x' })).toBe(true)
    expect(
      isLoginRequiredContent({ message: '暂未登录或token已经过期' }),
    ).toBe(true)
    expect(
      isLoginRequiredContent({ message: 'Full authentication is required' }),
    ).toBe(true)
    expect(isLoginRequiredContent({ code: 401, message: 'Unauthorized' })).toBe(true)
  })

  it('finds connector needing login from tool blocks', () => {
    const catalog = [{ name: 'PetsAdminController_findPage', connector_id: 'mall' }]
    expect(
      findLoginRequiredConnector(
        [
          {
            kind: 'tool',
            name: 'PetsAdminController_findPage',
            result: { code: 'login_required', message: 'x' },
          },
        ],
        catalog,
      ),
    ).toBe('mall')
    expect(findLoginRequiredConnector([{ kind: 'tool', name: 'x', result: { ok: 1 } }], catalog)).toBeUndefined()
  })

  it('findPendingLoginWait prefers hitl.waiting kind=login', () => {
    const catalog = [{ name: 'get_pets', connector_id: 'mall' }]
    const wait = findPendingLoginWait(
      [{ kind: 'tool', name: 'get_pets', result: { code: 'login_required' } }],
      catalog,
      [
        { type: 'tool.result', data: { name: 'get_pets' } },
        {
          type: 'hitl.waiting',
          data: { kind: 'login', connector_id: 'mall', tool_name: 'get_pets' },
        },
      ],
    )
    expect(wait).toEqual({ active: true, connectorId: 'mall' })
  })

  it('findPendingLoginWait carries the workflow step for workflow logins', () => {
    expect(
      findPendingLoginWait(
        [],
        [],
        [
          {
            type: 'hitl.waiting',
            data: { kind: 'login', connector_id: 'mall', workflow_step: 'b' },
          },
        ],
      ),
    ).toEqual({ active: true, connectorId: 'mall', workflowStep: 'b' })
  })

  it('findPendingLoginWait stays active without catalog connector', () => {
    expect(
      findPendingLoginWait(
        [{ kind: 'tool', name: 'unknown_tool', result: { code: 'login_required' } }],
        [],
      ),
    ).toEqual({ active: true })
  })

  it('findLoginRequiredConnector prefers connector_id on the tool result', () => {
    expect(
      findLoginRequiredConnector(
        [
          {
            kind: 'tool',
            name: 'unknown_tool',
            result: { code: 'login_required', connector_id: 'mall' },
          },
        ],
        [],
      ),
    ).toBe('mall')
  })

  it('findPendingLoginWait clears after login hitl.resumed even if tool still login_required', () => {
    const catalog = [{ name: 'get_pets', connector_id: 'mall' }]
    expect(
      findPendingLoginWait(
        [{ kind: 'tool', name: 'get_pets', result: { code: 'login_required' } }],
        catalog,
        [
          { type: 'hitl.waiting', data: { kind: 'login', connector_id: 'mall' } },
          { type: 'hitl.resumed', data: { decision: 'skip_login', kind: 'login' } },
        ],
      ),
    ).toEqual({ active: false })
  })

  it('findPendingLoginWait clears after skip_step', () => {
    const catalog = [{ name: 'get_pets', connector_id: 'mall' }]
    expect(
      findPendingLoginWait(
        [{ kind: 'tool', name: 'get_pets', result: { code: 'login_required' } }],
        catalog,
        [
          { type: 'hitl.waiting', data: { kind: 'login', connector_id: 'mall' } },
          { type: 'hitl.resumed', data: { decision: 'skip_step', kind: 'login', tool_name: 'get_pets' } },
        ],
      ),
    ).toEqual({ active: false })
  })

  it('resolveChatLoginBanner stays off when there is no live run (history login_required)', () => {
    const catalog = [{ name: 'get_pets', connector_id: 'mall' }]
    const blocks = [{ kind: 'tool', name: 'get_pets', result: { code: 'login_required' } }]
    expect(resolveChatLoginBanner(null, blocks, catalog)).toEqual({ active: false })
    expect(resolveChatLoginBanner('', blocks, catalog)).toEqual({ active: false })
    expect(resolveChatLoginBanner('run_1', blocks, catalog)).toEqual({
      active: true,
      connectorId: 'mall',
      source: 'hitl',
    })
  })

  it('resolveChatLoginBanner shows skill soft banner from pinned login-* without HITL', () => {
    expect(resolveChatLoginBanner(null, [], [], undefined, ['login-anxu'])).toEqual({
      active: true,
      connectorId: 'anxu',
      source: 'skill',
    })
    expect(
      resolveChatLoginBanner('run_live', [], [], undefined, ['login-anxu', 'other']),
    ).toEqual({
      active: true,
      connectorId: 'anxu',
      source: 'skill',
    })
  })

  it('resolveChatLoginBanner prefers HITL over skill soft banner', () => {
    const catalog = [{ name: 'get_pets', connector_id: 'mall' }]
    expect(
      resolveChatLoginBanner(
        'run_1',
        [{ kind: 'tool', name: 'get_pets', result: { code: 'login_required' } }],
        catalog,
        [{ type: 'hitl.waiting', data: { kind: 'login', connector_id: 'mall' } }],
        ['login-anxu'],
      ),
    ).toEqual({
      active: true,
      connectorId: 'mall',
      source: 'hitl',
    })
  })
})

describe('login skill pin helpers', () => {
  it('connectorIdFromLoginSkillID / findLoginSkillConnector', () => {
    expect(connectorIdFromLoginSkillID('login-anxu')).toBe('anxu')
    expect(connectorIdFromLoginSkillID('login-')).toBeUndefined()
    expect(connectorIdFromLoginSkillID('other')).toBeUndefined()
    expect(findLoginSkillConnector(['foo', 'login-crm'])).toBe('crm')
    expect(findLoginSkillConnector(['foo'])).toBeUndefined()
  })

  it('pinnedSkillsForLoginBanner prefers live run then latest login pin', () => {
    const messages = [
      { role: 'user', run_id: 'old', pinned_skills: ['login-old'] },
      { role: 'assistant', run_id: 'old' },
      { role: 'user', run_id: 'live', pinned_skills: ['login-anxu'] },
      { role: 'assistant', run_id: 'live' },
    ]
    expect(pinnedSkillsForLoginBanner(messages, 'live')).toEqual(['login-anxu'])
    expect(pinnedSkillsForLoginBanner(messages, null)).toEqual(['login-anxu'])
    expect(
      pinnedSkillsForLoginBanner(
        [...messages, { role: 'user', run_id: 'next', pinned_skills: ['dig'] }],
        null,
      ),
    ).toBeUndefined()
  })
})

describe('resolveConnectorId', () => {
  it('trims and rejects blank ids', () => {
    expect(resolveConnectorId('crm')).toBe('crm')
    expect(resolveConnectorId('  crm  ')).toBe('crm')
    expect(resolveConnectorId('')).toBeUndefined()
    expect(resolveConnectorId('   ')).toBeUndefined()
    expect(resolveConnectorId(undefined)).toBeUndefined()
    expect(resolveConnectorId(null)).toBeUndefined()
  })
})

describe('normalizeConnectorID / loginSkillID', () => {
  it('matches backend [a-zA-Z0-9_-] normalization', () => {
    expect(normalizeConnectorID('crm')).toBe('crm')
    expect(normalizeConnectorID('a/b')).toBe('ab')
    expect(normalizeConnectorID('my.conn_1-x')).toBe('myconn_1-x')
    expect(normalizeConnectorID('///')).toBe('')
    expect(loginSkillID('crm')).toBe('login-crm')
    expect(loginSkillID('a/b')).toBe('login-ab')
    expect(loginSkillID('///')).toBeUndefined()
    expect(loginSkillID('  a/b  ')).toBe('login-ab')
  })
})
