<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import {
  Collection,
  Compass,
  House,
  SetUp,
  Reading,
  Notebook,
  Clock,
  Setting,
  User,
  Plus,
} from '@element-plus/icons-vue'

import type { UserRole } from '@/api/contracts'
import { canUsePolaris } from '@/auth/roles'
import { useSession } from '@/auth/useSession'
import PolarisMark from '@/components/PolarisMark.vue'
import ConversationNav from '@/components/ai/ConversationNav.vue'
import { useWorkbench } from '@/workbench/useWorkbench'

const session = useSession()
const route = useRoute()
const workbench = useWorkbench()
const inAi = computed(() => route?.path === '/app/ai')

interface NavItem {
  label: string
  to: string
}

/** 只放本批真实存在的页面，不放任何点了没反应的假入口。 */
const ROLE_HOME_ITEMS: Record<UserRole, NavItem> = {
  student: { label: '学习概览', to: '/app/student' },
  teacher: { label: '教学概览', to: '/app/teacher' },
  admin: { label: '管理员说明', to: '/app/admin' },
}

const homeItem = computed<NavItem | null>(() => {
  const role = session.state.user?.role
  return role === undefined ? null : ROLE_HOME_ITEMS[role]
})

/** 入口只是体验：真正的授权判定在后端，管理员拿到的是说明页。 */
const canUseAi = computed(() => canUsePolaris(session.state.user?.role))

/** 复习中心只面向学生；教师/管理员没有入口，直达路由由角色守卫和后端共同拒绝。 */
const isStudent = computed(() => session.state.user?.role === 'student')

/** 课程与作业：学生走选课/学习入口，教师走教学管理入口，两边不共用页面。 */
const courseItems = computed<NavItem[]>(() => {
  const role = session.state.user?.role
  if (role === 'student') {
    return [
      { label: '课程广场', to: '/app/courses' },
      { label: '我的课程', to: '/app/my-courses' },
    ]
  }
  if (role === 'teacher') {
    return [{ label: '教学管理', to: '/app/teaching' }]
  }
  return []
})
</script>

<template>
  <nav class="app-sidebar" aria-label="主导航">
    <p class="app-sidebar__section">工作台</p>
    <RouterLink
      v-if="homeItem !== null"
      class="app-sidebar__link"
      :to="homeItem.to"
      :title="homeItem.label"
      :aria-label="homeItem.label"
      active-class="is-active"
    >
      <el-icon><House /></el-icon><span class="app-sidebar__label">{{ homeItem.label }}</span>
    </RouterLink>

    <template v-if="courseItems.length > 0">
      <p class="app-sidebar__section">课程</p>
      <RouterLink
        v-for="item in courseItems"
        :key="item.to"
        class="app-sidebar__link"
        :to="item.to"
        :title="item.label"
        :aria-label="item.label"
        active-class="is-active"
      >
        <el-icon
          ><Compass v-if="item.to === '/app/courses'" /><Collection
            v-else-if="item.to === '/app/my-courses'" /><Reading v-else /></el-icon
        ><span class="app-sidebar__label">{{ item.label }}</span>
      </RouterLink>
    </template>

    <template v-if="canUseAi">
      <p class="app-sidebar__section">智能助教</p>
      <div class="app-sidebar__ai-row">
        <RouterLink
          class="app-sidebar__link"
          to="/app/ai"
          active-class="is-active"
          title="Polaris"
          aria-label="Polaris"
        >
          <el-icon><PolarisMark /></el-icon><span class="app-sidebar__label">Polaris</span>
        </RouterLink>
        <el-button
          v-if="inAi"
          class="app-sidebar__new"
          text
          circle
          aria-label="新建会话"
          title="新建会话"
          @click="workbench.state.newConversationOpen = true"
          ><el-icon><Plus /></el-icon
        ></el-button>
      </div>
      <ConversationNav v-if="inAi" />
    </template>

    <template v-if="canUseAi">
      <p class="app-sidebar__section">学习</p>
      <RouterLink
        class="app-sidebar__link"
        to="/app/learning-profile"
        active-class="is-active"
        title="学习偏好"
        aria-label="学习偏好"
      >
        <el-icon><SetUp /></el-icon><span class="app-sidebar__label">学习偏好</span>
      </RouterLink>
      <RouterLink
        class="app-sidebar__link"
        to="/app/learning-records"
        active-class="is-active"
        title="学习记录"
        aria-label="学习记录"
      >
        <el-icon><Notebook /></el-icon><span class="app-sidebar__label">学习记录</span>
      </RouterLink>
    </template>

    <template v-if="isStudent">
      <p class="app-sidebar__section">复习</p>
      <RouterLink
        class="app-sidebar__link"
        to="/app/reviews"
        active-class="is-active"
        title="复习中心"
        aria-label="复习中心"
      >
        <el-icon><Clock /></el-icon><span class="app-sidebar__label">复习中心</span>
      </RouterLink>
    </template>

    <p class="app-sidebar__section">账号</p>
    <RouterLink
      class="app-sidebar__link"
      to="/app/system-status"
      active-class="is-active"
      title="系统状态"
      aria-label="系统状态"
    >
      <el-icon><Setting /></el-icon><span class="app-sidebar__label">系统状态</span>
    </RouterLink>
    <RouterLink
      class="app-sidebar__link"
      to="/app/account"
      active-class="is-active"
      title="账号信息"
      aria-label="账号信息"
    >
      <el-icon><User /></el-icon><span class="app-sidebar__label">账号信息</span>
    </RouterLink>
  </nav>
</template>
