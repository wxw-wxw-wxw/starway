import { inject } from 'vue'
import type { InjectionKey } from 'vue'

import { workbench } from './index'
import type { Workbench } from './store'

/** 组件取工作台状态的唯一入口；测试可以 provide 自己的一份。 */
export const workbenchKey: InjectionKey<Workbench> = Symbol('starway-workbench')

export function useWorkbench(): Workbench {
  return inject(workbenchKey, workbench)
}
