<script setup lang="ts">
import { computed } from 'vue'
import { EDUCATION_STAGES, EDUCATION_STAGE_LABELS, SUBJECTS, SUBJECT_LABELS } from '@/api/ai/enums'
import { useSession } from '@/auth/useSession'
import { useWorkbench } from '@/workbench/useWorkbench'

const workbench = useWorkbench()
const session = useSession()
const state = workbench.state
const canCreate = computed(
  () => state.newSubject !== null && state.newStage !== null && !state.creating,
)

async function create(): Promise<void> {
  if (!canCreate.value) return
  const scope = session.createScope()
  try {
    const created = await workbench.createConversation()
    if (created && scope.isCurrent()) state.newConversationOpen = false
  } finally {
    scope.dispose()
  }
}
</script>

<template>
  <el-dialog
    v-model="state.newConversationOpen"
    title="新建会话"
    width="440px"
    :close-on-click-modal="false"
    :close-on-press-escape="!state.creating"
    :show-close="!state.creating"
    destroy-on-close
  >
    <form class="new-conversation-form" @submit.prevent="create">
      <label
        >会话名称 <span class="field-hint">（可选）</span>
        <el-input
          v-model="state.newTitle"
          aria-label="新会话名称"
          placeholder="例如：导数与单调性"
          maxlength="200"
          :disabled="state.creating"
        />
      </label>
      <div class="new-conversation-form__row">
        <label
          >学科
          <el-select
            v-model="state.newSubject"
            aria-label="新会话学科"
            placeholder="选择学科"
            :disabled="state.creating"
          >
            <el-option
              v-for="subject in SUBJECTS"
              :key="subject"
              :label="SUBJECT_LABELS[subject]"
              :value="subject"
            />
          </el-select>
        </label>
        <label
          >学段
          <el-select
            v-model="state.newStage"
            aria-label="新会话学段"
            placeholder="选择学段"
            :disabled="state.creating"
          >
            <el-option
              v-for="stage in EDUCATION_STAGES"
              :key="stage"
              :label="EDUCATION_STAGE_LABELS[stage]"
              :value="stage"
            />
          </el-select>
        </label>
      </div>
      <p class="field-hint">选择学科和学段，帮助助手理解题目背景。</p>
      <p v-if="state.createNotice" class="field-error" role="alert">{{ state.createNotice }}</p>
      <div class="form-actions">
        <el-button :disabled="state.creating" @click="state.newConversationOpen = false"
          >取消</el-button
        >
        <el-button
          native-type="submit"
          type="primary"
          :loading="state.creating"
          :disabled="!canCreate"
          >创建并进入</el-button
        >
      </div>
    </form>
  </el-dialog>
</template>
