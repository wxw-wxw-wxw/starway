<script setup lang="ts">
import { computed, ref, watch } from 'vue'

import type { RunStatus } from '@/api/ai/enums'
import { MAX_SIDE_QUESTION_CHARS } from '@/api/side/sideApi'
import { renderMarkdown } from '@/markdown/render'
import { useSide } from '@/side/useSide'
import StateBlock from '@/components/StateBlock.vue'

/**
 * AI 旁路面板（工作台右侧）。
 *
 * 显示纪律：
 * - 正式回答只认**权威 `answer_content`**（`publishedAnswer`）；
 * - delta 只作为「生成中草稿」单独显示，不能冒充已完成答案；
 * - 服务端 `side_resource_not_found` 是**一个合并码**，界面按当前上下文说明「找不到哪一样」；
 * - **请求级恢复区放在历史列表之外**：创建结果未知、连 interaction.id 都还没有时，
 *   列表是空的，恢复控件照样要在（否则用户既看不到状态、又被锁住发送）。
 */
const side = useSide()
const state = computed(() => side.state)

const emit = defineEmits<{ revealAnchor: [messageId: string] }>()

const draft = ref('')
const confirmDelete = ref(false)
const confirmReplace = ref(false)
/** 线程列表是**显式入口**：打开它才去读，不影响「打开旁路 = 一次线程读写」的调用形状。 */
const threadsOpen = ref(false)

async function onToggleThreads(): Promise<void> {
  threadsOpen.value = !threadsOpen.value
  if (threadsOpen.value && state.value.threads.length === 0) {
    await side.loadThreads()
  }
}

// 认证身份变了：这些只属于「上一个人」的本地输入与确认态必须一起清掉。
watch(
  () => state.value.identity,
  () => {
    draft.value = ''
    confirmDelete.value = false
    confirmReplace.value = false
  },
)

/** 锚点摘要：截短**只用于展示**，不冒充服务端锚点。 */
const anchorSummary = computed(() => {
  const thread = state.value.thread
  if (thread === null) {
    return ''
  }
  return `锚点消息 ${thread.anchorMessageId.slice(0, 8)}…（第 ${thread.summaryThroughTurnNumber} 轮已总结）`
})

const threadClosed = computed(
  () => state.value.thread !== null && state.value.thread.closedAt !== null,
)
const threadDeleted = computed(
  () => state.value.thread !== null && state.value.thread.deletedAt !== null,
)

const busy = computed(() => state.value.phase === 'sending' || state.value.phase === 'streaming')

/** 恢复区：结果未知时（哪怕一条历史都读不到）也要给出可用的恢复入口。 */
const recoveryVisible = computed(
  () => state.value.unresolved || (side.hasOutstandingIntent && !busy.value),
)

const outstandingShort = computed(() => {
  const id = state.value.outstandingRequestId
  return id === null ? '' : `${id.slice(0, 8)}…`
})

function runStatusLabel(status: RunStatus): string {
  switch (status) {
    case 'pending':
      return '排队中'
    case 'running':
      return '进行中'
    case 'completed':
      return '已完成'
    case 'failed':
      return '失败'
    case 'cancelled':
      return '已取消'
    default:
      return status
  }
}

function isActive(interactionId: string): boolean {
  return state.value.activeInteractionId === interactionId
}

function answerOf(interaction: { id: string; answerContent: string }): string {
  return interaction.answerContent
}

function isCurrentThread(threadId: string): boolean {
  return state.value.thread?.id === threadId
}

const renderedAnswer = computed(() => {
  const answer = side.publishedAnswer
  return answer === null ? '' : renderMarkdown(answer)
})

const renderedDraft = computed(() => renderMarkdown(state.value.draft))

async function onSend(): Promise<void> {
  const question = draft.value
  if (question.trim() === '') {
    return
  }
  // 只有**确实发出去了**才清输入框；本地拒绝（超长/未登录）保留内容让用户改。
  const accepted = await side.send(question)
  if (accepted && draft.value === question) {
    draft.value = ''
  }
}

async function onDelete(): Promise<void> {
  if (!confirmDelete.value) {
    confirmDelete.value = true
    return
  }
  confirmDelete.value = false
  await side.deleteThread()
}
</script>

<template>
  <aside v-if="state.open" class="side-panel" aria-label="旁路追问">
    <header class="side-panel__head">
      <h3 class="side-panel__title">围绕这条回答追问</h3>
      <div class="side-panel__actions">
        <el-button size="small" :disabled="busy" @click="side.refresh()">刷新</el-button>
        <el-button size="small" :disabled="busy" @click="onDelete">
          {{ confirmDelete ? '确认删除' : '删除线程…' }}
        </el-button>
        <el-button v-if="confirmDelete" size="small" @click="confirmDelete = false">取消</el-button>
        <el-button size="small" @click="side.close()">关闭</el-button>
      </div>
    </header>

    <p class="field-hint">
      {{ anchorSummary }}
      <el-button
        v-if="state.thread !== null"
        size="small"
        text
        @click="emit('revealAnchor', state.thread.anchorMessageId)"
      >
        查看原回答
      </el-button>
    </p>
    <p v-if="threadDeleted" class="notice-bar notice-bar--warning" role="alert">
      这条线程已被删除，不能再追问。
    </p>
    <p v-else-if="threadClosed" class="notice-bar notice-bar--warning" role="alert">
      这条线程已关闭，不能再追问。
    </p>

    <p v-if="state.error !== ''" class="notice-bar notice-bar--warning" role="alert">
      {{ state.error }}
    </p>
    <p v-if="state.notice !== ''" class="notice-bar notice-bar--info" role="status">
      {{ state.notice }}
    </p>

    <!-- 请求级恢复区：放在列表**之外**，没有 interaction.id 时依然可用 -->
    <section v-if="recoveryVisible" class="side-panel__recovery" aria-label="未确认的追问">
      <p class="field-hint">
        有一次追问的结果还没确认（请求编号
        {{ outstandingShort }}）。核对与重放都会用**同一个编号**， 不会换号重发。
      </p>
      <div class="form-actions">
        <el-button size="small" :disabled="busy" @click="side.reconcile()">
          重新查询状态
        </el-button>
        <el-button size="small" :disabled="busy" @click="side.replayFrozen()">
          同号重放这次
        </el-button>
        <el-button size="small" :disabled="busy" @click="side.discardIntent()">
          放弃这次未确认的追问
        </el-button>
      </div>
    </section>

    <StateBlock
      v-if="state.threadLoading && state.thread === null"
      variant="loading"
      title="正在读取旁路线程…"
    />

    <template v-else>
      <StateBlock v-if="state.phase === 'opening'" variant="loading" title="正在打开旁路…" />

      <!-- 线程列表：最小的真实切换入口（显式打开，首次打开才去读） -->
      <div class="form-actions">
        <el-button size="small" text @click="onToggleThreads">
          {{ threadsOpen ? '收起线程列表' : '这条会话的线程列表' }}
        </el-button>
      </div>
      <section v-if="threadsOpen" class="side-panel__threads" aria-label="这条会话的旁路线程">
        <p v-if="state.threadsLoading && state.threads.length === 0" class="field-hint">
          正在读取线程列表…
        </p>
        <p v-else-if="state.threads.length === 0" class="field-hint">
          这条会话里还没有其它旁路线程。
        </p>
        <template v-else>
          <p class="field-hint">这条会话的相关线程（共 {{ state.threadsTotal }} 条）：</p>
          <ul class="plain-list">
            <li v-for="item in state.threads" :key="item.id">
              <el-button size="small" text @click="side.reopenThread(item)">
                锚点 {{ item.anchorMessageId.slice(0, 8) }}… · 第 {{ item.nextTurnNumber - 1 }} 问
                {{ isCurrentThread(item.id) ? '（当前）' : '' }}
              </el-button>
            </li>
          </ul>
          <el-button v-if="state.threadsHasMore" size="small" text @click="side.loadMoreThreads()">
            加载更多线程
          </el-button>
        </template>
        <p v-if="state.threadsError !== ''" class="field-error">{{ state.threadsError }}</p>
      </section>

      <StateBlock
        v-if="state.historyError !== ''"
        variant="error"
        title="旁路历史读取失败"
        :description="state.historyError"
      >
        <el-button size="small" @click="side.refresh()">重试</el-button>
      </StateBlock>
      <template v-else>
        <p v-if="state.historyLoading && state.interactions.length === 0" class="field-hint">
          正在读取这条旁路的历史…
        </p>
        <p v-else-if="state.interactions.length === 0" class="field-hint">
          还没有追问。下面的输入框就是用来连续追问这条回答的。
        </p>

        <ul class="side-list">
          <li
            v-for="interaction in state.interactions"
            :key="interaction.id"
            class="side-list__item"
          >
            <p class="side-list__q">
              第 {{ interaction.turnNumber }} 问：{{ interaction.questionContent }}
            </p>

            <div v-if="isActive(interaction.id)">
              <!-- 正式回答只认权威 answer_content -->
              <div v-if="renderedAnswer !== ''" class="side-list__a">
                <p class="field-hint">已接纳的权威回答：</p>
                <div class="markdown-body" v-html="renderedAnswer" />
              </div>
              <div v-else-if="state.draft !== ''" class="side-list__draft">
                <p class="field-hint">生成中草稿（未经正式接纳，仅供参考）</p>
                <div class="markdown-body" v-html="renderedDraft" />
              </div>
              <p v-else class="field-hint">
                状态：{{ runStatusLabel(interaction.latestRun?.run.status ?? 'pending') }}
              </p>
              <ul v-if="state.notices.length > 0" class="plain-list">
                <li v-for="notice in state.notices" :key="notice.code">
                  轨迹提示：{{ notice.message === '' ? notice.code : notice.message }}
                </li>
              </ul>
              <div class="form-actions">
                <el-button size="small" :disabled="!busy" @click="side.stopReceiving()">
                  停止接收
                </el-button>
                <!-- 重试只按**真实终态**准入：失败/取消的已结算轮次才可点 -->
                <el-button
                  v-if="state.canRetry"
                  size="small"
                  :disabled="state.unresolved || busy"
                  @click="side.retry()"
                >
                  重试这次（新编号，不重发问题）
                </el-button>
              </div>
            </div>

            <template v-else>
              <div v-if="answerOf(interaction) !== ''" class="side-list__a">
                <div class="markdown-body" v-html="renderMarkdown(answerOf(interaction))" />
              </div>
              <p v-else class="field-hint">
                尚未完成（最近一次运行：{{
                  interaction.latestRun === null
                    ? '没有运行摘要'
                    : runStatusLabel(interaction.latestRun.run.status)
                }}）
              </p>
            </template>
          </li>
        </ul>

        <div class="form-actions">
          <el-button v-if="state.historyHasMore" size="small" @click="side.loadMoreHistory()">
            加载更早的追问
          </el-button>
          <el-button v-if="side.hasNewerHistory" size="small" @click="side.loadNewerHistory()">
            回到更新的追问
          </el-button>
        </div>
        <!-- 新轮次可以先于下一次分页查询被权威接纳；旧 total 不能冒充当前总数。 -->
        <p class="field-hint">已载入 {{ state.interactions.length }} 条追问。</p>
      </template>
    </template>

    <div class="side-panel__composer">
      <label class="field">
        <span class="field__label">
          继续追问（最多 {{ MAX_SIDE_QUESTION_CHARS }} 字；旁路没有图片与回答偏好）
        </span>
        <el-input v-model="draft" type="textarea" :rows="2" :disabled="busy" />
      </label>
      <div class="form-actions">
        <el-button type="primary" size="small" :disabled="!side.canSend" @click="onSend">
          追问
        </el-button>
      </div>
      <p v-if="confirmReplace" class="field-hint">
        （替换固定上下文的确认由 Pin 区负责，这里不会自动改变 Pin。）
      </p>
    </div>
  </aside>
</template>
