<script setup lang="ts">
import { computed } from 'vue'

/**
 * 偏移分页。
 *
 * 两类接口分开对待：
 * - 课程/作业列表只返回 `{items, limit, offset}`，**没有** total/has_more，
 *   所以「下一页」只能按「这一页是否刚好装满」推断，并且如实说明可能为空；
 * - 提交历史/教师提交列表真的给了 `has_more` 与 `total`，就用权威字段，不猜。
 */
const props = withDefaults(
  defineProps<{
    offset: number
    limit: number
    /** 本页实际条数。 */
    count: number
    /** 服务端权威 has_more；没有这个字段时传 undefined。 */
    hasMore?: boolean
    /** 服务端权威 total；没有这个字段时传 undefined。 */
    total?: number
    loading?: boolean
  }>(),
  { hasMore: undefined, total: undefined, loading: false },
)

const emit = defineEmits<{ change: [offset: number] }>()

const canPrev = computed(() => props.offset > 0)

const canNext = computed(() => {
  if (props.hasMore !== undefined) {
    return props.hasMore
  }
  // 没有权威 has_more：只有「装满一页」才提供下一页，并说明可能为空。
  return props.count >= props.limit
})

const rangeText = computed(() => {
  if (props.count === 0) {
    return '本页没有内容'
  }
  const from = props.offset + 1
  const to = props.offset + props.count
  return props.total === undefined
    ? `第 ${from}–${to} 项`
    : `第 ${from}–${to} 项 / 共 ${props.total} 项`
})
</script>

<template>
  <div class="pager">
    <el-button
      size="small"
      :disabled="!canPrev || loading"
      @click="emit('change', Math.max(0, offset - limit))"
    >
      上一页
    </el-button>
    <span class="pager__info">
      {{ rangeText }}
      <template v-if="hasMore === undefined && canNext">（下一页可能为空）</template>
    </span>
    <el-button size="small" :disabled="!canNext || loading" @click="emit('change', offset + limit)">
      下一页
    </el-button>
  </div>
</template>
