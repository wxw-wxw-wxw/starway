<script setup lang="ts">
withDefaults(
  defineProps<{
    tone?: 'error' | 'warning' | 'info'
    message: string
  }>(),
  { tone: 'info' },
)
</script>

<template>
  <p class="notice-bar" :class="`notice-bar--${tone}`" role="alert">
    <span aria-hidden="true">●</span>
    <span>{{ message }}</span>
  </p>
</template>
