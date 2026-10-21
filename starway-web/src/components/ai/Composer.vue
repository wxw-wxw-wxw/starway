<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'

import { ANSWER_MODES, ANSWER_MODE_LABELS } from '@/api/ai/enums'
import { useSession } from '@/auth/useSession'
import { useWorkbench } from '@/workbench/useWorkbench'

/**
 * 提问输入区。
 *
 * 三条必须守住的：
 * - Enter 发送、Shift+Enter 换行，**中文输入法 composition 期间的 Enter 不发送**；
 * - 成功登记之前不清草稿；
 * - 图片还在上传时不能把问题发出去（否则等于「缺几张图」也照样问了）。
 */
const workbench = useWorkbench()
const session = useSession()

const fileInput = ref<HTMLInputElement | null>(null)
const composing = ref(false)
const picking = ref(false)
const pickNotice = ref('')

let uploadScope = session.createScope()

const draft = computed({
  get: () => workbench.state.draftContent,
  set: (value: string) => {
    workbench.state.draftContent = value
  },
})

const busy = computed(
  () =>
    workbench.state.retryPreparingMessageId !== null ||
    workbench.state.run?.phase === 'submitting' ||
    workbench.state.run?.phase === 'streaming',
)

const attachmentsBusy = computed(() => workbench.attachments.busy)

const canSend = computed(
  () =>
    workbench.state.currentConversationId !== null &&
    workbench.state.draftContent.trim() !== '' &&
    !busy.value &&
    !attachmentsBusy.value,
)

function onKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Enter' || event.shiftKey) {
    return
  }
  // 输入法组字期间的 Enter 是在选词，不是在发送。
  if (composing.value || event.isComposing) {
    return
  }
  event.preventDefault()
  if (canSend.value) {
    void workbench.send()
  }
}

function onCompositionStart(): void {
  composing.value = true
}

function onCompositionEnd(): void {
  composing.value = false
}

async function onFilesPicked(event: Event): Promise<void> {
  const target = event.target as HTMLInputElement
  const files = Array.from(target.files ?? [])
  target.value = ''
  if (files.length === 0 || picking.value) {
    return
  }
  picking.value = true
  pickNotice.value = ''
  try {
    const result = await workbench.attachments.addFiles(files, uploadScope)
    if (!result.ok) {
      pickNotice.value = result.message
    }
  } finally {
    picking.value = false
  }
}

function openPicker(): void {
  fileInput.value?.click()
}

function removeDraft(localId: string): void {
  workbench.attachments.removeDraft(localId)
}

function retryUpload(localId: string): void {
  void workbench.attachments.retryUpload(localId, uploadScope)
}

// 上传作用域必须**跟着会话**走：只跟账号的话，切会话之后那些在途上传
// 仍然算「属于当前草稿」，会继续往新会话里落对象。
watch(
  () => workbench.state.currentConversationId,
  () => {
    uploadScope.dispose()
    uploadScope = session.createScope()
    pickNotice.value = ''
  },
)

onUnmounted(() => {
  // 离开输入区就取消自己这边的上传读取；草稿的本地引用由工作台统一撤销。
  uploadScope.dispose()
})
</script>

<template>
  <section class="ai-composer" aria-label="提问输入">
    <div v-if="workbench.attachments.drafts.length > 0" class="ai-composer__drafts">
      <div
        v-for="item in workbench.attachments.drafts"
        :key="item.localId"
        class="ai-composer__draft"
      >
        <img class="ai-composer__draft-img" :src="item.objectUrl" :alt="item.fileName" />
        <span class="ai-composer__draft-state">
          {{
            item.status === 'uploaded'
              ? item.replayed
                ? '已确认（复用既有上传）'
                : '已上传'
              : item.status === 'uploading'
                ? '上传中…'
                : item.status === 'failed'
                  ? '上传失败'
                  : '待上传'
          }}
        </span>
        <p v-if="item.errorMessage !== null" class="field-error">{{ item.errorMessage }}</p>
        <el-button
          v-if="item.status === 'failed'"
          size="small"
          text
          @click="retryUpload(item.localId)"
        >
          重试这次上传
        </el-button>
        <el-button size="small" text @click="removeDraft(item.localId)">移除</el-button>
      </div>
    </div>

    <p v-if="attachmentsBusy" class="field-hint">图片还在上传，上传完成后才能发送。</p>
    <p v-if="pickNotice !== ''" class="field-error">{{ pickNotice }}</p>

    <textarea
      v-model="draft"
      class="ai-composer__input"
      rows="2"
      placeholder="输入问题；Enter 发送，Shift+Enter 换行"
      :disabled="workbench.state.currentConversationId === null"
      @keydown="onKeydown"
      @compositionstart="onCompositionStart"
      @compositionend="onCompositionEnd"
    />

    <div class="ai-composer__bar">
      <input
        ref="fileInput"
        class="ai-composer__file"
        type="file"
        accept="image/jpeg,image/png,image/webp"
        multiple
        @change="onFilesPicked"
      />
      <el-button
        size="small"
        :disabled="
          workbench.state.currentConversationId === null || workbench.attachments.drafts.length >= 3
        "
        @click="openPicker"
      >
        添加图片（{{ workbench.attachments.drafts.length }}/3）
      </el-button>

      <label class="ai-composer__mode">
        回答偏好
        <el-select v-model="workbench.state.answerMode" size="small" style="width: 8rem">
          <el-option
            v-for="mode in ANSWER_MODES"
            :key="mode"
            :label="ANSWER_MODE_LABELS[mode]"
            :value="mode"
          />
        </el-select>
      </label>

      <el-button type="primary" size="small" :disabled="!canSend" @click="workbench.send()">
        {{ busy ? '正在生成…' : '发送' }}
      </el-button>
    </div>

    <details class="ai-composer__help">
      <summary>回答偏好说明</summary>
      <p class="field-hint">
        「简明」「深入」只是篇幅与解题偏好，不承诺一定走某条执行路径；当前不可用时会明确拒绝，不会自动改回自动偏好重发。
      </p>
    </details>
  </section>
</template>
