<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import { createAssignmentsApi } from '@/api/assignments/assignmentsApi'
import { assignmentStatusLabel } from '@/api/assignments/enums'
import {
  allowedCourseTargets,
  canCreateLesson,
  canEditCourseDetails,
  courseStatusLabel,
  courseTargetLabel,
} from '@/api/courses/enums'
import type { CourseStatusTarget } from '@/api/courses/enums'
import { createCoursesApi } from '@/api/courses/coursesApi'
import {
  localInputToRfc3339,
  validateCapacity,
  validateDueAt,
  validateDuration,
  validateMaxScore,
  validatePosition,
  validateTitle,
} from '@/api/courses/formRules'
import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import SafeVideoLink from '@/components/courses/SafeVideoLink.vue'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource } from '@/courses/resource'
import { createResourceGuard } from '@/courses/resourceGuard'
import { formatDateTime } from '@/utils/format'

const route = useRoute()
const session = useSession()
const coursesApi = createCoursesApi(session)
const assignmentsApi = createAssignmentsApi(session)
const courseId = computed(() => String(route.params.courseId ?? ''))

/**
 * 页面身份 = 当前课程。参数化路由切换（同一个组件实例换课程）时换键，
 * 旧的写回执随即作废。必须在 courseId 之后创建：immediate 的 watch 会立刻读它。
 */
const guard = createResourceGuard(session)

watch(
  () => courseId.value,
  (key) => guard.setKey(key),
  { immediate: true },
)
/** 课程内作业列表的页大小（这类接口只有 limit/offset，没有总数）。 */
const ASSIGNMENT_PAGE_SIZE = 20
const assignmentOffset = ref(0)
const isTeacher = computed(() => session.state.user?.role === 'teacher')

const course = createResource(
  session,
  (scope) => coursesApi.getCourse(courseId.value, scope),
  messageForApiError,
)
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

const lessonItems = computed(() => lessons.state.data?.items ?? [])
const assignmentItems = computed(() => assignments.state.data?.items ?? [])
const editable = computed(
  () => course.state.data !== null && canEditCourseDetails(course.state.data.status),
)
const lessonCreatable = computed(
  () => course.state.data !== null && canCreateLesson(course.state.data.status),
)

// ————— 课程资料编辑（乐观锁是原始 updated_at 字符串） —————
const editForm = reactive({ title: '', description: '', capacity: '' })
const editErrors = reactive({ title: '', capacity: '' })
const savingDetails = ref(false)
const detailsNotice = ref('')
const detailsError = ref('')
const conflict = ref(false)

/**
 * 表单是否被用户改过。权威快照刷新（状态变更、显式重读）**不能**静默清掉草稿：
 * 只有在表单干净、或用户显式点了重读时，才把权威值写回表单。
 */
const detailsDirty = ref(false)
watch([() => editForm.title, () => editForm.description, () => editForm.capacity], () => {
  detailsDirty.value = true
})

function fillDetailsFromAuthority(value: {
  title: string
  description: string | null
  capacity: number | null
}): void {
  editForm.title = value.title
  editForm.description = value.description ?? ''
  editForm.capacity = value.capacity === null ? '' : String(value.capacity)
  detailsDirty.value = false
}

watch(
  () => course.state.data,
  (value) => {
    if (value === null || detailsDirty.value) {
      return
    }
    fillDetailsFromAuthority(value)
    conflict.value = false
  },
  { immediate: true },
)

function validateEditForm(): boolean {
  const title = validateTitle(editForm.title)
  const capacity = validateCapacity(editForm.capacity)
  editErrors.title = title.ok ? '' : title.message
  editErrors.capacity = capacity.ok ? '' : capacity.message
  return title.ok && capacity.ok
}

async function onSaveDetails(): Promise<void> {
  const current = course.state.data
  if (current === null || savingDetails.value || !validateEditForm()) {
    return
  }
  const ticket = guard.begin()
  if (ticket === null) {
    return
  }
  detailsNotice.value = ''
  detailsError.value = ''
  savingDetails.value = true
  const capacityText = editForm.capacity.trim()
  const descriptionText = editForm.description.trim()
  const nextDescription = descriptionText === '' ? null : descriptionText
  const nextCapacity = capacityText === '' ? null : Number.parseInt(capacityText, 10)
  const nextTitle = editForm.title.trim()
  try {
    const updated = await coursesApi.updateCourseDetails(
      current.id,
      {
        // 原样回传服务端给的字符串：经 Date 重编码会丢微秒精度，必然 409。
        expectedUpdatedAt: current.updatedAtRaw,
        // 只提交真正改过的字段：未改的省略，服务端保留权威值。
        title: nextTitle === current.title ? undefined : nextTitle,
        description: nextDescription === current.description ? undefined : nextDescription,
        capacity: nextCapacity === current.capacity ? undefined : nextCapacity,
      },
      ticket.scope,
    )
    if (!guard.settled(ticket)) {
      return
    }
    course.setData(updated)
    conflict.value = false
    fillDetailsFromAuthority(updated)
    detailsNotice.value = '课程资料已更新（并发令牌已换成服务端返回的新时间戳）。'
  } catch (error) {
    if (!guard.settled(ticket)) {
      return
    }
    if (error instanceof ApiError && error.code === ApiCode.courseUpdateConflict) {
      // 409：保留草稿，不自动覆盖，也不自动用新令牌重发。
      conflict.value = true
      detailsError.value = messageForApiError(error)
    } else {
      detailsError.value = messageForApiError(error)
    }
  } finally {
    if (guard.settled(ticket)) {
      savingDetails.value = false
    }
  }
}

async function rereadAuthoritative(): Promise<void> {
  conflict.value = false
  detailsError.value = ''
  detailsNotice.value = ''
  await course.load()
  const value = course.state.data
  if (value !== null) {
    // 这是用户**显式**要求用服务端版本覆盖草稿。
    fillDetailsFromAuthority(value)
  }
}

/**
 * 归档**不可逆**（后端没有恢复发布），所以详情页与列表一样要一次明确确认：
 * 第一次点击只进入确认态（零请求），确认后才真的发 PATCH。
 */
const confirmingArchive = ref(false)

function targetButtonLabel(target: CourseStatusTarget): string {
  if (target === 'archived') {
    return confirmingArchive.value ? '确认归档' : '归档…'
  }
  return courseTargetLabel(target)
}

function onTargetClick(target: CourseStatusTarget): void {
  if (target === 'archived' && !confirmingArchive.value) {
    confirmingArchive.value = true
    return
  }
  confirmingArchive.value = false
  void onStatus(target)
}

async function onStatus(target: CourseStatusTarget): Promise<void> {
  const current = course.state.data
  if (current === null || savingDetails.value) {
    return
  }
  const ticket = guard.begin()
  if (ticket === null) {
    return
  }
  detailsNotice.value = ''
  detailsError.value = ''
  savingDetails.value = true
  try {
    const updated = await coursesApi.updateCourseStatus(current.id, target, ticket.scope)
    if (!guard.settled(ticket)) {
      return
    }
    course.setData(updated)
    detailsNotice.value = `课程已${target === 'published' ? '发布' : '归档'}。`
  } catch (error) {
    if (!guard.settled(ticket)) {
      return
    }
    detailsError.value = messageForApiError(error)
  } finally {
    if (guard.settled(ticket)) {
      savingDetails.value = false
    }
  }
}

// ————— 新建课时 —————
const lessonForm = reactive({
  title: '',
  position: '',
  description: '',
  videoUrl: '',
  duration: '',
})
const lessonErrors = reactive({ title: '', position: '', duration: '' })
const creatingLesson = ref(false)
const lessonNotice = ref('')
const lessonError = ref('')

function nextPosition(): string {
  const max = lessonItems.value.reduce((acc, lesson) => Math.max(acc, lesson.position), 0)
  return String(max + 1)
}

watch(
  () => lessonItems.value.length,
  () => {
    if (lessonForm.position.trim() === '') {
      lessonForm.position = nextPosition()
    }
  },
  { immediate: true },
)

function validateLessonForm(): boolean {
  const title = validateTitle(lessonForm.title)
  const position = validatePosition(lessonForm.position)
  const duration = validateDuration(lessonForm.duration)
  lessonErrors.title = title.ok ? '' : title.message
  lessonErrors.position = position.ok ? '' : position.message
  lessonErrors.duration = duration.ok ? '' : duration.message
  return title.ok && position.ok && duration.ok
}

async function onCreateLesson(): Promise<void> {
  if (creatingLesson.value || !validateLessonForm()) {
    return
  }
  const ticket = guard.begin()
  if (ticket === null) {
    return
  }
  lessonNotice.value = ''
  lessonError.value = ''
  creatingLesson.value = true
  const durationText = lessonForm.duration.trim()
  try {
    const created = await coursesApi.createLesson(
      courseId.value,
      {
        title: lessonForm.title.trim(),
        position: Number.parseInt(lessonForm.position.trim(), 10),
        description:
          lessonForm.description.trim() === '' ? undefined : lessonForm.description.trim(),
        videoUrl: lessonForm.videoUrl.trim() === '' ? undefined : lessonForm.videoUrl.trim(),
        durationSeconds: durationText === '' ? undefined : Number.parseInt(durationText, 10),
      },
      ticket.scope,
    )
    if (!guard.settled(ticket)) {
      return
    }
    const current = lessons.state.data
    lessons.setData(
      current === null
        ? { items: [created] }
        : { items: [...current.items, created].sort((a, b) => a.position - b.position) },
    )
    lessonForm.title = ''
    lessonForm.description = ''
    lessonForm.videoUrl = ''
    lessonForm.duration = ''
    lessonForm.position = nextPosition()
    lessonNotice.value = `课时已创建（第 ${created.position} 节）。`
  } catch (error) {
    if (!guard.settled(ticket)) {
      return
    }
    lessonError.value = messageForApiError(error)
    if (error instanceof ApiError && error.code === ApiCode.lessonPositionConflict) {
      await lessons.load()
      lessonForm.position = nextPosition()
    }
  } finally {
    if (guard.settled(ticket)) {
      creatingLesson.value = false
    }
  }
}

// ————— 新建作业 —————
const assignmentForm = reactive({ title: '', description: '', dueAt: '', maxScore: '' })
const assignmentErrors = reactive({ title: '', maxScore: '', dueAt: '' })
const creatingAssignment = ref(false)
const assignmentNotice = ref('')
const assignmentError = ref('')

function validateAssignmentForm(): boolean {
  const title = validateTitle(assignmentForm.title)
  const maxScore = validateMaxScore(assignmentForm.maxScore)
  // 与编辑页同一口径：非空但非法的截止时间**零写请求**，
  // 绝不能退化成「不设截止时间」（那等于把用户的输入悄悄丢掉）。
  const due = validateDueAt(assignmentForm.dueAt)
  assignmentErrors.title = title.ok ? '' : title.message
  assignmentErrors.maxScore = maxScore.ok ? '' : maxScore.message
  assignmentErrors.dueAt = due.ok ? '' : due.message
  return title.ok && maxScore.ok && due.ok
}

async function onCreateAssignment(): Promise<void> {
  if (creatingAssignment.value || !validateAssignmentForm()) {
    return
  }
  const ticket = guard.begin()
  if (ticket === null) {
    return
  }
  assignmentNotice.value = ''
  assignmentError.value = ''
  creatingAssignment.value = true
  const due = localInputToRfc3339(assignmentForm.dueAt)
  try {
    const created = await assignmentsApi.createAssignment(
      courseId.value,
      {
        title: assignmentForm.title.trim(),
        description:
          assignmentForm.description.trim() === '' ? undefined : assignmentForm.description.trim(),
        dueAt: due,
        maxScore:
          assignmentForm.maxScore.trim() === '' ? undefined : assignmentForm.maxScore.trim(),
      },
      ticket.scope,
    )
    if (!guard.settled(ticket)) {
      return
    }
    const current = assignments.state.data
    assignments.setData(
      current === null
        ? { items: [created], limit: ASSIGNMENT_PAGE_SIZE, offset: 0 }
        : { ...current, items: [created, ...current.items] },
    )
    assignmentForm.title = ''
    assignmentForm.description = ''
    assignmentForm.dueAt = ''
    assignmentForm.maxScore = ''
    assignmentNotice.value = '作业已创建（草稿）。发布之后学生才能提交。'
  } catch (error) {
    if (!guard.settled(ticket)) {
      return
    }
    assignmentError.value = messageForApiError(error)
  } finally {
    if (guard.settled(ticket)) {
      creatingAssignment.value = false
    }
  }
}

onUnmounted(() => {
  course.dispose()
  lessons.dispose()
  assignments.dispose()
  guard.dispose()
})

async function loadPage(): Promise<void> {
  const key = courseId.value
  await Promise.all([course.load(), lessons.load(), assignments.load()])
  if (courseId.value !== key) {
    return
  }
}

/** 课程内作业列表翻页（这类接口只有 limit/offset）。 */
async function changeAssignmentOffset(next: number): Promise<void> {
  assignmentOffset.value = next
  await assignments.load()
}

/**
 * 参数化路由切换：同一个组件实例被复用，必须把上一门课的资源、选择、
 * 表单、确认态与在途回执整体作废，再按新的 courseId 加载。
 */
watch(courseId, async (next, previous) => {
  if (previous === undefined || next === previous) {
    return
  }
  course.reset()
  lessons.reset()
  assignments.reset()
  assignmentOffset.value = 0
  conflict.value = false
  detailsError.value = ''
  detailsNotice.value = ''
  lessonNotice.value = ''
  lessonError.value = ''
  assignmentNotice.value = ''
  assignmentError.value = ''
  confirmingArchive.value = false
  detailsDirty.value = false
  lessonForm.title = ''
  lessonForm.description = ''
  lessonForm.videoUrl = ''
  lessonForm.duration = ''
  lessonForm.position = ''
  assignmentForm.title = ''
  assignmentForm.description = ''
  assignmentForm.dueAt = ''
  assignmentForm.maxScore = ''
  await loadPage()
})

void loadPage()
</script>

<template>
  <section>
    <p class="page-subtitle"><RouterLink to="/app/teaching">← 返回教学管理</RouterLink></p>

    <StateBlock v-if="!isTeacher" variant="forbidden" title="课程维护面向教师账号" />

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
          <span class="field-hint">并发令牌 updated_at：{{ course.state.data.updatedAtRaw }}</span>
        </p>

        <p v-if="detailsNotice !== ''" class="notice-bar notice-bar--info" role="status">
          {{ detailsNotice }}
        </p>
        <p v-if="detailsError !== ''" class="notice-bar notice-bar--warning" role="alert">
          {{ detailsError }}
        </p>

        <div v-if="conflict" class="card conflict-card">
          <h2 class="card__title">课程资料已被改动</h2>
          <p class="field-hint">
            你的编辑草稿还在。服务端版本与你读到的不同，已停止保存。请先重新读取权威资料，
            再决定是否把你的改动重新应用一遍。
          </p>
          <div class="form-actions">
            <el-button size="small" type="primary" @click="rereadAuthoritative"
              >重新读取权威资料</el-button
            >
          </div>
        </div>

        <div class="card">
          <h2 class="card__title">课程资料</h2>
          <p v-if="!editable" class="field-hint">课程已归档，不能再修改资料。</p>
          <form class="form-grid" novalidate @submit.prevent="onSaveDetails">
            <label class="field">
              <span class="field__label">标题</span>
              <el-input v-model="editForm.title" :disabled="!editable" />
            </label>
            <p v-if="editErrors.title !== ''" class="field-error">{{ editErrors.title }}</p>

            <label class="field">
              <span class="field__label">简介（清空会保存为空）</span>
              <el-input
                v-model="editForm.description"
                type="textarea"
                :rows="3"
                :disabled="!editable"
              />
            </label>

            <label class="field">
              <span class="field__label">容量（清空表示不限人数）</span>
              <el-input v-model="editForm.capacity" :disabled="!editable" />
            </label>
            <p v-if="editErrors.capacity !== ''" class="field-error">{{ editErrors.capacity }}</p>

            <div class="form-actions">
              <el-button
                type="primary"
                native-type="submit"
                :loading="savingDetails"
                :disabled="!editable || savingDetails"
              >
                保存资料
              </el-button>
              <el-button
                v-for="target in allowedCourseTargets(course.state.data.status)"
                :key="target"
                size="small"
                :loading="savingDetails"
                :disabled="savingDetails"
                @click="onTargetClick(target)"
              >
                {{ targetButtonLabel(target) }}
              </el-button>
            </div>
          </form>
        </div>

        <div class="card">
          <h2 class="card__title">课时（{{ lessonItems.length }}）</h2>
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
          <template v-else>
            <p v-if="lessonItems.length === 0" class="field-hint">还没有课时。</p>
            <ol v-else class="lesson-list">
              <li v-for="lesson in lessonItems" :key="lesson.id" class="lesson-list__row">
                <span class="lesson-list__pos">#{{ lesson.position }}</span>
                <div>
                  <strong>{{ lesson.title }}</strong>
                  <p v-if="lesson.description !== null" class="field-hint">
                    {{ lesson.description }}
                  </p>
                  <p class="field-hint">
                    时长：{{
                      lesson.durationSeconds === null ? '未设置' : `${lesson.durationSeconds} 秒`
                    }}
                  </p>
                  <SafeVideoLink :url="lesson.videoUrl" />
                </div>
              </li>
            </ol>

            <hr class="divider" />
            <h3 class="card__title">添加课时</h3>
            <p v-if="!lessonCreatable" class="field-hint">课程已归档，不能再添加课时。</p>
            <form class="form-grid" novalidate @submit.prevent="onCreateLesson">
              <label class="field">
                <span class="field__label">课时标题</span>
                <el-input v-model="lessonForm.title" :disabled="!lessonCreatable" />
              </label>
              <p v-if="lessonErrors.title !== ''" class="field-error">{{ lessonErrors.title }}</p>

              <label class="field">
                <span class="field__label">序号（正整数，同课程不可重复）</span>
                <el-input v-model="lessonForm.position" :disabled="!lessonCreatable" />
              </label>
              <p v-if="lessonErrors.position !== ''" class="field-error">
                {{ lessonErrors.position }}
              </p>

              <label class="field">
                <span class="field__label">描述（可空）</span>
                <el-input
                  v-model="lessonForm.description"
                  type="textarea"
                  :rows="2"
                  :disabled="!lessonCreatable"
                />
              </label>

              <label class="field">
                <span class="field__label">视频地址（可空，仅 http/https 会渲染成可点链接）</span>
                <el-input v-model="lessonForm.videoUrl" :disabled="!lessonCreatable" />
              </label>

              <label class="field">
                <span class="field__label">时长（秒，可空）</span>
                <el-input v-model="lessonForm.duration" :disabled="!lessonCreatable" />
              </label>
              <p v-if="lessonErrors.duration !== ''" class="field-error">
                {{ lessonErrors.duration }}
              </p>

              <div class="form-actions">
                <el-button
                  type="primary"
                  native-type="submit"
                  :loading="creatingLesson"
                  :disabled="!lessonCreatable || creatingLesson"
                >
                  添加课时
                </el-button>
              </div>
            </form>
            <p v-if="lessonNotice !== ''" class="notice-bar notice-bar--info" role="status">
              {{ lessonNotice }}
            </p>
            <p v-if="lessonError !== ''" class="notice-bar notice-bar--warning" role="alert">
              {{ lessonError }}
            </p>
          </template>
        </div>

        <div class="card">
          <h2 class="card__title">作业（{{ assignmentItems.length }}）</h2>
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
          <template v-else>
            <p v-if="assignmentItems.length === 0" class="field-hint">还没有作业。</p>
            <ul v-else class="plain-list">
              <li v-for="assignment in assignmentItems" :key="assignment.id">
                <RouterLink :to="`/app/teaching/assignments/${assignment.id}`">{{
                  assignment.title
                }}</RouterLink>
                <span class="tag">{{ assignmentStatusLabel(assignment.status) }}</span>
                <span class="field-hint">
                  v{{ assignment.version }}
                  <template v-if="assignment.dueAt !== null"
                    >· 截止 {{ formatDateTime(assignment.dueAt) }}</template
                  >
                  <template v-if="assignment.maxScore !== null"
                    >· 满分 {{ assignment.maxScore }}</template
                  >
                  <template v-else>· 未设满分（只能评语）</template>
                </span>
              </li>
            </ul>

            <!-- 课程内作业列表只有 limit/offset：用有界上一页/下一页，不伪造总数。 -->
            <OffsetPager
              :offset="assignmentOffset"
              :limit="ASSIGNMENT_PAGE_SIZE"
              :count="assignmentItems.length"
              :loading="assignments.state.loading"
              @change="changeAssignmentOffset"
            />

            <hr class="divider" />
            <h3 class="card__title">新建作业</h3>
            <form class="form-grid" novalidate @submit.prevent="onCreateAssignment">
              <label class="field">
                <span class="field__label">作业标题</span>
                <el-input v-model="assignmentForm.title" />
              </label>
              <p v-if="assignmentErrors.title !== ''" class="field-error">
                {{ assignmentErrors.title }}
              </p>

              <label class="field">
                <span class="field__label">说明（可空）</span>
                <el-input v-model="assignmentForm.description" type="textarea" :rows="2" />
              </label>

              <label class="field">
                <span class="field__label">截止时间（本地时间，可空）</span>
                <el-input v-model="assignmentForm.dueAt" placeholder="2026-10-20T18:00" />
              </label>

              <label class="field">
                <span class="field__label">满分（可空；不填表示只能写评语）</span>
                <el-input v-model="assignmentForm.maxScore" placeholder="例如 100" />
              </label>
              <p v-if="assignmentErrors.maxScore !== ''" class="field-error">
                {{ assignmentErrors.maxScore }}
              </p>
              <p v-if="assignmentErrors.dueAt !== ''" class="field-error">
                {{ assignmentErrors.dueAt }}
              </p>

              <div class="form-actions">
                <el-button
                  type="primary"
                  native-type="submit"
                  :loading="creatingAssignment"
                  :disabled="creatingAssignment"
                >
                  创建作业（草稿）
                </el-button>
              </div>
            </form>
            <p v-if="assignmentNotice !== ''" class="notice-bar notice-bar--info" role="status">
              {{ assignmentNotice }}
            </p>
            <p v-if="assignmentError !== ''" class="notice-bar notice-bar--warning" role="alert">
              {{ assignmentError }}
            </p>
          </template>
        </div>
      </template>
    </template>
  </section>
</template>
