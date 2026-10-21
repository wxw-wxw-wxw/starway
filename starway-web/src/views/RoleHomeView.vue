<script setup lang="ts">
import { computed } from 'vue'

import type { UserRole } from '@/api/contracts'
import { roleLabelFor } from '@/auth/roles'
import { useSession } from '@/auth/useSession'
import AccountFacts from '@/components/AccountFacts.vue'
import StateBlock from '@/components/StateBlock.vue'

const props = defineProps<{ role: UserRole }>()
const session = useSession()

const user = computed(() => session.state.user)
const workspaceName = computed(() => `${roleLabelFor(props.role)}工作台`)
const welcome = computed(() => (user.value === null ? '' : `${user.value.username}，欢迎回来。`))
</script>

<template>
  <section>
    <h1 class="page-title">{{ workspaceName }}</h1>
    <p class="page-subtitle">{{ welcome }}这里展示真实登录身份；AI 工作台在左侧导航。</p>

    <div v-if="user !== null" class="card">
      <h2 class="card__title">当前登录账号</h2>
      <AccountFacts :user="user" />
    </div>

    <div class="card">
      <h2 class="card__title">
        {{
          props.role === 'student' ? '开始学习' : props.role === 'teacher' ? '开始教学' : '可用功能'
        }}
      </h2>
      <StateBlock
        v-if="props.role === 'student'"
        variant="empty"
        title="从这里进入课程"
        description="先去课程广场选课，然后在「我的课程」里看课时、保存进度、提交作业。"
      >
        <ul class="plain-list">
          <li><RouterLink to="/app/courses">课程广场：浏览并选择已发布课程</RouterLink></li>
          <li><RouterLink to="/app/my-courses">我的课程：课时、学习进度、作业提交</RouterLink></li>
          <li><RouterLink to="/app/ai">AI 工作台：提问与看图</RouterLink></li>
        </ul>
      </StateBlock>
      <StateBlock
        v-else-if="props.role === 'teacher'"
        variant="empty"
        title="从这里开始教学"
        description="创建课程、发布之后学生才能选课；在课程里加课时和作业，再给学生提交评分并发布成绩。"
      >
        <ul class="plain-list">
          <li>
            <RouterLink to="/app/teaching"
              >教学管理：创建课程、发布/归档、维护课时与作业</RouterLink
            >
          </li>
          <li><RouterLink to="/app/ai">AI 工作台：提问与看图</RouterLink></li>
        </ul>
      </StateBlock>
      <StateBlock
        v-else
        variant="empty"
        title="管理员没有课程与作业入口"
        description="后端只允许教师创建课程；管理员说明见本页上方的说明区。"
      >
        <ul class="plain-list">
          <li>课程与作业页面仅对教师与学生开放</li>
        </ul>
      </StateBlock>
    </div>
  </section>
</template>
