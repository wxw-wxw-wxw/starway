<script setup lang="ts">
import { computed, ref, watch } from 'vue'

import {
  ANSWER_MODE_LABELS,
  CHECK_STRENGTH_LABELS,
  EXECUTION_PATH_LABELS,
  labelOf,
} from '@/api/ai/enums'
import type { Message } from '@/api/ai/parse'
import { renderMarkdown } from '@/markdown/render'

import ImagePreview from './ImagePreview.vue'

/**
 * 一条消息。
 *
 * 助手消息的正文**只来自持久化的消息内容**（或本次运行已发布的 main_result.body），
 * 步骤、提示、草稿都不参与拼正文 —— 那是 RunPanel 的职责。
 */
const props = defineProps<{
  message: Message
  /** 本次运行已发布的正式正文；仅在持久化内容还没跟上时当兜底。 */
  liveBody?: string
}>()

const isUser = computed(() => props.message.role === 'user')

const body = computed(() => {
  if (props.message.content !== '') {
    return props.message.content
  }
  return props.liveBody ?? ''
})

const renderedBody = computed(() => renderMarkdown(body.value))
const copyNotice = ref('')
const statusLabel = computed(
  () =>
    ({
      pending: isUser.value ? '发送中' : '等待回答',
      completed: '已完成',
      failed: isUser.value ? '发送失败' : '生成失败',
    })[props.message.status],
)
watch(
  () => [props.message.id, body.value],
  () => {
    copyNotice.value = ''
  },
)

async function copy(): Promise<void> {
  const id = props.message.id
  const text = body.value
  try {
    await navigator.clipboard.writeText(text)
    if (props.message.id === id && body.value === text) copyNotice.value = '已复制'
  } catch {
    if (props.message.id === id) copyNotice.value = '复制失败，请手动选择正文复制'
  }
}

/** 事实面板：未知显示「未提供」，已知的 0 / false 原样显示。 */
function fact(value: unknown, kind: 'text' | 'bool' | 'number' = 'text'): string {
  if (value === null || value === undefined) {
    return '未提供'
  }
  if (kind === 'bool') {
    return value === true ? '是' : '否'
  }
  return String(value)
}

const facts = computed(() => {
  const run = props.message.run
  if (run === null) {
    return []
  }
  return [
    {
      label: '回答偏好',
      value: labelOf(ANSWER_MODE_LABELS, run.answerMode) ?? fact(run.answerMode),
    },
    {
      label: '执行路径',
      value: labelOf(EXECUTION_PATH_LABELS, run.executionPath) ?? fact(run.executionPath),
    },
    {
      label: '核查强度',
      value: labelOf(CHECK_STRENGTH_LABELS, run.checkStrength) ?? fact(run.checkStrength),
    },
    { label: '由简单流程升级', value: fact(run.upgradedFromSimple, 'bool') },
    { label: '模型请求次数', value: fact(run.modelRequestsStarted, 'number') },
    { label: '工具调用次数', value: fact(run.toolCallsStarted, 'number') },
    { label: '核查轮次', value: fact(run.verificationTurnsStarted, 'number') },
    { label: '修正次数', value: fact(run.revisionCount, 'number') },
    { label: '计费用量', value: fact(run.chargedTokens, 'number') },
    { label: '用量为估算值', value: fact(run.usageEstimated, 'bool') },
  ]
})
</script>

<template>
  <article class="ai-message" :class="isUser ? 'ai-message--user' : 'ai-message--assistant'">
    <header class="ai-message__head">
      <span class="ai-message__avatar" aria-hidden="true">{{ isUser ? '我' : 'AI' }}</span>
      <span class="ai-message__role">{{ isUser ? '我' : 'AI 助手' }}</span>
      <span class="ai-message__status" :class="{ 'is-error': message.status === 'failed' }">{{
        statusLabel
      }}</span>
    </header>

    <!-- 历史图片当时的下一步：用 vision_analysis 里契约保证的事实，不猜、不渲染整个对象。 -->
    <p v-if="message.vision !== null && message.vision.status !== 'sufficient'" class="field-hint">
      {{
        message.vision.status === 'needs_reupload'
          ? `当时这张图需要重新上传：${message.vision.reuploadReason ?? '（未提供原因）'}`
          : `当时这张图需要补充说明：${message.vision.clarificationQuestion ?? '（未提供问题）'}`
      }}
    </p>

    <div v-if="message.images.length > 0" class="ai-message__images">
      <ImagePreview
        v-for="image in message.images"
        :key="image.id"
        :image-id="image.id"
        :alt="image.originalFilename"
        :availability="image.availability"
      />
    </div>

    <!-- v-html 只吃受控渲染器的输出；模型原文绝不允许直接绑定。 -->
    <div v-if="body !== ''" class="ai-message__body" v-html="renderedBody" />
    <p v-else class="ai-message__empty">
      {{ message.status === 'failed' ? '这次没有生成回答。' : '等待助手回复…' }}
    </p>

    <slot name="status" />

    <details v-if="!isUser && facts.length > 0" class="ai-message__facts">
      <summary>运行事实</summary>
      <dl class="info-grid info-grid--compact">
        <template v-for="item in facts" :key="item.label">
          <dt>{{ item.label }}</dt>
          <dd>{{ item.value }}</dd>
        </template>
      </dl>
      <p class="field-hint">「语义核查」不等于保证正确；「未提供」表示服务端没有给出该事实。</p>
    </details>
    <footer v-if="!isUser" class="ai-message__actions">
      <button v-if="body !== ''" class="ai-copy" type="button" @click="copy">复制</button>
      <span v-if="copyNotice" class="field-hint" role="status">{{ copyNotice }}</span>
      <slot name="actions" />
    </footer>
  </article>
</template>
