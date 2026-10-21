<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'

import { messageForApiError } from '@/api/errors'
import { useSession } from '@/auth/useSession'
import { aiApi } from '@/workbench/index'

/**
 * 历史图片的短期授权预览。
 *
 * 预览地址是对象存储签发的**短期签名 URL**：
 * - 只驻留在本组件内存里，不写路由、不写日志、不进任何全局持久化；
 * - 不附加 Bearer（那是给对象存储的签名地址，不是我们的 API）；
 * - `referrerpolicy="no-referrer"`，避免把当前页面地址泄漏给对象存储；
 * - 过期或失败只显示占位，**不循环重签**，由用户点一次「重新获取」。
 */
const props = defineProps<{
  imageId: string
  alt: string
  /** 历史消息里的 `availability`：expired 就别再去要授权预览了。 */
  availability?: 'available' | 'expired' | null
}>()

const session = useSession()

const url = ref('')
const loading = ref(false)
const failure = ref('')
let scope = session.createScope()

const canRetry = computed(() => !loading.value)

async function load(): Promise<void> {
  if (loading.value) {
    return
  }
  if (props.availability === 'expired') {
    // 后端已经明说这张图过期了：不必再要一次必然失败的签名地址。
    url.value = ''
    failure.value = '原图已过期，无法预览。'
    return
  }
  loading.value = true
  failure.value = ''
  try {
    const result = await aiApi.previewImage(props.imageId, scope)
    if (!scope.isCurrent()) {
      return
    }
    url.value = result.url
  } catch (error) {
    if (!scope.isCurrent()) {
      return
    }
    url.value = ''
    failure.value = messageForApiError(error)
  } finally {
    if (scope.isCurrent()) {
      loading.value = false
    }
  }
}

function onImageError(): void {
  // 签名地址可能刚好过期：清掉地址显示占位，不自动再签一次。
  url.value = ''
  failure.value = '预览地址已失效。'
}

watch(
  () => props.imageId,
  () => {
    scope.dispose()
    scope = session.createScope()
    url.value = ''
    failure.value = ''
    void load()
  },
  { immediate: true },
)

onUnmounted(() => {
  // 撤销与取消都在这里一次做完，不留悬空的请求。
  scope.dispose()
  url.value = ''
})
</script>

<template>
  <span class="ai-thumb">
    <img
      v-if="url !== ''"
      class="ai-thumb__img"
      :src="url"
      :alt="alt"
      referrerpolicy="no-referrer"
      loading="lazy"
      @error="onImageError"
    />
    <span v-else class="ai-thumb__placeholder" :title="failure">
      {{ loading ? '预览加载中…' : failure !== '' ? '预览不可用' : '无预览' }}
    </span>
    <button
      v-if="url === '' && !loading && canRetry"
      type="button"
      class="ai-thumb__retry"
      @click="load"
    >
      重新获取
    </button>
  </span>
</template>
