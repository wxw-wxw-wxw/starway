<script setup lang="ts">
import { computed, onUnmounted, reactive, ref } from 'vue'

import { createCoursesApi } from '@/api/courses/coursesApi'
import type { CourseListSearchField, TeacherNameMatch } from '@/api/courses/coursesApi'
import type { Course, PublishedCoursePage } from '@/api/courses/parse'
import { courseStatusLabel } from '@/api/courses/enums'
import { ApiCode, messageForApiError, ApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import StateBlock from '@/components/StateBlock.vue'
import { createResource, createWriteGuard } from '@/courses/resource'
import { formatDateTime } from '@/utils/format'
import { malformedResponseError } from '@/api/readers'

const PAGE_SIZE = 20
const DIRECT_PAGES = 20
type SearchField = 'course_id' | CourseListSearchField
const searchOptions: Record<SearchField, { label: string; placeholder: string }> = {
  course_id: { label: '课程编号', placeholder: '完整课程 UUID' },
  course_name: { label: '课程名称', placeholder: '输入部分课程名称' },
  teacher_name: { label: '教师姓名（用户名）', placeholder: '完整教师用户名' },
  teacher_id: { label: '教师编号', placeholder: '完整教师 UUID' },
}

const session = useSession()
const api = createCoursesApi(session)
const searchField = ref<SearchField>('course_id')
const teacherNameMatch = ref<TeacherNameMatch>('exact')
const searchInput = ref('')
const appliedSearch = ref<{ field: SearchField; keyword: string; match?: TeacherNameMatch } | null>(
  null,
)
const lookupError = ref('')
const pageNumber = ref(1)
const pageCursors = new Map<number, string>()
const searchPlaceholder = computed(() =>
  searchField.value === 'teacher_name' && teacherNameMatch.value === 'partial'
    ? '输入部分教师用户名'
    : searchOptions[searchField.value].placeholder,
)

/** 课程广场只展示已发布课程；这是公开列表，任何角色都能读。 */
const courses = createResource<PublishedCoursePage>(
  session,
  async (scope) => {
    const search = appliedSearch.value
    if (search?.field !== 'course_id') {
      const filter = search
        ? { field: search.field, keyword: search.keyword, match: search.match }
        : undefined
      if (pageNumber.value <= DIRECT_PAGES) {
        const offset = (pageNumber.value - 1) * PAGE_SIZE
        return api.listPublishedCourses({ limit: PAGE_SIZE, offset, search: filter }, scope)
      }
      const cursor = pageCursors.get(pageNumber.value)
      if (cursor === undefined) throw malformedResponseError('course list cursor')
      return api.listPublishedCourses({ limit: PAGE_SIZE, cursor, search: filter }, scope)
    }
    try {
      const course = await api.getCourse(search.keyword, scope)
      if (course.id.toLowerCase() !== search.keyword)
        throw malformedResponseError('course lookup identity')
      return { items: course.status === 'published' ? [course] : [], limit: 1, offset: 0 }
    } catch (error) {
      if (error instanceof ApiError && error.code === ApiCode.courseNotFound) {
        return { items: [], limit: 1, offset: 0 }
      }
      throw error
    }
  },
  messageForApiError,
)

/** 学生自己的选课：用来判断「我是不是已经选过了」，避免重复点。 */
const enrollments = createResource(
  session,
  (scope) => api.listMyEnrollments({ limit: 100, offset: 0 }, scope),
  messageForApiError,
)

const writeGuard = createWriteGuard(session)

const enrolling = reactive<Record<string, boolean>>({})
const rowNotice = reactive<Record<string, string>>({})
const rowError = reactive<Record<string, string>>({})
const notice = ref('')

const items = computed<Course[]>(() => courses.state.data?.items ?? [])
const canGoNext = computed(() => {
  if (courses.state.error !== '') return false
  return pageNumber.value < DIRECT_PAGES
    ? items.value.length >= PAGE_SIZE
    : courses.state.data?.nextCursor !== undefined
})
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

async function changePage(next: number): Promise<void> {
  if (next < 1 || next === pageNumber.value || courses.state.loading) return
  if (next > DIRECT_PAGES) {
    const cursor =
      next === pageNumber.value + 1 ? courses.state.data?.nextCursor : pageCursors.get(next)
    if (cursor === undefined) return
    pageCursors.set(next, cursor)
  } else {
    pageCursors.clear()
  }
  pageNumber.value = next
  await courses.load()
}

async function searchCourse(): Promise<void> {
  const field = searchField.value
  const isID = field === 'course_id' || field === 'teacher_id'
  const input = searchInput.value.trim()
  const keyword = isID ? input.toLowerCase() : input
  lookupError.value = ''
  if (
    isID &&
    keyword !== '' &&
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(keyword)
  ) {
    lookupError.value = `请输入完整的${searchOptions[field].label}（UUID）。`
    return
  }
  if ([...keyword].length > 120) {
    lookupError.value = '关键词最多 120 个字符。'
    return
  }
  appliedSearch.value =
    keyword === ''
      ? null
      : { field, keyword, match: field === 'teacher_name' ? teacherNameMatch.value : undefined }
  pageNumber.value = 1
  pageCursors.clear()
  courses.reset()
  await courses.load()
}

async function clearSearch(): Promise<void> {
  searchInput.value = ''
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
        <label for="course-search-by">查询方式</label>
        <select id="course-search-by" v-model="searchField" @change="lookupError = ''">
          <option v-for="(option, value) in searchOptions" :key="value" :value="value">
            {{ option.label }}
          </option>
        </select>
        <template v-if="searchField === 'teacher_name'">
          <label for="teacher-name-match">匹配方式</label>
          <select id="teacher-name-match" v-model="teacherNameMatch">
            <option value="exact">完全匹配</option>
            <option value="partial">包含</option>
          </select>
        </template>
        <el-input
          id="course-id-search"
          v-model="searchInput"
          :aria-label="searchOptions[searchField].label"
          :placeholder="searchPlaceholder"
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
        :title="
          appliedSearch !== null
            ? '未找到可展示的已发布课程'
            : pageNumber > 1
              ? '本页没有课程'
              : '暂时没有已发布的课程'
        "
        :description="appliedSearch === null ? undefined : '可以调整搜索关键词，或查看全部课程。'"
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
      </template>
      <nav
        v-if="
          appliedSearch?.field !== 'course_id' &&
          (pageNumber > 1 || courses.state.data !== null) &&
          (items.length > 0 || pageNumber > 1)
        "
        class="pager"
        aria-label="课程列表分页"
      >
        <el-button
          size="small"
          :disabled="pageNumber === 1 || courses.state.loading"
          @click="changePage(pageNumber - 1)"
        >
          上一页
        </el-button>
        <label for="course-page">跳转页码</label>
        <select
          id="course-page"
          class="course-page-select"
          :value="pageNumber"
          :disabled="courses.state.loading"
          @change="changePage(Number(($event.target as HTMLSelectElement).value))"
        >
          <option v-if="pageNumber > DIRECT_PAGES" :value="pageNumber" disabled>
            第 {{ pageNumber }} 页
          </option>
          <option v-for="page in DIRECT_PAGES" :key="page" :value="page">第 {{ page }} 页</option>
        </select>
        <el-button
          size="small"
          :disabled="!canGoNext || courses.state.loading"
          @click="changePage(pageNumber + 1)"
        >
          下一页
        </el-button>
      </nav>
    </template>
  </section>
</template>

<style scoped>
.course-page-select {
  color: inherit;
  font: inherit;
}
</style>
