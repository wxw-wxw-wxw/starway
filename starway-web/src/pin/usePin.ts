import { inject } from 'vue'
import type { InjectionKey } from 'vue'

import { pinStore } from './index'
import type { PinStore } from './store'

/** 组件取 Pin 状态的唯一入口；测试可以 provide 自己的一份。 */
export const pinKey: InjectionKey<PinStore> = Symbol('starway-pin')

export function usePin(): PinStore {
  return inject(pinKey, pinStore)
}
