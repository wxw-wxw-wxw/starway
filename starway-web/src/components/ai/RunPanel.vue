<script setup lang="ts">
import { computed } from 'vue'

import {
  STEP_ACTION_LABELS,
  STEP_ROLE_LABELS,
  STEP_STAGE_LABELS,
  STEP_STATUS_LABELS,
  VISION_STATUS_LABELS,
  labelOf,
} from '@/api/ai/enums'
import { useWorkbench } from '@/workbench/useWorkbench'

/**
 * 当前运行的**过程**面板。
 *
 * 这里出现的东西都不是正式答案：
 * 步骤只讲这一轮做了什么，delta 只是「生成中草稿」，notice 只是轨迹告警。
 * 正式正文永远走消息气泡那条路。
 */
const workbench = useWorkbench()

const run = computed(() => workbench.state.run)
const steps = computed(() => run.value?.steps ?? [])
const busy = computed(() => run.value?.phase === 'submitting' || run.value?.phase === 'streaming')

/** 已知的 stage 给中文标签；不认识的一律显示通用文案，不回显原文。 */
function stageLabel(stage: string): string {
  return labelOf(STEP_STAGE_LABELS, stage) ?? '进行中'
}

const vision = computed(() => workbench.visionOutcome.value)
const answer = computed(() => workbench.publishedAnswer.value)
const clarification = computed(() => workbench.publishedClarification.value)
const illegal = computed(() => workbench.hasIllegalResult.value)

const unresolved = computed(() => workbench.hasUnresolvedIntent.value)
const canStop = computed(
  () => run.value?.phase === 'streaming' || run.value?.phase === 'submitting',
)
const canReconcile = computed(
  () => run.value !== null && !busy.value && (run.value.phase !== 'settled' || unresolved.value),
)
const canRetry = computed(
  () =>
    run.value?.canRetry === true &&
    run.value.runId !== null &&
    !unresolved.value &&
    !busy.value &&
    run.value.phase !== 'reconciling' &&
    workbench.state.retryPreparingMessageId === null,
)
const phaseLabel = computed(
  () =>
    ({
      idle: '就绪',
      submitting: '正在提交',
      streaming: '正在生成',
      stopped: '已停止接收',
      reconciling: '正在核对',
      unknown: '待确认',
      settled: '已结束',
    })[run.value?.phase ?? 'idle'],
)

function onAbandon(): void {
  workbench.abandonUnresolvedIntent()
}

function onStop(): void {
  void workbench.stopReceiving()
}

function onReconcile(): void {
  void workbench.reconcile()
}

function onRetry(): void {
  void workbench.retry()
}

function onClarificationSubmit(): void {
  void workbench.submitClarification()
}

function onFollowUpSubmit(): void {
  const sourceRunId = run.value?.runId
  if (sourceRunId === null || sourceRunId === undefined) {
    return
  }
  // 把当前选中的图组作为**明确的替换意图**传进去：
  // 选着图却没就绪时会被同一道门槛拦下，而不是悄悄继承来源图组。
  void workbench.startFollowUp(
    sourceRunId,
    workbench.state.clarificationInput,
    workbench.attachments.readyImageIds(),
  )
}
</script>

<template>
  <section v-if="run !== null" class="ai-run" aria-label="当前运行">
    <header class="ai-run__head">
      <h3 class="ai-run__title">当前运行</h3>
      <span class="ai-run__phase">{{ phaseLabel }}</span>
    </header>

    <p v-if="run.message !== null" class="ai-run__message" role="status">{{ run.message }}</p>

    <p v-if="run.lastStage !== null" class="field-hint">
      进度：{{ stageLabel(run.lastStage) }}（步骤只表示过程，不是答案）
    </p>

    <ul v-if="run.notices.length > 0" class="plain-list">
      <li v-for="notice in run.notices" :key="notice.code">
        轨迹提示：{{ notice.message === '' ? notice.code : notice.message }}
      </li>
    </ul>

    <!-- legacy 的增量正文只作为草稿显示，绝不能标成独立核查通过的答案。 -->
    <details v-if="run.draft !== ''" class="ai-run__draft">
      <summary class="field-hint">生成中草稿（未经正式发布，仅供参考）</summary>
      <pre class="ai-run__draft-body">{{ run.draft }}</pre>
    </details>

    <details v-if="steps.length > 0" class="ai-run__steps">
      <summary>运行步骤（共 {{ steps.length }} 步）</summary>
      <ol class="ai-run__step-list">
        <li v-for="step in steps" :key="step.sequence">
          <span class="ai-run__step-seq">#{{ step.sequence }}</span>
          <span>{{ labelOf(STEP_ROLE_LABELS, step.role) ?? step.role }}</span>
          <span>· {{ labelOf(STEP_STAGE_LABELS, step.stage) ?? step.stage }}</span>
          <span v-if="step.action !== null"
            >· {{ labelOf(STEP_ACTION_LABELS, step.action) ?? step.action }}</span
          >
          <span>· {{ labelOf(STEP_STATUS_LABELS, step.status) ?? step.status }}</span>
          <span v-if="step.code !== null"> · {{ step.code }}</span>
        </li>
      </ol>
      <p class="field-hint">这里只是运行轨迹，不是完整的思维链，也不能当作答案。</p>
    </details>

    <!-- 正式结果区：只有通过发布校验的内容才出现在这里。 -->
    <div v-if="answer !== null" class="ai-run__outcome ai-run__outcome--answer">
      <p>正式答案已发布，内容见上方的助手消息。</p>
      <p v-if="answer.missingInformation.length > 0" class="field-hint">
        答案中标注的缺失信息：{{ answer.missingInformation.join('；') }}
      </p>
    </div>

    <div v-else-if="illegal" class="ai-run__outcome ai-run__outcome--warn">
      <p>这次返回的主结果不满足已知的正式发布规则（路径与核查强度组合不合法）。</p>
      <p class="field-hint">已拒绝把它当作正式答案显示。请重新查询运行状态。</p>
    </div>

    <div v-else-if="vision !== null" class="ai-run__outcome ai-run__outcome--warn">
      <p>{{ labelOf(VISION_STATUS_LABELS, vision.visionStatus) ?? vision.visionStatus }}</p>
      <p v-if="vision.prompt !== null">{{ vision.prompt }}</p>
      <p v-if="vision.visionStatus === 'needs_reupload'" class="field-hint">
        请重新选择并上传图片后再提问；本次没有生成正式答案。
      </p>
      <template v-else>
        <p class="field-hint">先补充说明，服务端会用原图继续这一次提问。</p>
        <textarea
          v-model="workbench.state.clarificationInput"
          class="ai-run__input"
          rows="2"
          placeholder="补充说明"
          :disabled="workbench.state.clarificationPending"
        />
        <el-button
          type="primary"
          size="small"
          :loading="workbench.state.clarificationPending"
          :disabled="
            workbench.state.clarificationPending || workbench.state.clarificationInput.trim() === ''
          "
          @click="onClarificationSubmit"
        >
          提交补充说明
        </el-button>
      </template>
    </div>

    <div v-else-if="clarification !== null" class="ai-run__outcome ai-run__outcome--warn">
      <p>助手需要你补充信息后才能继续这次提问。</p>
      <p v-if="clarification.missingInformation.length > 0">
        需要补充：{{ clarification.missingInformation.join('；') }}
      </p>
      <textarea
        v-model="workbench.state.clarificationInput"
        class="ai-run__input"
        rows="2"
        placeholder="回答助手的追问"
      />
      <el-button
        type="primary"
        size="small"
        :disabled="workbench.state.clarificationInput.trim() === '' || run.runId === null"
        @click="onFollowUpSubmit"
      >
        提交并继续这一问
      </el-button>
      <p class="field-hint">
        这是「通用补问」入口：只会把这段说明发出去，原题由服务端按来源运行重建。
      </p>
    </div>

    <p v-if="workbench.state.clarificationNotice !== ''" class="notice-bar notice-bar--warning">
      {{ workbench.state.clarificationNotice }}
    </p>

    <div class="ai-run__actions">
      <el-button v-if="canStop" size="small" @click="onStop">停止接收</el-button>
      <el-button v-if="canReconcile" size="small" @click="onReconcile">重新查询运行状态</el-button>
      <el-button v-if="canRetry" size="small" type="primary" plain @click="onRetry">
        主动重试这一问
      </el-button>
      <el-button v-if="unresolved" size="small" text @click="onAbandon">
        放弃这次未确认的提问
      </el-button>
    </div>
    <p v-if="unresolved" class="field-hint">
      这次动作的回执没有确认，原始请求编号与正文都保留着；
      在重新查询或显式放弃之前，不会再发新的写请求。
    </p>
  </section>
</template>
