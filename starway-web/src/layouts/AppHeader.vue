<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'

import { canUsePolaris, roleLabelFor } from '@/auth/roles'
import { useSession } from '@/auth/useSession'
import PolarisMark from '@/components/PolarisMark.vue'

const router = useRouter()
const session = useSession()

const user = computed(() => session.state.user)
const roleLabel = computed(() => (user.value === null ? '' : roleLabelFor(user.value.role)))
const pending = computed(() => session.state.logoutPending || session.state.securityPending)

async function onLogout(): Promise<void> {
  const outcome = await session.logout()
  if (outcome.status !== 'unconfirmed') {
    await router.replace({ name: 'login' })
  }
  // 未确认时不跳转：外壳顶部的提示条会说明情况，由用户显式重试。
}
</script>

<template>
  <header class="app-header">
    <RouterLink
      v-if="canUsePolaris(user?.role)"
      class="polaris-link"
      to="/app/ai"
      aria-label="进入 Polaris"
      title="进入 Polaris"
    >
      <PolarisMark /><span>Polaris</span>
    </RouterLink>
    <div v-if="user !== null" class="app-header__who">
      <span class="app-header__name">{{ user.username }}</span>
      <span class="app-header__role">{{ roleLabel }}</span>
    </div>
    <el-button type="primary" plain :loading="pending" :disabled="pending" @click="onLogout">
      {{
        session.state.securityPending ? '账号安全操作中…' : pending ? '正在退出…' : '退出当前设备'
      }}
    </el-button>
  </header>
</template>

<style scoped>
.polaris-link {
  display: inline-flex;
  align-items: center;
  gap: 9px;
  min-height: 44px;
  padding: 0 8px;
  margin-right: auto;
  border-radius: 9px;
  color: var(--sw-text);
  font-size: 18px;
  font-weight: 600;
  letter-spacing: 0.015em;
  text-decoration: none;
}
.polaris-link svg {
  font-size: 34px;
}
.polaris-link:hover,
.polaris-link:focus-visible {
  background: var(--sw-surface-soft);
}
.polaris-link.router-link-active {
  color: #93e1f8;
}
@media (max-width: 800px) {
  .polaris-link {
    padding: 0 4px;
  }
  .polaris-link span {
    display: none;
  }
}
</style>
