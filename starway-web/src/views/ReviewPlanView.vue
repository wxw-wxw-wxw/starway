<script setup lang="ts">
import { computed, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  PLAN_STATUS_LABELS,
  REVIEW_RESULT_LABELS,
  RESULT_SOURCE_LABELS,
  SESSION_STATUS_LABELS,
  STAGE_LABELS,
} from '@/api/review/enums'
import type { ReviewSessionSummary } from '@/api/review/parse'
import { useSession } from '@/auth/useSession'
import StateBlock from '@/components/StateBlock.vue'
import RecoveryWarning from '@/components/RecoveryWarning.vue'
import { createPlanStore } from '@/review/planStore'
import { provideReviewPlan } from '@/review/useReview'
import { formatDateTime } from '@/utils/format'

/**
 * 计划详情与开始复习。
 *
 * 纪律：
 * - 暂停/恢复/推迟/删除都只认**服务端回执**（版本不倒退、目标状态正确）；
 * - 未到期时的「提前复习」必须由用户**明确确认**，前端不自动带 allow_early；
 * - 开始可能复用同计划已有场次：如实显示「继续已有复习」，不伪称新建成功；
 * - 未知结果保留冻结事实，可核对、同号重放（开始）或显式放弃。
 */
const route = useRoute()
const router = useRouter()
const session = useSession()

const planId = computed(() => {
  const raw = route.params['planId']
  return typeof raw === 'string' ? raw : ''
})

const store = provideReviewPlan(createPlanStore(session, planId.value))
const state = computed(() => store.state)

onMounted(() => {
  if (planId.value !== '' && !state.value.loaded && !state.value.loading) {
    void store.load()
  }
})

onUnmounted(() => {
  store.dispose()
})

const plan = computed(() => state.value.plan)

const unresolvedLabel = computed(() => {
  const entry = state.value.unresolved
  if (entry === null) {
    return ''
  }
  switch (entry.kind) {
    case 'start':
      return '开始复习'
    case 'pause':
      return '暂停计划'
    case 'resume':
      return '恢复计划'
    case 'snooze':
      return '推迟 24 小时'
    case 'delete':
      return '删除计划'
  }
})

const startReused = computed(() => state.value.startOutcome?.reused === true)

function onStart(): void {
  void store.start()
}

function onConfirmEarly(): void {
  void store.start({ allowEarly: true })
}

function enterSession(): void {
  const outcome = state.value.startOutcome
  if (outcome === null) {
    return
  }
  void router.push(`/app/reviews/sessions/${outcome.session.id}`)
}

function openSession(summary: ReviewSessionSummary): void {
  void router.push(`/app/reviews/sessions/${summary.id}`)
}

function stageLabel(stage: number): string {
  return STAGE_LABELS[stage] ?? `阶段 ${stage}`
}

function resultLabel(summary: ReviewSessionSummary): string {
  if (summary.result === null) {
    return '（还没有结论）'
  }
  const source =
    summary.resultSource === null ? '' : ` · ${RESULT_SOURCE_LABELS[summary.resultSource]}`
  return `${REVIEW_RESULT_LABELS[summary.result]}${source}`
}
</script>

<template>
  <section>
    <p class="page-subtitle"><RouterLink to="/app/reviews">← 返回复习中心</RouterLink></p>
    <h1 class="page-title">复习计划</h1>

    <StateBlock
      v-if="planId === ''"
      variant="error"
      title="计划编号无效"
      description="地址里缺少复习计划编号。"
    />

    <template v-else>
      <StateBlock
        v-if="state.loading && !state.loaded"
        variant="loading"
        title="正在读取复习计划…"
      />
      <StateBlock
        v-else-if="!state.loaded && state.error !== ''"
        variant="error"
        :title="state.deleted ? '这个计划已经不存在' : '复习计划读取失败'"
        :description="state.error"
      >
        <el-button size="small" @click="store.refresh()">重试</el-button>
        <RouterLink to="/app/reviews"><el-button size="small">返回复习中心</el-button></RouterLink>
      </StateBlock>

      <template v-else-if="plan !== null">
        <p v-if="state.deleted" class="notice-bar notice-bar--warning" role="alert">
          这个计划已经被删除（或不再属于当前账号）。
          <RouterLink to="/app/reviews">返回复习中心</RouterLink>
        </p>

        <section v-if="!state.deleted" class="review-card" aria-label="计划事实">
          <div class="review-plan__head">
            <strong>知识点 {{ plan.knowledgePointId }}</strong>
            <span class="badge">{{ PLAN_STATUS_LABELS[plan.status] }}</span>
            <span class="badge">{{ stageLabel(plan.stage) }}</span>
            <span class="badge">v{{ plan.version }}</span>
          </div>
          <dl class="info-grid info-grid--compact">
            <dt>下次复习（服务端排期）</dt>
            <dd>{{ formatDateTime(plan.nextReviewAt) }}</dd>
            <dt>推迟提醒至</dt>
            <dd>{{ plan.snoozedUntil === null ? '未推迟' : formatDateTime(plan.snoozedUntil) }}</dd>
            <dt>上次复习</dt>
            <dd>
              {{
                plan.lastReviewedAt === null ? '还没有复习过' : formatDateTime(plan.lastReviewedAt)
              }}
            </dd>
            <dt>来源记录</dt>
            <dd>
              创建：{{ plan.createdFromLearningEventId ?? '未提供' }}<br />
              最近触发：{{ plan.latestTriggerLearningEventId ?? '未提供' }}
            </dd>
            <dt>更新时间</dt>
            <dd>{{ formatDateTime(plan.updatedAt) }}</dd>
          </dl>
          <p class="field-hint">
            阶段 S0–S4 与下次复习时间都由服务端计算；这里的操作不会改变评分规则或知识点内容。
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

        <RecoveryWarning />
        <!-- 未确认的计划写/开始：冻结事实与恢复入口 -->
        <section v-if="state.unresolved !== null" class="review-card" aria-label="未确认的操作">
          <h2>有一次「{{ unresolvedLabel }}」的结果还没确认</h2>
          <p v-if="state.unresolved.kind === 'start'" class="field-hint">
            冻结的请求编号：{{ state.unresolved.requestId }}<br />
            提前复习选择：{{ state.unresolved.allowEarly ? '是' : '否' }}
          </p>
          <p v-else class="field-hint">基于版本 v{{ state.unresolved.baseVersion }} 发出。</p>
          <p
            v-if="state.intentPhase === 'inflight'"
            class="notice-bar notice-bar--info"
            role="status"
          >
            上一页发出的这次请求**仍在等待结果**（已冻结完整发送事实）；
            返回结果前不会生成新编号，也不会改发不同事实。
          </p>
          <p class="field-hint">
            核对会**重新读取**计划/历史；读取不到不能证明操作失败。开始复习可同号重放（服务端按同一编号幂等），
            计划写没有幂等号，只提供核对与显式放弃。
          </p>
          <div class="form-actions">
            <el-button size="small" @click="store.reconcile()">核对</el-button>
            <el-button
              v-if="state.unresolved.kind === 'start'"
              size="small"
              type="primary"
              @click="store.replayStart()"
            >
              同号重放这次开始
            </el-button>
            <el-button size="small" @click="store.discardUnresolved()"
              >放弃这条未确认记录</el-button
            >
          </div>
        </section>

        <!-- 开始结果 -->
        <section
          v-if="state.startOutcome !== null"
          class="review-card review-card--emphasis"
          aria-label="开始结果"
        >
          <h2>{{ startReused ? '已继续这场已有的复习' : '已开始这场复习' }}</h2>
          <p class="field-hint">
            <template v-if="startReused">
              服务端识别到这个计划已经有一场未结束的复习，本次直接复用它（不是新建）。
            </template>
            <template v-else> 第一题正在由服务端生成；进入场次后可以显式接收出题进度。 </template>
          </p>
          <div class="form-actions">
            <el-button type="primary" size="small" @click="enterSession">进入复习场次</el-button>
          </div>
        </section>

        <!-- 未到期：提前复习必须明确确认 -->
        <section
          v-if="state.earlyPrompt"
          class="review-card review-card--emphasis"
          aria-label="提前复习确认"
        >
          <h2>这个计划还没有到期</h2>
          <p class="field-hint">
            服务端判定还没到下次复习时间。提前复习会生成新的题目与评价（需要 AI 运行时），
            确定要以「提前复习」开始吗？
          </p>
          <div class="form-actions">
            <el-button
              type="primary"
              size="small"
              :disabled="!store.canStart"
              @click="onConfirmEarly"
            >
              确认提前开始复习
            </el-button>
            <el-button size="small" @click="store.cancelEarlyStart()">取消，暂不开始</el-button>
          </div>
        </section>

        <div v-if="!state.deleted" class="form-actions review-actions">
          <el-button
            type="primary"
            size="small"
            :disabled="!store.canStart || state.unresolved !== null"
            :loading="state.action === 'start'"
            @click="onStart"
          >
            开始复习
          </el-button>
          <el-button
            v-if="plan.status === 'active'"
            size="small"
            :disabled="!store.canWrite"
            :loading="state.action === 'pause'"
            @click="store.pause()"
          >
            暂停计划
          </el-button>
          <el-button
            v-if="plan.status === 'paused'"
            size="small"
            :disabled="!store.canWrite"
            :loading="state.action === 'resume'"
            @click="store.resume()"
          >
            恢复计划
          </el-button>
          <el-button
            v-if="plan.status === 'active'"
            size="small"
            :disabled="!store.canWrite"
            :loading="state.action === 'snooze'"
            @click="store.snooze()"
          >
            推迟提醒 24 小时
          </el-button>
          <el-button size="small" :disabled="!store.canWrite" @click="store.requestDelete()">
            删除计划…
          </el-button>
          <el-button size="small" :disabled="state.loading" @click="store.refresh()"
            >重新读取</el-button
          >
        </div>

        <p v-if="state.confirmDelete" class="notice-bar notice-bar--warning" role="alert">
          删除的是这个复习计划本身（保留历史复习记录），删除后不能靠页面恢复。
          <span class="form-actions">
            <el-button
              size="small"
              type="danger"
              :loading="state.action === 'delete'"
              @click="store.deletePlan()"
            >
              确认删除计划
            </el-button>
            <el-button size="small" @click="store.cancelDelete()">取消</el-button>
          </span>
        </p>

        <!-- 历史场次 -->
        <section class="review-section" aria-label="这个计划的复习历史">
          <div class="review-section__head">
            <h2>复习历史</h2>
            <div class="form-actions">
              <el-button size="small" :disabled="state.historyLoading" @click="store.loadHistory()"
                >刷新</el-button
              >
              <el-button size="small" :disabled="!store.canHistoryPrev" @click="store.historyPrev()"
                >上一页</el-button
              >
              <el-button size="small" :disabled="!store.canHistoryNext" @click="store.historyNext()"
                >下一页</el-button
              >
            </div>
          </div>
          <p v-if="state.historyError !== ''" class="notice-bar notice-bar--warning" role="alert">
            {{ state.historyError }}
          </p>
          <StateBlock
            v-if="state.historyLoading && !state.historyLoaded"
            variant="loading"
            title="正在读取复习历史…"
          />
          <StateBlock
            v-else-if="state.historyLoaded && state.history.length === 0"
            variant="empty"
            title="这个计划还没有复习记录"
          />
          <template v-else-if="state.history.length > 0">
            <ul class="plain-list">
              <li v-for="summary in state.history" :key="summary.id" class="review-history">
                <div class="review-plan__head">
                  <strong>{{ SESSION_STATUS_LABELS[summary.status] }}</strong>
                  <span class="badge">{{ resultLabel(summary) }}</span>
                  <span class="badge">{{ summary.itemCount }} 题</span>
                </div>
                <p class="field-hint">
                  开始阶段 {{ stageLabel(summary.startStage) }} · 创建
                  {{ formatDateTime(summary.createdAt) }}
                  <template v-if="summary.finishedAt !== null">
                    · 结束 {{ formatDateTime(summary.finishedAt) }}
                  </template>
                </p>
                <el-button size="small" @click="openSession(summary)">查看场次</el-button>
              </li>
            </ul>
            <p class="field-hint">共 {{ state.historyTotal }} 场复习。</p>
          </template>
        </section>
      </template>
    </template>
  </section>
</template>
