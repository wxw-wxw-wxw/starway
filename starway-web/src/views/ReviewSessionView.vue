<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  DIFFICULTY_LABELS,
  ITEM_STATUS_LABELS,
  MAX_REVIEW_ANSWER_CHARS,
  REVIEW_RESULT_LABELS,
  REVIEW_STAGE_LABELS,
  RESULT_SOURCE_LABELS,
  SELF_ASSESSMENT_LABELS,
  SESSION_STATUS_LABELS,
  STAGE_LABELS,
} from '@/api/review/enums'
import type { ReviewItem } from '@/api/review/parse'
import type { SelfAssessment } from '@/api/review/enums'
import { useSession } from '@/auth/useSession'
import StateBlock from '@/components/StateBlock.vue'
import RecoveryWarning from '@/components/RecoveryWarning.vue'
import SidePanel from '@/components/ai/SidePanel.vue'
import { renderMarkdown } from '@/markdown/render'
import { createReviewSessionStore } from '@/review/sessionStore'
import { provideReviewSession } from '@/review/useReview'
import { useSide } from '@/side/useSide'
import { formatDateTime } from '@/utils/format'

/**
 * 一场复习的完整闭环。
 *
 * 显示与动作的纪律：
 * - 下一步只认服务端 `next_action`；`next_action=stream_next_question` 只在终帧里，
 *   前端不生成下一题编号、不再次 POST 开始；
 * - `completed` 运行只表示「这条运行结束」；整场结论看场次 status（失败/取消分开显示）；
 * - 正式题面/反馈只来自权威场次 GET；delta 只是生成中草稿，绝不与 completed 拼接；
 * - 一道题只有一次正式答案；自评会直接结算整场，需二次确认；
 * - 追问只在「已完成评价且反馈已写回」的题目上出现，创建走复习专属入口。
 */
const route = useRoute()
const router = useRouter()
const session = useSession()
const side = useSide()

const sessionId = computed(() => {
  const raw = route.params['sessionId']
  return typeof raw === 'string' ? raw : ''
})

const store = provideReviewSession(createReviewSessionStore(session, sessionId.value))
const state = computed(() => store.state)

const confirmCancel = ref(false)
const confirmAssess = ref<SelfAssessment | ''>('')
const sideAnchorItemId = ref('')

onMounted(() => {
  if (sessionId.value !== '' && !state.value.loaded && !state.value.loading) {
    void store.load()
  }
})

onUnmounted(() => {
  // 复习页自己打开的面板：离开时收起，不影响主线会话事实，也不声称服务端取消了运行。
  if (state.value.sideThread !== null && side.state.thread?.id === state.value.sideThread.id) {
    side.close()
  }
  store.dispose()
})

// 换身份：只能属于「上一个人」的本地确认态与追问面板一起清掉。
watch(
  () => state.value.identity,
  () => {
    confirmCancel.value = false
    confirmAssess.value = ''
    sideAnchorItemId.value = ''
  },
)

watch(
  () => state.value.session?.currentItem?.id ?? '',
  () => {
    confirmAssess.value = ''
  },
)

const current = computed(() => state.value.session)
const planId = computed(() => current.value?.planId ?? '')
const draftLength = computed(() => Array.from(state.value.draftAnswer.trim()).length)
const overLimit = computed(() => draftLength.value > MAX_REVIEW_ANSWER_CHARS)

const resultText = computed(() => {
  const value = current.value
  if (value === null || value.result === null) {
    return ''
  }
  const source =
    value.resultSource === null ? '' : `（${RESULT_SOURCE_LABELS[value.resultSource]}）`
  return `${REVIEW_RESULT_LABELS[value.result]}${source}`
})

/** 终态里只有 completed 才是「复习完成」；failed/cancelled 必须分开显示。 */
const terminalTitle = computed(() => {
  const value = current.value
  if (value === null) {
    return ''
  }
  if (value.status === 'completed') {
    return '这场复习已完成'
  }
  if (value.status === 'failed') {
    return '这场复习已失败'
  }
  if (value.status === 'cancelled') {
    return '这场复习已取消'
  }
  return ''
})

/** 之前的题（当前题在单独的作答卡里显示）。 */
const previousItems = computed<ReviewItem[]>(() => {
  const value = current.value
  if (value === null) {
    return []
  }
  const currentId = value.currentItem?.id ?? null
  return value.items.filter((item) => item.id !== currentId)
})

const streamLabel = computed(() => {
  const stage = state.value.stream.stage
  return stage === null ? '正在等待运行进度…' : REVIEW_STAGE_LABELS[stage]
})

const nextActionText = computed(() => {
  const value = current.value
  if (value === null) {
    return ''
  }
  switch (value.nextAction) {
    case 'stream':
      return '服务端要求先接收当前运行的流式结果。'
    case 'answer':
      return '这道题等待你的正式答案。'
    case 'self_assessment':
      return '这道题等待你自评（自评会直接结算整场）。'
    case 'completed':
      return '服务端已经给出收口动作；整场结论以场次状态为准。'
    case 'retry':
      return '上一次运行失败且可重试；重试需要可核验的失败运行编号。'
    default:
      return '服务端没有给出明确的下一步动作。'
  }
})

const unidentifiedAction = computed(
  () => current.value !== null && current.value.nextAction === null,
)

function stageLabel(stage: number): string {
  return STAGE_LABELS[stage] ?? `阶段 ${stage}`
}

function rendered(text: string | null): string {
  return text === null || text.trim() === '' ? '' : renderMarkdown(text)
}

function openSide(itemId: string): void {
  void (async () => {
    await store.openSideThread(itemId)
    const thread = state.value.sideThread
    if (thread === null) {
      return
    }
    sideAnchorItemId.value = itemId
    await side.reopenThread(thread)
  })()
}

function revealAnchor(): void {
  if (typeof document === 'undefined') {
    return
  }
  const target = document.querySelector(`[data-review-feedback="${sideAnchorItemId.value}"]`)
  target?.scrollIntoView({ behavior: 'smooth', block: 'center' })
}

function onStopReading(): void {
  store.stopReading()
}

function onCancel(): void {
  if (!confirmCancel.value) {
    confirmCancel.value = true
    return
  }
  confirmCancel.value = false
  void store.cancelSession()
}

function onAssess(decision: SelfAssessment): void {
  if (confirmAssess.value !== decision) {
    confirmAssess.value = decision
    return
  }
  confirmAssess.value = ''
  void store.assess(decision)
}

function backToPlan(): void {
  if (planId.value === '') {
    void router.push('/app/reviews')
    return
  }
  void router.push(`/app/reviews/plans/${planId.value}`)
}
</script>

<template>
  <section>
    <p class="page-subtitle">
      <RouterLink to="/app/reviews">← 复习中心</RouterLink>
      <template v-if="planId !== ''">
        · <RouterLink :to="`/app/reviews/plans/${planId}`">查看计划与历史</RouterLink>
      </template>
    </p>
    <h1 class="page-title">复习场次</h1>

    <StateBlock
      v-if="sessionId === ''"
      variant="error"
      title="场次编号无效"
      description="地址里缺少复习场次编号。"
    />

    <template v-else>
      <StateBlock
        v-if="state.loading && !state.loaded"
        variant="loading"
        title="正在读取复习场次…"
      />
      <StateBlock
        v-else-if="!state.loaded && state.error !== ''"
        variant="error"
        title="复习场次读取失败"
        :description="state.error"
      >
        <el-button size="small" @click="store.refresh()">重试</el-button>
      </StateBlock>

      <template v-else-if="current !== null">
        <section class="review-card" aria-label="场次状态">
          <div class="review-plan__head">
            <span class="badge">{{ SESSION_STATUS_LABELS[current.status] }}</span>
            <span class="badge">{{ current.itemCount }} / 3 题</span>
            <span class="badge">v{{ current.version }}</span>
            <span class="badge">开始阶段 {{ stageLabel(current.startStage) }}</span>
          </div>
          <p class="field-hint">
            场次 {{ current.id }} · 创建 {{ formatDateTime(current.createdAt) }}
            <template v-if="current.finishedAt !== null">
              · 结束 {{ formatDateTime(current.finishedAt) }}
            </template>
          </p>
          <p v-if="terminalTitle !== ''" class="notice-bar notice-bar--info" role="status">
            <strong>{{ terminalTitle }}</strong>
            <template v-if="resultText !== ''"> · 结论：{{ resultText }}</template>
          </p>
          <p class="field-hint">{{ nextActionText }}</p>
          <div class="form-actions">
            <el-button size="small" :disabled="state.loading" @click="store.refresh()">
              重新读取场次
            </el-button>
            <el-button
              v-if="store.canContinueStream"
              size="small"
              type="primary"
              :disabled="state.stream.active"
              @click="store.continueStream()"
            >
              继续接收结果
            </el-button>
            <el-button v-if="state.stream.active" size="small" @click="onStopReading">
              停止接收（不取消服务端）
            </el-button>
          </div>
          <p class="field-hint">
            「继续接收」只是订阅服务端**已经存在**的运行，不会新建题目或重复提交；刷新页面也不会自动开始。
          </p>
        </section>

        <p v-if="state.actionError !== ''" class="notice-bar notice-bar--warning" role="alert">
          {{ state.actionError }}
        </p>
        <p v-if="state.actionNotice !== ''" class="notice-bar notice-bar--info" role="status">
          {{ state.actionNotice }}
        </p>
        <p v-if="state.reconcileNotice !== ''" class="notice-bar notice-bar--info" role="status">
          {{ state.reconcileNotice }}
        </p>

        <!-- 运行流 -->
        <section class="review-card" aria-label="运行进度">
          <h2>出题 / 评价进度</h2>
          <p v-if="current.activeRun !== null" class="field-hint">
            当前运行：{{ current.activeRun.mode === 'review_generate' ? '出题' : '评价' }} ·
            {{ current.activeRun.status === 'pending' ? '排队中' : '进行中' }} · 请求编号
            {{ current.activeRun.requestId }}
          </p>
          <p v-else class="field-hint">服务端当前没有活跃运行。</p>

          <template v-if="state.stream.active">
            <p class="field-hint" role="status">
              正在接收运行 {{ state.stream.requestId }}… 阶段：{{ streamLabel }}
            </p>
            <div v-if="state.stream.draft !== ''" class="review-draft">
              <p class="field-hint">
                生成中的公开文本（未经正式接纳，仅供参考；正式内容以场次为准）
              </p>
              <pre class="review-pre">{{ state.stream.draft }}</pre>
            </div>
          </template>
          <p
            v-else-if="state.stream.notice !== ''"
            class="notice-bar notice-bar--info"
            role="status"
          >
            {{ state.stream.notice }}
          </p>

          <p
            v-if="state.stream.readError !== ''"
            class="notice-bar notice-bar--warning"
            role="alert"
          >
            读取事件流失败：{{ state.stream.readError }}
            这不等于服务端运行失败；可以核对场次或再次接收。
          </p>
          <p
            v-if="state.stream.errorCode !== ''"
            class="notice-bar notice-bar--warning"
            role="alert"
          >
            {{ state.stream.errorMessage }}（错误码 {{ state.stream.errorCode }}）
          </p>
          <div
            v-if="!state.ready && state.stream.finalText !== null && state.stream.finalText !== ''"
            class="review-draft"
          >
            <p class="field-hint">
              本次运行产出的公开文本（权威场次读取失败，尚未与场次统一；请刷新场次后再引用）
            </p>
            <pre class="review-pre">{{ state.stream.finalText }}</pre>
          </div>
          <p v-if="state.stream.runId !== null" class="field-hint">
            运行编号：{{ state.stream.runId }}（运行编号与请求编号不是同一个）
          </p>
        </section>

        <RecoveryWarning />
        <!-- 未确认的操作 -->
        <section
          v-if="state.unresolved !== null"
          class="review-card review-card--emphasis"
          aria-label="未确认的操作"
        >
          <h2>有一次操作的结果还没确认</h2>
          <p class="field-hint">
            <template v-if="state.unresolved.kind === 'answer'">
              作答请求编号：{{ state.unresolved.requestId }} · 题目：{{ state.unresolved.itemId }}
            </template>
            <template v-else-if="state.unresolved.kind === 'retry'">
              父运行：{{ state.unresolved.parentRequestId }} · 新的子运行：{{
                state.unresolved.requestId
              }}
            </template>
            <template v-else-if="state.unresolved.kind === 'self-assessment'">
              自评选择：{{
                state.unresolved.decision === undefined
                  ? '未知'
                  : SELF_ASSESSMENT_LABELS[state.unresolved.decision]
              }}
            </template>
            <template v-else>取消场次</template>
          </p>
          <p
            v-if="state.intentPhase === 'inflight'"
            class="notice-bar notice-bar--info"
            role="status"
          >
            上一页发出的这次请求**仍在等待结果**（已冻结完整发送事实）；
            返回结果前不会生成新编号，也不会改发不同答案。
          </p>
          <p class="field-hint">
            网络/超时/服务端异常时无法断言操作没发生。核对只做一次权威读取；
            作答与重试可以同号重放（父/子编号与模式不变），自评与取消没有幂等号，
            只提供核对与显式放弃（服务端可能仍然处理了它）。
          </p>
          <details v-if="state.unresolved.kind === 'answer'">
            <summary>查看冻结的答案原文</summary>
            <pre class="review-pre">{{ state.unresolved.answer }}</pre>
          </details>
          <div class="form-actions">
            <el-button size="small" @click="store.reconcile()">核对</el-button>
            <el-button
              v-if="state.unresolved.kind === 'answer'"
              size="small"
              type="primary"
              @click="store.replayAnswer()"
            >
              同号重放这次作答
            </el-button>
            <el-button
              v-if="state.unresolved.kind === 'retry'"
              size="small"
              type="primary"
              @click="store.replayRetry()"
            >
              同号重放这次重试（父/子编号不变）
            </el-button>
            <el-button size="small" @click="store.discardUnresolved()"
              >放弃这条未确认记录</el-button
            >
          </div>
        </section>

        <!-- 当前题 -->
        <section v-if="current.currentItem !== null" class="review-card" aria-label="当前题目">
          <div class="review-plan__head">
            <h2>第 {{ current.currentItem.ordinal }} 题</h2>
            <span class="badge">{{ DIFFICULTY_LABELS[current.currentItem.difficulty] }}</span>
            <span class="badge">{{ ITEM_STATUS_LABELS[current.currentItem.status] }}</span>
          </div>

          <div
            v-if="current.currentItem.question !== null"
            class="markdown-body review-question"
            v-html="rendered(current.currentItem.question)"
          />
          <p v-else class="field-hint">题目还没有生成（出题运行结束后才会出现正式题面）。</p>

          <div
            v-if="current.currentItem.feedback !== null"
            :data-review-feedback="current.currentItem.id"
            class="review-feedback"
          >
            <p class="field-hint">公开反馈：</p>
            <div class="markdown-body" v-html="rendered(current.currentItem.feedback)" />
            <p v-if="current.currentItem.result !== null" class="field-hint">
              本题结论：{{ REVIEW_RESULT_LABELS[current.currentItem.result] }}
              <template v-if="current.currentItem.selfAssessment !== null">
                · 自评：{{ SELF_ASSESSMENT_LABELS[current.currentItem.selfAssessment] }}
              </template>
            </p>
          </div>

          <!-- 作答 -->
          <template v-if="store.canAnswer">
            <label class="field">
              <span class="field__label">
                你的正式答案（最多 {{ MAX_REVIEW_ANSWER_CHARS }} 字；一道题只有一次正式答案）
              </span>
              <el-input
                v-model="state.draftAnswer"
                type="textarea"
                :rows="6"
                :disabled="state.action !== ''"
                placeholder="写下你的解答过程"
              />
            </label>
            <p class="field-hint" :class="{ 'field-error': overLimit }">
              {{ draftLength }} / {{ MAX_REVIEW_ANSWER_CHARS }} 字符
              <template v-if="overLimit">（已超出上限，提交会被服务端拒绝）</template>
            </p>
            <div class="form-actions">
              <el-button
                type="primary"
                size="small"
                :disabled="draftLength === 0 || overLimit || state.action !== ''"
                :loading="state.action === 'answer'"
                @click="store.submitAnswer()"
              >
                提交答案并开始评价
              </el-button>
            </div>
          </template>
          <div v-else-if="current.currentItem.answer !== null" class="review-answer">
            <span class="field__label">你提交的答案：</span>
            <pre class="review-pre">{{ current.currentItem.answer }}</pre>
          </div>

          <!-- 自评 -->
          <template v-if="store.canSelfAssess">
            <p class="notice-bar notice-bar--info" role="status">
              模型没有给出最终结论，需要你自己判断。这是**你的自评**，会直接结算整场复习并影响下次复习时间，
              不会被伪装成模型的高置信判断。
            </p>
            <div class="form-actions">
              <el-button
                size="small"
                :type="confirmAssess === 'mastered' ? 'primary' : 'default'"
                :disabled="state.action !== ''"
                @click="onAssess('mastered')"
              >
                {{ confirmAssess === 'mastered' ? '确认：我已掌握' : '我已掌握' }}
              </el-button>
              <el-button
                size="small"
                :type="confirmAssess === 'needs_review' ? 'primary' : 'default'"
                :disabled="state.action !== ''"
                @click="onAssess('needs_review')"
              >
                {{ confirmAssess === 'needs_review' ? '确认：还需要复习' : '还需要复习' }}
              </el-button>
              <el-button v-if="confirmAssess !== ''" size="small" @click="confirmAssess = ''">
                取消
              </el-button>
            </div>
          </template>

          <!-- 追问入口：已完成评价且反馈已写回 -->
          <div
            v-if="
              current.currentItem.status === 'completed' && current.currentItem.feedback !== null
            "
            class="form-actions"
          >
            <el-button
              size="small"
              :disabled="state.sideBusy"
              @click="openSide(current.currentItem.id)"
            >
              针对这道题追问…
            </el-button>
          </div>
          <p v-if="state.sideError !== ''" class="notice-bar notice-bar--warning" role="alert">
            {{ state.sideError }}
          </p>
          <p v-if="state.sideNotice !== ''" class="notice-bar notice-bar--info" role="status">
            {{ state.sideNotice }}
          </p>
        </section>

        <p
          v-else-if="current.status === 'retryable_failed'"
          class="notice-bar notice-bar--warning"
          role="alert"
        >
          这次运行失败了（可重试）。题目正文与反馈以服务端场次为准。
        </p>

        <!-- 重试 / 取消 -->
        <section class="review-card" aria-label="场次操作">
          <h2>场次操作</h2>
          <template v-if="current.status === 'retryable_failed'">
            <p v-if="store.hasVerifiedFailure" class="field-hint">
              本页已收到这次运行的**可重试错误**，可以按新的子运行编号重试（不会改写已有答案）。
            </p>
            <p v-else class="notice-bar notice-bar--info" role="status">
              场次处于可重试失败，但本页没有可核验的失败运行编号（刷新后服务端不投影失败父运行）。
              为避免猜编号，重试在这里被禁用；你可以取消这场复习，或返回计划稍后开始新的复习。
            </p>
            <div class="form-actions">
              <el-button
                v-if="store.hasVerifiedFailure"
                type="primary"
                size="small"
                :disabled="!store.canRetry"
                :loading="state.action === 'retry'"
                @click="store.retryFailedRun()"
              >
                重试失败运行
              </el-button>
            </div>
          </template>

          <p v-if="terminalTitle !== ''" class="field-hint">
            这场复习已经结束；不能在这里继续生成新题。需要再复习时，回到计划页显式开始一场新的复习。
          </p>
          <div class="form-actions">
            <el-button
              v-if="store.canCancel"
              size="small"
              type="danger"
              :disabled="state.action !== ''"
              :loading="state.action === 'cancel'"
              @click="onCancel"
            >
              {{ confirmCancel ? '确认取消这场复习' : '取消这场复习…' }}
            </el-button>
            <el-button v-if="confirmCancel" size="small" @click="confirmCancel = false"
              >保留场次</el-button
            >
            <el-button size="small" @click="backToPlan">查看计划</el-button>
          </div>
          <p class="field-hint">
            取消会结束这场复习；「停止接收」只是断掉前端读取，两者不是同一个动作。
          </p>
        </section>

        <!-- 整场结果 -->
        <section
          v-if="terminalTitle !== ''"
          class="review-card review-card--emphasis"
          aria-label="整场结果"
        >
          <h2>{{ terminalTitle }}</h2>
          <dl class="info-grid info-grid--compact">
            <dt>场次状态</dt>
            <dd>{{ SESSION_STATUS_LABELS[current.status] }}</dd>
            <dt>整场结论</dt>
            <dd>{{ resultText === '' ? '没有结论' : resultText }}</dd>
            <dt>题目数量</dt>
            <dd>{{ current.itemCount }}</dd>
            <dt>结束时间</dt>
            <dd>
              {{ current.finishedAt === null ? '未提供' : formatDateTime(current.finishedAt) }}
            </dd>
          </dl>
          <p v-if="current.status === 'completed'" class="field-hint">
            下次复习时间已由服务端按阶段推进；可以在计划页查看新的排期。
          </p>
        </section>

        <!-- 之前的题 -->
        <section v-if="previousItems.length > 0" class="review-section" aria-label="之前的题目">
          <h2>之前的题目</h2>
          <ul class="plain-list">
            <li v-for="item in previousItems" :key="item.id" class="review-card">
              <div class="review-plan__head">
                <strong>第 {{ item.ordinal }} 题</strong>
                <span class="badge">{{ DIFFICULTY_LABELS[item.difficulty] }}</span>
                <span class="badge">{{ ITEM_STATUS_LABELS[item.status] }}</span>
              </div>
              <div
                v-if="item.question !== null"
                class="markdown-body"
                v-html="rendered(item.question)"
              />
              <p v-if="item.answer !== null" class="field-hint">你的答案：</p>
              <pre v-if="item.answer !== null" class="review-pre">{{ item.answer }}</pre>
              <div v-if="item.feedback !== null" :data-review-feedback="item.id">
                <p class="field-hint">公开反馈：</p>
                <div class="markdown-body" v-html="rendered(item.feedback)" />
              </div>
              <p v-if="item.result !== null" class="field-hint">
                本题结论：{{ REVIEW_RESULT_LABELS[item.result] }}
                <template v-if="item.selfAssessment !== null">
                  · 自评：{{ SELF_ASSESSMENT_LABELS[item.selfAssessment] }}
                </template>
              </p>
              <div
                v-if="item.status === 'completed' && item.feedback !== null"
                class="form-actions"
              >
                <el-button size="small" :disabled="state.sideBusy" @click="openSide(item.id)">
                  针对这道题追问…
                </el-button>
              </div>
            </li>
          </ul>
        </section>

        <section v-if="unidentifiedAction" class="review-card" aria-label="未知的下一步">
          <h2>服务端没有给出可执行的下一步</h2>
          <p class="field-hint">
            场次既不是等待作答/自评，也没有活跃运行。出于安全，这里不会猜测下一步或自动发起新工作；
            可以重新读取场次，或回到计划页。
          </p>
          <div class="form-actions">
            <el-button size="small" @click="store.refresh()">重新读取场次</el-button>
            <el-button size="small" @click="backToPlan">返回计划</el-button>
          </div>
        </section>

        <!-- D 的旁路面板（只在复习线程被真正打开后出现） -->
        <SidePanel
          v-if="
            state.sideThread !== null &&
            side.state.open &&
            side.state.thread?.id === state.sideThread.id
          "
          @reveal-anchor="revealAnchor"
        />
      </template>
    </template>
  </section>
</template>
