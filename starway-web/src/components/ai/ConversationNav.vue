<script setup lang="ts">
import { ref, watch } from 'vue'
import { EDUCATION_STAGE_LABELS, SUBJECT_LABELS } from '@/api/ai/enums'
import type { Conversation } from '@/api/ai/parse'
import { useSession } from '@/auth/useSession'
import { useWorkbench } from '@/workbench/useWorkbench'

const workbench = useWorkbench()
const session = useSession()
const state = workbench.state
const deleting = ref<Conversation | null>(null)
const editor = ref<{ id: string; title: string; version: number; ready: boolean } | null>(null)

watch(session.generation, () => {
  deleting.value = null
  editor.value = null
})

function closeMenu(event: Event): void {
  const menu = (event.currentTarget as HTMLElement).closest('details')
  if (menu) menu.open = false
}

function askDelete(item: Conversation, event: Event): void {
  closeMenu(event)
  deleting.value = { ...item }
}

async function rename(item: Conversation, event: Event): Promise<void> {
  closeMenu(event)
  editor.value = { id: item.id, title: item.title ?? '', version: item.version, ready: false }
  await reloadName(true)
}

async function reloadName(replace = false): Promise<void> {
  const target = editor.value
  if (!target) return
  const scope = session.createScope()
  try {
    const latest = await workbench.loadConversationForRename(target.id)
    if (latest && scope.isCurrent() && editor.value === target) {
      target.version = latest.version
      if (replace) target.title = latest.title ?? ''
      target.ready = true
    }
  } finally {
    scope.dispose()
  }
}

async function saveName(): Promise<void> {
  const target = editor.value
  if (!target?.ready) return
  const scope = session.createScope()
  try {
    const saved = await workbench.renameConversation(target.id, target.title, target.version)
    if (scope.isCurrent() && editor.value === target) {
      if (saved) editor.value = null
      else target.ready = false
    }
  } finally {
    scope.dispose()
  }
}

async function remove(): Promise<void> {
  const target = deleting.value
  if (!target) return
  const current = state.conversations.find((item) => item.id === target.id)
  if (!current || current.version !== target.version) {
    state.sendNotice = '会话已更新，请核对最新内容后重新确认删除。'
    deleting.value = null
    return
  }
  await workbench.deleteConversation(target.id)
  if (deleting.value === target) deleting.value = null
}
</script>

<template>
  <section class="conversation-nav" aria-label="会话列表">
    <p class="conversation-nav__heading">最近会话</p>
    <p v-if="state.listLoading && !state.conversations.length" class="field-hint">正在加载会话…</p>
    <p v-else-if="!state.conversations.length" class="field-hint">点上方 ＋ 开始新会话</p>
    <p v-if="state.listError" class="field-error">{{ state.listError }}</p>
    <ul class="ai-workbench__items">
      <li
        v-for="item in state.conversations"
        :key="item.id"
        class="ai-workbench__item"
        :class="{ 'is-active': item.id === state.currentConversationId }"
      >
        <button
          class="ai-workbench__item-btn"
          type="button"
          :aria-current="item.id === state.currentConversationId ? 'true' : undefined"
          :title="item.title ?? '未命名会话'"
          @click="workbench.selectConversation(item.id)"
        >
          <span class="ai-workbench__item-title">{{ item.title ?? '（未命名会话）' }}</span>
          <span class="ai-workbench__item-meta"
            >{{ item.subject ? SUBJECT_LABELS[item.subject] : '未设学科' }} ·
            {{
              item.educationStage ? EDUCATION_STAGE_LABELS[item.educationStage] : '未设学段'
            }}</span
          >
        </button>
        <details class="conversation-menu">
          <summary :aria-label="`${item.title ?? '未命名会话'}的操作`" title="会话操作">⋯</summary>
          <div class="conversation-menu__items">
            <button
              type="button"
              :disabled="state.renamingId !== null"
              @click="rename(item, $event)"
            >
              重命名
            </button>
            <button type="button" :disabled="state.deleting" @click="askDelete(item, $event)">
              删除会话
            </button>
          </div>
        </details>
      </li>
    </ul>
    <el-button
      v-if="state.listHasMore"
      text
      size="small"
      :loading="state.listLoading"
      @click="workbench.loadConversations(false)"
      >加载更多会话</el-button
    >
    <el-dialog
      :model-value="editor !== null"
      title="修改会话名称"
      width="440px"
      :close-on-click-modal="false"
      :show-close="state.renamingId === null"
      :close-on-press-escape="state.renamingId === null"
      @close="editor = null"
    >
      <form v-if="editor" class="new-conversation-form" @submit.prevent="saveName">
        <el-input
          v-model="editor.title"
          aria-label="侧栏会话名称"
          maxlength="200"
          :disabled="state.titleLoadingId !== null || state.renamingId !== null"
        />
        <p v-if="state.renameNotice" class="field-hint" role="status">{{ state.renameNotice }}</p>
        <div class="form-actions">
          <el-button
            :disabled="state.titleLoadingId !== null || state.renamingId !== null"
            @click="reloadName()"
            >读取最新版本</el-button
          >
          <el-button
            type="primary"
            native-type="submit"
            :loading="state.renamingId !== null"
            :disabled="
              !editor.ready ||
              !editor.title.trim() ||
              state.titleLoadingId !== null ||
              state.renamingId !== null
            "
            >保存名称</el-button
          >
        </div>
      </form>
    </el-dialog>
    <el-dialog
      :model-value="deleting !== null"
      title="删除会话？"
      width="420px"
      :close-on-click-modal="false"
      :show-close="!state.deleting"
      :close-on-press-escape="!state.deleting"
      @close="deleting = null"
    >
      <p>确认删除「{{ deleting?.title ?? '未命名会话' }}」？请确认这是你要删除的会话。</p>
      <template #footer>
        <el-button :disabled="state.deleting" @click="deleting = null">取消</el-button>
        <el-button
          type="danger"
          :loading="state.deleting"
          :disabled="state.deleting"
          @click="remove"
          >确认删除</el-button
        >
      </template>
    </el-dialog>
  </section>
</template>
