import { createSessionStore } from './sessionStore'

/**
 * 应用唯一的会话状态源。
 *
 * 认证只在 src/auth 与 src/api 里发生，页面组件不各写一套：
 * 视图只读这里的 state、调用这里的动作。
 */
export const session = createSessionStore()
