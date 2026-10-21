<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'

import { roleLabelFor } from '@/auth/roles'
import { useSession } from '@/auth/useSession'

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
