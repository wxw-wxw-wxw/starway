<script setup lang="ts">
import { computed, onUnmounted, reactive, ref } from 'vue'

import { createCoursesApi } from '@/api/courses/coursesApi'
import type { Course } from '@/api/courses/parse'
import { courseStatusLabel } from '@/api/courses/enums'
import { ApiCode, messageForApiError, ApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource, createWriteGuard } from '@/courses/resource'
import { formatDateTime } from '@/utils/format'
import { malformedResponseError } from '@/api/readers'

const PAGE_SIZE = 20

const session = useSession()
const api = createCoursesApi(session)
const lookupId = ref('')
const courseIdInput = ref('')
const lookupError = ref('')

/** 课程广场只展示已发布课程；这是公开列表，任何角色都能读。 */
const courses = createResource(
  session,
  async (scope) => {
    const id = lookupId.value
    if (id === '')
      return api.listPublishedCourses({ limit: PAGE_SIZE, offset: offset.value }, scope)
    const course = await api.getCourse(id, scope)
    if (course.id.toLowerCase() !== id) throw malformedResponseError('course lookup identity')
    return { items: course.status === 'published' ? [course] : [], limit: 1, offset: 0 }
  },
  messageForApiError,
)

/** 学生自己的选课：用来判断「我是不是已经选过了」，避免重复点。 */
const enrollments = createResource(
  session,
  (scope) => api.listMyEnrollments({ limit: 100, offset: 0 }, scope),
  messageForApiError,
)

const offset = ref(0)
const writeGuard = createWriteGuard(session)

const enrolling = reactive<Record<string, boolean>>({})
const rowNotice = reactive<Record<string, string>>({})
const rowError = reactive<Record<string, string>>({})
const notice = ref('')

const items = computed<Course[]>(() => courses.state.data?.items ?? [])
const enrolledCourseIds = computed(
  () =>
    new Set(
      (enrollments.state.data?.items ?? [])
        .filter((item) => item.enrollment.status === 'active')
        .map((item) => item.course.id),
    ),
)

const isStudent = computed(() => session.state.user?.role === 'student')

onUnmounted(() => {
  courses.dispose()
  enrollments.dispose()
  writeGuard.dispose()
})

async function loadAll(): Promise<void> {
  await Promise.all([courses.load(), enrollments.load()])
}

async function changeOffset(next: number): Promise<void> {
  offset.value = next
  await courses.load()
}

async function searchCourse(): Promise<void> {
  const id = courseIdInput.value.trim().toLowerCase()
  lookupError.value = ''
  if (id !== '' && !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(id)) {
    lookupError.value = '请输入完整的课程编号（UUID），不是课程名称或自定义短号。'
    return
  }
  lookupId.value = id
  offset.value = 0
  courses.reset()
  await courses.load()
}

async function clearSearch(): Promise<void> {
  courseIdInput.value = ''
  await searchCourse()
}

void loadAll()

function clearRow(courseId: string): void {
  rowNotice[courseId] = ''
  rowError[courseId] = ''
}

async function onEnroll(course: Course): Promise<void> {
  if (enrolling[course.id] === true || !writeGuard.isCurrent()) {
    return
  }
  clearRow(course.id)
  notice.value = ''
  enrolling[course.id] = true
  // 归属在首个 await 之前就固定在这次作用域上：换账号/离页后结果不再落地。
  const scope = writeGuard.scope
  try {
    await api.enrollCourse(course.id, scope)
    if (!writeGuard.isCurrent()) {
      return
    }
    rowNotice[course.id] = '选课成功。可以在「我的课程」里开始学习。'
    await enrollments.load()
  } catch (error) {
    if (!writeGuard.isCurrent()) {
      return
    }
    const code = error instanceof ApiError ? error.code : ''
    if (code === ApiCode.enrollmentAlreadyExists) {
      // 已经选过（含退课记录）：不是故障，但也不能假装刚刚成功。
      rowNotice[course.id] = '你已经选过这门课了，不需要重复选课。'
      await enrollments.load()
      return
    }
    rowError[course.id] = messageForApiError(error)
    if (code === ApiCode.courseCapacityReached || code === ApiCode.courseNotOpenForEnrollment) {
      // 列表可能已经过期：重新读一次权威状态，而不是靠本地推算。
      await courses.load()
    }
  } finally {
    if (writeGuard.isCurrent()) {
      enrolling[course.id] = false
    }
  }
}
</script>

<template>
  <section>
    <h1 class="page-title">课程广场</h1>
    <p class="page-subtitle">这里列出所有已发布的课程。选课之后可以在「我的课程」里学习。</p>

    <StateBlock v-if="!isStudent" variant="forbidden" title="课程广场面向学生账号">
      <p class="field-hint">教师请用左侧的「我的课程」管理自己创建的课程；选课是学生专属操作。</p>
    </StateBlock>

    <template v-else>
      <form class="course-search" @submit.prevent="searchCourse">
        <label for="course-id-search">按课程编号查询</label>
        <el-input
          id="course-id-search"
          v-model="courseIdInput"
          placeholder="完整课程 UUID；留空查看全部"
          clearable
        />
        <el-button native-type="submit" type="primary">查询</el-button>
        <el-button native-type="button" @click="clearSearch">查看全部</el-button>
      </form>
      <p v-if="lookupError !== ''" class="field-error" role="alert">{{ lookupError }}</p>
      <p v-if="notice !== ''" class="notice-bar notice-bar--info" role="status">{{ notice }}</p>

      <StateBlock
        v-if="courses.state.loading && courses.state.data === null"
        variant="loading"
        title="正在读取课程列表…"
      />

      <StateBlock
        v-else-if="courses.state.error !== ''"
        variant="error"
        title="课程列表读取失败"
        :description="courses.state.error"
      >
        <el-button size="small" @click="loadAll">重试</el-button>
      </StateBlock>

      <StateBlock
        v-else-if="items.length === 0"
        variant="empty"
        :title="lookupId === '' ? '暂时没有已发布的课程' : '未找到可展示的已发布课程'"
        description="课程广场只展示已发布课程；编号请向授课老师获取。"
      />

      <template v-else>
        <ul class="plain-list course-list">
          <li v-for="course in items" :key="course.id" class="course-list__item">
            <div class="course-list__head">
              <h2 class="course-list__title">{{ course.title }}</h2>
              <span class="tag">{{ courseStatusLabel(course.status) }}</span>
            </div>
            <p class="course-list__meta">
              课程编号：<code>{{ course.id }}</code
              ><br />
              容量：{{ course.capacity === null ? '不限' : `${course.capacity} 人` }} · 更新于
              {{ formatDateTime(course.updatedAtRaw) }}
            </p>
            <p v-if="course.description !== null" class="course-list__desc">
              {{ course.description }}
            </p>

            <p v-if="rowNotice[course.id]" class="notice-bar notice-bar--info" role="status">
              {{ rowNotice[course.id] }}
            </p>
            <p v-if="rowError[course.id]" class="notice-bar notice-bar--warning" role="alert">
              {{ rowError[course.id] }}
            </p>

            <div class="course-list__actions">
              <el-button v-if="enrolledCourseIds.has(course.id)" size="small" disabled>
                已选课
              </el-button>
              <el-button
                v-else
                type="primary"
                size="small"
                :loading="enrolling[course.id] === true"
                :disabled="enrolling[course.id] === true"
                @click="onEnroll(course)"
              >
                选这门课
              </el-button>
              <RouterLink class="course-list__link" :to="`/app/my-courses/${course.id}`">
                查看课程与课时
              </RouterLink>
            </div>
          </li>
        </ul>

        <OffsetPager
          v-if="lookupId === ''"
          :offset="offset"
          :limit="PAGE_SIZE"
          :count="items.length"
          :loading="courses.state.loading"
          @change="changeOffset"
        />
      </template>
    </template>
  </section>
</template>
