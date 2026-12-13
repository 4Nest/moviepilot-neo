import { create } from 'zustand'
import { createJSONStorage, persist, type StateStorage } from 'zustand/middleware'

const safeLocalStorage: StateStorage = {
  getItem: name => {
    try {
      if (typeof window !== 'undefined' && typeof window.localStorage?.getItem === 'function') {
        return window.localStorage.getItem(name)
      }
    } catch {
      // ignore
    }
    return null
  },
  setItem: (name, value) => {
    try {
      if (typeof window !== 'undefined' && typeof window.localStorage?.setItem === 'function') {
        window.localStorage.setItem(name, value)
      }
    } catch {
      // ignore
    }
  },
  removeItem: name => {
    try {
      if (typeof window !== 'undefined' && typeof window.localStorage?.removeItem === 'function') {
        window.localStorage.removeItem(name)
      }
    } catch {
      // ignore
    }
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
  hydrated: boolean
  setToken: (token: string | null) => void
  setUser: (user: CurrentUser | null) => void
  setSession: (token: string, user?: CurrentUser | null) => void
  resetSession: () => void
  setHydrated: (v: boolean) => void
}

export const useAuthStore = create<AuthState>()(
  persist(
    set => ({
      token: null,
      user: null,
      hydrated: false,
      setToken: token => set({ token }),
      setUser: user => set({ user }),
      setSession: (token, user = null) => set({ token, user }),
      resetSession: () => set({ token: null, user: null }),
      setHydrated: hydrated => set({ hydrated }),
    }),
    {
      name: 'mp-neo-auth',
      storage: createJSONStorage(() => safeLocalStorage),
      partialize: state => ({ token: state.token, user: state.user }),
      onRehydrateStorage: () => state => {
        state?.setHydrated(true)
      },
    },
  ),
)
