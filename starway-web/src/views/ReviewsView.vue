<script setup lang="ts">
import { computed, onMounted, onUnmounted, watch } from 'vue'

import type { ReviewPlan } from '@/api/learning/parse'
import type { PlanStatus } from '@/api/review/enums'
import { PLAN_STATUS_LABELS, STAGE_LABELS } from '@/api/review/enums'
import StateBlock from '@/components/StateBlock.vue'
import { createOverviewStore } from '@/review/overviewStore'
import { provideReviewOverview } from '@/review/useReview'
import { useSession } from '@/auth/useSession'
import { formatDateTime } from '@/utils/format'

/**
 * 复习中心首页：待复习与全部计划。
 *
 * - 到期提醒**只做读**：间隔由服务端 `poll_interval_seconds` 决定，页面隐藏/注销即清；
 * - 计划只有 active/paused；「全部」筛选不带 status（空串会被后端当非法筛选）；
 * - 知识点公开数据只有编号：这里显示保守编号，不虚构名称。
 */
const session = useSession()
const store = provideReviewOverview(createOverviewStore(session))
const state = computed(() => store.state)

onMounted(() => {
  if (!state.value.dueLoaded && !state.value.planLoaded && !state.value.dueLoading) {
    void store.load()
  }
})

onUnmounted(() => {
  store.dispose()
})

// 换身份：只清本地确认态（store 自己会重置数据）。
watch(
  () => state.value.identity,
  () => {
    store.pokeVisible()
  },
)

const statusOptions: { value: '' | PlanStatus; label: string }[] = [
  { value: '', label: '全部' },
  { value: 'active', label: PLAN_STATUS_LABELS.active },
  { value: 'paused', label: PLAN_STATUS_LABELS.paused },
]

const pollSeconds = computed(() => state.value.pollIntervalSeconds)

const dueStart = computed(() => (state.value.dueTotal === 0 ? 0 : state.value.dueOffset + 1))
const dueEnd = computed(() => state.value.dueOffset + state.value.dueItems.length)
const planStart = computed(() => (state.value.planTotal === 0 ? 0 : state.value.planOffset + 1))
const planEnd = computed(() => state.value.planOffset + state.value.planItems.length)

function stageLabel(stage: number): string {
  return STAGE_LABELS[stage] ?? `阶段 ${stage}`
}

function planStatusLabel(status: ReviewPlan['status']): string {
  return PLAN_STATUS_LABELS[status]
}

function onStatusChange(): void {
  void store.setPlanStatus(state.value.planStatus)
}

function shortId(id: string): string {
  return id.length <= 12 ? id : `${id.slice(0, 8)}…`
}
</script>

<template>
  <section>
    <h1 class="page-title">复习中心</h1>
    <p class="page-subtitle">
      复习计划来自你在学习记录里做出的复习判断。这里的「待复习」只是提醒，不会自动开始出题或评价。
    </p>

    <p v-if="pollSeconds !== null" class="field-hint" role="status">
      待复习列表建议每
      {{ pollSeconds }} 秒刷新一次（服务端下发；只在页面可见时刷新，切换页面或退出即停止）。
    </p>
    <p v-if="state.notice !== ''" class="notice-bar notice-bar--info" role="status">
      {{ state.notice }}
    </p>

    <!-- ——————————————— 待复习 ——————————————— -->
    <section class="review-section" aria-label="待复习计划">
      <div class="review-section__head">
        <h2>待复习</h2>
        <div class="form-actions">
          <el-button size="small" :disabled="state.dueLoading" @click="store.refreshDue()">
            刷新
          </el-button>
          <el-button size="small" :disabled="!store.canDuePrev" @click="store.duePrev()">
            上一页
          </el-button>
          <el-button size="small" :disabled="!store.canDueNext" @click="store.dueNext()">
            下一页
          </el-button>
        </div>
      </div>

      <p v-if="state.dueError !== ''" class="notice-bar notice-bar--warning" role="alert">
        {{ state.dueError }}
      </p>
      <StateBlock
        v-if="state.dueLoading && !state.dueLoaded"
        variant="loading"
        title="正在读取待复习计划…"
      />
      <StateBlock
        v-else-if="!state.dueLoaded && state.dueError !== ''"
        variant="error"
        title="待复习列表读取失败"
        :description="state.dueError"
      >
        <el-button size="small" @click="store.refreshDue()">重试</el-button>
      </StateBlock>
      <StateBlock
        v-else-if="state.dueLoaded && state.dueItems.length === 0"
        variant="empty"
        title="现在没有到期需要复习的计划"
        description="到了服务端排期的下次复习时间后，这里会出现对应计划。"
      />

      <template v-else-if="state.dueItems.length > 0">
        <ul class="plain-list review-plans">
          <li v-for="plan in state.dueItems" :key="plan.id" class="review-plan">
            <div class="review-plan__head">
              <strong>知识点 {{ shortId(plan.knowledgePointId) }}</strong>
              <span class="badge">{{ planStatusLabel(plan.status) }}</span>
              <span class="badge">{{ stageLabel(plan.stage) }}</span>
            </div>
            <p class="field-hint">
              下次复习：{{ formatDateTime(plan.nextReviewAt) }}
              <template v-if="plan.snoozedUntil !== null">
                · 已推迟提醒到 {{ formatDateTime(plan.snoozedUntil) }}
              </template>
              · 版本 v{{ plan.version }}
            </p>
            <RouterLink :to="`/app/reviews/plans/${plan.id}`">
              <el-button size="small" type="primary">进入计划</el-button>
            </RouterLink>
          </li>
        </ul>
        <p v-if="state.dueTotal > state.dueLimit" class="field-hint">
          显示 {{ dueStart }}–{{ dueEnd }}，共 {{ state.dueTotal }} 个到期计划。
        </p>
      </template>
    </section>

    <!-- ——————————————— 全部计划 ——————————————— -->
    <section class="review-section" aria-label="全部复习计划">
      <div class="review-section__head">
        <h2>全部计划</h2>
        <div class="form-actions">
          <el-select v-model="state.planStatus" size="small" @change="onStatusChange">
            <el-option
              v-for="option in statusOptions"
              :key="option.value"
              :label="option.label"
              :value="option.value"
            />
          </el-select>
          <el-button
            size="small"
            :disabled="state.planLoading"
            @click="store.setPlanStatus(state.planStatus)"
          >
            应用筛选
          </el-button>
          <el-button size="small" :disabled="!store.canPlanPrev" @click="store.planPrev()">
            上一页
          </el-button>
          <el-button size="small" :disabled="!store.canPlanNext" @click="store.planNext()">
            下一页
          </el-button>
        </div>
      </div>

      <p v-if="state.planError !== ''" class="notice-bar notice-bar--warning" role="alert">
        {{ state.planError }}
      </p>
      <p
        v-if="state.planLoading && state.planLoaded"
        class="notice-bar notice-bar--info"
        role="status"
      >
        正在按新条件读取；下面的旧数据只能参考。
      </p>

      <StateBlock
        v-if="state.planLoading && !state.planLoaded"
        variant="loading"
        title="正在读取复习计划…"
      />
      <StateBlock
        v-else-if="!state.planLoaded && state.planError !== ''"
        variant="error"
        title="复习计划读取失败"
        :description="state.planError"
      >
        <el-button size="small" @click="store.setPlanStatus(state.planStatus)">重试</el-button>
      </StateBlock>
      <StateBlock
        v-else-if="state.planLoaded && state.planItems.length === 0"
        variant="empty"
        title="当前条件下还没有复习计划"
        description="计划来自学习记录里「已掌握 / 需要复习」的判断，不会在这里凭空创建。"
      />

      <template v-else-if="state.planItems.length > 0">
        <ul class="plain-list review-plans">
          <li v-for="plan in state.planItems" :key="plan.id" class="review-plan">
            <div class="review-plan__head">
              <strong>知识点 {{ shortId(plan.knowledgePointId) }}</strong>
              <span class="badge">{{ planStatusLabel(plan.status) }}</span>
              <span class="badge">{{ stageLabel(plan.stage) }}</span>
            </div>
            <p class="field-hint">
              下次复习：{{ formatDateTime(plan.nextReviewAt) }}
              <template v-if="plan.lastReviewedAt !== null">
                · 上次复习：{{ formatDateTime(plan.lastReviewedAt) }}
              </template>
              · 版本 v{{ plan.version }}
            </p>
            <p class="field-hint">计划编号：{{ plan.id }}</p>
            <RouterLink :to="`/app/reviews/plans/${plan.id}`">
              <el-button size="small">查看计划与历史</el-button>
            </RouterLink>
          </li>
        </ul>
        <p v-if="state.planTotal > state.planLimit" class="field-hint">
          显示 {{ planStart }}–{{ planEnd }}，共 {{ state.planTotal }} 个计划。
        </p>
      </template>
    </section>
  </section>
</template>
