import { computed, reactive, watch } from 'vue'

import { ApiCode, ApiError, messageForApiError } from '@/api/errors'
import { createLearningApi } from '@/api/learning/learningApi'
import type { ProfilePatchInput } from '@/api/learning/learningApi'
import { DETAIL_LEVELS, GUIDANCE_MODES, PROFILE_TEXT_LIMITS } from '@/api/learning/enums'
import type { DetailLevel, GuidanceMode } from '@/api/learning/enums'
import type { LearningProfile } from '@/api/learning/parse'
import type { RequestScope, SessionStore } from '@/auth/sessionStore'

/**
 * 学习画像（用户偏好）的页面状态。
 *
 * 与真实契约绑定的规矩：
 * 1. **默认画像不是「已保存」**：GET 在无记录时返回 version=0、时间字段缺省的安全默认；
 *    页面必须标明「尚未保存」，并且在读取失败时**不能**拿本地默认当 version=0 去写。
 * 2. **只 PATCH 真正改动的字段**：省略 = 不改，`null` = 明确清空；布尔 `false` 必须原样提交。
 * 3. **快照分离**：权威画像用于显示，草稿用于编辑，提交用发送期快照；
 *    晚到的回执不能清掉用户在等待期间继续输入的新内容。
 * 4. **409 保草稿**：保留用户改动，提供「显式读取最新（会覆盖草稿）」或继续编辑，**不自动取新版本重发**。
 * 5. **未确认不装成功**：网络/超时/5xx/坏回执 → 先读回权威画像供核对，并明确「不能断定没有发生任何变化」。
 * 6. 认证代次变化会清空全部私有状态，并为新代次重建可用作用域。
 */

export interface ProfileDraft {
  educationStage: string
  gradeLevel: string
  primarySubject: string
  learningGoal: string
  detailLevel: DetailLevel
  guidanceMode: GuidanceMode
  preferExamples: boolean
  preferFormulas: boolean
  preferVisuals: boolean
  proactiveCorrection: boolean
  reviewReminders: boolean
  personalizationEnabled: boolean
}

export interface ProfileState {
  identity: number
  /** 被接纳的权威画像；null 表示还没读到。 */
  profile: LearningProfile | null
  loaded: boolean
  loading: boolean
  /** 服务端是否已有持久化记录（version>0）。默认画像 = false。 */
  persisted: boolean
  saving: boolean
  error: string
  notice: string
  conflict: boolean
  unconfirmed: boolean
  draft: ProfileDraft
  /** 草稿与权威画像是否有差异（提交快照按它计算）。 */
  dirty: boolean
  /** 本地校验错误（非法值不触网）。 */
  localError: string
}

export interface ProfileStore {
  readonly state: ProfileState
  readonly canSave: boolean
  readonly canReload: boolean
  load: () => Promise<void>
  /** 409 之后的显式覆盖：先读取最新（会覆盖草稿）。组件必须二次确认。 */
  overwriteWithLatest: () => Promise<void>
  save: () => Promise<boolean>
  setText: (field: keyof typeof PROFILE_TEXT_LIMITS, value: string) => void
  setDetailLevel: (value: DetailLevel) => void
  setGuidanceMode: (value: GuidanceMode) => void
  setBoolean: (
    field:
      | 'preferExamples'
      | 'preferFormulas'
      | 'preferVisuals'
      | 'proactiveCorrection'
      | 'reviewReminders'
      | 'personalizationEnabled',
    value: boolean,
  ) => void
  resetDraft: () => void
  dispose: () => void
}

function draftFromProfile(profile: LearningProfile | null): ProfileDraft {
  return {
    educationStage: profile?.educationStage ?? '',
    gradeLevel: profile?.gradeLevel ?? '',
    primarySubject: profile?.primarySubject ?? '',
    learningGoal: profile?.learningGoal ?? '',
    detailLevel: profile?.detailLevel ?? 'standard',
    guidanceMode: profile?.guidanceMode ?? 'hint_first',
    preferExamples: profile?.preferExamples ?? false,
    preferFormulas: profile?.preferFormulas ?? false,
    preferVisuals: profile?.preferVisuals ?? false,
    proactiveCorrection: profile?.proactiveCorrection ?? false,
    reviewReminders: profile?.reviewReminders ?? false,
    personalizationEnabled: profile?.personalizationEnabled ?? true,
  }
}

/** 文本的规范化比较：null 与空串都表示「没有内容」。 */
function normalizeText(value: string | null): string {
  return value === null ? '' : value
}

function countRunes(value: string): number {
  return [...value].length
}

/**
 * 计算「真正需要提交的字段」。
 *
 * - 文本：trim 后与权威值不同才提交；空串提交为 null（后端把空白当清空）。
 * - 枚举/布尔：与权威值不同才提交；`false` 照常提交。
 * 返回 null 表示没有改动（不发空补丁）。
 */
export function buildProfilePatch(
  profile: LearningProfile,
  draft: ProfileDraft,
): Omit<ProfilePatchInput, 'expectedVersion'> | null {
  const patch: Omit<ProfilePatchInput, 'expectedVersion'> = {}
  let changed = false

  const textField = (
    key: 'educationStage' | 'gradeLevel' | 'primarySubject' | 'learningGoal',
  ): void => {
    const next = draft[key].trim()
    const current = normalizeText(profile[key])
    if (next !== current) {
      changed = true
      ;(patch as Record<string, unknown>)[key] = next === '' ? null : next
    }
  }
  textField('educationStage')
  textField('gradeLevel')
  textField('primarySubject')
  textField('learningGoal')

  if (draft.detailLevel !== profile.detailLevel) {
    changed = true
    patch.detailLevel = draft.detailLevel
  }
  if (draft.guidanceMode !== profile.guidanceMode) {
    changed = true
    patch.guidanceMode = draft.guidanceMode
  }
  const bools = [
    'preferExamples',
    'preferFormulas',
    'preferVisuals',
    'proactiveCorrection',
    'reviewReminders',
    'personalizationEnabled',
  ] as const
  for (const key of bools) {
    if (draft[key] !== profile[key]) {
      changed = true
      patch[key] = draft[key]
    }
  }
  return changed ? patch : null
}

/** 本地预检：与后端同口径（trim 后按 Unicode 计数、禁止 NUL）。 */
export function validateProfileDraft(draft: ProfileDraft): string {
  const texts: Array<[keyof typeof PROFILE_TEXT_LIMITS, string, number]> = [
    ['educationStage', draft.educationStage, PROFILE_TEXT_LIMITS.educationStage],
    ['gradeLevel', draft.gradeLevel, PROFILE_TEXT_LIMITS.gradeLevel],
    ['primarySubject', draft.primarySubject, PROFILE_TEXT_LIMITS.primarySubject],
    ['learningGoal', draft.learningGoal, PROFILE_TEXT_LIMITS.learningGoal],
  ]
  for (const [key, value, limit] of texts) {
    if (value.includes(String.fromCharCode(0))) {
      return `「${key}」不能包含 NUL 字符。`
    }
    if (countRunes(value.trim()) > limit) {
      return `「${key}」最多 ${limit} 个字。`
    }
  }
  if (!DETAIL_LEVELS.includes(draft.detailLevel)) {
    return '讲解详细程度取值非法。'
  }
  if (!GUIDANCE_MODES.includes(draft.guidanceMode)) {
    return '引导方式取值非法。'
  }
  return ''
}

const TEXT_PATCH_KEYS = ['educationStage', 'gradeLevel', 'primarySubject', 'learningGoal'] as const

/**
 * 成功回执是否**真的反映了本次提交**。
 *
 * 200 只说明服务端回了成功状态；保存到底有没有生效要看：
 * - 版本确实前进了（首次 `expected_version=0` 可能直接到 2，所以只要求 > 基础版本，
 *   既不强制 +1，也不本地自增）；
 * - 本次提交的每一个字段都在回执里体现了（文本按后端的 trim/null 口径比较，
 *   布尔 `false` 不能被零值吞掉）。
 */
function receiptProblem(
  updated: LearningProfile,
  patch: Omit<ProfilePatchInput, 'expectedVersion'>,
  baseVersion: number,
): string {
  if (updated.version <= baseVersion) {
    return '服务端返回的版本没有前进，不能确认这次保存已经生效。'
  }
  const record = updated as unknown as Record<string, unknown>
  for (const [key, value] of Object.entries(patch as Record<string, unknown>)) {
    if ((TEXT_PATCH_KEYS as readonly string[]).includes(key)) {
      const expected = value === null ? '' : String(value).trim()
      const actual = record[key] === null ? '' : String(record[key]).trim()
      if (expected !== actual) {
        return `服务端返回的「${key}」与本次提交不一致，不能确认保存已经生效。`
      }
      continue
    }
    if (record[key] !== value) {
      return `服务端返回的「${key}」与本次提交不一致，不能确认保存已经生效。`
    }
  }
  return ''
}

interface ProfileTicket {
  identity: number
  epoch: number
  scope: RequestScope
  baseVersion: number
}

export function createProfileStore(session: SessionStore): ProfileStore {
  const api = createLearningApi(session)
  let scope: RequestScope = session.createScope()
  let disposed = false
  let identity = 0
  /** 资源代次：显式重读/身份变化时推进，用来丢弃陈旧回执。 */
  let epoch = 0
  /**
   * 写锁按**操作票据**结算：旧身份的在途保存不能拦住新身份，
   * 旧操作的 finally 也不能清掉新操作的锁。null 表示没有在途写。
   */
  let writingToken: number | null = null
  let writingIdentity: number | null = null
  let nextWriteToken = 1

  const state = reactive<ProfileState>({
    identity: 0,
    profile: null,
    loaded: false,
    loading: false,
    persisted: false,
    saving: false,
    error: '',
    notice: '',
    conflict: false,
    unconfirmed: false,
    draft: draftFromProfile(null),
    dirty: false,
    localError: '',
  })

  const canSave = computed(
    () => state.loaded && state.profile !== null && !state.saving && !state.loading,
  )
  const canReload = computed(() => !state.saving && !state.loading)

  function recomputeDirty(): void {
    state.dirty = state.profile !== null && buildProfilePatch(state.profile, state.draft) !== null
  }

  function applyProfile(profile: LearningProfile, resetDraft: boolean): void {
    state.profile = profile
    state.loaded = true
    state.persisted = profile.version > 0
    if (resetDraft) {
      state.draft = draftFromProfile(profile)
    }
    recomputeDirty()
  }

  function ticket(): ProfileTicket {
    return {
      identity,
      epoch,
      scope,
      baseVersion: state.profile?.version ?? 0,
    }
  }

  function holds(t: ProfileTicket): boolean {
    return (
      !disposed &&
      t.identity === identity &&
      t.epoch === epoch &&
      t.scope === scope &&
      t.scope.isCurrent()
    )
  }

  /**
   * 读取最新画像。
   *
   * **草稿保护**：只要有未保存的改动，普通读取一律不执行（否则会把用户的草稿
   * 静默覆盖成服务端值）；只有用户明确确认过「覆盖草稿」才会带 `force` 调用。
   * 这样「重新读取 / 刷新并采纳」这些入口都无法绕过冲突确认。
   */
  async function load(options: { force?: boolean } = {}): Promise<void> {
    if (disposed || state.loading || state.saving) {
      return
    }
    if (state.dirty && options.force !== true) {
      state.notice = '有未保存的改动；读取最新版本会覆盖草稿，请先在上方确认覆盖。'
      return
    }
    epoch += 1
    const t = ticket()
    state.loading = true
    state.error = ''
    try {
      const profile = await api.getProfile(t.scope)
      if (!holds(t)) {
        return
      }
      applyProfile(profile, true)
      state.conflict = false
      state.unconfirmed = false
      state.notice = ''
    } catch (error) {
      if (!holds(t)) {
        return
      }
      // 读取失败/未完成：不能把本地默认当成 version=0 去写。
      state.loaded = false
      state.error = messageForApiError(error)
    } finally {
      if (t.identity === identity && t.epoch === epoch) {
        state.loading = false
      }
    }
  }

  async function overwriteWithLatest(): Promise<void> {
    if (disposed) {
      return
    }
    // 这是用户显式确认过「覆盖草稿」的入口。
    await load({ force: true })
  }

  /**
   * 保存结果不可信/丢失的**唯一出口**：读回权威画像供核对、保留草稿、标记未确认。
   * 不改变版本自动重试，也不宣称成功。
   */
  async function markUnconfirmed(message: string): Promise<void> {
    epoch += 1
    const retry = ticket()
    state.loading = true
    try {
      const authoritative = await api.getProfile(retry.scope)
      if (holds(retry)) {
        applyProfile(authoritative, false)
      }
    } catch (readError) {
      if (holds(retry)) {
        state.loading = false
        state.error = messageForApiError(readError)
        state.unconfirmed = true
        state.notice = '保存结果未确认，且暂时读不到权威画像；请稍后重试读取。'
        return
      }
    }
    if (!holds(retry)) {
      return
    }
    state.loading = false
    state.unconfirmed = true
    state.notice =
      '保存结果未确认。已读回服务端当前的画像供你核对；不能断定这次保存没有发生任何变化。'
    if (state.error === '') {
      state.error = message
    }
  }

  async function save(): Promise<boolean> {
    const profile = state.profile
    if (!canSave.value || profile === null) {
      return false
    }
    const patchBase = buildProfilePatch(profile, state.draft)
    if (patchBase === null) {
      state.notice = '没有改动需要保存。'
      state.error = ''
      return false
    }
    const localProblem = validateProfileDraft(state.draft)
    if (localProblem !== '') {
      state.localError = localProblem
      state.error = localProblem
      return false
    }
    state.localError = ''
    // 写锁只拦**同一身份**的重复点击；旧身份在途的保存不拦住新身份。
    if (writingToken !== null && writingIdentity === identity) {
      return false
    }
    const myToken = nextWriteToken++
    const myIdentity = identity
    writingToken = myToken
    writingIdentity = myIdentity
    const snapshot = JSON.stringify(state.draft)
    const snapshotPatch = { ...patchBase }
    const t = ticket()
    state.saving = true
    state.error = ''
    state.notice = ''
    state.unconfirmed = false
    try {
      const updated = await api.patchProfile(
        { ...snapshotPatch, expectedVersion: t.baseVersion },
        t.scope,
      )
      if (!holds(t)) {
        return true
      }
      if (state.profile !== null && state.profile.version !== t.baseVersion) {
        // 等待期间权威版本已经变了：这次回执不覆盖新读到的画像。
        state.conflict = true
        state.notice = '保存期间已经读取到了新的版本，请核对后再决定是否重试。'
        return true
      }
      // **200 不等于保存成功**：回执必须反映本次提交的改动、且版本确实前进了。
      const problem = receiptProblem(updated, snapshotPatch, t.baseVersion)
      if (problem !== '') {
        await markUnconfirmed(problem)
        return true
      }
      applyProfile(updated, false)
      // 只在草稿仍等于发送快照时重置；用户后来改的内容不能被覆盖。
      if (JSON.stringify(state.draft) === snapshot) {
        state.draft = draftFromProfile(updated)
        recomputeDirty()
      }
      state.notice = '已保存学习偏好。'
      return true
    } catch (error) {
      if (!holds(t)) {
        return true
      }
      const apiError = error instanceof ApiError ? error : null
      if (apiError?.code === ApiCode.learningProfileVersionConflict) {
        // 409：保草稿与选择，等用户显式决定。
        state.conflict = true
        state.error = messageForApiError(error)
        return false
      }
      const unconfirmed =
        apiError === null ||
        apiError.reason === 'network' ||
        apiError.reason === 'timeout' ||
        (apiError.reason === 'http' && apiError.status >= 500) ||
        apiError.code === ApiCode.malformedResponse
      if (unconfirmed) {
        // 回执丢失/不可信：先读回权威画像供核对，**保留草稿**，不改变版本重试。
        await markUnconfirmed(messageForApiError(error))
        return true
      }
      state.error = messageForApiError(error)
      return false
    } finally {
      // 只结算自己这张票据：旧操作的 finally 不能清掉新操作的锁。
      if (writingToken === myToken) {
        writingToken = null
        writingIdentity = null
      }
      if (t.identity === identity) {
        state.saving = false
      }
    }
  }

  function setText(field: keyof typeof PROFILE_TEXT_LIMITS, value: string): void {
    state.draft[field] = value
    recomputeDirty()
  }

  function setDetailLevel(value: DetailLevel): void {
    state.draft.detailLevel = value
    recomputeDirty()
  }

  function setGuidanceMode(value: GuidanceMode): void {
    state.draft.guidanceMode = value
    recomputeDirty()
  }

  function setBoolean(
    field:
      | 'preferExamples'
      | 'preferFormulas'
      | 'preferVisuals'
      | 'proactiveCorrection'
      | 'reviewReminders'
      | 'personalizationEnabled',
    value: boolean,
  ): void {
    state.draft[field] = value
    recomputeDirty()
  }

  function resetDraft(): void {
    state.draft = draftFromProfile(state.profile)
    recomputeDirty()
  }

  function resetForNewIdentity(): void {
    identity += 1
    state.identity = identity
    epoch += 1
    writingToken = null
    writingIdentity = null
    state.profile = null
    state.loaded = false
    state.loading = false
    state.persisted = false
    state.saving = false
    state.error = ''
    state.notice = ''
    state.conflict = false
    state.unconfirmed = false
    state.localError = ''
    state.draft = draftFromProfile(null)
    state.dirty = false
    const previous = scope
    scope = session.createScope()
    previous.dispose()
  }

  const stopGeneration = watch(
    () => session.generation.value,
    () => {
      if (!disposed) {
        resetForNewIdentity()
      }
    },
    { flush: 'sync' },
  )

  function dispose(): void {
    disposed = true
    stopGeneration()
    scope.dispose()
  }

  return {
    state,
    get canSave(): boolean {
      return canSave.value
    },
    get canReload(): boolean {
      return canReload.value
    },
    load,
    overwriteWithLatest,
    save,
    setText,
    setDetailLevel,
    setGuidanceMode,
    setBoolean,
    resetDraft,
    dispose,
  }
}
