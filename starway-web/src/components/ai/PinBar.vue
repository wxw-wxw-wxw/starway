<script setup lang="ts">
import { computed, ref, watch } from 'vue'

import type { Message } from '@/api/ai/parse'
import { formatDateTime } from '@/utils/format'
import { renderMarkdown } from '@/markdown/render'

/**
 * 会话固定的上下文（Pin）。
 *
 * 显示纪律（都来自真实契约）：
 * - Pin 接口**只有元数据**（message_id / message_version / version / drift_count），
 *   没有正文；只有拿到**匹配 id 与 version 的真实消息**才显示完整内容；
 * - 消息不在当前已加载的历史页时，明确说「不在当前页」，绝不用另一条回答顶替；
 * - 读取失败/未读完**不是**「无 Pin」，界面按「未知」显示并给重试；
 * - `pin_drift` 是**非阻塞提醒**，只提示，不自动解除或替换。
 */
const props = defineProps<{
  messages: Message[]
  /** 权威 Pin 状态由父组件传入（单一事实源）。 */
  state: {
    pin: {
      messageId: string
      messageVersion: number
      version: number
      driftCount: number
      updatedAt: string
    } | null
    resolved: boolean
    loading: boolean
    error: string
    notice: string
    conflict: boolean
    unconfirmed: boolean
    driftNotice: string
    busy: boolean
    /** 认证身份代次：换了人就作废本地确认态。 */
    identity: number
  }
  canCreate: boolean
  embedded?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  release: []
  reveal: []
}>()

const confirmRelease = ref(false)

// 换身份 / 换会话 / Pin 目标变了：二次确认不能跨对象延续下去。
watch(
  () => props.state.identity,
  () => {
    confirmRelease.value = false
  },
)
watch(
  () => [props.state.pin?.messageId ?? '', props.state.pin?.version ?? -1],
  () => {
    confirmRelease.value = false
  },
)

/** 只有 id 与 version 都匹配当前加载的权威消息时，才显示它的正文。 */
const pinnedMessage = computed(() => {
  const pin = props.state.pin
  if (pin === null) {
    return null
  }
  return (
    props.messages.find(
      (message) => message.id === pin.messageId && message.version === pin.messageVersion,
    ) ?? null
  )
})

/** Pin 指向的消息在当前页里出现过（版本不同也算出现过，只是内容已变）。 */
const messageOnPage = computed(() => {
  const pin = props.state.pin
  if (pin === null) {
    return null
  }
  return props.messages.find((message) => message.id === pin.messageId) ?? null
})

const versionDrift = computed(() => messageOnPage.value !== null && pinnedMessage.value === null)

function onRelease(): void {
  if (!confirmRelease.value) {
    confirmRelease.value = true
    return
  }
  confirmRelease.value = false
  emit('release')
}
</script>

<template>
  <section class="pin-bar" :class="{ 'pin-bar--embedded': embedded }" aria-label="固定的上下文">
    <h3 v-if="!embedded" class="pin-bar__title">固定上下文</h3>

    <p v-if="state.loading && !state.resolved" class="field-hint">正在读取固定上下文…</p>

    <!-- 读取失败/未读完：不是「无 Pin」，不显示成未固定 -->
    <p v-else-if="!state.resolved" class="notice-bar notice-bar--warning" role="alert">
      固定上下文的状态暂时未知（读取失败），这不代表没有固定内容。
      <el-button size="small" @click="emit('refresh')">重试读取</el-button>
    </p>

    <template v-else>
      <p v-if="state.pin === null" class="field-hint">
        当前会话还没有固定上下文。可以在任意一条已完成的回答上点「固定为上下文」。
      </p>

      <p v-if="state.pin !== null" class="pin-bar__meta">
        固定消息 {{ state.pin.messageId.slice(0, 8) }}… · 消息版本 v{{ state.pin.messageVersion }} ·
        Pin 版本 v{{ state.pin.version }} · 更新于 {{ formatDateTime(state.pin.updatedAt) }}
      </p>

      <div
        v-if="state.pin !== null && pinnedMessage !== null"
        class="pin-bar__body markdown-body"
        v-html="renderMarkdown(pinnedMessage.content)"
      />
      <p
        v-else-if="state.pin !== null && versionDrift"
        class="notice-bar notice-bar--warning"
        role="alert"
      >
        这条固定消息的内容已经变化（消息版本与固定时不一致），这里不显示可能是旧内容的正文；可以重新固定。
      </p>
      <p v-else-if="state.pin !== null" class="field-hint">
        被固定的原回答不在当前已加载的历史页里（可以加载更早的消息后再看）。仅凭元数据不显示正文。
      </p>

      <p v-if="state.driftNotice !== ''" class="notice-bar notice-bar--info" role="status">
        {{ state.driftNotice }}
        <span class="field-hint">（只是提醒，固定内容没有变；要不要换由你决定。）</span>
      </p>

      <!--
        冲突/未确认/错误/提示**不论当前有没有 Pin 都要显示**：
        手里还没有 Pin 时服务端返回 409（别处刚建了一条），
        如果这些提示被藏在「已有 Pin」分支里，用户就只看到「还没有固定上下文」而拿不到显式重读入口。
      -->
      <p v-if="state.conflict" class="notice-bar notice-bar--warning" role="alert">
        固定上下文已被其他操作改动（版本冲突）。在显式重读之前不会再用过期版本去写。
        <el-button size="small" @click="emit('refresh')">重读最新版本</el-button>
      </p>
      <p v-if="state.unconfirmed" class="notice-bar notice-bar--warning" role="alert">
        上一次修改的回执没有拿到，已按未确认处理并重新读取权威状态，请以上面的内容为准。
      </p>
      <p v-if="state.error !== ''" class="notice-bar notice-bar--warning" role="alert">
        {{ state.error }}
      </p>
      <p v-if="state.notice !== ''" class="notice-bar notice-bar--info" role="status">
        {{ state.notice }}
      </p>

      <div v-if="state.pin !== null" class="form-actions">
        <el-button size="small" @click="emit('reveal')">查看原回答</el-button>
        <el-button size="small" :disabled="state.busy" @click="emit('refresh')">刷新</el-button>
        <el-button size="small" :disabled="state.busy || state.conflict" @click="onRelease">
          {{ confirmRelease ? '确认解除固定' : '解除固定…' }}
        </el-button>
        <el-button v-if="confirmRelease" size="small" @click="confirmRelease = false"
          >取消</el-button
        >
      </div>
      <p class="field-hint">
        固定内容会作为这个会话的上下文参与后续提问；解除只影响上下文，不会删除消息。
        <template v-if="canCreate">（当前没有 Pin，下一次固定会用版本 0 创建。）</template>
      </p>
    </template>
  </section>
</template>
