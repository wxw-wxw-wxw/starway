<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { readHealth } from '@/api/healthApi'
import type { DependencyStatus, HealthSnapshot } from '@/api/healthApi'

const snapshot = ref<HealthSnapshot | null>(null)
const loading = ref(false)
const error = ref('')
const checkedAt = ref('')
let owner: AbortController | null = null
const ready = computed(
  () =>
    snapshot.value?.status === 'ok' &&
    Object.values(snapshot.value.dependencies).every((status) => status === 'available'),
)
const labels = {
  database: 'PostgreSQL 数据库',
  redis: 'Redis 缓存与限流',
  object_storage: 'MinIO 图片与附件',
  agent_runtime: 'Python AI Runtime',
} as const
const statusLabels: Record<DependencyStatus, string> = {
  available: '可用',
  unavailable: '不可用',
  disabled: '未启用',
}

async function refresh(): Promise<void> {
  owner?.abort()
  const mine = new AbortController()
  owner = mine
  loading.value = true
  snapshot.value = null
  error.value = ''
  checkedAt.value = ''
  try {
    const result = await readHealth(mine.signal)
    if (owner !== mine || mine.signal.aborted) return
    snapshot.value = result
    checkedAt.value = new Date().toLocaleTimeString()
  } catch (cause) {
    if (owner !== mine || mine.signal.aborted) return
    error.value = cause instanceof Error ? cause.message : '无法读取健康状态。'
  } finally {
    if (owner === mine) loading.value = false
  }
}
onMounted(() => {
  void refresh()
})
onUnmounted(() => {
  owner?.abort()
  owner = null
})
</script>

<template>
  <section>
    <h1 class="page-title">系统状态</h1>
    <p class="page-subtitle">只读查看后端已有的 /health 快照，不调用模型、不产生问答费用。</p>
    <el-button type="primary" :loading="loading" :disabled="loading" @click="refresh"
      >刷新健康状态</el-button
    >
    <p v-if="error" class="notice-bar notice-bar--warning" role="alert">{{ error }}</p>
    <div v-if="snapshot" class="card">
      <h2 class="card__title">{{ ready ? '全部依赖可用' : '部分服务不可用或未启用' }}</h2>
      <p class="field-hint">最近读取：{{ checkedAt }} · 后端状态：{{ snapshot.status }}</p>
      <ul class="plain-list">
        <li v-for="(label, key) in labels" :key="key">
          {{ label }}：{{ statusLabels[snapshot.dependencies[key]] }}
        </li>
      </ul>
      <p v-if="snapshot.dependencies.redis !== 'available'" class="field-hint">
        Redis 未就绪可能导致严格降级限流，请先处理依赖再反复登录或提问。
      </p>
      <p class="field-hint">
        这是后端最近的探测快照；模型装配可用不代表供应商余额、每个模型权限或生成质量已验证。
      </p>
    </div>
    <div class="card">
      <h2 class="card__title">本机查看日志</h2>
      <p>在项目根目录的终端运行，网页不开放原始日志下载：</p>
      <pre class="review-pre">
python deploy/stack.py logs --service backend
python deploy/stack.py logs --service runtime
python deploy/stack.py logs --service web</pre>
      <p class="field-hint">
        分别是 Go 接口、Python 模型运行与前端代理日志（最近 100
        行）。日志可能含业务内容，分享前请脱敏，不要粘贴密钥、Cookie 或签名链接。
      </p>
    </div>
  </section>
</template>
