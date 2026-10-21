<script setup lang="ts">
import { computed, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { useSession } from '@/auth/useSession'
import StateBlock from '@/components/StateBlock.vue'
import { sanitizeRedirectQuery } from '@/router/safeRedirect'

const session = useSession()
const route = useRoute()
const router = useRouter()

/**
 * 启动时先等会话恢复有结论，再渲染路由 —— 这样受保护页面不会先闪一下。
 * 具体等待由路由守卫和这里的 computed 共同保证：两者读的是同一份相位。
 */
const initializing = computed(() => session.state.phase === 'initializing')

/**
 * 会话在受保护页面上结束时（例如刷新凭据被明确判失效），**不等下一次导航**：
 * 立刻回到登录页。受保护内容本身由 AppShell 按同一份状态停摆。
 */
watch(
  () => session.isAuthenticated.value,
  (authenticated) => {
    if (authenticated || route.meta.public === true) {
      return
    }
    void router.replace({
      name: 'login',
      query: { redirect: sanitizeRedirectQuery(route.fullPath) },
    })
  },
)
</script>

<template>
  <div v-if="initializing" class="app-boot">
    <StateBlock
      variant="loading"
      title="正在确认登录状态"
      description="正在尝试用浏览器持有的会话恢复登录，请稍候。"
    />
  </div>
  <RouterView v-else />
</template>
