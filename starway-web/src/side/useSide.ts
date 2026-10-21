import { inject } from 'vue'
import type { InjectionKey } from 'vue'

import { sideStore } from './index'
import type { SideStore } from './store'

/** 组件取旁路状态的唯一入口；测试可以 provide 自己的一份。 */
export const sideKey: InjectionKey<SideStore> = Symbol('starway-side')

export function useSide(): SideStore {
  return inject(sideKey, sideStore)
}
