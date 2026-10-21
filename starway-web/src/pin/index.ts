import { session } from '@/auth/session'

import { createPinStore } from './store'

/** 应用级单例：Pin 的页面状态只有一份事实（与 workbench 同样的注入方式）。 */
export const pinStore = createPinStore(session)
