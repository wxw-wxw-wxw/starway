import { session } from '@/auth/session'
import { pinStore } from '@/pin/index'

import { createSideStore } from './store'

/**
 * 应用级单例：旁路状态只有一份事实。
 * 旁路流里的 `pin_drift` 只转成 Pin 区的**非阻塞提醒**，不改 Pin 本身。
 */
export const sideStore = createSideStore(session, {
  onPinDrift: (message) => pinStore.noteDrift(message),
})
