<script setup lang="ts">
import { onMounted, onUnmounted, useTemplateRef } from 'vue'

const mark = useTemplateRef<SVGSVGElement>('mark')
const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)')
let rotation: Animation | undefined

function syncRotation() {
  rotation?.cancel()
  if (reducedMotion.matches || !mark.value?.animate) return

  rotation = mark.value.animate([{ transform: 'rotate(0turn)' }, { transform: 'rotate(1turn)' }], {
    duration: 60_000,
    iterations: Infinity,
  })
  // 以文档时间线零点为共同起点，切换路由后新挂载的标志也与顶栏同相位。
  rotation.startTime = 0
}

onMounted(() => {
  syncRotation()
  reducedMotion.addEventListener('change', syncRotation)
})
onUnmounted(() => {
  reducedMotion.removeEventListener('change', syncRotation)
  rotation?.cancel()
})
</script>

<template>
  <svg
    ref="mark"
    class="polaris-mark"
    aria-hidden="true"
    viewBox="0 0 40 40"
    width="1em"
    height="1em"
    fill="none"
  >
    <g v-for="angle in [0, 90, 180, 270]" :key="angle" :transform="`rotate(${angle} 20 20)`">
      <circle class="dust" cx="42" cy="14" r="0.82" fill="#a5e7ff" />
      <circle cx="45" cy="27" r="0.48" fill="#87c7ff" />
      <path
        class="glint"
        fill="#d5f7ff"
        d="M37 31.5 37.55 33.45 39.5 34 37.55 34.55 37 36.5 36.45 34.55 34.5 34 36.45 33.45Z"
      />
      <circle cx="34" cy="42" r="0.55" fill="#8acaff" />
    </g>
    <circle fill="none" cx="20" cy="20" r="11.5" stroke="#92d8ef" stroke-width="1.25" />
    <path d="M8 8 20 15 32 8 25 20 32 32 20 25 8 32 15 20Z" fill="#80a4e8" />
    <path d="M20 0 24.5 15.5 40 20 24.5 24.5 20 40 15.5 24.5 0 20 15.5 15.5Z" fill="#e6fbff" />
    <path
      d="M20 0V20L24.5 15.5ZM40 20H20L24.5 24.5ZM20 40V20L15.5 24.5ZM0 20H20L15.5 15.5Z"
      fill="#5fcde7"
    />
    <path d="M20 15.5 24.5 20 20 24.5 15.5 20Z" fill="#13294b" />
  </svg>
</template>

<style scoped>
.polaris-mark {
  overflow: visible;
  transform-origin: center;
  pointer-events: none;
}
.dust,
.glint {
  opacity: 0.7;
}
@media (prefers-reduced-motion: no-preference) {
  .dust {
    animation: twinkle 3s ease-in-out infinite;
  }
  .glint {
    animation: twinkle 5s ease-in-out -2s infinite;
  }
}
@keyframes twinkle {
  0%,
  100% {
    opacity: 0.22;
  }
  50% {
    opacity: 1;
  }
}
</style>
