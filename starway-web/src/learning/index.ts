import { session } from '@/auth/session'

import { createEventsStore } from './eventsStore'
import { createProfileStore } from './profileStore'

/**
 * 应用级单例：画像与记录各自只有一份事实（与 Pin / 旁路同样的注入方式）。
 *
 * 两者都在构造时监听认证代次：登录/退出/失效后自动清空私有状态并换新作用域，
 * 不需要用户整页刷新。
 */
export const profileStore = createProfileStore(session)
export const eventsStore = createEventsStore(session)
