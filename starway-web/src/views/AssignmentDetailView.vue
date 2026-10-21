<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'

import { createAssignmentsApi } from '@/api/assignments/assignmentsApi'
import {
  MAX_SUBMISSION_CONTENT_CHARS,
  MAX_SUBMISSION_FILES,
  MAX_SUBMISSION_FILE_BYTES,
  MAX_SUBMISSION_TOTAL_BYTES,
  acceptsSubmissions,
  assignmentStatusLabel,
  attemptStatusLabel,
} from '@/api/assignments/enums'
import {
  validateSubmissionContent,
  validateSubmissionFiles,
  validateSubmissionIsNotEmpty,
} from '@/api/courses/formRules'
import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import OffsetPager from '@/components/courses/OffsetPager.vue'
import StateBlock from '@/components/StateBlock.vue'
import { createResource } from '@/courses/resource'
import type { StudentSubmissionHistory } from '@/api/assignments/parse'
import { gradeTextOf, publishedGradeOf } from '@/submissions/grades'
import { createAttachmentDownloader } from '@/submissions/download'
import { createSubmissionIntentStore } from '@/submissions/intent'
import { formatDateTime } from '@/utils/format'

const route = useRoute()
const session = useSession()
const api = createAssignmentsApi(session)

const assignmentId = computed(() => String(route.params.assignmentId ?? ''))
const isStudent = computed(() => session.state.user?.role === 'student')

const assignment = createResource(
  session,
  (scope) => api.getAssignment(assignmentId.value, scope),
  messageForApiError,
)

/** 学生历史的页大小与当前偏移；换作业时重置。 */
const HISTORY_PAGE_SIZE = 20
const historyOffset = ref(0)

/**
 * 我的提交历史。**没有任何提交记录时后端给 404 `submission_not_found`**，
 * 那是空态而不是故障；其它错误照常报出来。
 */
const history = createResource<StudentSubmissionHistory | null>(
  session,
  async (scope) => {
    const offset = historyOffset.value
    try {
      return await api.getMySubmissions(
        assignmentId.value,
        { limit: HISTORY_PAGE_SIZE, offset },
        scope,
      )
    } catch (error) {
      if (error instanceof ApiError && error.code === ApiCode.submissionNotFound) {
        // 权威地说明「没有记录」：这时才允许用版本 0 发起首次提交。
        return null
      }
      throw error
    }
  },
  messageForApiError,
)

const intent = createSubmissionIntentStore(session, api, messageForApiError)
const downloader = createAttachmentDownloader(session, api, messageForApiError)

const draftContent = ref('')
const files = ref<File[]>([])
const fileInput = ref<HTMLInputElement | null>(null)
const formError = ref('')
const formNotice = ref('')

/**
 * 历史是否已有**权威结论**：由被接纳的资源状态推导
 * （`loaded && 无错误` = 这一次选择读到了结论：有记录 或 明确 404 都算），
 * 而不是由 loader 在 await 之后写共享标志 —— 迟到的旧读取不能给新作业开门。
 */
const historyResolved = computed(() => history.state.loaded && history.state.error === '')

const attempts = computed(() => history.state.data?.attempts ?? [])
const hasMoreHistory = computed(() => history.state.data?.hasMore ?? false)
const historyTotal = computed(() => history.state.data?.total)
const canSubmit = computed(
  () =>
    assignment.state.data !== null &&
    acceptsSubmissions(assignment.state.data.status) &&
    // 历史还没读出权威结论时不允许提交：那时候的「期望版本」是未知，不是 0。
    historyResolved.value,
)
/** 下一次「新提交」要用的期望版本：权威确认没有记录时才是 0。 */
const nextExpectedVersion = computed(() =>
  history.state.data === null && historyResolved.value ? 0 : (history.state.data?.version ?? null),
)

onUnmounted(() => {
  assignment.dispose()
  history.dispose()
  intent.dispose()
  downloader.dispose()
})

async function loadPage(): Promise<void> {
  const key = assignmentId.value
  await Promise.all([assignment.load(), history.load()])
  if (assignmentId.value !== key) {
    // 已经切到别的作业了：这一轮结果不属于当前页面。
    return
  }
}

void loadPage()

/**
 * 参数化路由切换：同一个组件实例会被复用，必须把上一份作业的资源、
 * 草稿、附件引用与**未确认的提交意图**全部作废，再按新的 assignmentId 加载。
 */
watch(assignmentId, async (next, previous) => {
  if (previous === undefined || next === previous) {
    return
  }
  assignment.reset()
  history.reset()
  historyOffset.value = 0
  draftContent.value = ''
  clearFiles()
  formError.value = ''
  formNotice.value = ''
  intent.resetFor(next)
  await loadPage()
})

function onFilesPicked(event: Event): void {
  const input = event.target as HTMLInputElement
  files.value = input.files === null ? [] : Array.from(input.files)
  formError.value = ''
}

function clearFiles(): void {
  files.value = []
  if (fileInput.value !== null) {
    fileInput.value.value = ''
  }
}

/** 预检：数量/大小/正文长度都在本地先说清楚，真实类型由后端裁决。 */
function precheck(): boolean {
  const content = validateSubmissionContent(draftContent.value)
  if (!content.ok) {
    formError.value = content.message
    return false
  }
  const notEmpty = validateSubmissionIsNotEmpty(draftContent.value, files.value)
  if (!notEmpty.ok) {
    formError.value = notEmpty.message
    return false
  }
  const limits = validateSubmissionFiles(files.value, {
    maxCount: MAX_SUBMISSION_FILES,
    maxFileBytes: MAX_SUBMISSION_FILE_BYTES,
    maxTotalBytes: MAX_SUBMISSION_TOTAL_BYTES,
  })
  if (!limits.ok) {
    formError.value = limits.message
    return false
  }
  formError.value = ''
  return true
}

/**
 * 这一次真正发出去的内容/有序文件。意图在确认成功后会被清掉，
 * 所以清理必须靠这份**发送期快照**：只清「没被动过的已提交草稿」，
 * 用户在等待期间新写/新选的内容一律保留。
 */
const lastSent = ref<{ content: string; files: File[] } | null>(null)

function captureSentFacts(): void {
  const frozen = intent.state.intent
  lastSent.value =
    frozen === null ? null : { content: frozen.content ?? '', files: [...frozen.files] }
}

async function onSubmit(): Promise<void> {
  // 历史没读出权威版本时不允许提交：把未知当 0 会变成「另一次首次提交」。
  const version = nextExpectedVersion.value
  if (version === null || !canSubmit.value || !precheck()) {
    return
  }
  formNotice.value = ''
  const prepared = intent.prepare({
    assignmentId: assignmentId.value,
    content: draftContent.value,
    files: files.value,
    expectedSubmissionVersion: version,
  })
  if (!prepared) {
    return
  }
  captureSentFacts()
  await intent.submit()
  await afterAttempt()
}

async function onReplay(): Promise<void> {
  formNotice.value = ''
  captureSentFacts()
  await intent.replay()
  await afterAttempt()
}

async function afterAttempt(): Promise<void> {
  if (intent.state.result === null) {
    return
  }
  // 权威回执到了：拿**发送期快照**精确比对。
  const sent = lastSent.value
  const contentUnchanged = draftContent.value.trim() === (sent?.content ?? '')
  const filesUnchanged =
    sent !== null &&
    files.value.length === sent.files.length &&
    files.value.every((file, index) => file === sent.files[index])
  if (sent !== null && contentUnchanged && filesUnchanged) {
    // 没被动过的已提交草稿：清掉，避免用户误以为还要再交一次。
    draftContent.value = ''
    clearFiles()
  } else if (draftContent.value.trim() !== '' || files.value.length > 0) {
    formNotice.value = '提交已完成。你在等待期间新写的内容保留在输入框里，没有被动过。'
  }
  lastSent.value = null
  await history.load()
  // 只读刷新题目信息，避免状态在等待期间被别处改动（例如作业被关闭）。
  await assignment.load()
}

async function changeHistoryOffset(next: number): Promise<void> {
  historyOffset.value = next
  await history.load()
}

function onDiscard(): void {
  intent.discard()
}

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

/**
 * 成绩展示统一走这三个函数：
 * 学生一栏的可见性只由 `grade_published_at` 决定（见 submissions/grades.ts），
 * 未发布就显示「未发布」，绝不显示 0 分，也不拿教师端字段补齐。
 */
function gradeLabel(attempt: (typeof attempts.value)[number]): string {
  return gradeTextOf(publishedGradeOf(attempt))
}

function gradeFeedback(attempt: (typeof attempts.value)[number]): string | null {
  const grade = publishedGradeOf(attempt)
  return grade.kind === 'published' ? grade.feedback : null
}

function gradeIsUnpublished(attempt: (typeof attempts.value)[number]): boolean {
  return publishedGradeOf(attempt).kind === 'not-published'
}
</script>

<template>
  <section>
    <p class="page-subtitle"><RouterLink to="/app/my-courses">← 返回我的课程</RouterLink></p>

    <StateBlock v-if="!isStudent" variant="forbidden" title="作业提交面向学生账号">
      <p class="field-hint">教师请从课程详情进入作业管理页查看学生提交。</p>
    </StateBlock>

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
            满分：{{
              assignment.state.data.maxScore === null
                ? '未设置（只能评语）'
                : assignment.state.data.maxScore
            }}
            <template v-if="assignment.state.data.dueAt !== null"
              >· 截止 {{ formatDateTime(assignment.state.data.dueAt) }}</template
            >
          </span>
        </p>
        <p v-if="assignment.state.data.description !== null" class="card">
          {{ assignment.state.data.description }}
        </p>

        <div class="card">
          <h2 class="card__title">提交作业</h2>
          <p v-if="!canSubmit" class="field-hint">
            这个作业当前不接受提交（只有已发布或已关闭的作业可以提交）。
          </p>

          <template v-else>
            <p class="field-hint">
              正文最多 {{ MAX_SUBMISSION_CONTENT_CHARS }} 字；附件最多
              {{ MAX_SUBMISSION_FILES }} 个、 单个不超过 20MiB、总计不超过
              100MiB。正文与附件至少要有一个。
            </p>

            <p
              v-if="intent.state.phase === 'uncertain'"
              class="notice-bar notice-bar--warning"
              role="alert"
            >
              {{ intent.state.notice }}
            </p>

            <label class="field">
              <span class="field__label">正文（可空）</span>
              <el-input
                v-model="draftContent"
                type="textarea"
                :rows="5"
                :disabled="intent.state.phase === 'submitting'"
                placeholder="写下你的作答"
              />
            </label>

            <label class="field">
              <span class="field__label">附件（可多选，最多 5 个）</span>
              <input
                ref="fileInput"
                type="file"
                multiple
                :disabled="intent.state.phase === 'submitting'"
                @change="onFilesPicked"
              />
            </label>
            <ul v-if="files.length > 0" class="plain-list">
              <li v-for="file in files" :key="file.name">
                {{ file.name }} · {{ (file.size / 1024).toFixed(0) }} KiB
              </li>
            </ul>

            <p v-if="formError !== ''" class="field-error">{{ formError }}</p>
            <p v-if="intent.state.error !== ''" class="notice-bar notice-bar--warning" role="alert">
              {{ intent.state.error }}
            </p>
            <p
              v-if="intent.state.phase === 'succeeded'"
              class="notice-bar notice-bar--info"
              role="status"
            >
              {{ intent.state.notice }}
            </p>
            <p v-if="formNotice !== ''" class="notice-bar notice-bar--info" role="status">
              {{ formNotice }}
            </p>

            <div class="form-actions">
              <el-button
                type="primary"
                size="small"
                :loading="intent.state.phase === 'submitting'"
                :disabled="
                  intent.state.phase === 'submitting' || intent.state.phase === 'uncertain'
                "
                @click="onSubmit"
              >
                {{ nextExpectedVersion === 0 ? '提交作业' : '再次提交（新编号）' }}
              </el-button>
              <template v-if="intent.state.phase === 'uncertain'">
                <el-button size="small" @click="onReplay">用同一编号重放这次提交</el-button>
                <el-button size="small" @click="onDiscard">放弃这次未确认的提交</el-button>
              </template>
            </div>
            <p class="field-hint">
              本次提交的期望版本：{{ nextExpectedVersion }}（首次为 0，之后用服务端权威版本）。
              重放永远使用冻结的编号、正文与文件，不会把编辑后的草稿套进旧编号。
            </p>
          </template>
        </div>

        <div class="card">
          <h2 class="card__title">我的提交记录</h2>
          <StateBlock
            v-if="history.state.loading && history.state.data === null"
            variant="loading"
            title="正在读取提交记录…"
          />
          <StateBlock
            v-else-if="history.state.error !== ''"
            variant="error"
            title="提交记录读取失败"
            :description="history.state.error"
          >
            <el-button size="small" @click="history.load">重试</el-button>
          </StateBlock>
          <p v-else-if="history.state.data === null" class="field-hint">还没有提交记录。</p>
          <template v-else>
            <p class="field-hint">
              共 {{ history.state.data.total }} 次提交记录，当前最新第
              {{ history.state.data.latestAttemptNumber }} 次，逻辑版本 v{{
                history.state.data.version
              }}。
            </p>
            <ol class="attempt-list">
              <li v-for="attempt in attempts" :key="attempt.id" class="attempt-list__item">
                <div class="attempt-list__head">
                  <strong>第 {{ attempt.attemptNumber }} 次</strong>
                  <span class="tag">{{ attemptStatusLabel(attempt.status) }}</span>
                  <span class="field-hint">提交于 {{ formatDateTime(attempt.submittedAt) }}</span>
                </div>
                <p v-if="attempt.content !== null" class="attempt-list__content">
                  {{ attempt.content }}
                </p>
                <p v-else class="field-hint">这次没有正文。</p>

                <p class="attempt-list__grade">
                  成绩：<strong>{{ gradeLabel(attempt) }}</strong>
                  <span v-if="gradeFeedback(attempt) !== null">
                    · 评语：{{ gradeFeedback(attempt) }}</span
                  >
                </p>
                <p v-if="gradeIsUnpublished(attempt)" class="field-hint">
                  教师评分后还需要发布，你才会看到分数与评语。
                </p>

                <div v-if="attempt.attachments.length > 0" class="attempt-list__files">
                  <el-button
                    v-for="attachment in attempt.attachments"
                    :key="attachment.id"
                    size="small"
                    :loading="downloader.state.busyAttachmentId === attachment.id"
                    :disabled="downloader.state.busyAttachmentId !== null"
                    @click="onDownload(attachment)"
                  >
                    下载 {{ attachment.originalFilename }}（{{
                      (attachment.sizeBytes / 1024).toFixed(0)
                    }}
                    KiB）
                  </el-button>
                </div>
              </li>
            </ol>

            <!-- 真分页接口：学生历史带权威 total/has_more，必须给出可用的翻页入口。 -->
            <OffsetPager
              :offset="historyOffset"
              :limit="HISTORY_PAGE_SIZE"
              :count="attempts.length"
              :has-more="hasMoreHistory"
              :total="historyTotal"
              :loading="history.state.loading"
              @change="changeHistoryOffset"
            />
          </template>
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
      </template>
    </template>
  </section>
</template>
