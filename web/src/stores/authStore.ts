import { create } from 'zustand'
import { createJSONStorage, persist, type StateStorage } from 'zustand/middleware'

export const AUTH_PERSIST_KEY = 'mp-neo-auth'
export const LOGIN_REMEMBER_KEY = 'mp-neo-login-remember'

function safeGet(storage: Storage | undefined, key: string): string | null {
  try {
    if (storage && typeof storage.getItem === 'function') {
      return storage.getItem(key)
    }
  } catch {
    // 忽略浏览器隐私模式或存储受限场景
  }
  return null
}

function safeSet(storage: Storage | undefined, key: string, value: string): void {
  try {
    if (storage && typeof storage.setItem === 'function') {
      storage.setItem(key, value)
    }
  } catch {
    // ignore
  }
}

function safeRemove(storage: Storage | undefined, key: string): void {
  try {
    if (storage && typeof storage.removeItem === 'function') {
      storage.removeItem(key)
    }
  } catch {
    // ignore
  }
}

function getLocal(): Storage | undefined {
  return typeof window !== 'undefined' ? window.localStorage : undefined
}

function getSession(): Storage | undefined {
  return typeof window !== 'undefined' ? window.sessionStorage : undefined
}

function readInitialRememberPreference(): boolean {
  const local = getLocal()
  const session = getSession()
  // 若 sessionStorage 已有当前会话记录，优先认定为非持久会话
  if (safeGet(session, AUTH_PERSIST_KEY)) {
    return false
  }
  if (safeGet(local, AUTH_PERSIST_KEY)) {
    return true
  }
  const raw = safeGet(local, LOGIN_REMEMBER_KEY)
  return raw !== '0' && raw !== 'false'
}

let activeRemember = readInitialRememberPreference()

/**
 * 动态存储适配层：
 * - remember = true：持久化写入 localStorage 并清除 sessionStorage；
 * - remember = false：仅写入 sessionStorage 并清除 localStorage，防止后续 setUser/setToken 静默回写 localStorage。
 */
const dynamicAuthStorage: StateStorage = {
  getItem: name => {
    const sessionRaw = safeGet(getSession(), name)
    if (sessionRaw) {
      activeRemember = false
      return sessionRaw
    }
    const localRaw = safeGet(getLocal(), name)
    if (localRaw) {
      activeRemember = true
      return localRaw
    }
    return null
  },
  setItem: (name, value) => {
    let shouldRemember = activeRemember
    let hasSession = true
    try {
      const parsed = JSON.parse(value) as { state?: { remember?: boolean; token?: string | null; user?: unknown } }
      if (typeof parsed?.state?.remember === 'boolean') {
        shouldRemember = parsed.state.remember
        activeRemember = shouldRemember
      }
      if (!parsed?.state?.token && !parsed?.state?.user) {
        hasSession = false
      }
    } catch {
      // ignore
    }

    if (!hasSession) {
      safeRemove(getLocal(), name)
      safeRemove(getSession(), name)
      return
    }

    if (shouldRemember) {
      safeSet(getLocal(), name, value)
      safeRemove(getSession(), name)
    } else {
      safeSet(getSession(), name, value)
      safeRemove(getLocal(), name)
    }
  },
  removeItem: name => {
    safeRemove(getLocal(), name)
    safeRemove(getSession(), name)
  },
}

export interface CurrentUser {
  id: number
  name: string
  email?: string
  avatar?: string
  is_superuser: boolean
  is_active?: boolean
  is_otp?: boolean
  nickname?: string
  level?: number
  permissions?: Record<string, unknown>
  settings?: Record<string, string | null>
}

interface AuthState {
  token: string | null
  user: CurrentUser | null
  remember: boolean
  hydrated: boolean
  setToken: (token: string | null) => void
  setUser: (user: CurrentUser | null) => void
  setRemember: (remember: boolean) => void
  setSession: (token: string, user?: CurrentUser | null, remember?: boolean) => void
  resetSession: () => void
  setHydrated: (v: boolean) => void
}

export const useAuthStore = create<AuthState>()(
  persist(
    (set, get) => ({
      token: null,
      user: null,
      remember: activeRemember,
      hydrated: false,
      setToken: token => set({ token }),
      setUser: user => set({ user }),
      setRemember: remember => {
        activeRemember = remember
        set({ remember })
      },
      setSession: (token, user = null, remember) => {
        const nextRemember = typeof remember === 'boolean' ? remember : get().remember
        activeRemember = nextRemember
        if (nextRemember) {
          safeRemove(getSession(), AUTH_PERSIST_KEY)
        } else {
          safeRemove(getLocal(), AUTH_PERSIST_KEY)
        }
        set({ token, user, remember: nextRemember })
      },
      resetSession: () => {
        safeRemove(getLocal(), AUTH_PERSIST_KEY)
        safeRemove(getSession(), AUTH_PERSIST_KEY)
        set({ token: null, user: null })
      },
      setHydrated: hydrated => set({ hydrated }),
    }),
    {
      name: AUTH_PERSIST_KEY,
      storage: createJSONStorage(() => dynamicAuthStorage),
      partialize: state => ({ token: state.token, user: state.user, remember: state.remember }),
      onRehydrateStorage: () => state => {
        if (state) {
          activeRemember = state.remember
          state.setHydrated(true)
        }
      },
    },
  ),
)
