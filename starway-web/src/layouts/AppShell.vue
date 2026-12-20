<script setup lang="ts">
import { computed, ref, watch, onUnmounted } from 'vue'
import { Fold, Expand } from '@element-plus/icons-vue'

import { useRoute } from 'vue-router'

import { useSession } from '@/auth/useSession'
import NoticeBar from '@/components/NoticeBar.vue'
import StateBlock from '@/components/StateBlock.vue'
import NewConversationDialog from '@/components/ai/NewConversationDialog.vue'

import AppHeader from './AppHeader.vue'
import AppSidebar from './AppSidebar.vue'

const session = useSession()
const route = useRoute()
const compact = window.matchMedia('(max-width: 800px)')
const sidebarCollapsed = ref(compact.matches)
function syncSidebar() {
  sidebarCollapsed.value = compact.matches
}
compact.addEventListener('change', syncSidebar)
onUnmounted(() => compact.removeEventListener('change', syncSidebar))
watch(
  () => route.path,
  () => {
    if (compact.matches) sidebarCollapsed.value = true
  },
)
const inAi = computed(() => route.path === '/app/ai')

const authenticated = computed(() => session.isAuthenticated.value)

/**
 * 会话在过程中结束时，保留会话状态并持续给出可恢复提示，直到用户重试成功；
 * 刷新只是暂时不可用时也一样给提示，但不冒充已失效。
 */
const notice = computed(() => {
  if (session.state.phase === 'unconfirmed' && session.state.unconfirmedKind === 'logout') {
    return session.state.notice
  }
  if (session.state.phase === 'authenticated') {
    return session.state.notice
  }
  return ''
})
</script>

<template>
  <div
    v-if="authenticated"
    class="app-shell"
    :class="{ 'app-shell--collapsed': sidebarCollapsed, 'app-shell--ai': inAi }"
  >
    <div class="app-shell__brand">
      <span class="app-shell__brand-label starway-brand"
        ><img src="@/assets/starway.svg" alt="" />Starway</span
      >
      <button
        class="sidebar-toggle"
        type="button"
        :aria-label="sidebarCollapsed ? '展开导航' : '收起导航'"
        :title="sidebarCollapsed ? '展开导航' : '收起导航'"
        :aria-expanded="!sidebarCollapsed"
        @click="sidebarCollapsed = !sidebarCollapsed"
      >
        <el-icon><Expand v-if="sidebarCollapsed" /><Fold v-else /></el-icon>
      </button>
    </div>
    <AppHeader />
    <AppSidebar />
    <main class="app-main">
      <NoticeBar v-if="notice !== ''" class="app-main__notice" tone="warning" :message="notice" />
      <!--
        按**路径**加 key：参数化路由（/app/assignments/:id 这类）换 id 时页面必须重建，
        而不是复用旧组件实例继续显示上一个资源。查询串变化不会在这里重建。
      -->
      <RouterView :key="route.path" />
    </main>
    <NewConversationDialog />
  </div>

  <!-- 会话一旦不再是已认证，立刻停止展示任何受保护内容，不等下一次导航。 -->
  <div v-else class="app-boot">
    <StateBlock
      variant="error"
      title="会话已结束"
      description="当前登录状态已不再有效，正在返回登录页。"
    />
  </div>
</template>
