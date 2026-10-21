import { flushPromises, mount } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import type { Router } from 'vue-router'

import App from '@/App.vue'
import { createSessionStore } from '@/auth/sessionStore'
import type { SessionStore } from '@/auth/sessionStore'
import { sessionKey } from '@/auth/useSession'
import { createAppRouter } from '@/router'

export interface Harness {
  store: SessionStore
  router: Router
  wrapper: VueWrapper
  /** 等待所有 microtask 与后续导航完成。 */
  settle: () => Promise<void>
}

export interface MountAppOptions {
  /**
   * 默认等首次导航（含守卫与重定向）结束。
   * 想观察「恢复还在进行中」的画面时必须传 false，否则会一直等到恢复有结论。
   */
  waitForReady?: boolean
}

/**
 * 挂载整个应用（真实路由 + 真实守卫 + 真实会话状态源），
 * 只把 fetch 换成替身。这样断言的是真实交互，不是被拆散的单元。
 */
export async function mountApp(initialPath = '/', options: MountAppOptions = {}): Promise<Harness> {
  const { waitForReady = true } = options
  window.history.replaceState({}, '', initialPath)

  const store = createSessionStore()
  const router = createAppRouter(store)

  const wrapper = mount(App, {
    attachTo: document.body,
    global: {
      plugins: [router, ElementPlus],
      provide: { [sessionKey]: store },
    },
  })

  const settle = async (): Promise<void> => {
    await flushPromises()
    await flushPromises()
  }

  if (waitForReady) {
    await router.isReady()
    await settle()
  }

  return { store, router, wrapper, settle }
}

/** 找到原生 input（Element Plus 会把 id 透传到内层 input）。 */
export function inputById(wrapper: VueWrapper, id: string): ReturnType<VueWrapper['find']> {
  return wrapper.find(`input#${id}`)
}
