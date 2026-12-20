import { createApp } from 'vue'
import ElementPlus from 'element-plus'
import zhCn from 'element-plus/es/locale/lang/zh-cn'

import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import '@/styles/main.css'

import App from '@/App.vue'
import { session } from '@/auth/session'
import { sessionKey } from '@/auth/useSession'
import { createAppRouter } from '@/router'
import { eventsStore, profileStore } from '@/learning/index'
import { eventsKey, profileKey } from '@/learning/useLearning'
import { pinStore } from '@/pin/index'
import { pinKey } from '@/pin/usePin'
import { sideStore } from '@/side/index'
import { sideKey } from '@/side/useSide'
import { workbench } from '@/workbench/index'
import { workbenchKey } from '@/workbench/useWorkbench'

const app = createApp(App)

app.use(ElementPlus, { locale: zhCn })
app.use(createAppRouter(session))

// 会话状态源只有一个：应用级实例，既交给路由守卫，也 provide 给所有组件。
app.provide(sessionKey, session)
// AI 工作台状态同理：会话列表、当前会话与运行状态只有一份事实。
app.provide(workbenchKey, workbench)
// 批次 D：会话固定上下文与旁路追问各一份应用级状态。
app.provide(pinKey, pinStore)
app.provide(sideKey, sideStore)
// 批次 E：学习偏好与学习记录各一份应用级状态（都按认证代次自愈）。
app.provide(profileKey, profileStore)
app.provide(eventsKey, eventsStore)

app.mount('#app')

// 立刻开始一次启动恢复。路由守卫 await 的是同一个 promise，因此只会真正执行一次。
void session.bootstrap()
