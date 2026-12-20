<script setup lang="ts">
import { computed, ref } from 'vue'
import { discardBrokenReviewRecovery, reviewRecoveryError } from '@/review/pendingIntents'

const notice = computed(reviewRecoveryError)
const cleanupError = ref('')
const confirming = ref(false)
function clear(): void {
  try {
    discardBrokenReviewRecovery()
    cleanupError.value = ''
    confirming.value = false
  } catch {
    cleanupError.value = '浏览器仍不允许清理恢复记录，请检查存储权限；没有发送业务请求。'
  }
}
</script>

<template>
  <section v-if="notice !== ''" class="notice-bar notice-bar--warning" role="alert">
    <p>{{ notice }}</p>
    <p v-if="cleanupError">{{ cleanupError }}</p>
    <p>清理不会撤销服务端已执行的动作；请先查看计划和场次的权威状态。</p>
    <el-button v-if="!confirming" @click="confirming = true">我已核对，准备清理恢复记录</el-button>
    <template v-else>
      <el-button @click="clear">确认放弃损坏的恢复记录</el-button>
      <el-button @click="confirming = false">保留记录</el-button>
    </template>
  </section>
</template>
