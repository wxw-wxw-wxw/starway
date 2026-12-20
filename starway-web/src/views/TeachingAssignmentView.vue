<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import { createAssignmentsApi } from '@/api/assignments/assignmentsApi'
import {
  allowedAssignmentTargets,
  assignmentStatusLabel,
  assignmentTargetLabel,
  attemptStatusLabel,
  canEditAssignment,
  isGradable,
} from '@/api/assignments/enums'
import type { AssignmentStatusTarget } from '@/api/assignments/enums'
import type { ManagedAttemptDetail } from '@/api/assignments/parse'
import {
  localInputToRfc3339,
  rfc3339ToLocalInput,
  validateDueAt,
  validateFeedback,
  validateMaxScore,
  validateScore,
  validateTitle,
} from '@/api/courses/formRules'
import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource } from '@/courses/resource'
import { createPendingRegistry } from '@/courses/pendingOps'
import { createResourceGuard } from '@/courses/resourceGuard'
import { createAttachmentDownloader } from '@/submissions/download'
import { publishResultMessage } from '@/submissions/grades'
import { formatDateTime } from '@/utils/format'

const PAGE_SIZE = 20
/** 某一名学生历次记录的页大小；这类接口带权威 total/has_more。 */
const ATTEMPT_PAGE_SIZE = 20

const route = useRoute()
const session = useSession()
const api = createAssignmentsApi(session)
const downloader = createAttachmentDownloader(session, api, messageForApiError)

const assignmentId = computed(() => String(route.params.assignmentId ?? ''))
const isTeacher = computed(() => session.state.user?.role === 'teacher')
const offset = ref(0)
const selectedSubmissionId = ref<string | null>(null)
const selectedAttemptId = ref<string | null>(null)
const attemptOffset = ref(0)

/**
 * 两级页面身份，按**动作实际所属资源**划分：
 * - `assignmentGuard`：作业级动作（编辑资料、改状态、发布成绩）—— 切学生不该把它们作废；
 * - `selectionGuard`：选择级动作（评分）—— 换学生/换次数必须让旧回执作废。
 * 只看 scope 不够：页内切换不离页，作用域一直当前，旧回执会写进新表单。
 */
const selectionKey = computed(
  () =>
    `${assignmentId.value}:${selectedSubmissionId.value ?? ''}:${selectedAttemptId.value ?? ''}`,
)
const assignmentGuard = createResourceGuard(session)
const selectionGuard = createResourceGuard(session)

watch(
  () => assignmentId.value,
  (key) => assignmentGuard.setKey(key),
  { immediate: true },
)
watch(selectionKey, (key) => selectionGuard.setKey(key), { immediate: true })

const assignment = createResource(
  session,
  (scope) => api.getAssignment(assignmentId.value, scope),
  messageForApiError,
)
const submissions = createResource(
  session,
  (scope) =>
    api.listManagedSubmissions(
      assignmentId.value,
      { limit: PAGE_SIZE, offset: offset.value },
      scope,
    ),
  messageForApiError,
)
const attempts = createResource(
  session,
  (scope) => {
    const submissionId = selectedSubmissionId.value
    if (submissionId === null) {
      return Promise.resolve(null)
    }
    return api.getSubmissionAttempts(
      submissionId,
      { limit: ATTEMPT_PAGE_SIZE, offset: attemptOffset.value },
      scope,
    )
  },
  messageForApiError,
)
const detail = createResource(
  session,
  (scope) => {
    const attemptId = selectedAttemptId.value
    if (attemptId === null) {
      return Promise.resolve(null)
    }
    return api.getAttempt(attemptId, scope)
  },
  messageForApiError,
)

const submissionItems = computed(() => submissions.state.data?.items ?? [])
const attemptItems = computed(() => attempts.state.data?.attempts ?? [])
const hasMoreAttempts = computed(() => attempts.state.data?.hasMore ?? false)
const attemptsTotal = computed(() => attempts.state.data?.total)
const canGrade = computed(
  () => gradable.value && selectedIsLatest.value && detailResolved.value && !grading.value,
)
const gradable = computed(
  () => assignment.state.data !== null && isGradable(assignment.state.data.status),
)

/**
 * 后端按 `attempt_number DESC` 返回历次记录（**最新在前**），
 * 所以「哪一次是最新」绝不能按数组位置猜：一律比 `latest_attempt_number`。
 * 猜错位置的后果很具体 —— 会给旧次数评分，后端直接 409 submission_grade_conflict。
 */
const latestAttemptNumber = computed(() => attempts.state.data?.latestAttemptNumber ?? null)
const selectedAttempt = computed(
  () => attemptItems.value.find((attempt) => attempt.id === selectedAttemptId.value) ?? null,
)
const selectedIsLatest = computed(() => {
  const attempt = selectedAttempt.value
  return (
    attempt !== null &&
    latestAttemptNumber.value !== null &&
    attempt.attemptNumber === latestAttemptNumber.value
  )
})

// ————— 作业编辑（只有草稿能改） —————
const editForm = reactive({ title: '', description: '', dueAt: '', maxScore: '' })
const editError = ref('')
const editNotice = ref('')
/**
 * pending 归属：记录**哪个资源**正在写。旧任务的 finally 只结算自己的标记，
 * 因此既不会把新资源锁住，也不会清掉新资源刚开始的那次写。
 */
const savingEdit = computed(() => pendingOps.isPending(`edit:${assignmentId.value}`))
/** 409 之后进入的受控状态：草稿原样保留，等用户显式决定重载还是继续编辑。 */
const editConflict = ref(false)

/**
 * 编辑表单同样用**快照**判断「用户改过没有」：后台读回（状态变更、并发刷新）
 * 不能静默清掉用户正在写的草稿；换作业（另一份资源）才无条件重填。
 */
let lastEditFilled = {
  assignmentId: '',
  title: '',
  description: '',
  dueAt: '',
  maxScore: '',
}

function fillEditFormFrom(value: {
  id: string
  title: string
  description: string | null
  dueAt: string | null
  maxScore: string | null
}): void {
  editForm.title = value.title
  editForm.description = value.description ?? ''
  editForm.dueAt = rfc3339ToLocalInput(value.dueAt)
  editForm.maxScore = value.maxScore ?? ''
  lastEditFilled = {
    assignmentId: value.id,
    title: editForm.title,
    description: editForm.description,
    dueAt: editForm.dueAt,
    maxScore: editForm.maxScore,
  }
}

watch(
  () => assignment.state.data,
  (value) => {
    if (value === null) {
      return
    }
    const untouched =
      editForm.title === lastEditFilled.title &&
      editForm.description === lastEditFilled.description &&
      editForm.dueAt === lastEditFilled.dueAt &&
      editForm.maxScore === lastEditFilled.maxScore
    const differentAssignment = value.id !== lastEditFilled.assignmentId
    if (!untouched && !differentAssignment) {
      return
    }
    fillEditFormFrom(value)
  },
  { immediate: true },
)

/**
 * 用户显式要求「用服务端最新版本覆盖表单」：真的去读一次权威事实，
 * 采纳最新内容与版本号；读取失败就保留草稿与冲突态，不声称已重载。
 */
async function reloadEditFormFromAuthority(): Promise<void> {
  editError.value = ''
  editNotice.value = ''
  await assignment.load()
  if (assignment.state.error !== '') {
    editError.value = '重新读取失败：' + assignment.state.error + '。你的草稿与冲突状态都保留着。'
    return
  }
  const value = assignment.state.data
  if (value === null) {
    editError.value = '重新读取没有返回内容，草稿与冲突状态都保留着。'
    return
  }
  // 这是**显式**覆盖：用户要求用权威值替换草稿。
  fillEditFormFrom(value)
  editConflict.value = false
  editNotice.value = '已重新读取服务端最新版本（v' + value.version + '），表单已用权威值填充。'
}

/**
 * 只提交**用户真正改过**的字段：
 * 未改的字段一律省略，服务端保留权威值（否则会把带微秒的截止时间截成分钟）。
 * 空字符串表示用户明确清空 → 发 null。
 */
function changedEditBody(current: {
  title: string
  description: string | null
  dueAt: string | null
  maxScore: string | null
}) {
  const body: {
    expectedVersion?: number
    title?: string
    description?: string | null
    dueAt?: string | null
    maxScore?: string | null
  } = {}
  const titleText = editForm.title.trim()
  if (titleText !== current.title) {
    body.title = titleText
  }
  const descriptionText = editForm.description.trim()
  const nextDescription = descriptionText === '' ? null : descriptionText
  if (nextDescription !== current.description) {
    body.description = nextDescription
  }
  // 截止时间：表单只有**分钟**精度，而权威值是带微秒的字符串，
  // 所以必须按同一精度比较：把权威值也转成表单格式再比，才判得出「没改过」。
  const formDue = editForm.dueAt.trim()
  if (formDue !== rfc3339ToLocalInput(current.dueAt)) {
    body.dueAt = localInputToRfc3339(formDue) ?? null
  }
  const maxScoreText = editForm.maxScore.trim()
  const nextMaxScore = maxScoreText === '' ? null : maxScoreText
  if (nextMaxScore !== current.maxScore) {
    body.maxScore = nextMaxScore
  }
  return body
}

async function onSaveEdit(): Promise<void> {
  const current = assignment.state.data
  if (current === null || savingEdit.value) {
    return
  }
  const title = validateTitle(editForm.title)
  const maxScore = validateMaxScore(editForm.maxScore)
  // 非空但非法的时间：零写请求（绝不悄悄退化成「清空截止时间」）。
  const due = validateDueAt(editForm.dueAt)
  if (!title.ok) {
    editError.value = title.message
    return
  }
  if (!maxScore.ok) {
    editError.value = maxScore.message
    return
  }
  if (!due.ok) {
    editError.value = due.message
    return
  }
  const body = changedEditBody({
    title: current.title,
    description: current.description,
    dueAt: current.dueAt,
    maxScore: current.maxScore,
  })
  if (Object.keys(body).length === 0) {
    editNotice.value = '没有检测到改动，未发送请求。'
    return
  }
  const ticket = assignmentGuard.begin()
  if (ticket === null) {
    return
  }
  editError.value = ''
  editNotice.value = ''
  const ownKey = `edit:${assignmentId.value}`
  const opId = pendingOps.begin(ownKey)
  try {
    const updated = await api.updateAssignment(
      current.id,
      {
        expectedVersion: current.version,
        ...body,
      },
      ticket.scope,
    )
    if (!assignmentGuard.settled(ticket)) {
      return
    }
    assignment.setData(updated)
    editConflict.value = false
    editNotice.value = `已保存，版本升到 v${updated.version}。`
  } catch (error) {
    if (!assignmentGuard.settled(ticket)) {
      return
    }
    editError.value = messageForApiError(error)
    if (error instanceof ApiError && error.code === ApiCode.assignmentUpdateConflict) {
      // **不**自动重读：自动重读会把用户没保存的草稿直接换掉。
      // 只标记冲突，让用户在「保留草稿」和「显式重读权威」之间自己选。
      editConflict.value = true
    }
  } finally {
    pendingOps.end(ownKey, opId)
  }
}

async function onStatus(target: AssignmentStatusTarget): Promise<void> {
  const current = assignment.state.data
  if (current === null || savingEdit.value) {
    return
  }
  const ticket = assignmentGuard.begin()
  if (ticket === null) {
    return
  }
  editError.value = ''
  editNotice.value = ''
  const ownKey = `edit:${assignmentId.value}`
  const opId = pendingOps.begin(ownKey)
  try {
    const updated = await api.updateAssignmentStatus(
      current.id,
      { expectedVersion: current.version, status: target },
      ticket.scope,
    )
    if (!assignmentGuard.settled(ticket)) {
      return
    }
    assignment.setData(updated)
    editNotice.value = `作业已${target === 'published' ? '发布' : '关闭'}（v${updated.version}）。`
  } catch (error) {
    if (!assignmentGuard.settled(ticket)) {
      return
    }
    editError.value = messageForApiError(error)
    if (error instanceof ApiError && error.code === ApiCode.assignmentStatusConflict) {
      // 状态冲突只重读权威状态；编辑草稿由用户显式决定是否重载。
      await assignment.load()
    }
  } finally {
    pendingOps.end(ownKey, opId)
  }
}

// ————— 评分 —————
const gradeForm = reactive({ score: '', feedback: '' })
const gradeError = ref('')
const gradeNotice = ref('')
/** 在途写的登记：按操作票据记账（作业级与选择级用不同前缀，互不牵连）。 */
const pendingOps = createPendingRegistry()

const grading = computed(() => pendingOps.isPending(`grade:${selectionKey.value}`))
/**
 * 当前选中的次数是否已有**权威详情**：由被接纳的资源状态推导，
 * 而不是由 loader 在 await 之后写共享标志（迟到的旧读取会替新选择开门）。
 */
const detailResolved = computed(() => detail.state.loaded && detail.state.error === '')
const gradeConflict = ref(false)

/**
 * 评分表单用**快照**判断「用户改过没有」，而不是布尔脏标记：
 * 布尔标记会被「我们用权威值清空/填充表单」这个动作本身置脏，于是新选择的表单永远填不上。
 *
 * 规则：
 * - 表单仍等于我们上次写入的权威值（没动过）→ 可以刷新；
 * - 数据属于**另一个次数**（显式换选择）→ 必须重填；
 * - 两者都不是（用户改过、且还是同一次次数）→ 保持在写的内容，不静默覆盖。
 */
let lastFilled = { attemptId: '', score: '', feedback: '' }

function fillGradeForm(value: {
  attempt: { id: string; score: string | null; feedback: string | null }
}): void {
  gradeForm.score = value.attempt.score ?? ''
  gradeForm.feedback = value.attempt.feedback ?? ''
  lastFilled = {
    attemptId: value.attempt.id,
    score: gradeForm.score,
    feedback: gradeForm.feedback,
  }
}

watch(
  () => detail.state.data,
  (value) => {
    if (value === null) {
      gradeForm.score = ''
      gradeForm.feedback = ''
      lastFilled = { attemptId: '', score: '', feedback: '' }
      return
    }
    const untouched =
      gradeForm.score === lastFilled.score && gradeForm.feedback === lastFilled.feedback
    const differentAttempt = value.attempt.id !== lastFilled.attemptId
    if (!untouched && !differentAttempt) {
      return
    }
    fillGradeForm(value)
    gradeConflict.value = false
    gradeError.value = ''
    // 刻意**不**在这里清「已保存评分」：保存成功本身会触发这次 watch，
    // 在这里清掉就等于成功提示永远不会出现。清理由「换一次提交/次数」负责。
  },
  { immediate: true },
)

function acceptGradedAttempt(updated: ManagedAttemptDetail): void {
  const history = attempts.state.data
  if (history?.id === updated.submission.id) {
    attempts.setData({
      ...history,
      attempts: history.attempts.map((attempt) =>
        attempt.id === updated.attempt.id && attempt.version <= updated.attempt.version
          ? updated.attempt
          : attempt,
      ),
    })
  }
  const list = submissions.state.data
  if (list !== null) {
    submissions.setData({
      ...list,
      items: list.items.map((item) =>
        item.submissionId === updated.submission.id &&
        item.latestAttemptId === updated.attempt.id &&
        item.submissionVersion <= updated.submission.version
          ? {
              ...item,
              submissionVersion: updated.submission.version,
              latestAttemptStatus: updated.attempt.status,
              score: updated.attempt.score,
              gradePublished: updated.attempt.gradePublishedAt !== null,
              attachmentCount: updated.attempt.attachments.length,
            }
          : item,
      ),
    })
  }
}

async function onGrade(): Promise<void> {
  const current = detail.state.data
  if (current === null || !canGrade.value) {
    return
  }
  const maxScore = assignment.state.data?.maxScore ?? null
  const score = validateScore(gradeForm.score, maxScore)
  const feedback = validateFeedback(gradeForm.feedback)
  if (!score.ok) {
    gradeError.value = score.message
    return
  }
  if (!feedback.ok) {
    gradeError.value = feedback.message
    return
  }
  const scoreText = gradeForm.score.trim()
  const feedbackText = gradeForm.feedback.trim()
  if (scoreText === '' && feedbackText === '') {
    gradeError.value = '分数与评语至少要填一个。'
    return
  }
  const ticket = selectionGuard.begin()
  if (ticket === null) {
    return
  }
  gradeError.value = ''
  gradeNotice.value = ''
  const ownKey = `grade:${selectionKey.value}`
  const opId = pendingOps.begin(ownKey)
  try {
    const updated = await api.gradeAttempt(
      current.attempt.id,
      {
        // 版本号属于**这一次 attempt**，不是逻辑提交版本。
        expectedVersion: current.attempt.version,
        score: scoreText === '' ? null : scoreText,
        feedback: feedbackText === '' ? null : feedbackText,
      },
      ticket.scope,
    )
    if (!selectionGuard.settled(ticket)) {
      // 已经切到别的学生/次数：这份回执属于上一次选择，整份丢弃。
      return
    }
    fillGradeForm(updated)
    detail.setData(updated)
    acceptGradedAttempt(updated)
    gradeNotice.value = '已保存评分。注意：评分不等于发布，学生此时还看不到。'
  } catch (error) {
    if (!selectionGuard.settled(ticket)) {
      return
    }
    gradeError.value = messageForApiError(error)
    if (error instanceof ApiError && error.code === ApiCode.submissionGradeConflict) {
      // 旧次数不可继续评分：保留草稿，重新读最新次数列表，让用户重新选择。
      gradeConflict.value = true
      await reloadAttempts()
      await submissions.load()
    }
  } finally {
    pendingOps.end(ownKey, opId)
  }
}

// ————— 发布成绩 —————
const publishing = computed(() => pendingOps.isPending(`publish:${assignmentId.value}`))
const publishNotice = ref('')
const publishError = ref('')
const confirmPublish = ref(false)

async function onPublish(): Promise<void> {
  if (!confirmPublish.value) {
    confirmPublish.value = true
    return
  }
  confirmPublish.value = false
  if (publishing.value) {
    return
  }
  const ticket = assignmentGuard.begin()
  if (ticket === null) {
    return
  }
  publishNotice.value = ''
  publishError.value = ''
  const ownKey = `publish:${assignmentId.value}`
  const publishedSelection = selectionKey.value
  const opId = pendingOps.begin(ownKey)
  try {
    const result = await api.publishGrades(assignmentId.value, ticket.scope)
    if (!assignmentGuard.settled(ticket)) {
      return
    }
    // 0 是合法成功：说清楚「没有可发布的次数」，而不是报错或假造数量。
    publishNotice.value = publishResultMessage(result.publishedCount)
    if (selectionKey.value === publishedSelection) {
      gradeNotice.value = ''
    }
    await Promise.all([submissions.load(), attempts.load(), refreshDetail()])
  } catch (error) {
    if (!assignmentGuard.settled(ticket)) {
      return
    }
    publishError.value = messageForApiError(error)
  } finally {
    pendingOps.end(ownKey, opId)
  }
}

async function refreshDetail(): Promise<void> {
  if (selectedAttemptId.value !== null) {
    await detail.load()
  }
}

async function changeOffset(next: number): Promise<void> {
  offset.value = next
  await submissions.load()
}

/** 只重读当前这名学生的历次记录（保持已选的次数页偏移）。 */
async function reloadAttempts(): Promise<void> {
  attempts.reset()
  if (selectedSubmissionId.value !== null) {
    await attempts.load()
  }
}

async function changeAttemptOffset(next: number): Promise<void> {
  attemptOffset.value = next
  await reloadAttempts()
}

async function onSelectSubmission(submissionId: string): Promise<void> {
  selectedSubmissionId.value = submissionId
  selectedAttemptId.value = null
  attemptOffset.value = 0
  // 换一名学生：上一次的详情、提示与错误都不再适用，先把详情清空。
  detail.reset()
  gradeNotice.value = ''
  gradeError.value = ''
  gradeConflict.value = false
  const key = submissionId
  await attempts.load()
  // await 之后确认用户没有又切到别的学生：迟到的旧选择不能重启。
  if (selectedSubmissionId.value !== key) {
    return
  }
  // 默认选中**权威认定的最新次数**（按 attempt_number 找，不按位置）。
  const latest = attemptItems.value.find(
    (attempt) => attempt.attemptNumber === latestAttemptNumber.value,
  )
  if (latest !== undefined) {
    selectedAttemptId.value = latest.id
    await detail.load()
  }
}

async function onSelectAttempt(attemptId: string): Promise<void> {
  selectedAttemptId.value = attemptId
  detail.reset()
  gradeNotice.value = ''
  gradeError.value = ''
  gradeConflict.value = false
  await detail.load()
}

onUnmounted(() => {
  assignment.dispose()
  submissions.dispose()
  attempts.dispose()
  detail.dispose()
  downloader.dispose()
  assignmentGuard.dispose()
  selectionGuard.dispose()
})

async function loadPage(): Promise<void> {
  const key = assignmentId.value
  await Promise.all([assignment.load(), submissions.load()])
  if (assignmentId.value !== key) {
    return
  }
}

void loadPage()

/**
 * 参数化路由切换：同一个组件实例被复用时，必须把上一份作业的资源、
 * 选择、表单与在途回执整体作废，再按新的 assignmentId 加载。
 */
watch(assignmentId, async (next, previous) => {
  if (previous === undefined || next === previous) {
    return
  }
  assignment.reset()
  submissions.reset()
  attempts.reset()
  detail.reset()
  offset.value = 0
  attemptOffset.value = 0
  selectedSubmissionId.value = null
  selectedAttemptId.value = null
  editConflict.value = false
  editError.value = ''
  editNotice.value = ''
  gradeNotice.value = ''
  gradeError.value = ''
  gradeConflict.value = false
  publishNotice.value = ''
  publishError.value = ''
  confirmPublish.value = false
  await loadPage()
})

async function onDownload(attachment: {
  id: string
  originalFilename: string
  contentType: string
  sizeBytes: number
  sha256: string
}): Promise<void> {
  await downloader.download({
    id: attachment.id,
    filename: attachment.originalFilename,
    // 权威元数据一路带到下载边界：按长度事实校验字节，而不是按类型猜。
    expected: {
      contentType: attachment.contentType,
      sizeBytes: attachment.sizeBytes,
      sha256: attachment.sha256,
    },
  })
}
</script>

<template>
  <section>
    <p class="page-subtitle"><RouterLink to="/app/teaching">← 返回教学管理</RouterLink></p>

    <StateBlock v-if="!isTeacher" variant="forbidden" title="作业管理面向教师账号" />

    <template v-else>
      <StateBlock
        v-if="assignment.state.loading && assignment.state.data === null"
        variant="loading"
        title="正在读取作业…"
      />
      <StateBlock
        v-else-if="assignment.state.error !== ''"
        variant="error"
        title="作业读取失败"
        :description="assignment.state.error"
      >
        <el-button size="small" @click="loadPage">重试</el-button>
      </StateBlock>

      <template v-else-if="assignment.state.data !== null">
        <h1 class="page-title">{{ assignment.state.data.title }}</h1>
        <p class="page-subtitle">
          <span class="tag">{{ assignmentStatusLabel(assignment.state.data.status) }}</span>
          <span class="field-hint">
            v{{ assignment.state.data.version }} · 满分：{{
              assignment.state.data.maxScore === null
                ? '未设置（只能评语）'
                : assignment.state.data.maxScore
            }}
            <template v-if="assignment.state.data.dueAt !== null"
              >· 截止 {{ formatDateTime(assignment.state.data.dueAt) }}</template
            >
          </span>
        </p>

        <p v-if="editNotice !== ''" class="notice-bar notice-bar--info" role="status">
          {{ editNotice }}
        </p>
        <p v-if="editError !== ''" class="notice-bar notice-bar--warning" role="alert">
          {{ editError }}
        </p>
        <!-- 409：草稿原样保留。要不要用服务端的新版本覆盖，由用户显式决定。 -->
        <div v-if="editConflict" class="conflict-card">
          <p class="field-hint">
            作业已被其他操作改动：你的编辑草稿原样保留在表单里，没有被覆盖，也没有自动重发。
          </p>
          <div class="form-actions">
            <el-button size="small" type="primary" @click="reloadEditFormFromAuthority">
              用服务端最新版本覆盖表单
            </el-button>
            <el-button size="small" @click="editConflict = false">继续编辑我的草稿</el-button>
          </div>
        </div>

        <div class="card">
          <h2 class="card__title">作业内容与状态</h2>
          <p v-if="!canEditAssignment(assignment.state.data.status)" class="field-hint">
            已发布的作业不能修改内容（后端会拒绝），这里只保留阅读。
          </p>
          <form class="form-grid" novalidate @submit.prevent="onSaveEdit">
            <label class="field">
              <span class="field__label">标题</span>
              <el-input
                v-model="editForm.title"
                :disabled="!canEditAssignment(assignment.state.data.status)"
              />
            </label>
            <label class="field">
              <span class="field__label">说明（清空会保存为空）</span>
              <el-input
                v-model="editForm.description"
                type="textarea"
                :rows="3"
                :disabled="!canEditAssignment(assignment.state.data.status)"
              />
            </label>
            <label class="field">
              <span class="field__label">截止时间（本地时间；清空表示不设）</span>
              <el-input
                v-model="editForm.dueAt"
                :disabled="!canEditAssignment(assignment.state.data.status)"
              />
            </label>
            <label class="field">
              <span class="field__label">满分（清空表示不设满分）</span>
              <el-input
                v-model="editForm.maxScore"
                :disabled="!canEditAssignment(assignment.state.data.status)"
              />
            </label>
            <div class="form-actions">
              <el-button
                type="primary"
                native-type="submit"
                size="small"
                :loading="savingEdit"
                :disabled="!canEditAssignment(assignment.state.data.status) || savingEdit"
              >
                保存（用 v{{ assignment.state.data.version }} 作为期望版本）
              </el-button>
              <el-button
                v-for="target in allowedAssignmentTargets(assignment.state.data.status)"
                :key="target"
                size="small"
                :loading="savingEdit"
                :disabled="savingEdit"
                @click="onStatus(target)"
              >
                {{ assignmentTargetLabel(target) }}
              </el-button>
            </div>
          </form>
        </div>

        <div class="card">
          <h2 class="card__title">发布成绩</h2>
          <p class="field-hint">
            发布只会作用于**当前最新、已评分、尚未发布**的次数。评分不等于发布：不发布学生看不到。
          </p>
          <div class="form-actions">
            <el-button
              size="small"
              type="primary"
              :loading="publishing"
              :disabled="publishing || !gradable"
              @click="onPublish"
            >
              {{ confirmPublish ? '确认发布当前最新已评分次数' : '发布成绩…' }}
            </el-button>
            <el-button v-if="confirmPublish" size="small" @click="confirmPublish = false"
              >取消</el-button
            >
          </div>
          <p v-if="!gradable" class="field-hint">作业不是已发布/已关闭状态，暂时不能发布成绩。</p>
          <p v-if="publishNotice !== ''" class="notice-bar notice-bar--info" role="status">
            {{ publishNotice }}
          </p>
          <p v-if="publishError !== ''" class="notice-bar notice-bar--warning" role="alert">
            {{ publishError }}
          </p>
        </div>

        <div class="card">
          <h2 class="card__title">学生提交</h2>
          <StateBlock
            v-if="submissions.state.loading && submissions.state.data === null"
            variant="loading"
            title="正在读取提交列表…"
          />
          <StateBlock
            v-else-if="submissions.state.error !== ''"
            variant="error"
            title="提交列表读取失败"
            :description="submissions.state.error"
          >
            <el-button size="small" @click="submissions.load">重试</el-button>
          </StateBlock>
          <p v-else-if="submissionItems.length === 0" class="field-hint">还没有学生提交。</p>
          <template v-else>
            <table class="data-table">
              <thead>
                <tr>
                  <th>学生</th>
                  <th>最新次数</th>
                  <th>状态</th>
                  <th>分数</th>
                  <th>已发布</th>
                  <th>附件</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="item in submissionItems" :key="item.submissionId">
                  <td>{{ item.studentUsername }}</td>
                  <td>第 {{ item.latestAttemptNumber }} 次 · v{{ item.submissionVersion }}</td>
                  <td>{{ attemptStatusLabel(item.latestAttemptStatus) }}</td>
                  <td>{{ item.score === null ? '—' : item.score }}</td>
                  <td>{{ item.gradePublished ? '已发布' : '未发布' }}</td>
                  <td>{{ item.attachmentCount }}</td>
                  <td>
                    <el-button size="small" @click="onSelectSubmission(item.submissionId)"
                      >查看次数</el-button
                    >
                  </td>
                </tr>
              </tbody>
            </table>

            <OffsetPager
              :offset="offset"
              :limit="PAGE_SIZE"
              :count="submissionItems.length"
              :has-more="submissions.state.data?.hasMore"
              :total="submissions.state.data?.total"
              :loading="submissions.state.loading"
              @change="changeOffset"
            />
          </template>
        </div>

        <div v-if="selectedSubmissionId !== null" class="card">
          <h2 class="card__title">这次提交的历次记录</h2>
          <StateBlock
            v-if="attempts.state.loading && attempts.state.data === null"
            variant="loading"
            title="正在读取次数…"
          />
          <StateBlock
            v-else-if="attempts.state.error !== ''"
            variant="error"
            title="次数读取失败"
            :description="attempts.state.error"
          >
            <el-button size="small" @click="attempts.load">重试</el-button>
          </StateBlock>
          <ol v-else class="attempt-list">
            <li v-for="attempt in attemptItems" :key="attempt.id" class="attempt-list__item">
              <div class="attempt-list__head">
                <strong>第 {{ attempt.attemptNumber }} 次</strong>
                <span v-if="attempt.attemptNumber === latestAttemptNumber" class="tag">最新</span>
                <span class="tag">{{ attemptStatusLabel(attempt.status) }}</span>
                <span class="field-hint">提交于 {{ formatDateTime(attempt.submittedAt) }}</span>
                <span class="field-hint">attempt v{{ attempt.version }}</span>
                <el-button size="small" @click="onSelectAttempt(attempt.id)">查看/评分</el-button>
              </div>
              <p v-if="attempt.content !== null" class="attempt-list__content">
                {{ attempt.content }}
              </p>
              <p v-else class="field-hint">这次没有正文。</p>
              <p class="field-hint">
                评分：{{ attempt.score === null ? '未评分' : `${attempt.score} 分` }} ·
                {{ attempt.gradePublishedAt === null ? '未发布' : '已发布' }}
              </p>
            </li>
          </ol>

          <!-- 真分页接口：这名学生的历次记录带权威 total/has_more。 -->
          <OffsetPager
            :offset="attemptOffset"
            :limit="ATTEMPT_PAGE_SIZE"
            :count="attemptItems.length"
            :has-more="hasMoreAttempts"
            :total="attemptsTotal"
            :loading="attempts.state.loading"
            @change="changeAttemptOffset"
          />
        </div>

        <div v-if="detail.state.data !== null" class="card">
          <h2 class="card__title">给第 {{ detail.state.data.attempt.attemptNumber }} 次评分</h2>
          <p v-if="!selectedIsLatest" class="notice-bar notice-bar--warning" role="alert">
            这不是这名学生的最新一次提交：后端只允许给最新次数评分。请在上面的列表里选择最新一次。
          </p>
          <p class="field-hint">
            当前为{{ detail.state.data.attempt.gradePublishedAt === null ? '未发布' : '已发布' }}；
            attempt 版本 v{{ detail.state.data.attempt.version }}。
          </p>
          <p v-if="gradeConflict" class="notice-bar notice-bar--warning" role="alert">
            评分被拒绝（只能给最新次数评分，或版本已变化）。你的草稿还在，请重新选择最新次数再提交。
          </p>

          <form class="form-grid" novalidate @submit.prevent="onGrade">
            <label class="field">
              <span class="field__label">分数（十进制字符串；不设满分的作业不能给分）</span>
              <el-input
                v-model="gradeForm.score"
                :disabled="!gradable || !selectedIsLatest"
                placeholder="例如 85.5"
              />
            </label>
            <label class="field">
              <span class="field__label">评语</span>
              <el-input
                v-model="gradeForm.feedback"
                type="textarea"
                :rows="3"
                :disabled="!canGrade"
              />
            </label>
            <div class="form-actions">
              <el-button
                type="primary"
                native-type="submit"
                size="small"
                :loading="grading"
                :disabled="!canGrade"
              >
                保存评分
              </el-button>
            </div>
          </form>
          <p v-if="gradeNotice !== ''" class="notice-bar notice-bar--info" role="status">
            {{ gradeNotice }}
          </p>
          <p v-if="gradeError !== ''" class="notice-bar notice-bar--warning" role="alert">
            {{ gradeError }}
          </p>

          <div v-if="detail.state.data.attempt.attachments.length > 0">
            <h3 class="card__title">附件</h3>
            <el-button
              v-for="attachment in detail.state.data.attempt.attachments"
              :key="attachment.id"
              size="small"
              :loading="downloader.state.busyAttachmentId === attachment.id"
              :disabled="downloader.state.busyAttachmentId !== null"
              @click="onDownload(attachment)"
            >
              下载 {{ attachment.originalFilename }}（{{ (attachment.sizeBytes / 1024).toFixed(0) }}
              KiB）
            </el-button>
            <p
              v-if="downloader.state.error !== ''"
              class="notice-bar notice-bar--warning"
              role="alert"
            >
              {{ downloader.state.error }}
            </p>
            <p v-if="downloader.state.notice !== ''" class="field-hint">
              {{ downloader.state.notice }}
            </p>
          </div>
        </div>
      </template>
    </template>
  </section>
</template>
