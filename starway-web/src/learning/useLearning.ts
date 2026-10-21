import { inject } from 'vue'
import type { InjectionKey } from 'vue'

import { eventsStore, profileStore } from './index'
import type { EventsStore } from './eventsStore'
import type { ProfileStore } from './profileStore'

/** 组件取画像状态的唯一入口；测试可以 provide 自己的一份。 */
export const profileKey: InjectionKey<ProfileStore> = Symbol('starway-learning-profile')

/** 组件取学习记录状态的唯一入口。 */
export const eventsKey: InjectionKey<EventsStore> = Symbol('starway-learning-events')

export function useLearningProfile(): ProfileStore {
  return inject(profileKey, profileStore)
}

export function useLearningEvents(): EventsStore {
  return inject(eventsKey, eventsStore)
}

/** 页面按真实准入矩阵决定显示哪些按钮；真正授权仍由后端裁决。 */
export { canDecide, canDelete, canDispute, canResolve, canRestore } from './eventsStore'
