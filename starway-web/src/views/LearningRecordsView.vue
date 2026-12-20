<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'

import {
  EVIDENCE_DIRECTION_LABELS,
  EVIDENCE_STRENGTH_LABELS,
  EVENT_STATUSES,
  EVENT_STATUS_LABELS,
  KNOWN_SOURCE_LABELS,
  REVIEW_DECISION_LABELS,
} from '@/api/learning/enums'
import type { ReviewDecision } from '@/api/learning/enums'
import type { LearningEvent } from '@/api/learning/parse'
import { useSession } from '@/auth/useSession'
import StateBlock from '@/components/StateBlock.vue'
import {
  canDecide,
  canDelete,
  canDispute,
  canResolve,
  canRestore,
  useLearningEvents,
} from '@/learning/useLearning'
import type { EventFilters } from '@/learning/eventsStore'
import { formatDateTime } from '@/utils/format'

/**
 * 学习记录。
 *
 * 显示纪律：
 * - 状态与动作按后端准入矩阵给出，真正授权仍在后端；
 * - 删除只对 main/side 派生记录开放，且二次确认绑定「这条记录 + 当前账号」；
 * - `hidden/disputed/superseded` 只展示，不造不存在的反向动作；
 * - 没有单事件 GET：未确认时只做**有界**核对（重读当前页），不扫全库；
 * - 未知 `event_type`/`source_type` 原样展示，不让新类型打坏整页。
 */
const session = useSession()
const store = useLearningEvents()
const state = computed(() => store.state)

const role = computed(() => session.state.user?.role)
const confirmDeleteId = ref('')
const confirmDecision = reactive<Record<string, ReviewDecision | ''>>({})

const draftFilters = reactive<EventFilters>({
  subject: '',
  educationStage: '',
  knowledgePointKey: '',
  status: '',
})

onMounted(() => {
  if (!state.value.loaded && !state.value.loading) {
    void store.load()
  }
})

// 换身份：本地确认态一律作废。
watch(
  () => state.value.identity,
  () => {
    confirmDeleteId.value = ''
    for (const key of Object.keys(confirmDecision)) {
      delete confirmDecision[key]
    }
  },
)

const statusOptions = EVENT_STATUSES.map((value) => ({
  value,
  label: EVENT_STATUS_LABELS[value],
}))

function sourceLabel(sourceType: string): string {
  return KNOWN_SOURCE_LABELS[sourceType] ?? sourceType
}

function eventTypeLabel(eventType: string): string {
  // event_type 是自由字符串：已知的给中文说明，未知的原样展示。
  if (eventType === 'learning_signal') {
    return '学习信号'
  }
  if (eventType === 'user_self_assessment') {
    return '用户自评'
  }
  if (eventType === 'review_summary') {
    return '复习小结'
  }
  if (eventType.startsWith('user_review_decision_')) {
    return '复习判断'
  }
  return eventType
}

function rowOf(eventId: string) {
  return state.value.rows[eventId]
}

function pendingOf(eventId: string): boolean {
  return state.value.rows[eventId]?.pending === true
}

function hasUnconfirmed(eventId: string): boolean {
  return (state.value.rows[eventId]?.unconfirmed ?? '') !== ''
}

async function onApply(): Promise<void> {
  await store.setFilters({ ...draftFilters })
}

async function onReset(): Promise<void> {
  draftFilters.subject = ''
  draftFilters.educationStage = ''
  draftFilters.knowledgePointKey = ''
  draftFilters.status = ''
  await store.setFilters({ ...draftFilters })
}

function onDelete(event: LearningEvent): void {
  if (confirmDeleteId.value !== event.id) {
    confirmDeleteId.value = event.id
    return
  }
  confirmDeleteId.value = ''
  void store.deleteEvent(event.id)
}

function onDecision(event: LearningEvent, decision: ReviewDecision): void {
  confirmDecision[event.id] = ''
  void store.submitDecision(event.id, decision)
}

/** 冻结的未确认操作（与行内提示分开；目标不在当前页时也在这里可见）。 */
const unresolvedList = computed(() =>
  Object.values(state.value.unresolved).sort((left, right) =>
    left.eventId.localeCompare(right.eventId),
  ),
)

const pageStart = computed(() => (state.value.total === 0 ? 0 : state.value.offset + 1))
const pageEnd = computed(() => state.value.offset + state.value.items.length)
</script>

<template>
  <section>
    <h1 class="page-title">学习记录</h1>
    <p class="page-subtitle">
      这里是根据你的学习过程整理出的记录。置信度是证据元数据，不是成绩或能力百分比。
    </p>

    <form class="filter-bar" @submit.prevent="onApply">
      <label class="field">
        <span class="field__label">学科（精确匹配，可空）</span>
        <el-input v-model="draftFilters.subject" placeholder="例如：数学" />
      </label>
      <label class="field">
        <span class="field__label">学段（精确匹配，可空）</span>
        <el-input v-model="draftFilters.educationStage" placeholder="例如：初中" />
      </label>
      <label class="field">
        <span class="field__label">知识点键（精确匹配，可空）</span>
        <el-input v-model="draftFilters.knowledgePointKey" placeholder="例如：function.linear" />
      </label>
      <label class="field">
        <span class="field__label">状态</span>
        <el-select v-model="draftFilters.status" clearable placeholder="全部">
          <el-option
            v-for="option in statusOptions"
            :key="option.value"
            :label="option.label"
            :value="option.value"
          />
        </el-select>
      </label>
      <div class="form-actions">
        <el-button type="primary" native-type="submit" :disabled="!store.canApply">
          应用筛选
        </el-button>
        <el-button :disabled="!store.canApply" @click="onReset">重置</el-button>
        <el-button :disabled="!store.canApply" @click="store.refresh()">刷新</el-button>
      </div>
    </form>

    <p v-if="state.error !== ''" class="notice-bar notice-bar--warning" role="alert">
      {{ state.error }}
    </p>
    <p v-if="state.notice !== ''" class="notice-bar notice-bar--info" role="status">
      {{ state.notice }}
    </p>

    <p v-if="state.loading && state.loaded" class="notice-bar notice-bar--info" role="status">
      正在按当前条件读取新结果；下面的旧数据只能参考，暂时不能对它做操作。
    </p>

    <section v-if="unresolvedList.length > 0" class="learning-unresolved" aria-label="未确认的操作">
      <p class="field-hint">
        有
        {{ unresolvedList.length }}
        次操作的结果还没确认。这里按<strong>记录</strong>保留，切换筛选或分页都不会丢；
        核对只重读当前页，不会扫描全部记录。
      </p>
      <ul class="plain-list">
        <li v-for="item in unresolvedList" :key="item.eventId">
          <span class="field-hint">
            记录 {{ item.eventId.slice(0, 8) }}… ·
            {{
              item.action === 'review-decision'
                ? `复习判断（${item.decision === 'mastered' ? '已掌握' : '需要复习'}）`
                : item.action === 'delete'
                  ? '删除'
                  : item.action === 'resolve'
                    ? '标记已掌握'
                    : item.action === 'restore'
                      ? '恢复记录'
                      : '提出异议'
            }}
          </span>
          <el-button
            size="small"
            :disabled="pendingOf(item.eventId)"
            @click="store.reconcile(item.eventId)"
          >
            核对
          </el-button>
          <el-button size="small" @click="store.discardUnresolved(item.eventId)">
            放弃这条未确认记录
          </el-button>
        </li>
      </ul>
    </section>

    <StateBlock v-if="state.loading && !state.loaded" variant="loading" title="正在读取学习记录…" />
    <StateBlock
      v-else-if="!state.loaded"
      variant="error"
      title="学习记录读取失败"
      :description="state.error || '请稍后重试'"
    >
      <el-button size="small" @click="store.refresh()">重试</el-button>
    </StateBlock>
    <StateBlock
      v-else-if="state.items.length === 0 && state.offset === 0 && state.total === 0"
      variant="empty"
      title="当前条件下还没有学习记录"
      description="可以放宽筛选条件，或先在 Polaris 里学习一段时间再来。"
    />

    <template v-else>
      <p v-if="state.items.length === 0" class="notice-bar notice-bar--info" role="status">
        这一页已经没有记录了（共 {{ state.total }} 条）；可以返回上一页继续查看。
      </p>
      <ul class="plain-list learning-records">
        <li v-for="event in state.items" :key="event.id" class="learning-record">
          <div class="learning-record__head">
            <strong>{{ event.knowledgePointLabel }}</strong>
            <span class="badge">{{ EVENT_STATUS_LABELS[event.status] }}</span>
            <span class="field-hint">{{ formatDateTime(event.occurredAt) }}</span>
          </div>
          <p class="learning-record__summary">{{ event.summary }}</p>
          <p class="field-hint">
            {{ eventTypeLabel(event.eventType) }} · 来源 {{ sourceLabel(event.sourceType) }} · 证据
            {{ EVIDENCE_DIRECTION_LABELS[event.evidenceDirection] }}/{{
              EVIDENCE_STRENGTH_LABELS[event.evidenceStrength]
            }}
            · 置信度 {{ event.confidence.toFixed(2) }}
          </p>

          <details class="learning-record__facts">
            <summary>查看来源与版本等事实</summary>
            <dl class="info-grid info-grid--compact">
              <dt>记录编号</dt>
              <dd>{{ event.id }}</dd>
              <dt>知识点键</dt>
              <dd>{{ event.knowledgePointKey }}</dd>
              <dt>知识点编号</dt>
              <dd>{{ event.knowledgePointId ?? '未提供' }}</dd>
              <dt>来源编号</dt>
              <dd>{{ event.sourceId }}</dd>
              <dt>来源会话</dt>
              <dd>
                {{ event.conversationId ?? '未提供' }}
                <span v-if="event.conversationId" class="field-hint">
                  （可在 Polaris 按会话查找）
                </span>
              </dd>
              <dt>来源运行</dt>
              <dd>
                {{ event.sourceAgentRunId ?? '未提供' }}
                <span v-if="event.sourceAgentRunId" class="field-hint">
                  （内部运行编号，不是请求编号，不能直接拼接口）
                </span>
              </dd>
              <dt>学科 / 学段</dt>
              <dd>{{ event.subject ?? '未提供' }} / {{ event.educationStage ?? '未提供' }}</dd>
              <dt>版本</dt>
              <dd>v{{ event.version }}</dd>
              <dt>转化时间</dt>
              <dd>{{ event.resolvedAt ?? '未提供' }}</dd>
            </dl>
          </details>

          <p v-if="rowOf(event.id)?.error" class="notice-bar notice-bar--warning" role="alert">
            {{ rowOf(event.id)?.error }}
          </p>
          <p v-if="rowOf(event.id)?.notice" class="notice-bar notice-bar--info" role="status">
            {{ rowOf(event.id)?.notice }}
          </p>
          <div v-if="rowOf(event.id)?.decision" class="notice-bar notice-bar--info" role="status">
            复习判断已记录：{{
              rowOf(event.id)?.decision?.decisionRecorded ? '本次写入' : '此前已记录'
            }}；
            {{
              rowOf(event.id)?.decision?.planCreated
                ? '新建了复习计划'
                : rowOf(event.id)?.decision?.planUpdated
                  ? '更新了复习计划'
                  : '没有新建或更新计划'
            }}。
            <template v-if="rowOf(event.id)?.decision?.plan">
              计划阶段 S{{ rowOf(event.id)?.decision?.plan?.stage }}，下次复习
              {{ rowOf(event.id)?.decision?.plan?.nextReviewAt }}。
            </template>
          </div>
          <div v-if="hasUnconfirmed(event.id)" class="form-actions">
            <span class="field-hint">这次操作的结果还没确认。</span>
            <el-button
              size="small"
              :disabled="pendingOf(event.id) || !state.ready"
              @click="store.reconcile(event.id)"
            >
              重新读取当前页核对
            </el-button>
            <el-button size="small" @click="store.clearRow(event.id)">稍后再说</el-button>
            <el-button size="small" @click="store.discardUnresolved(event.id)">
              放弃这条未确认记录
            </el-button>
          </div>

          <div class="form-actions">
            <el-button
              v-if="canResolve(event)"
              size="small"
              :disabled="pendingOf(event.id) || !state.ready"
              @click="store.runAction(event.id, 'resolve')"
            >
              标记这条已掌握
            </el-button>
            <el-button
              v-if="canRestore(event)"
              size="small"
              :disabled="pendingOf(event.id) || !state.ready"
              @click="store.runAction(event.id, 'restore')"
            >
              恢复这条记录
            </el-button>
            <el-button
              v-if="canDispute(event)"
              size="small"
              :disabled="pendingOf(event.id) || !state.ready"
              @click="store.runAction(event.id, 'dispute')"
            >
              提出异议
            </el-button>
            <template v-if="canDelete(event)">
              <el-button
                v-if="confirmDeleteId === event.id"
                size="small"
                type="danger"
                :disabled="pendingOf(event.id) || !state.ready"
                @click="onDelete(event)"
              >
                确认删除这条学习记录
              </el-button>
              <el-button
                v-if="confirmDeleteId === event.id"
                size="small"
                @click="confirmDeleteId = ''"
              >
                取消
              </el-button>
              <el-button
                v-else
                size="small"
                type="danger"
                text
                :disabled="pendingOf(event.id) || !state.ready"
                @click="onDelete(event)"
              >
                删除…
              </el-button>
            </template>

            <template v-if="canDecide(event, role)">
              <span class="field-hint">知识点自评：</span>
              <el-button
                size="small"
                :disabled="pendingOf(event.id) || !state.ready"
                @click="onDecision(event, 'mastered')"
              >
                {{ REVIEW_DECISION_LABELS.mastered }}
              </el-button>
              <el-button
                size="small"
                :disabled="pendingOf(event.id) || !state.ready"
                @click="onDecision(event, 'needs_review')"
              >
                {{ REVIEW_DECISION_LABELS.needs_review }}
              </el-button>
            </template>
            <span
              v-else-if="role === 'student' && event.knowledgePointId === null"
              class="field-hint"
            >
              这条记录还没有规范的知识点，暂时不能安排复习。
            </span>
          </div>
        </li>
      </ul>

      <div class="form-actions">
        <el-button size="small" :disabled="!store.canPrev" @click="store.prevPage()">
          上一页
        </el-button>
        <span class="field-hint">
          第 {{ pageStart }}–{{ pageEnd }} 条 / 共 {{ state.total }} 条
        </span>
        <el-button size="small" :disabled="!store.canNext" @click="store.nextPage()">
          下一页
        </el-button>
      </div>
    </template>
  </section>
</template>
