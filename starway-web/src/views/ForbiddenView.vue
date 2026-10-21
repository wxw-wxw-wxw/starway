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
      variant="forbidden"
      title="403 · 无权访问这个页面"
      description="当前登录角色不被允许进入该页面。角色边界以后端授权为准，界面不会用隐藏入口来代替它，也不会把角色伪装成另一个。"
    >
      <RouterLink :to="backTo">
        <el-button type="primary">{{ backLabel }}</el-button>
      </RouterLink>
    </StateBlock>
  </div>
</template>
