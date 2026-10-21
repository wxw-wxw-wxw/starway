<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'

import { createCoursesApi } from '@/api/courses/coursesApi'
import { courseStatusLabel, enrollmentStatusLabel } from '@/api/courses/enums'
import { messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource } from '@/courses/resource'
import { formatDateTime } from '@/utils/format'

const PAGE_SIZE = 20

const session = useSession()
const api = createCoursesApi(session)
const offset = ref(0)

/** 学生的「我的课程」走 `/enrollments/mine`，与教师的 `/courses/mine` 不是一回事。 */
const mine = createResource(
  session,
  (scope) => api.listMyEnrollments({ limit: PAGE_SIZE, offset: offset.value }, scope),
  messageForApiError,
)

const items = computed(() => mine.state.data?.items ?? [])
const isStudent = computed(() => session.state.user?.role === 'student')

onUnmounted(() => mine.dispose())

async function changeOffset(next: number): Promise<void> {
  offset.value = next
  await mine.load()
}

void mine.load()
</script>

<template>
  <section>
    <h1 class="page-title">我的课程</h1>
    <p class="page-subtitle">这里是你选过的课程。点进课程可以看课时、保存学习进度、查看作业。</p>

    <StateBlock v-if="!isStudent" variant="forbidden" title="我的课程面向学生账号">
      <p class="field-hint">教师的课程管理入口在左侧的「教学管理」。</p>
    </StateBlock>

    <template v-else>
      <StateBlock
        v-if="mine.state.loading && mine.state.data === null"
        variant="loading"
        title="正在读取你的选课…"
      />

      <StateBlock
        v-else-if="mine.state.error !== ''"
        variant="error"
        title="选课列表读取失败"
        :description="mine.state.error"
      >
        <el-button size="small" @click="mine.load">重试</el-button>
      </StateBlock>

      <StateBlock
        v-else-if="items.length === 0"
        variant="empty"
        title="你还没有选课"
        description="去「课程广场」看看已经发布的课程，选一门开始学习。"
      >
        <RouterLink to="/app/courses"><el-button size="small">前往课程广场</el-button></RouterLink>
      </StateBlock>

      <template v-else>
        <ul class="plain-list course-list">
          <li v-for="item in items" :key="item.enrollment.id" class="course-list__item">
            <div class="course-list__head">
              <h2 class="course-list__title">{{ item.course.title }}</h2>
              <span class="tag">{{ courseStatusLabel(item.course.status) }}</span>
              <span class="tag">{{ enrollmentStatusLabel(item.enrollment.status) }}</span>
            </div>
            <p class="course-list__meta">
              选课时间：{{ formatDateTime(item.enrollment.createdAt) }}
            </p>
            <p v-if="item.course.description !== null" class="course-list__desc">
              {{ item.course.description }}
            </p>
            <div class="course-list__actions">
              <RouterLink :to="`/app/my-courses/${item.course.id}`">
                <el-button size="small" type="primary">进入学习</el-button>
              </RouterLink>
            </div>
          </li>
        </ul>

        <OffsetPager
          :offset="offset"
          :limit="PAGE_SIZE"
          :count="items.length"
          :loading="mine.state.loading"
          @change="changeOffset"
        />
      </template>
    </template>
  </section>
</template>
