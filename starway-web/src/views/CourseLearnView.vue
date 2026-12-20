<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import { createAssignmentsApi } from '@/api/assignments/assignmentsApi'
import { assignmentStatusLabel, acceptsSubmissions } from '@/api/assignments/enums'
import { createCoursesApi } from '@/api/courses/coursesApi'
import { courseStatusLabel } from '@/api/courses/enums'
import { validateProgressSeconds } from '@/api/courses/formRules'
import type { LessonProgress } from '@/api/courses/parse'
import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import SafeVideoLink from '@/components/courses/SafeVideoLink.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource } from '@/courses/resource'
import { createPendingRegistry } from '@/courses/pendingOps'
import { createResourceGuard } from '@/courses/resourceGuard'
import { formatDateTime } from '@/utils/format'

const route = useRoute()
const session = useSession()
const coursesApi = createCoursesApi(session)
const assignmentsApi = createAssignmentsApi(session)

const courseId = computed(() => String(route.params.courseId ?? ''))
/** 课程内作业列表的页大小（这类接口只有 limit/offset，没有总数）。 */
const ASSIGNMENT_PAGE_SIZE = 20
const assignmentOffset = ref(0)
const selectedLessonId = ref<string | null>(null)

/** 页面身份（= 资源键）：课程 + 当前课时。 */
const selectionKey = computed(() => `${courseId.value}:${selectedLessonId.value ?? ''}`)
/**
 * 切课时会让旧票作废：「课时 A 的保存」迟到回来时不能再覆盖已经切过去的 B 的表单。
 * 必须在 selectionKey 之后创建：immediate 的 watch 会立刻读它。
 */
const guard = createResourceGuard(session)

watch(selectionKey, (key) => guard.setKey(key), { immediate: true })

const course = createResource(
  session,
  (scope) => coursesApi.getCourse(courseId.value, scope),
  messageForApiError,
)

/** 课时列表只有 `{items}`，没有分页也没有单独的课时详情接口。 */
const lessons = createResource(
  session,
  (scope) => coursesApi.listLessons(courseId.value, scope),
  messageForApiError,
)

const assignments = createResource(
  session,
  (scope) =>
    assignmentsApi.listCourseAssignments(
      courseId.value,
      { limit: ASSIGNMENT_PAGE_SIZE, offset: assignmentOffset.value },
      scope,
    ),
  messageForApiError,
)

/**
 * 学习进度：**初次没有记录是 404 `lesson_progress_not_found`**，
 * 那是「尚无记录」而不是故障；其它 404/403（例如没有选课）必须如实报错，不能吞。
 */
const progress = createResource<LessonProgress | null>(
  session,
  async (scope) => {
    const lessonId = selectedLessonId.value
    if (lessonId === null) {
      return null
    }
    try {
      return await coursesApi.getLessonProgress(lessonId, scope)
    } catch (error) {
      if (error instanceof ApiError && error.code === ApiCode.lessonProgressNotFound) {
        // 权威地说明「这个课时还没有记录」：这与「读取失败」是两件事。
        return null
      }
      throw error
    }
  },
  messageForApiError,
)

const progressInput = ref('')
const progressCompleted = ref(false)
/**
 * 在途保存的登记：按**操作票据**记账（详见 courses/pendingOps）。
 * 只比较资源键会在 A→B→A 时把两次操作混成一次。
 */
const pendingSaves = createPendingRegistry()
const saveNotice = ref('')
const saveError = ref('')
const progressInputError = ref('')

const items = computed(() => lessons.state.data?.items ?? [])
const selectedLesson = computed(
  () => items.value.find((lesson) => lesson.id === selectedLessonId.value) ?? null,
)

const saving = computed(() => pendingSaves.isPending(selectionKey.value))
/**
 * 当前课时的进度是否已有**权威结论**：由**被接纳的**资源状态推导，而不是由 loader
 * 在 await 之后写共享标志 —— 否则迟到的旧读取会把新课时误标成「就绪」。
 * `loaded && 无错误` 就表示这一次选择的读取有结论（有记录 或 明确 404 都算）。
 */
const progressResolved = computed(
  () => progress.state.loaded && progress.state.error === '' && selectedLessonId.value !== null,
)
/** 只有已经拿到当前课时的权威进度（或明确无记录）才允许保存。 */
const canSave = computed(() => progressResolved.value && !saving.value)
const isStudent = computed(() => session.state.user?.role === 'student')
const hasProgress = computed(() => progress.state.data !== null)

onUnmounted(() => {
  course.dispose()
  lessons.dispose()
  assignments.dispose()
  progress.dispose()
  guard.dispose()
})

/** 课程内作业翻页。 */
async function changeAssignmentOffset(next: number): Promise<void> {
  assignmentOffset.value = next
  await assignments.load()
}

async function loadPage(): Promise<void> {
  const key = courseId.value
  await Promise.all([course.load(), lessons.load(), assignments.load()])
  // 读完再确认还是同一门课：中途换了课程就别去改新页面的选择。
  if (courseId.value !== key) {
    return
  }
  const first = items.value[0]
  if (first !== undefined) {
    selectedLessonId.value = first.id
    await progress.load()
  }
}

void loadPage()

/**
 * 参数化路由切换：同一个组件实例会被复用，所以必须显式把上一门课的
 * 资源、选择、草稿与在途回执全部作废，再按新的 courseId 重新加载。
 */
watch(courseId, async (next, previous) => {
  if (previous === undefined || next === previous) {
    return
  }
  course.reset()
  lessons.reset()
  assignments.reset()
  progress.reset()
  selectedLessonId.value = null
  progressInput.value = ''
  progressCompleted.value = false
  progressInputError.value = ''
  saveNotice.value = ''
  saveError.value = ''
  await loadPage()
})

watch(selectedLessonId, () => {
  // 换课时先把上一份进度与输入清掉：在拿到新课时的权威值之前，
  // 页面上不该还留着旧值，更不能拿它去写。
  progress.reset()
  progressInput.value = ''
  progressCompleted.value = false
  progressInputError.value = ''
  saveNotice.value = ''
  saveError.value = ''
  void progress.load()
})

// 权威进度一回来就填进输入框（服务端可能钳制过进度），不让本地数字冒充服务端事实。
watch(
  () => progress.state.data,
  (value) => {
    if (value === null) {
      progressInput.value = ''
      progressCompleted.value = false
      return
    }
    progressInput.value = String(value.progressSeconds)
    progressCompleted.value = value.completed
  },
)

function validateInput(): boolean {
  // 进度用**进度**规则（0 合法），不是课时时长规则（必须 > 0）。
  const result = validateProgressSeconds(progressInput.value)
  if (!result.ok) {
    progressInputError.value = result.message
    return false
  }
  progressInputError.value = ''
  return true
}

async function saveProgress(markCompleted: boolean): Promise<void> {
  const lessonId = selectedLessonId.value
  // 没有当前课时的**权威进度**（或明确无记录）之前不允许保存：
  // 否则会把上一课时的旧值当成这一课时的事实写回去。
  if (lessonId === null || !canSave.value) {
    return
  }
  const duration = selectedLesson.value?.durationSeconds ?? null
  if (markCompleted && duration !== null) {
    // 「标记完成」在有时长的课时上就按整段时长记：与服务端的钳制口径一致。
    progressInput.value = String(duration)
  }
  if (progressInput.value.trim() === '') {
    // 没有时长、也没填过：按 0 记，完成状态单独由 completed 表达。
    progressInput.value = '0'
  }
  if (!validateInput()) {
    return
  }
  // 票在首个 await 之前拿到：它绑定的是**这一次课时选择**，不是整个页面。
  const ticket = guard.begin()
  if (ticket === null) {
    return
  }
  const ownKey = selectionKey.value
  const opId = pendingSaves.begin(ownKey)
  saveNotice.value = ''
  saveError.value = ''
  const seconds = Number.parseInt(progressInput.value.trim(), 10)
  try {
    const saved = await coursesApi.saveLessonProgress(
      lessonId,
      markCompleted ? { progressSeconds: seconds, completed: true } : { progressSeconds: seconds },
      ticket.scope,
    )
    if (!guard.settled(ticket)) {
      // 用户已经切到别的课时：这份回执属于上一次选择，整份丢弃。
      return
    }
    // 采纳权威回执：完成状态与进度以服务端为准。
    progress.setData(saved)
    saveNotice.value =
      markCompleted || saved.completed ? '已保存，这次学习已标记完成。' : '进度已保存。'
  } catch (error) {
    if (!guard.settled(ticket)) {
      return
    }
    saveError.value = messageForApiError(error)
  } finally {
    // 只结算**自己那一张票**：A→B→A 时旧 A 不会清掉新 A 的在途标记。
    pendingSaves.end(ownKey, opId)
  }
}
</script>

<template>
  <section>
    <p class="page-subtitle"><RouterLink to="/app/my-courses">← 返回我的课程</RouterLink></p>

    <StateBlock v-if="!isStudent" variant="forbidden" title="学习页面向学生账号">
      <p class="field-hint">教师查看课程内容请走「教学管理」里的课程详情。</p>
    </StateBlock>

    <template v-else>
      <StateBlock
        v-if="course.state.loading && course.state.data === null"
        variant="loading"
        title="正在读取课程…"
      />

      <StateBlock
        v-else-if="course.state.error !== ''"
        variant="error"
        title="课程读取失败"
        :description="course.state.error"
      >
        <el-button size="small" @click="loadPage">重试</el-button>
      </StateBlock>

      <template v-else-if="course.state.data !== null">
        <h1 class="page-title">{{ course.state.data.title }}</h1>
        <p class="page-subtitle">
          <span class="tag">{{ courseStatusLabel(course.state.data.status) }}</span>
          <span class="course-list__meta">
            容量：{{
              course.state.data.capacity === null ? '不限' : `${course.state.data.capacity} 人`
            }}
          </span>
        </p>
        <p v-if="course.state.data.description !== null" class="card">
          {{ course.state.data.description }}
        </p>

        <div class="learn-grid">
          <div class="card">
            <h2 class="card__title">课时</h2>
            <StateBlock
              v-if="lessons.state.loading && lessons.state.data === null"
              variant="loading"
              title="正在读取课时…"
            />
            <StateBlock
              v-else-if="lessons.state.error !== ''"
              variant="error"
              title="课时读取失败"
              :description="lessons.state.error"
            >
              <el-button size="small" @click="lessons.load">重试</el-button>
            </StateBlock>
            <p v-else-if="items.length === 0" class="field-hint">这门课还没有课时。</p>
            <ol v-else class="lesson-list">
              <li v-for="lesson in items" :key="lesson.id">
                <button
                  type="button"
                  class="lesson-list__btn"
                  :class="{ 'is-active': lesson.id === selectedLessonId }"
                  @click="selectedLessonId = lesson.id"
                >
                  <span class="lesson-list__pos">#{{ lesson.position }}</span>
                  <span>{{ lesson.title }}</span>
                </button>
              </li>
            </ol>
          </div>

          <div class="card">
            <h2 class="card__title">
              {{ selectedLesson === null ? '学习内容' : selectedLesson.title }}
            </h2>

            <template v-if="selectedLesson === null">
              <p class="field-hint">从左侧选一个课时开始学习。</p>
            </template>
            <template v-else>
              <p v-if="selectedLesson.description !== null" class="lesson-desc">
                {{ selectedLesson.description }}
              </p>
              <p class="field-hint">
                时长：{{
                  selectedLesson.durationSeconds === null
                    ? '未设置'
                    : `${selectedLesson.durationSeconds} 秒`
                }}
              </p>
              <SafeVideoLink :url="selectedLesson.videoUrl" />

              <hr class="divider" />
              <h3 class="card__title">学习进度</h3>
              <p
                v-if="progress.state.error !== ''"
                class="notice-bar notice-bar--warning"
                role="alert"
              >
                进度读取失败：{{ progress.state.error }}
                <el-button size="small" @click="progress.load">重试</el-button>
              </p>
              <div class="progress-form">
                <!--
                  读取期间**保留**表单与按钮（禁用），而不是整块换成加载态：
                  否则用户看到的是一闪而过的空白，而且「按钮不存在」和「按钮不可点」
                  这两种状态在无障碍与测试上都表达不了「还没拿到这门课时的权威进度」。
                -->
                <p v-if="progress.state.loading && progress.state.data === null" class="field-hint">
                  正在读取这门课时的进度…
                </p>
                <p v-else-if="!hasProgress" class="field-hint">
                  尚无进度记录。保存一次之后，这里会显示服务端记录的进度。
                </p>
                <p v-else class="field-hint">
                  服务端记录：{{ progress.state.data?.progressSeconds }} 秒 ·
                  {{ progress.state.data?.completed ? '已标记完成' : '尚未完成' }}
                  <template
                    v-if="
                      progress.state.data?.completedAt !== null &&
                      progress.state.data?.completedAt !== undefined
                    "
                  >
                    （完成于 {{ formatDateTime(progress.state.data.completedAt) }}）
                  </template>
                </p>

                <label class="field">
                  <span class="field__label">已学习秒数</span>
                  <el-input v-model="progressInput" placeholder="例如 300" :disabled="!canSave" />
                </label>
                <p v-if="progressInputError !== ''" class="field-error">{{ progressInputError }}</p>

                <div class="form-actions">
                  <el-button
                    size="small"
                    :loading="saving"
                    :disabled="!canSave"
                    @click="saveProgress(false)"
                  >
                    保存进度
                  </el-button>
                  <el-button
                    size="small"
                    type="primary"
                    :loading="saving"
                    :disabled="!canSave"
                    @click="saveProgress(true)"
                  >
                    标记完成
                  </el-button>
                </div>
                <p v-if="saveNotice !== ''" class="notice-bar notice-bar--info" role="status">
                  {{ saveNotice }}
                </p>
                <p v-if="saveError !== ''" class="notice-bar notice-bar--warning" role="alert">
                  {{ saveError }}
                </p>
                <p class="field-hint">
                  进度只来自服务端记录：打开页面不会自动累加时长，必须显式保存。
                </p>
              </div>
            </template>
          </div>
        </div>

        <div class="card">
          <h2 class="card__title">这门课的作业</h2>
          <StateBlock
            v-if="assignments.state.loading && assignments.state.data === null"
            variant="loading"
            title="正在读取作业…"
          />
          <StateBlock
            v-else-if="assignments.state.error !== ''"
            variant="error"
            title="作业列表读取失败"
            :description="assignments.state.error"
          >
            <el-button size="small" @click="assignments.load">重试</el-button>
          </StateBlock>
          <p v-else-if="(assignments.state.data?.items.length ?? 0) === 0" class="field-hint">
            这门课还没有已发布的作业。
          </p>
          <ul v-else class="plain-list">
            <li v-for="assignment in assignments.state.data?.items ?? []" :key="assignment.id">
              <RouterLink :to="`/app/assignments/${assignment.id}`">{{
                assignment.title
              }}</RouterLink>
              <span class="tag">{{ assignmentStatusLabel(assignment.status) }}</span>
              <span class="field-hint">
                {{ acceptsSubmissions(assignment.status) ? '可提交' : '当前不可提交' }}
                <template v-if="assignment.dueAt !== null"
                  >· 截止 {{ formatDateTime(assignment.dueAt) }}</template
                >
                <template v-if="assignment.maxScore !== null"
                  >· 满分 {{ assignment.maxScore }}</template
                >
              </span>
            </li>
          </ul>

          <!-- 课程内作业列表只有 limit/offset：有界上一页/下一页，不伪造总数。 -->
          <OffsetPager
            :offset="assignmentOffset"
            :limit="ASSIGNMENT_PAGE_SIZE"
            :count="assignments.state.data?.items.length ?? 0"
            :loading="assignments.state.loading"
            @change="changeAssignmentOffset"
          />
        </div>
      </template>
    </template>
  </section>
</template>
