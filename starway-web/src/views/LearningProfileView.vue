<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'

import {
  DETAIL_LEVELS,
  DETAIL_LEVEL_LABELS,
  GUIDANCE_MODES,
  GUIDANCE_MODE_LABELS,
  PROFILE_TEXT_LIMITS,
} from '@/api/learning/enums'
import type { DetailLevel, GuidanceMode } from '@/api/learning/enums'
import StateBlock from '@/components/StateBlock.vue'
import { useLearningProfile } from '@/learning/useLearning'

/**
 * 学习偏好（学习画像）。
 *
 * 显示纪律：
 * - 服务端默认画像（version=0）**不是已保存的偏好**，页面要明说；
 * - 读取失败时不允许拿本地默认当 version=0 去写；
 * - 保存只提交真正改动的字段；`false` 与「清空文本」都会被如实提交；
 * - 409 保留草稿，只有用户显式确认「读取最新」才覆盖；
 * - 未确认时先读回权威画像供核对，不会改版本自动重试。
 */
const store = useLearningProfile()
const state = computed(() => store.state)

const confirmOverwrite = ref(false)

// 换身份 / 换页面状态时，二次确认不能跨对象延续。
watch(
  () => state.value.identity,
  () => {
    confirmOverwrite.value = false
  },
)

onMounted(() => {
  if (!state.value.loaded) {
    void store.load()
  }
})

const isDefault = computed(() => state.value.loaded && !state.value.persisted)
const detailOptions = DETAIL_LEVELS.map((value) => ({ value, label: DETAIL_LEVEL_LABELS[value] }))
const guidanceOptions = GUIDANCE_MODES.map((value) => ({
  value,
  label: GUIDANCE_MODE_LABELS[value],
}))

const booleanFields = [
  { key: 'preferExamples', label: '多用例子解释' },
  { key: 'preferFormulas', label: '多用公式表达' },
  { key: 'preferVisuals', label: '多用图示/可视化' },
  { key: 'proactiveCorrection', label: '主动纠正我的错误' },
  { key: 'reviewReminders', label: '复习提醒' },
  { key: 'personalizationEnabled', label: '启用个性化' },
] as const

async function onSave(): Promise<void> {
  await store.save()
}

async function onOverwrite(): Promise<void> {
  if (!confirmOverwrite.value) {
    confirmOverwrite.value = true
    return
  }
  confirmOverwrite.value = false
  await store.overwriteWithLatest()
}
</script>

<template>
  <section>
    <h1 class="page-title">学习偏好</h1>
    <p class="page-subtitle">
      这些是你自己的偏好设置，会影响讲解的详略与引导方式。它们不是成绩，也不代表能力判断。
    </p>

    <StateBlock v-if="!state.loaded && state.loading" variant="loading" title="正在读取学习偏好…" />

    <StateBlock
      v-else-if="!state.loaded"
      variant="error"
      title="学习偏好读取失败"
      :description="state.error"
    >
      <p class="field-hint">读取失败时不提供保存入口：不知道服务端版本就写入可能覆盖数据。</p>
      <el-button size="small" :disabled="!store.canReload" @click="store.load()">
        重试读取
      </el-button>
    </StateBlock>

    <template v-else>
      <p v-if="isDefault" class="notice-bar notice-bar--info" role="status">
        这是服务端给出的默认画像，<strong>尚未保存</strong>。保存后才会成为你的偏好。
      </p>

      <p v-if="state.conflict" class="notice-bar notice-bar--warning" role="alert">
        学习偏好已被其他操作改动，你的改动还保留着。
        <template v-if="confirmOverwrite">
          读取最新版本会<strong>覆盖当前草稿</strong>，确定吗？
          <el-button size="small" @click="onOverwrite">确认读取最新</el-button>
          <el-button size="small" @click="confirmOverwrite = false">继续编辑</el-button>
        </template>
        <template v-else>
          <el-button size="small" :disabled="!store.canReload" @click="onOverwrite">
            读取最新版本…
          </el-button>
        </template>
      </p>

      <p v-if="state.unconfirmed" class="notice-bar notice-bar--warning" role="alert">
        上一次保存的结果未确认。已读回服务端当前的画像供你核对，但不能断定那次保存没有发生任何变化。
      </p>
      <p v-else-if="state.error !== ''" class="notice-bar notice-bar--warning" role="alert">
        {{ state.error }}
      </p>
      <p v-if="state.notice !== ''" class="notice-bar notice-bar--info" role="status">
        {{ state.notice }}
      </p>

      <p class="field-hint">
        当前版本 v{{ state.profile?.version ?? 0 }}
        <template v-if="state.profile?.updatedAt">
          · 更新于 {{ state.profile.updatedAt }}
        </template>
        <template v-if="state.dirty"> · 有未保存的改动</template>
      </p>

      <form class="form-card" @submit.prevent="onSave">
        <label class="field">
          <span class="field__label"
            >学段（可选，最多 {{ PROFILE_TEXT_LIMITS.educationStage }} 字）</span
          >
          <el-input
            :model-value="state.draft.educationStage"
            :maxlength="PROFILE_TEXT_LIMITS.educationStage"
            placeholder="例如：初中 / 高中"
            @update:model-value="(v: string) => store.setText('educationStage', v)"
          />
        </label>
        <label class="field">
          <span class="field__label"
            >年级（可选，最多 {{ PROFILE_TEXT_LIMITS.gradeLevel }} 字）</span
          >
          <el-input
            :model-value="state.draft.gradeLevel"
            :maxlength="PROFILE_TEXT_LIMITS.gradeLevel"
            placeholder="例如：八年级"
            @update:model-value="(v: string) => store.setText('gradeLevel', v)"
          />
        </label>
        <label class="field">
          <span class="field__label">
            主要学科（可选，最多 {{ PROFILE_TEXT_LIMITS.primarySubject }} 字）
          </span>
          <el-input
            :model-value="state.draft.primarySubject"
            :maxlength="PROFILE_TEXT_LIMITS.primarySubject"
            placeholder="自由文本，例如：数学"
            @update:model-value="(v: string) => store.setText('primarySubject', v)"
          />
        </label>
        <label class="field">
          <span class="field__label">
            学习目标（可选，最多 {{ PROFILE_TEXT_LIMITS.learningGoal }} 字）
          </span>
          <el-input
            :model-value="state.draft.learningGoal"
            type="textarea"
            :rows="3"
            :maxlength="PROFILE_TEXT_LIMITS.learningGoal"
            placeholder="例如：这学期把函数与几何的薄弱点补起来"
            @update:model-value="(v: string) => store.setText('learningGoal', v)"
          />
        </label>

        <label class="field">
          <span class="field__label">讲解详细程度</span>
          <el-select
            :model-value="state.draft.detailLevel"
            @update:model-value="(v: DetailLevel) => store.setDetailLevel(v)"
          >
            <el-option
              v-for="option in detailOptions"
              :key="option.value"
              :label="option.label"
              :value="option.value"
            />
          </el-select>
        </label>

        <label class="field">
          <span class="field__label">引导方式</span>
          <el-select
            :model-value="state.draft.guidanceMode"
            @update:model-value="(v: GuidanceMode) => store.setGuidanceMode(v)"
          >
            <el-option
              v-for="option in guidanceOptions"
              :key="option.value"
              :label="option.label"
              :value="option.value"
            />
          </el-select>
        </label>

        <div class="field">
          <span class="field__label">其它偏好</span>
          <ul class="plain-list">
            <li v-for="item in booleanFields" :key="item.key">
              <el-switch
                :model-value="state.draft[item.key]"
                @update:model-value="(v: boolean) => store.setBoolean(item.key, v)"
              />
              <span class="field-hint">{{ item.label }}</span>
            </li>
          </ul>
        </div>

        <div class="form-actions">
          <el-button
            type="primary"
            :disabled="!store.canSave || !state.dirty"
            :loading="state.saving"
            native-type="submit"
          >
            保存
          </el-button>
          <el-button :disabled="!store.canReload" @click="store.load()">重新读取</el-button>
          <el-button :disabled="!state.dirty" @click="store.resetDraft()">还原改动</el-button>
        </div>
        <p v-if="state.dirty" class="field-hint">
          只会提交你有改动的字段；没改的字段保持服务端原值。
        </p>
        <p v-else class="field-hint">没有改动时不会发送空补丁。</p>
      </form>
    </template>
  </section>
</template>
