<script setup lang="ts">
import { computed } from 'vue'

/**
 * 课时视频只做**安全外链**，不做播放器平台：
 * - 只允许明确的 http/https 来源；其它协议（javascript:、data:、blob:…）一律不渲染可点链接；
 * - 外链一律 `rel="noopener noreferrer"` + `target="_blank"`，绝不内嵌 iframe/HTML；
 * - 打不开就如实说不打不开，不假装受限视频能在页面里自动播放。
 */
const props = defineProps<{ url: string | null }>()

const isSafe = computed(() => {
  const raw = props.url
  if (raw === null || raw.trim() === '') {
    return false
  }
  try {
    const parsed = new URL(raw.trim())
    return parsed.protocol === 'http:' || parsed.protocol === 'https:'
  } catch {
    return false
  }
})
</script>

<template>
  <div v-if="url !== null && url.trim() !== ''" class="video-link">
    <template v-if="isSafe">
      <a class="video-link__anchor" :href="url" target="_blank" rel="noopener noreferrer">
        在新标签页打开视频地址
      </a>
      <p class="field-hint">这里只提供外部链接，页面内不内嵌第三方内容。</p>
    </template>
    <p v-else class="field-hint">
      这个视频地址不是可安全打开的 http/https 链接，已按不可信内容处理，不提供点击入口。
    </p>
  </div>
</template>
