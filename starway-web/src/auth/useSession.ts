import { inject } from 'vue'
import type { InjectionKey } from 'vue'

import { session as appSession } from './session'
import type { SessionStore } from './sessionStore'

/** 组件取会话的唯一入口。应用只 provide 一个实例；不 provide 时回落到应用级单例。 */
export const sessionKey: InjectionKey<SessionStore> = Symbol('starway-session')

export function useSession(): SessionStore {
  return inject(sessionKey, appSession)
}
