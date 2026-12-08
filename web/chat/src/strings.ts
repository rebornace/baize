import { ApiError } from './api'
import { getPack, setPack, subscribePack } from './locale/pack'
import { zhPack } from './locales/zh'

// Default to Chinese so unit tests without LocaleProvider stay green.
setPack(zhPack)

export type TierId = 'light' | 'standard' | 'power'

function liveGroup<K extends keyof typeof zhPack>(key: K): (typeof zhPack)[K] {
  return new Proxy({} as object, {
    get(_target, prop) {
      if (typeof prop === 'symbol') return undefined
      const section = getPack()[key] as Record<string, unknown>
      const val = section[prop]
      return typeof val === 'function' ? (val as (...a: unknown[]) => unknown).bind(section) : val
    },
  }) as (typeof zhPack)[K]
}

export let AUTO_LABEL = zhPack.AUTO_LABEL
export let VISION_LABEL = zhPack.VISION_LABEL
export let PDF_LABEL = zhPack.PDF_LABEL
export let WORKFLOW_PREPARING = zhPack.WORKFLOW_PREPARING

subscribePack((p) => {
  AUTO_LABEL = p.AUTO_LABEL
  VISION_LABEL = p.VISION_LABEL
  PDF_LABEL = p.PDF_LABEL
  WORKFLOW_PREPARING = p.WORKFLOW_PREPARING
})

export const TIER_LABELS = liveGroup('TIER_LABELS')
export const ACTIONS = liveGroup('ACTIONS')
export const HITL = liveGroup('HITL')
export const WELCOME = liveGroup('WELCOME')
export const CHAT = liveGroup('CHAT')
export const SEARCH = liveGroup('SEARCH')
export const FEATURE_SEARCH = liveGroup('FEATURE_SEARCH')
export const GOAL = liveGroup('GOAL')
export const MEMORY = liveGroup('MEMORY')
export const SCHEDULE = liveGroup('SCHEDULE')
export const ACCOUNTS = liveGroup('ACCOUNTS')
export const STORAGE = liveGroup('STORAGE')
export const METRICS = liveGroup('METRICS')
export const EVAL = liveGroup('EVAL')
export const WEBHOOKS = liveGroup('WEBHOOKS')
export const RUNTIME = liveGroup('RUNTIME')
export const MODELS = liveGroup('MODELS')
export const SKILLS = liveGroup('SKILLS')
export const LOGIN_AT = liveGroup('LOGIN_AT')
export const TOOLS = liveGroup('TOOLS')
export const CONNECTORS = liveGroup('CONNECTORS')
export const MCP_EXPORTS = liveGroup('MCP_EXPORTS')
export const EXTERNAL_LOGIN = liveGroup('EXTERNAL_LOGIN')
export const WEIXIN = liveGroup('WEIXIN')
export const INBOX = liveGroup('INBOX')
export const LOCALE = liveGroup('LOCALE')
export const THEME = liveGroup('THEME')
export const WORKFLOW = liveGroup('WORKFLOW')
export const SUBAGENT = liveGroup('SUBAGENT')
export const SETTINGS_NAV = liveGroup('SETTINGS_NAV')
export const MODEL_SELECT = liveGroup('MODEL_SELECT')
export const COMMON = liveGroup('COMMON')
export const UNLOCK = liveGroup('UNLOCK')
export const COMING_SOON = liveGroup('COMING_SOON')
export const ROUTE_ERROR = liveGroup('ROUTE_ERROR')

/** 内部档位 id -> 对外叫法；未知值按「标准」。 */
export function tierLabel(tier?: string): string {
  const labels = getPack().TIER_LABELS
  if (tier === 'light' || tier === 'standard' || tier === 'power') {
    return labels[tier]
  }
  return labels.standard
}

export interface FriendlyError {
  title: string
  /** 技术细节，默认收起，供「详情」展开。 */
  detail?: string
}

/** 弹窗/行内错误：人话标题 + 可选服务端原因（换行展示）。 */
export function formatFriendlyError(f: FriendlyError): string {
  const detail = f.detail?.trim()
  if (detail && detail !== f.title.trim()) {
    return `${f.title}\n${detail}`
  }
  return f.title
}

function isNetworkish(e: unknown): boolean {
  const msg = e instanceof Error ? e.message : String(e ?? '')
  return /failed to fetch|networkerror|load failed|network request/i.test(msg)
}

/** 把任意抛出值翻译为人话标题；未知错误附带可展开的技术 detail。 */
export function friendlyError(e: unknown): FriendlyError {
  const p = getPack()
  if (e instanceof ApiError) {
    const codeTitle = (p.CODE_TITLE as Record<string, string>)[e.code]
    if (codeTitle) return { title: codeTitle }
    if (e.status === 401) {
      return { title: p.ERRORS.unauthorized }
    }
    if (e.status === 403) {
      return { title: p.ERRORS.forbidden }
    }
    if (e.status >= 500) {
      return { title: p.CODE_TITLE.internal_error, detail: `${e.code}: ${e.message}` }
    }
    return { title: p.ERRORS.generic, detail: `${e.code}: ${e.message}` }
  }
  if (isNetworkish(e)) {
    return { title: p.ERRORS.network }
  }
  const detail = e instanceof Error ? e.message : String(e ?? '')
  return { title: p.ERRORS.unknown, detail: detail || undefined }
}

/** Chat「浏览器登录」失败：优先映射托管登录相关错误码。 */
export function loginBrowserError(e: unknown): FriendlyError {
  const L = getPack().LOGIN_AT
  if (e instanceof ApiError) {
    switch (e.code) {
      case 'public_base_required':
        return { title: L.browserLoginNeedPublicBase }
      case 'hosted_login_disabled':
        return { title: L.browserLoginNeedHosted }
      case 'hosted_login_incomplete':
        return { title: L.browserLoginIncomplete }
      case 'invalid_hosted_login':
        if (/password field/i.test(e.message)) {
          return { title: L.browserLoginNeedPasswordField }
        }
        return { title: L.browserLoginFailed, detail: e.message }
      default:
        break
    }
    if (/password_form needs a password field/i.test(e.message)) {
      return { title: L.browserLoginNeedPasswordField }
    }
  }
  const f = friendlyError(e)
  if (f.title === getPack().ERRORS.generic || f.title === getPack().ERRORS.unknown) {
    return { title: L.browserLoginFailed, detail: f.detail }
  }
  return f
}

/** 身份来源 -> 界面文案；未知来源显示原值，不吞信息。 */
export function identitySourceLabel(source: string): string {
  const map = getPack().IDENTITY_SOURCES as Record<string, string>
  return map[source] ?? source
}

/** 存储驱动 -> 界面选项；未知驱动显示原值。提交值仍用英文 driver。 */
export function driverLabel(driver: string): string {
  return (getPack().DRIVER_LABELS as Record<string, string>)[driver] ?? driver
}

/** 把模型设置页相关异常翻译为人话标题；未知错误附技术详情。 */
export function modelErrorText(e: unknown): FriendlyError {
  const M = getPack().MODELS
  if (e instanceof ApiError) {
    if (e.code === 'not_found') return { title: M.errNotFound }
    if (e.code === 'invalid_request') return { title: M.errInvalidRequest }
    if (e.code === 'internal_error' || e.status >= 500) {
      return { title: M.errInternal, detail: `${e.code}: ${e.message}` }
    }
    return { title: M.errGeneric, detail: `${e.code}: ${e.message}` }
  }
  return friendlyError(e)
}

/** 把技能设置页相关异常翻译为人话标题；未知错误附技术详情。 */
export function skillErrorText(e: unknown): FriendlyError {
  const S = getPack().SKILLS
  if (e instanceof ApiError) {
    if (e.code === 'not_found') return { title: S.errNotFound }
    if (e.code === 'invalid_request') return { title: S.errInvalidRequest }
    if (e.code === 'internal_error' || e.status >= 500) {
      return { title: S.errInternal, detail: `${e.code}: ${e.message}` }
    }
    return { title: S.errGeneric, detail: `${e.code}: ${e.message}` }
  }
  return friendlyError(e)
}

/** 把助手功能页相关异常翻译为人话标题；未知错误附技术详情。 */
export function toolErrorText(e: unknown): FriendlyError {
  const T = getPack().TOOLS
  if (e instanceof ApiError) {
    if (e.code === 'not_found') return { title: T.errNotFound }
    if (e.code === 'invalid_request') return { title: T.errInvalidRequest }
    if (e.code === 'internal_error' || e.status >= 500) {
      return { title: T.errInternal, detail: `${e.code}: ${e.message}` }
    }
    return { title: T.errGeneric, detail: `${e.code}: ${e.message}` }
  }
  return friendlyError(e)
}

/** 外部来信通道列表上的密钥尾号展示。 */
export function inboxSecretHint(tail: string): string {
  return getPack().inboxSecretHint(tail)
}

/** 把连接器相关异常翻译为 {title, detail?}；未知错误给出通用标题与可展开技术详情。 */
export function connectorErrorText(e: unknown): FriendlyError {
  const p = getPack()
  if (e instanceof ApiError) {
    const byCode = p.CONNECTOR_CODE_TITLES[e.code as keyof typeof p.CONNECTOR_CODE_TITLES]
    if (byCode) {
      // 人话标题保留；服务端 message 作为可操作细节（如 OpenAPI 路径/字段校验）。
      const detail = e.message?.trim()
      return detail ? { title: byCode, detail } : { title: byCode }
    }
    if (e.code === 'invalid_mcp') {
      if (/command is required|unsupported mcp transport/.test(e.message)) {
        return { title: p.CONNECTOR_EXTRA.incompleteConfig }
      }
      if (/url is required/.test(e.message)) return { title: p.CONNECTOR_EXTRA.needRemoteUrl }
      if (/401|403|unauthor|forbidden/i.test(e.message)) {
        return {
          title: p.CONNECTOR_EXTRA.needAuth,
          detail: `${e.code}: ${e.message}`,
        }
      }
      return { title: p.CONNECTORS.errMcpConnect, detail: `${e.code}: ${e.message}` }
    }
    if (/base_url is required/.test(e.message)) return { title: p.CONNECTOR_EXTRA.needBaseUrl }
    if (/spec is required/.test(e.message)) return { title: p.CONNECTOR_EXTRA.needSpec }
    return { title: p.CONNECTORS.errorGeneric, detail: `${e.code}: ${e.message}` }
  }
  return friendlyError(e)
}

/** 把「对外提供能力」页身份/密钥接口异常翻译为人话标题；未知错误附技术详情。 */
export function mcpExportErrorText(e: unknown): FriendlyError {
  const M = getPack().MCP_EXPORTS
  if (e instanceof ApiError) {
    if (e.code === 'not_found') {
      if (/key/i.test(e.message)) return { title: M.errKeyNotFound }
      return { title: M.errIdentityNotFound }
    }
    if (e.code === 'internal_error') {
      return { title: M.errInternal, detail: `${e.code}: ${e.message}` }
    }
    if (e.code === 'invalid_request') {
      if (/name is required/.test(e.message)) return { title: M.errNameRequired }
      if (/identity/.test(e.message)) return { title: M.errIdentityRequired }
      return { title: M.errInvalidRequest, detail: `${e.code}: ${e.message}` }
    }
    return { title: M.errGeneric, detail: `${e.code}: ${e.message}` }
  }
  return friendlyError(e)
}

/** 连接卡上的一行权限摘要；两项皆空返回 null。 */
export function permissionSummary(loginNames: string[], approvalNames: string[]): string | null {
  const p = getPack()
  const parts: string[] = []
  if (loginNames.length > 0) parts.push(p.permissionSummaryLogin(loginNames.length))
  if (approvalNames.length > 0) parts.push(p.permissionSummaryApproval(approvalNames.length))
  return parts.length > 0 ? parts.join(' · ') : null
}
