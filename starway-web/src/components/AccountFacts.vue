<script setup lang="ts">
import type { UserProfile } from '@/api/contracts'
import { roleLabelFor, statusLabelFor } from '@/auth/roles'
import { formatDateTime } from '@/utils/format'

/**
 * 账号事实的只读展示。数据全部来自真实 GET /api/v1/me，不做任何本地推测。
 */
defineProps<{ user: UserProfile }>()
</script>

<template>
  <dl class="info-grid">
    <dt>用户名</dt>
    <dd>{{ user.username }}</dd>
    <dt>角色</dt>
    <dd>{{ roleLabelFor(user.role) }}（{{ user.role }}）</dd>
    <dt>账号状态</dt>
    <dd>{{ statusLabelFor(user.status) }}（{{ user.status }}）</dd>
    <dt>用户标识</dt>
    <dd>{{ user.id }}</dd>
    <dt>注册时间</dt>
    <dd>{{ formatDateTime(user.createdAt) }}</dd>
  </dl>
</template>
