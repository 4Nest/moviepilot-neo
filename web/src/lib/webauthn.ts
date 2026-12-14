import { ApiError } from '@/lib/api/client'

export type WebAuthnMode = 'authenticate' | 'register'

export interface WebAuthnSupportResult {
  supported: boolean
  reason?: 'ip-hostname' | 'insecure-context' | 'unsupported-browser'
  message?: string
}

/**
 * 判断主机名是否为裸 IPv4 或 IPv6 地址（WebAuthn 规范要求使用有效域名或 localhost）。
 */
export function isIpHostname(hostname: string): boolean {
  if (!hostname) return false
  const cleaned = hostname.trim().replace(/^\[|\]$/g, '')
  if (!cleaned) return false
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(cleaned)) return true
  return cleaned.includes(':')
}

/**
 * 将标准 Base64URL 字符串解码为 ArrayBuffer 支持的 Uint8Array（供 WebAuthn BufferSource 使用）。
 */
export function base64UrlToUint8Array(base64url: string): Uint8Array<ArrayBuffer> {
  const normalized = base64url.trim().replace(/-/g, '+').replace(/_/g, '/')
  const padded = normalized + '='.repeat((4 - (normalized.length % 4)) % 4)
  const raw = window.atob(padded)
  const buffer = new ArrayBuffer(raw.length)
  const out = new Uint8Array(buffer)
  for (let i = 0; i < raw.length; i++) {
    out[i] = raw.charCodeAt(i)
  }
  return out
}

/**
 * 将 ArrayBuffer 或 Uint8Array 编码为无填充 Base64URL 字符串。
 */
export function bufferToBase64Url(buf: ArrayBuffer | Uint8Array): string {
  const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf)
  let binary = ''
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i])
  }
  return window.btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')
}

/**
 * 检测当前浏览器及访问地址是否满足 WebAuthn / Passkey 运行条件。
 */
export function checkWebAuthnSupport(mode: WebAuthnMode = 'authenticate'): WebAuthnSupportResult {
  if (typeof window === 'undefined') {
    return {
      supported: false,
      reason: 'unsupported-browser',
      message: '当前环境不支持通行密钥',
    }
  }
  const hostname = window.location?.hostname || ''
  if (isIpHostname(hostname)) {
    return {
      supported: false,
      reason: 'ip-hostname',
      message:
        mode === 'register'
          ? '当前通过裸 IP 地址访问，WebAuthn 规范要求使用域名或 localhost 才能注册通行密钥'
          : '通行密钥需通过 HTTPS 域名访问，当前为裸 IP 地址',
    }
  }
  if (!window.isSecureContext) {
    return {
      supported: false,
      reason: 'insecure-context',
      message:
        mode === 'register'
          ? '当前页面非安全上下文（需 HTTPS 或 localhost），浏览器禁止调用 WebAuthn 接口'
          : '通行密钥需通过 HTTPS 域名访问',
    }
  }
  const hasApi =
    typeof window.PublicKeyCredential !== 'undefined' &&
    Boolean(mode === 'register' ? navigator.credentials?.create : navigator.credentials?.get)
  if (!hasApi) {
    return {
      supported: false,
      reason: 'unsupported-browser',
      message: '当前浏览器不支持通行密钥（WebAuthn）',
    }
  }
  return { supported: true }
}

interface RawCredentialDescriptor {
  id: string
  type?: string
  transports?: AuthenticatorTransport[]
}

/**
 * 将后端返回的 authenticate/start options（Base64URL 字符串）转换为浏览器 navigator.credentials.get 所需的二进制选项。
 */
export function prepareAuthenticationOptions(rawOptions: unknown): PublicKeyCredentialRequestOptions {
  const parsed = typeof rawOptions === 'string' ? JSON.parse(rawOptions) : rawOptions
  if (!parsed || typeof parsed !== 'object' || !('challenge' in parsed) || !parsed.challenge) {
    throw new Error('服务端返回的通行密钥认证参数无效')
  }
  const opts = parsed as Record<string, unknown>
  const allowCredentials = Array.isArray(opts.allowCredentials)
    ? (opts.allowCredentials as RawCredentialDescriptor[]).map(cred => ({
        ...cred,
        type: 'public-key' as const,
        id: base64UrlToUint8Array(String(cred.id)),
      }))
    : undefined

  return {
    ...(opts as unknown as PublicKeyCredentialRequestOptions),
    challenge: base64UrlToUint8Array(String(opts.challenge)),
    ...(allowCredentials ? { allowCredentials } : {}),
  }
}

/**
 * 将浏览器返回的 PublicKeyCredential (AuthenticatorAssertionResponse) 序列化为标准 Base64URL JSON，供后端验签。
 */
export function serializeAuthenticationCredential(credential: PublicKeyCredential) {
  const response = credential.response as AuthenticatorAssertionResponse
  return {
    id: credential.id,
    rawId: bufferToBase64Url(credential.rawId),
    type: credential.type,
    response: {
      clientDataJSON: bufferToBase64Url(response.clientDataJSON),
      authenticatorData: bufferToBase64Url(response.authenticatorData),
      signature: bufferToBase64Url(response.signature),
      ...(response.userHandle ? { userHandle: bufferToBase64Url(response.userHandle) } : {}),
    },
  }
}

/**
 * 将后端返回的 register/start options（Base64URL 字符串）转换为浏览器 navigator.credentials.create 所需的二进制选项。
 */
export function prepareRegistrationOptions(rawOptions: unknown): PublicKeyCredentialCreationOptions {
  const parsed = typeof rawOptions === 'string' ? JSON.parse(rawOptions) : rawOptions
  if (
    !parsed ||
    typeof parsed !== 'object' ||
    !('challenge' in parsed) ||
    !parsed.challenge ||
    !('user' in parsed) ||
    !parsed.user ||
    typeof parsed.user !== 'object' ||
    !('id' in parsed.user) ||
    !(parsed.user as { id?: unknown }).id
  ) {
    throw new Error('服务端返回的通行密钥注册参数无效')
  }
  const opts = parsed as Record<string, unknown>
  const userObj = opts.user as Record<string, unknown>
  const excludeCredentials = Array.isArray(opts.excludeCredentials)
    ? (opts.excludeCredentials as RawCredentialDescriptor[]).map(cred => ({
        ...cred,
        type: 'public-key' as const,
        id: base64UrlToUint8Array(String(cred.id)),
      }))
    : undefined

  return {
    ...(opts as unknown as PublicKeyCredentialCreationOptions),
    challenge: base64UrlToUint8Array(String(opts.challenge)),
    user: {
      ...(userObj as unknown as PublicKeyCredentialUserEntity),
      id: base64UrlToUint8Array(String(userObj.id)),
    },
    ...(excludeCredentials ? { excludeCredentials } : {}),
  }
}

/**
 * 将浏览器返回的 PublicKeyCredential (AuthenticatorAttestationResponse) 序列化为标准 Base64URL JSON。
 */
export function serializeRegistrationCredential(credential: PublicKeyCredential) {
  const attResp = credential.response as AuthenticatorAttestationResponse
  // 优先提取 SPKI 公钥（与 Go 后端 x509.ParsePKIXPublicKey 验签完全契合）
  const spkiBuf = typeof attResp.getPublicKey === 'function' ? attResp.getPublicKey() : null
  return {
    id: credential.id,
    rawId: bufferToBase64Url(credential.rawId),
    type: credential.type,
    response: {
      clientDataJSON: bufferToBase64Url(attResp.clientDataJSON),
      attestationObject: bufferToBase64Url(attResp.attestationObject),
      ...(spkiBuf ? { publicKey: bufferToBase64Url(spkiBuf) } : {}),
      transports: typeof attResp.getTransports === 'function' ? attResp.getTransports() : [],
    },
  }
}

/**
 * 将 WebAuthn DOMException 与网络异常统一映射为清晰中文分型提示，严禁向用户裸露英文异常文案。
 */
export function formatWebAuthnError(err: unknown, mode: WebAuthnMode = 'authenticate'): string {
  if (err instanceof ApiError && err.message && /[\u4e00-\u9fa5]/.test(err.message)) {
    return err.message
  }
  const e = err as { name?: string; message?: string } | null | undefined
  switch (e?.name) {
    case 'NotAllowedError':
    case 'AbortError':
      return mode === 'register'
        ? '通行密钥注册已取消或操作超时，请重试'
        : '已取消通行密钥验证或操作超时，请重试'
    case 'InvalidStateError':
      return mode === 'register'
        ? '当前设备已注册过该账号的通行密钥'
        : '当前通行密钥状态异常，请尝试使用账号密码登录'
    case 'SecurityError':
      return '当前访问域名与安全校验（RP ID）不匹配，请确认通过绑定时的 HTTPS 域名访问'
    case 'NotSupportedError':
      return '当前设备或浏览器不支持所需的 ES256 通行密钥算法'
    case 'ConstraintError':
      return '当前设备未满足通行密钥的用户身份验证要求'
    case 'UnknownError':
      return '验证器响应异常，请检查设备解锁状态后重试'
    default:
      break
  }
  if (typeof e?.message === 'string' && /[\u4e00-\u9fa5]/.test(e.message)) {
    return e.message
  }
  return mode === 'register' ? '通行密钥注册失败，请稍后重试' : '通行密钥验证失败，请改用账号密码登录'
}
