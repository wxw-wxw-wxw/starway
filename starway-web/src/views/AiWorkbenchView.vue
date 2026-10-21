<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'

import Composer from '@/components/ai/Composer.vue'
import MessageBubble from '@/components/ai/MessageBubble.vue'
import PinBar from '@/components/ai/PinBar.vue'
import SidePanel from '@/components/ai/SidePanel.vue'
import RunPanel from '@/components/ai/RunPanel.vue'
import StateBlock from '@/components/StateBlock.vue'
import { usePin } from '@/pin/usePin'
import { useSide } from '@/side/useSide'
import { useWorkbench } from '@/workbench/useWorkbench'

const workbench = useWorkbench()
const pin = usePin()
const side = useSide()

const pinCollapsed = ref(false)
const thread = ref<HTMLElement | null>(null)
const followsLatest = ref(true)
const hasNewContent = ref(false)
const nameEditor = ref<{
  conversationId: string
  title: string
  version: number
  ready: boolean
} | null>(null)
/** 正在确认替换固定上下文的目标消息（避免误替换）。 */
const pendingPinMessageId = ref('')

/**
 * 符合条件的助手气泡才能作为旁路锚点 / 固定对象：
 * **已完成、有正文、并且是当前会话里真实存在的消息**（版本来自消息本身，不猜）。
 */
function canUseAsAnchor(message: {
  role: string
  status: string
  content: string
  id: string
}): boolean {
  return (
    message.role === 'assistant' &&
    message.status === 'completed' &&
    message.content !== '' &&
    message.id !== ''
  )
}

function isPinnedMessage(messageId: string): boolean {
  return pin.state.pin?.messageId === messageId
}

async function onOpenSide(message: { id: string }): Promise<void> {
  const conversationId = state.value.currentConversationId
  if (conversationId === null) {
    return
  }
  await side.openThreadFor(conversationId, message.id)
}

/** Pin 写入的前提：已拿到权威结论、当前没有在途读/写、也没有未解决的冲突。 */
const pinWritable = computed(() => pin.state.resolved && !pin.state.busy && !pin.state.conflict)

function onPinAction(message: { id: string; version: number }): void {
  if (!pinWritable.value) {
    return
  }
  // 没有 Pin（且已读到权威结论）或就是当前固定的那条：直接执行。
  if (pin.state.pin === null || pin.state.pin.messageId === message.id) {
    pendingPinMessageId.value = ''
    void pin.pinMessage({ messageId: message.id, messageVersion: message.version })
    return
  }
  // 指向另一条消息：先进入确认态，再点一次才真的替换。
  pendingPinMessageId.value = pendingPinMessageId.value === message.id ? '' : message.id
}

async function onConfirmPinReplace(message: { id: string; version: number }): Promise<void> {
  pendingPinMessageId.value = ''
  if (!pinWritable.value) {
    return
  }
  await pin.pinMessage({ messageId: message.id, messageVersion: message.version })
}

/** 定位被固定/被追问的那条原回答；不在当前已加载页里就如实说明，不假装跳转成功。 */
const anchorNotice = ref('')

function focusAnchorMessage(messageId: string): void {
  const target = document.querySelector(`[data-message-id="${messageId}"]`)
  if (target === null) {
    anchorNotice.value = '被固定的原回答不在当前已加载的历史页里，可以先加载更早的消息再定位。'
    return
  }
  anchorNotice.value = ''
  target.scrollIntoView({ block: 'center' })
  target.classList.add('ai-bubble-slot--highlight')
  window.setTimeout(() => target.classList.remove('ai-bubble-slot--highlight'), 1500)
}

const state = computed(() => workbench.state)

/**
 * 会话一变就重读这个会话的 Pin，并**同时**把旁路上下文切过来：
 * 只换 Pin 会让上一个会话的旁路面板留在新会话界面上。
 * 旧会话的迟到响应不会被写进新会话（两个 store 内部都按归属核对）。
 */
watch(
  () => state.value.currentConversationId,
  (conversationId) => {
    nameEditor.value = null
    pinCollapsed.value = false
    followsLatest.value = true
    hasNewContent.value = false
    pendingPinMessageId.value = ''
    anchorNotice.value = ''
    side.syncConversation(conversationId)
    void pin.loadFor(conversationId)
  },
  { immediate: true },
)

/** 认证身份变了：气泡上的二次确认态不跨身份保留。 */
watch(
  () => pin.state.identity,
  () => {
    pendingPinMessageId.value = ''
    anchorNotice.value = ''
  },
)

/** 主线流里的 `pin_drift` 只是一条非阻塞提醒：不改 Pin、不重发问题。 */
watch(
  () =>
    state.value.run?.notices
      .map((notice) => notice.code + '|' + notice.message)
      .join(String.fromCharCode(10)) ?? '',
  () => {
    const notices = state.value.run?.notices ?? []
    const drift = notices.find((notice) => notice.code === 'pin_drift')
    if (drift !== undefined) {
      pin.noteDrift(drift.message)
    }
  },
)

onUnmounted(() => {
  // 离开工作台：只停前端接收，不删任何东西；Pin/旁路的状态由各自 store 持有。
  side.close()
})

const currentConversation = computed(
  () =>
    state.value.conversations.find((item) => item.id === state.value.currentConversationId) ?? null,
)

async function onEditName(): Promise<void> {
  const current = currentConversation.value
  if (current === null) return
  nameEditor.value = {
    conversationId: current.id,
    title: current.title ?? '',
    version: current.version,
    ready: false,
  }
  const editor = nameEditor.value
  const latest = await workbench.loadConversationForRename(current.id)
  if (
    latest !== null &&
    nameEditor.value === editor &&
    currentConversation.value?.id === current.id
  ) {
    nameEditor.value.title = latest.title ?? ''
    nameEditor.value.version = latest.version
    nameEditor.value.ready = true
  }
}

async function onReloadNameVersion(): Promise<void> {
  const editor = nameEditor.value
  if (editor === null) return
  const latest = await workbench.loadConversationForRename(editor.conversationId)
  if (latest !== null && nameEditor.value === editor) {
    editor.version = latest.version
    editor.ready = true
    workbench.state.renameNotice = `已读取最新版本；当前服务端名称：${latest.title ?? '（未命名会话）'}。请核对后保存。`
  }
}

async function onSaveName(): Promise<void> {
  const editor = nameEditor.value
  if (editor === null || !editor.ready) return
  const saved = await workbench.renameConversation(
    editor.conversationId,
    editor.title,
    editor.version,
  )
  if (saved && nameEditor.value === editor) nameEditor.value = null
  else if (nameEditor.value === editor) editor.ready = false
}

/**
 * 本次运行对应的助手消息。
 *
 * 用**真实的助手消息 ID**绑定（来自 202 回执的 turn 或权威核对结果），
 * 而不是靠 `message.run?.requestId` —— 真实 202 的助手消息并不带历史投影才有的 `run`。
 *
 * 正文只从持久化消息取；持久化内容还没跟上时，才用已发布的 main_result.body 兜底，
 * 两者不会同时出现，避免重复气泡。
 */
const liveAssistantMessageId = computed(() => state.value.run?.assistantMessageId ?? null)
const retryBlocked = computed(
  () =>
    state.value.retryPreparingMessageId !== null ||
    state.value.historyLoading ||
    state.value.run?.unresolved === true ||
    ['submitting', 'streaming', 'reconciling'].includes(state.value.run?.phase ?? ''),
)

const liveBody = computed(
  () => workbench.publishedAnswer.value?.body ?? workbench.publishedClarification.value?.body,
)

/** 历史里的补问入口（刷新页面后依然可用）。 */
const followUpInputs = reactive<Record<string, string>>({})

async function onFollowUp(entry: { messageId: string; sourceRunId: string }): Promise<void> {
  const text = (followUpInputs[entry.messageId] ?? '').trim()
  if (text === '') {
    return
  }
  followUpInputs[entry.messageId] = ''
  // 实时与历史两个入口传同一份「当前图片意图」，行为才一致。
  await workbench.startFollowUp(entry.sourceRunId, text, workbench.attachments.readyImageIds())
}

function onThreadScroll(): void {
  const element = thread.value
  if (!element) return
  followsLatest.value = element.scrollHeight - element.scrollTop - element.clientHeight < 80
  if (followsLatest.value) hasNewContent.value = false
}

function showLatest(): void {
  if (thread.value) thread.value.scrollTop = thread.value.scrollHeight
  followsLatest.value = true
  hasNewContent.value = false
}

watch(
  () => [
    state.value.currentConversationId,
    state.value.messages.length,
    state.value.run?.draft,
    state.value.run?.lastStage,
    state.value.run?.phase,
    state.value.run?.message,
    state.value.run?.steps.length,
    liveBody.value,
  ],
  async () => {
    const follow = followsLatest.value
    await nextTick()
    if (follow) showLatest()
    else hasNewContent.value = true
  },
  { flush: 'post' },
)

async function loadOlder(): Promise<void> {
  const element = thread.value
  const conversationId = state.value.currentConversationId
  if (!element) return
  const height = element.scrollHeight
  const top = element.scrollTop
  followsLatest.value = false
  await workbench.loadOlderMessages()
  await nextTick()
  if (thread.value === element && state.value.currentConversationId === conversationId)
    element.scrollTop = top + element.scrollHeight - height
}

onMounted(() => {
  workbench.mount()
  void workbench.loadConversations(true)
  void nextTick(showLatest)
})

onUnmounted(() => {
  // 离开页面：作废在途读取并撤销本地图片引用。
  workbench.dispose()
})
</script>

<template>
  <section
    class="ai-workbench"
    :class="{
      'ai-workbench--has-pin': pin.state.pin !== null,
      'ai-workbench--pin-collapsed': pinCollapsed,
    }"
  >
    <aside v-if="pin.state.pin !== null" class="ai-pin-panel" aria-label="固定上下文面板">
      <header class="ai-pin-panel__head">
        <h3 v-show="!pinCollapsed">固定上下文</h3>
        <el-button
          text
          size="small"
          :aria-label="pinCollapsed ? '展开固定上下文' : '收起固定上下文'"
          :title="pinCollapsed ? '展开固定上下文' : '收起固定上下文'"
          :aria-expanded="!pinCollapsed"
          @click="pinCollapsed = !pinCollapsed"
          >{{ pinCollapsed ? '❯' : '收起' }}</el-button
        >
      </header>
      <PinBar
        v-show="!pinCollapsed"
        embedded
        :messages="state.messages"
        :state="pin.state"
        :can-create="pin.canCreate"
        @refresh="pin.reload()"
        @release="pin.release()"
        @reveal="focusAnchorMessage(pin.state.pin!.messageId)"
      />
    </aside>

    <div class="ai-workbench__main">
      <p v-if="state.sendNotice !== ''" class="notice-bar notice-bar--warning" role="status">
        {{ state.sendNotice }}
      </p>
      <template v-if="currentConversation === null">
        <StateBlock
          variant="empty"
          title="选择或新建一个会话"
          description="从左侧选择一段对话，或开始一个新话题。"
        />
        <el-button
          class="ai-workbench__empty-create"
          type="primary"
          @click="state.newConversationOpen = true"
          >新建会话</el-button
        >
      </template>

      <template v-else>
        <header class="ai-workbench__head">
          <div class="ai-workbench__name-row">
            <h2 class="ai-workbench__title">{{ currentConversation.title ?? '（未命名会话）' }}</h2>
            <el-button
              v-if="nameEditor === null"
              size="small"
              text
              :disabled="state.renamingId !== null"
              @click="onEditName"
              >重命名</el-button
            >
            <button
              class="ai-workbench__new-shortcut"
              type="button"
              aria-label="新建会话"
              title="新建会话"
              @click="state.newConversationOpen = true"
            >
              ＋
            </button>
          </div>
          <form
            v-if="nameEditor !== null"
            class="ai-workbench__rename"
            @submit.prevent="onSaveName"
          >
            <el-input
              v-model="nameEditor.title"
              aria-label="会话名称"
              placeholder="输入会话名称"
              maxlength="200"
              :disabled="state.titleLoadingId !== null || state.renamingId !== null"
            />
            <el-button
              native-type="submit"
              size="small"
              type="primary"
              :loading="state.renamingId !== null"
              :disabled="
                !nameEditor.ready ||
                state.titleLoadingId !== null ||
                state.renamingId !== null ||
                nameEditor.title.trim() === ''
              "
              >保存名称</el-button
            >
            <el-button
              size="small"
              :disabled="state.titleLoadingId !== null || state.renamingId !== null"
              @click="onReloadNameVersion"
              >读取最新版本</el-button
            >
            <el-button size="small" :disabled="state.renamingId !== null" @click="nameEditor = null"
              >取消</el-button
            >
          </form>
          <p v-if="state.renameNotice !== ''" class="field-hint" role="status">
            {{ state.renameNotice }}
          </p>
          <p
            v-if="
              currentConversation.subject === null || currentConversation.educationStage === null
            "
            class="field-hint"
          >
            这个会话缺少学科或学段信息，提问可能被服务端拒绝；不提供默认值，请新建会话时明确选择。
          </p>
        </header>

        <p
          v-if="
            pin.state.pin === null &&
            ((!pin.state.resolved && !pin.state.loading) ||
              pin.state.conflict ||
              pin.state.unconfirmed ||
              pin.state.error)
          "
          class="ai-pin-notice"
          role="status"
        >
          {{
            pin.state.error ||
            (pin.state.conflict
              ? '固定上下文有版本冲突，请核对。'
              : '固定上下文状态尚未确认，这不代表没有固定内容。')
          }}
          <el-button
            text
            size="small"
            :disabled="pin.state.loading || pin.state.busy"
            @click="pin.reload()"
            >重读固定上下文</el-button
          >
        </p>

        <div
          ref="thread"
          class="ai-workbench__thread"
          aria-label="聊天消息"
          @scroll="onThreadScroll"
        >
          <p v-if="state.historyLoading && state.messages.length === 0" class="field-hint">
            正在加载历史…
          </p>
          <p v-else-if="state.messages.length === 0" class="field-hint">这个会话还没有消息。</p>

          <el-button
            v-if="state.historyHasMore"
            size="small"
            text
            :loading="state.historyLoading"
            @click="loadOlder"
          >
            加载更早的消息
          </el-button>

          <p v-if="state.historyError !== ''" class="field-error">{{ state.historyError }}</p>

          <p v-if="anchorNotice !== ''" class="notice-bar notice-bar--info" role="status">
            {{ anchorNotice }}
          </p>

          <div
            v-for="message in state.messages"
            :key="message.id"
            class="ai-bubble-slot"
            :class="message.role === 'user' ? 'ai-bubble-slot--user' : 'ai-bubble-slot--assistant'"
            :data-message-id="message.id"
          >
            <MessageBubble
              :message="message"
              :live-body="message.id === liveAssistantMessageId ? liveBody : undefined"
            >
              <template #status><RunPanel v-if="message.id === liveAssistantMessageId" /></template>
              <template #actions>
                <div
                  v-if="
                    workbench.canRetryMessage(message.id) && message.id !== liveAssistantMessageId
                  "
                  class="ai-bubble-slot__actions"
                  aria-label="失败运行恢复"
                >
                  <el-button
                    type="primary"
                    size="small"
                    plain
                    :loading="state.retryPreparingMessageId === message.id"
                    :disabled="retryBlocked"
                    @click="workbench.retryMessage(message.id)"
                    >重新尝试</el-button
                  >
                  <span class="field-hint"
                    >核对后重新运行原题，保留本次失败记录；可能产生模型费用。</span
                  >
                </div>

                <!--
              旁路与固定的入口只给**真实存在且已完成**的助手消息：
              没有权威 id/version 时不给入口，也不猜版本。
            -->
                <div v-if="canUseAsAnchor(message)" class="ai-bubble-slot__actions">
                  <el-button size="small" text @click="onOpenSide(message)">
                    围绕这条回答追问
                  </el-button>
                  <template v-if="isPinnedMessage(message.id)">
                    <span class="field-hint">已固定为上下文</span>
                  </template>
                  <template v-else-if="pendingPinMessageId === message.id">
                    <el-button
                      size="small"
                      type="primary"
                      :disabled="!pinWritable"
                      @click="onConfirmPinReplace(message)"
                    >
                      确认替换固定上下文
                    </el-button>
                    <el-button size="small" @click="pendingPinMessageId = ''">取消</el-button>
                  </template>
                  <el-button
                    v-else
                    size="small"
                    text
                    :disabled="!pinWritable"
                    @click="onPinAction(message)"
                  >
                    {{ pin.state.pin === null ? '固定为上下文' : '替换固定上下文…' }}
                  </el-button>
                </div>
              </template>
            </MessageBubble>
          </div>

          <RunPanel
            v-if="!state.messages.some((message) => message.id === liveAssistantMessageId)"
          />

          <!-- 历史补问入口：来源是持久化的 run.id，刷新页面后依然可继续。 -->
          <section
            v-for="entry in workbench.historyContinuations.value.filter(
              (item) => item.messageId !== liveAssistantMessageId,
            )"
            :key="entry.messageId"
            class="ai-run"
            aria-label="历史补问"
          >
            <h3 class="ai-run__title">这条追问还可以继续</h3>
            <textarea
              v-model="followUpInputs[entry.messageId]"
              class="ai-run__input"
              rows="2"
              placeholder="补充说明后继续这一问"
            />
            <el-button
              type="primary"
              size="small"
              :disabled="(followUpInputs[entry.messageId] ?? '').trim() === ''"
              @click="onFollowUp(entry)"
            >
              补充并继续这一问
            </el-button>
            <p class="field-hint">
              只会把这段说明发出去，原题由服务端按来源运行重建；不带新图片即继承来源图组。
            </p>
          </section>
        </div>

        <button v-if="hasNewContent" class="ai-jump-latest" type="button" @click="showLatest">
          查看最新消息 ↓
        </button>
        <Composer />
      </template>
    </div>

    <SidePanel @reveal-anchor="focusAnchorMessage" />
  </section>
</template>
