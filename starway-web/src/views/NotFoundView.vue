<script setup lang="ts">
import { computed } from 'vue'

import { homePathForRole } from '@/auth/roles'
import { useSession } from '@/auth/useSession'
import StateBlock from '@/components/StateBlock.vue'

const session = useSession()
const role = computed(() => session.state.user?.role)
const backTo = computed(() => (role.value === undefined ? '/login' : homePathForRole(role.value)))
const backLabel = computed(() => (role.value === undefined ? '返回登录' : '返回我的工作台'))
</script>

<template>
  <div class="auth-page">
    <StateBlock
      variant="error"
      title="404 · 找不到这个页面"
      description="地址可能写错了，或者该页面属于尚未实现的后续批次。"
    >
      <RouterLink :to="backTo">
        <el-button type="primary">{{ backLabel }}</el-button>
      </RouterLink>
    </StateBlock>
  </div>
</template>
