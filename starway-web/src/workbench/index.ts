import { createAiApi } from '@/api/ai/aiApi'
import { session } from '@/auth/session'

import { createWorkbench } from './store'
import type { Workbench } from './store'

/**
 * 应用级单例。
 *
 * 之所以做成单例而不是每个组件各建一份：会话列表、当前会话、运行状态和草稿
 * 必须是**同一个事实来源**，否则同一个会话会在两个地方显示成两种状态。
 */
export const aiApi = createAiApi(session)

export const workbench: Workbench = createWorkbench(session, aiApi)
