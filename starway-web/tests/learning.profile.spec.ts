import { describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'

import {
  buildProfilePatch,
  createProfileStore,
  validateProfileDraft,
} from '@/learning/profileStore'
import type { ProfileDraft } from '@/learning/profileStore'
import { parseLearningProfile } from '@/api/learning/parse'
import { courseHarness } from './helpers/courseFixtures'
import { createDeferred, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import { defaultLearningProfile, learningProfile, PROFILE_PATH } from './helpers/learningFixtures'

function draftOf(overrides: Partial<ProfileDraft> = {}): ProfileDraft {
  return {
    educationStage: '',
    gradeLevel: '',
    primarySubject: '',
    learningGoal: '',
    detailLevel: 'standard',
    guidanceMode: 'hint_first',
    preferExamples: false,
    preferFormulas: false,
    preferVisuals: false,
    proactiveCorrection: false,
    reviewReminders: false,
    personalizationEnabled: true,
    ...overrides,
  }
}

describe('学习画像：草稿与提交快照', () => {
  it('只提交真正改动的字段；false 与「清空文本」都会发出', () => {
    const profile = parseLearningProfile(learningProfile())
    const patch = buildProfilePatch(
      profile,
      draftOf({
        educationStage: '高中',
        gradeLevel: '高二',
        primarySubject: '数学',
        learningGoal: '',
        detailLevel: 'detailed',
        proactiveCorrection: true,
        reviewReminders: true,
        // 只有下面这三处真的变了：false、清空、枚举。
        preferExamples: false,
      }),
    )
    expect(patch).toEqual({
      preferExamples: false,
      learningGoal: null,
      detailLevel: 'detailed',
    })
    // 没改的字段一个都不出现（尤其不能把 null 当成「没改」）。
    expect(patch).not.toHaveProperty('educationStage')
    expect(patch).not.toHaveProperty('gradeLevel')
    expect(patch).not.toHaveProperty('guidanceMode')
  })

  it('没有改动时返回 null（不发空补丁）', () => {
    const profile = parseLearningProfile(learningProfile())
    const patch = buildProfilePatch(
      profile,
      draftOf({
        educationStage: '高中',
        gradeLevel: '高二',
        primarySubject: '数学',
        learningGoal: '把函数与几何的薄弱点补起来',
        detailLevel: 'standard',
        guidanceMode: 'hint_first',
        preferExamples: true,
        preferFormulas: false,
        preferVisuals: false,
        proactiveCorrection: true,
        reviewReminders: true,
        personalizationEnabled: true,
      }),
    )
    expect(patch).toBeNull()
  })

  it('本地预检与后端同口径：超长与 NUL 直接拒绝', () => {
    expect(validateProfileDraft(draftOf({ educationStage: 'x'.repeat(51) }))).toContain('50')
    expect(validateProfileDraft(draftOf({ learningGoal: 'x'.repeat(1001) }))).toContain('1000')
    expect(
      validateProfileDraft(draftOf({ primarySubject: '数' + String.fromCharCode(0) + '学' })),
    ).toContain('NUL')
    expect(validateProfileDraft(draftOf({ educationStage: '高中' }))).toBe('')
  })
})

describe('学习画像：读取与保存', () => {
  it('默认画像不是「已保存」：version=0、persisted=false', async () => {
    const { session } = await courseHarness('student', {
      [PROFILE_PATH]: () => jsonResponse(defaultLearningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    expect(store.state.loaded).toBe(true)
    expect(store.state.profile?.version).toBe(0)
    expect(store.state.persisted).toBe(false)
    expect(store.state.draft.detailLevel).toBe('standard')
    expect(store.state.draft.personalizationEnabled).toBe(true)
  })

  it('读取失败时不允许保存（不拿本地默认当 version=0 去写）', async () => {
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: () => errorResponse(503, 'internal_error'),
    })
    const store = createProfileStore(session)
    await store.load()
    expect(store.state.loaded).toBe(false)
    expect(store.state.error).not.toBe('')
    const saved = await store.save()
    expect(saved).toBe(false)
    expect(stub.calls.filter((call) => call.method === 'PATCH')).toHaveLength(0)
  })

  it('正常保存：只发改动字段、核对返回、草稿同步为新值', async () => {
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? jsonResponse(learningProfile({ detail_level: 'detailed', version: 3 }))
          : jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setDetailLevel('detailed')
    expect(store.state.dirty).toBe(true)
    const saved = await store.save()
    expect(saved).toBe(true)
    const patch = stub.calls.find((call) => call.method === 'PATCH')
    expect(patch?.body).toEqual({ expected_version: 2, detail_level: 'detailed' })
    expect(store.state.profile?.version).toBe(3)
    expect(store.state.draft.detailLevel).toBe('detailed')
    expect(store.state.dirty).toBe(false)
    expect(store.state.notice).toContain('已保存')
  })

  it('没有改动时不发请求', async () => {
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: () => jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    const saved = await store.save()
    expect(saved).toBe(false)
    expect(store.state.notice).toContain('没有改动')
    expect(stub.calls.filter((call) => call.method === 'PATCH')).toHaveLength(0)
  })

  it('本地非法值零请求', async () => {
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: () => jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('educationStage', 'x'.repeat(80))
    const saved = await store.save()
    expect(saved).toBe(false)
    expect(store.state.error).toContain('50')
    expect(stub.calls.filter((call) => call.method === 'PATCH')).toHaveLength(0)
  })

  it('在途双击只发一次写', async () => {
    const gate = createDeferred<StubResponse>()
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH' ? gate.promise : jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setDetailLevel('concise')
    const first = store.save()
    const second = store.save()
    await flushPromises()
    expect(stub.calls.filter((call) => call.method === 'PATCH')).toHaveLength(1)
    gate.resolve(jsonResponse(learningProfile({ detail_level: 'concise', version: 3 })))
    await Promise.all([first, second])
  })
})

describe('学习画像：409 与未确认', () => {
  it('409 保留草稿与选择，不自动重发', async () => {
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? errorResponse(409, 'learning_profile_version_conflict')
          : jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', '新的目标')
    const saved = await store.save()
    expect(saved).toBe(false)
    expect(store.state.conflict).toBe(true)
    expect(store.state.draft.learningGoal).toBe('新的目标')
    expect(store.state.profile?.version).toBe(2)
    expect(stub.calls.filter((call) => call.method === 'PATCH')).toHaveLength(1)
  })

  it('显式读取最新会覆盖草稿（由组件二次确认后触发）', async () => {
    let version = 2
    const { session } = await courseHarness('student', {
      [PROFILE_PATH]: (call) => {
        if (call.method === 'PATCH') {
          return errorResponse(409, 'learning_profile_version_conflict')
        }
        return jsonResponse(
          learningProfile({
            version,
            learning_goal: version >= 1 ? '服务端上的目标' : '旧目标',
            updated_at: '2026-10-17T03:00:00Z',
          }),
        )
      },
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', '我的草稿')
    await store.save()
    expect(store.state.conflict).toBe(true)

    version = 5
    await store.overwriteWithLatest()
    expect(store.state.conflict).toBe(false)
    expect(store.state.draft.learningGoal).toBe('服务端上的目标')
    expect(store.state.profile?.version).toBe(5)
  })

  it('回执丢失：先读回权威画像，不假成功，也不改版本重试', async () => {
    let reads = 0
    const { session, stub } = await courseHarness('student', {
      [PROFILE_PATH]: (call) => {
        if (call.method === 'PATCH') {
          return errorResponse(503, 'internal_error')
        }
        reads += 1
        return reads === 1
          ? jsonResponse(learningProfile())
          : jsonResponse(learningProfile({ detail_level: 'concise', version: 3 }))
      },
    })
    const store = createProfileStore(session)
    await store.load()
    store.setDetailLevel('concise')
    const saved = await store.save()
    expect(saved).toBe(true)
    expect(store.state.unconfirmed).toBe(true)
    expect(store.state.notice).toContain('未确认')
    // 读回的是服务端的真实值，而不是把本地草稿当成功。
    expect(store.state.profile?.detailLevel).toBe('concise')
    expect(store.state.profile?.version).toBe(3)
    expect(stub.calls.filter((call) => call.method === 'PATCH')).toHaveLength(1)
  })

  it('晚到的保存回执不清掉用户后来编辑的新内容', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH' ? gate.promise : jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', '第一次写的内容')
    const saving = store.save()
    await flushPromises()
    // 保存还没回来，用户又改了另一处。
    store.setText('educationStage', '大学')
    gate.resolve(jsonResponse(learningProfile({ learning_goal: '第一次写的内容', version: 3 })))
    await saving
    expect(store.state.draft.educationStage).toBe('大学')
    expect(store.state.profile?.version).toBe(3)
  })
})

describe('学习画像：身份与归属', () => {
  it('换代次后清空私有状态，且新身份仍可正常读取与保存', async () => {
    const { session } = await courseHarness('student', {
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? jsonResponse(learningProfile({ version: 3, prefer_visuals: true }))
          : jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    expect(store.state.profile).not.toBeNull()

    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    expect(store.state.profile).toBeNull()
    expect(store.state.loaded).toBe(false)

    await store.load()
    expect(store.state.loaded).toBe(true)
    store.setBoolean('preferVisuals', true)
    expect(await store.save()).toBe(true)
    expect(store.state.profile?.preferVisuals).toBe(true)
  })

  it('保存回执属于别的账号 → 按未确认处理（不覆盖本页画像）', async () => {
    let reads = 0
    const { session } = await courseHarness('student', {
      [PROFILE_PATH]: (call) => {
        if (call.method === 'PATCH') {
          return jsonResponse(learningProfile({ user_id: 'someone-else', version: 3 }))
        }
        reads += 1
        return jsonResponse(learningProfile())
      },
    })
    const store = createProfileStore(session)
    await store.load()
    store.setDetailLevel('detailed')
    await store.save()
    expect(store.state.unconfirmed).toBe(true)
    expect(store.state.profile?.version).toBe(2)
    expect(reads).toBe(2)
  })
})
