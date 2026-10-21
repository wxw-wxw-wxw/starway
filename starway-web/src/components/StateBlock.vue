<script setup lang="ts">
/**
 * 通用的加载 / 空 / 错误 / 拒绝状态块。
 * 存在的意义：任何等待都必须能说出「在等什么、失败了怎么走」，不能无限转圈。
 */
withDefaults(
  defineProps<{
    variant: 'loading' | 'empty' | 'error' | 'forbidden'
    title: string
    description?: string
  }>(),
  { description: '' },
)
</script>

<template>
  <div
    class="state-block"
    :class="`state-block--${variant}`"
    :role="variant === 'loading' ? 'status' : 'alert'"
    :aria-live="variant === 'loading' ? 'polite' : 'assertive'"
    :aria-busy="variant === 'loading' ? 'true' : 'false'"
  >
    <span v-if="variant === 'loading'" class="spinner" aria-hidden="true" />
    <h2 class="state-block__title">{{ title }}</h2>
    <p v-if="description !== ''" class="state-block__desc">{{ description }}</p>
    <div class="state-block__actions">
      <slot />
    </div>
  </div>
</template>
