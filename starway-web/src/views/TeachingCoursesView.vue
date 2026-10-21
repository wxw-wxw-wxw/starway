<script setup lang="ts">
import { computed, onUnmounted, reactive, ref } from 'vue'

import { allowedCourseTargets, courseStatusLabel, courseTargetLabel } from '@/api/courses/enums'
import type { CourseStatusTarget } from '@/api/courses/enums'
import { createCoursesApi } from '@/api/courses/coursesApi'
import { validateCapacity, validateTitle } from '@/api/courses/formRules'
import { ApiError, ApiCode, messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource, createWriteGuard } from '@/courses/resource'
import { formatDateTime } from '@/utils/format'

const PAGE_SIZE = 20

const session = useSession()
const api = createCoursesApi(session)
const offset = ref(0)
const writeGuard = createWriteGuard(session)

/** 教师自己的课程（`/courses/mine` 只对 teacher 开放，管理员也会 403）。 */
const courses = createResource(
  session,
  (scope) => api.listOwnCourses({ limit: PAGE_SIZE, offset: offset.value }, scope),
  messageForApiError,
)

const items = computed(() => courses.state.data?.items ?? [])
const isTeacher = computed(() => session.state.user?.role === 'teacher')

const form = reactive({ title: '', description: '', capacity: '' })
const formErrors = reactive({ title: '', capacity: '' })
const creating = ref(false)
const createNotice = ref('')
const createError = ref('')

const busyCourseId = ref<string | null>(null)
const rowNotice = reactive<Record<string, string>>({})
const rowError = reactive<Record<string, string>>({})
const confirmingArchive = ref<string | null>(null)

onUnmounted(() => {
  courses.dispose()
  writeGuard.dispose()
})

void courses.load()

async function changeOffset(next: number): Promise<void> {
  offset.value = next
  await courses.load()
}

function validateForm(): boolean {
  const title = validateTitle(form.title)
  const capacity = validateCapacity(form.capacity)
  formErrors.title = title.ok ? '' : title.message
  formErrors.capacity = capacity.ok ? '' : capacity.message
  return title.ok && capacity.ok
}

async function onCreate(): Promise<void> {
  if (creating.value || !writeGuard.isCurrent() || !validateForm()) {
    return
  }
  createNotice.value = ''
  createError.value = ''
  creating.value = true
  const scope = writeGuard.scope
  const capacityText = form.capacity.trim()
  try {
    const created = await api.createCourse(
      {
        title: form.title.trim(),
        description: form.description.trim() === '' ? undefined : form.description.trim(),
        capacity: capacityText === '' ? undefined : Number.parseInt(capacityText, 10),
      },
      scope,
    )
    if (!writeGuard.isCurrent()) {
      return
    }
    // 采纳权威回执：新课程直接进列表第一页，不靠本地猜测。
    const current = courses.state.data
    courses.setData(
      current === null
        ? { items: [created], limit: PAGE_SIZE, offset: 0 }
        : { ...current, items: [created, ...current.items] },
    )
    form.title = ''
    form.description = ''
    form.capacity = ''
    createNotice.value = '课程已创建（草稿）。发布之后学生才能在课程广场看到它。'
  } catch (error) {
    if (!writeGuard.isCurrent()) {
      return
    }
    createError.value = messageForApiError(error)
  } finally {
    if (writeGuard.isCurrent()) {
      creating.value = false
    }
  }
}

function targetButtonLabel(courseId: string, target: CourseStatusTarget): string {
  if (target === 'archived') {
    return confirmingArchive.value === courseId ? '确认归档' : '归档…'
  }
  return courseTargetLabel(target)
}

/**
 * 归档是**不可逆**的（后端没有恢复发布），所以要一次明确确认；
 * 发布是幂等的普通动作，直接执行。确认态挂在每行上，不跨行串。
 */
function onTargetClick(courseId: string, target: CourseStatusTarget): void {
  if (target === 'archived' && confirmingArchive.value !== courseId) {
    confirmingArchive.value = courseId
    return
  }
  void changeStatus(courseId, target)
}

async function changeStatus(courseId: string, target: CourseStatusTarget): Promise<void> {
  if (busyCourseId.value !== null || !writeGuard.isCurrent()) {
    return
  }
  rowNotice[courseId] = ''
  rowError[courseId] = ''
  confirmingArchive.value = null
  busyCourseId.value = courseId
  const scope = writeGuard.scope
  try {
    const updated = await api.updateCourseStatus(courseId, target, scope)
    if (!writeGuard.isCurrent()) {
      return
    }
    const current = courses.state.data
    if (current !== null) {
      courses.setData({
        ...current,
        items: current.items.map((item) => (item.id === updated.id ? updated : item)),
      })
      rowNotice[courseId] = `已${target === 'published' ? '发布' : '归档'}。`
    }
  } catch (error) {
    if (!writeGuard.isCurrent()) {
      return
    }
    rowError[courseId] = messageForApiError(error)
    if (error instanceof ApiError && error.code === ApiCode.courseStatusConflict) {
      // 状态已被别处改过：以服务端为准重新读，而不是拿本地状态继续猜。
      await courses.load()
    } else {
      await courses.load()
    }
  } finally {
    if (writeGuard.isCurrent()) {
      busyCourseId.value = null
    }
  }
}
</script>

<template>
  <section>
    <h1 class="page-title">教学管理</h1>
    <p class="page-subtitle">
      这里管理你自己创建的课程：创建、发布、归档，以及进入课程维护课时与作业。
    </p>

    <StateBlock v-if="!isTeacher" variant="forbidden" title="教学管理面向教师账号">
      <p class="field-hint">
        学生请用左侧的「课程广场」「我的课程」；管理员账号没有创建课程的权限（后端会拒绝）。
      </p>
    </StateBlock>

    <template v-else>
      <div class="card">
        <h2 class="card__title">创建课程</h2>
        <form class="form-grid" novalidate @submit.prevent="onCreate">
          <label class="field">
            <span class="field__label">课程标题（必填，最多 120 字）</span>
            <el-input v-model="form.title" placeholder="例如：高一物理 · 运动学" />
          </label>
          <p v-if="formErrors.title !== ''" class="field-error">{{ formErrors.title }}</p>

          <label class="field">
            <span class="field__label">课程简介（可空）</span>
            <el-input
              v-model="form.description"
              type="textarea"
              :rows="2"
              placeholder="这门课讲什么"
            />
          </label>

          <label class="field">
            <span class="field__label">容量（可空；不填表示不限人数）</span>
            <el-input v-model="form.capacity" placeholder="例如 30" />
          </label>
          <p v-if="formErrors.capacity !== ''" class="field-error">{{ formErrors.capacity }}</p>

          <div class="form-actions">
            <el-button type="primary" native-type="submit" :loading="creating" :disabled="creating">
              创建课程（草稿）
            </el-button>
          </div>
        </form>
        <p v-if="createNotice !== ''" class="notice-bar notice-bar--info" role="status">
          {{ createNotice }}
        </p>
        <p v-if="createError !== ''" class="notice-bar notice-bar--warning" role="alert">
          {{ createError }}
        </p>
      </div>

      <div class="card">
        <h2 class="card__title">我的课程</h2>
        <StateBlock
          v-if="courses.state.loading && courses.state.data === null"
          variant="loading"
          title="正在读取课程…"
        />
        <StateBlock
          v-else-if="courses.state.error !== ''"
          variant="error"
          title="课程列表读取失败"
          :description="courses.state.error"
        >
          <el-button size="small" @click="courses.load">重试</el-button>
        </StateBlock>
        <StateBlock
          v-else-if="items.length === 0"
          variant="empty"
          title="你还没有创建课程"
          description="用上面的表单创建第一门课程，发布后学生就能选课。"
        />

        <template v-else>
          <ul class="plain-list course-list">
            <li v-for="course in items" :key="course.id" class="course-list__item">
              <div class="course-list__head">
                <h2 class="course-list__title">{{ course.title }}</h2>
                <span class="tag">{{ courseStatusLabel(course.status) }}</span>
              </div>
              <p class="course-list__meta">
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
                <RouterLink :to="`/app/teaching/courses/${course.id}`">
                  <el-button size="small">课程详情</el-button>
                </RouterLink>
                <el-button
                  v-for="target in allowedCourseTargets(course.status)"
                  :key="target"
                  size="small"
                  :type="target === 'published' ? 'primary' : 'default'"
                  :loading="busyCourseId === course.id"
                  :disabled="busyCourseId !== null"
                  @click="onTargetClick(course.id, target)"
                >
                  {{ targetButtonLabel(course.id, target) }}
                </el-button>
                <span v-if="course.status === 'archived'" class="field-hint"
                  >已归档课程不能恢复发布。</span
                >
              </div>
            </li>
          </ul>

          <OffsetPager
            :offset="offset"
            :limit="PAGE_SIZE"
            :count="items.length"
            :loading="courses.state.loading"
            @change="changeOffset"
          />
        </template>
      </div>
    </template>
  </section>
</template>
