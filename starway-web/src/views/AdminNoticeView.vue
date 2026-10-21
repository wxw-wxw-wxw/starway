<script setup lang="ts">
import { computed } from 'vue'

import { useSession } from '@/auth/useSession'
import AccountFacts from '@/components/AccountFacts.vue'
import StateBlock from '@/components/StateBlock.vue'

const session = useSession()
const user = computed(() => session.state.user)
</script>

<template>
  <section>
    <h1 class="page-title">管理员账号</h1>
    <p class="page-subtitle">当前账号的角色是管理员。</p>

    <div v-if="user !== null" class="card">
      <h2 class="card__title">当前登录账号</h2>
      <AccountFacts :user="user" />
    </div>

    <div class="card">
      <h2 class="card__title">本展示版未提供管理员工作台</h2>
      <StateBlock
        variant="empty"
        title="管理员功能不在本批范围内"
        description="本展示版没有管理员后台。为避免误导，这里不放置任何看似可用的管理入口。"
      >
        <RouterLink to="/app/account">
          <el-button>前往账号信息</el-button>
        </RouterLink>
      </StateBlock>
    </div>
  </section>
</template>
