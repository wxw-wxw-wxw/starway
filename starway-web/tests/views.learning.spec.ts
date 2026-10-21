import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'

import { sessionKey } from '@/auth/useSession'
import { LEARNING_PATHS } from '@/api/learning/learningApi'
import { createEventsStore } from '@/learning/eventsStore'
import { createProfileStore } from '@/learning/profileStore'
import { eventsKey, profileKey } from '@/learning/useLearning'
import LearningProfileView from '@/views/LearningProfileView.vue'
import LearningRecordsView from '@/views/LearningRecordsView.vue'
import { courseHarness } from './helpers/courseFixtures'
import { errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubHandler } from './helpers/fetchStub'
import {
  defaultLearningProfile,
  EVENT_ID,
  learningEvent,
  learningEventPage,
  learningProfile,
  PROFILE_PATH,
} from './helpers/learningFixtures'

/** 按字段标签找输入框（el-input 真实的 input 在 label.field 里）。 */
function inputByLabel(wrapper: ReturnType<typeof mount>, label: string) {
  const field = wrapper.findAll('label.field').find((item) => item.text().includes(label))
  return field?.find('input, textarea')
}

async function mountProfile(
  routes: Record<string, StubHandler>,
  role: 'student' | 'teacher' = 'student',
) {
  const { session, stub } = await courseHarness(role, routes)
  const store = createProfileStore(session)
  await store.load()
  const wrapper = mount(LearningProfileView, {
    global: {
      plugins: [ElementPlus],
      provide: { [sessionKey as symbol]: session, [profileKey as symbol]: store },
    },
  })
  await flushPromises()
  return { wrapper, store, stub, session }
}

async function mountRecords(
  routes: Record<string, StubHandler>,
  role: 'student' | 'teacher' = 'student',
) {
  const { session, stub } = await courseHarness(role, routes)
  const store = createEventsStore(session)
  await store.load()
  const wrapper = mount(LearningRecordsView, {
    global: {
      plugins: [ElementPlus],
      provide: { [sessionKey as symbol]: session, [eventsKey as symbol]: store },
    },
  })
  await flushPromises()
  return { wrapper, store, stub, session }
}

describe('学习偏好页：真实组件与真实 store', () => {
  it('默认画像明说「尚未保存」；改一个字段保存只发该字段', async () => {
    const { wrapper, stub } = await mountProfile({
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? jsonResponse(learningProfile({ education_stage: '高中', version: 3 }))
          : jsonResponse(defaultLearningProfile()),
    })
    expect(wrapper.text()).toContain('尚未保存')

    const input = inputByLabel(wrapper, '学段')
    await input?.setValue('高中')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const patch = stub.calls.find((call) => call.method === 'PATCH')
    expect(patch?.body).toEqual({ expected_version: 0, education_stage: '高中' })
    expect(wrapper.text()).toContain('已保存学习偏好')
  })

  it('409 在页面上可见，且有「读取最新版本…」入口（二次确认后才覆盖草稿）', async () => {
    const { wrapper, store } = await mountProfile({
      [PROFILE_PATH]: (call) =>
        call.method === 'PATCH'
          ? errorResponse(409, 'learning_profile_version_conflict')
          : jsonResponse(learningProfile()),
    })
    store.setText('learningGoal', '我的草稿')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.text()).toContain('已被其他操作改动')
    expect(wrapper.text()).toContain('读取最新版本')

    const button = wrapper.findAll('button').find((item) => item.text().includes('读取最新版本'))
    await button?.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('覆盖当前草稿')
  })

  it('读取失败时不给保存入口，只给重试', async () => {
    const { wrapper } = await mountProfile({
      [PROFILE_PATH]: () => errorResponse(503, 'internal_error'),
    })
    expect(wrapper.text()).toContain('学习偏好读取失败')
    const save = wrapper.findAll('button').find((item) => item.text().trim() === '保存')
    expect(save).toBeUndefined()
  })
})

describe('学习记录页：真实组件与真实 store', () => {
  it('点「标记这条已掌握」发正确的 POST 与版本', async () => {
    const { wrapper, stub } = await mountRecords({
      [LEARNING_PATHS.events]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () =>
        jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 })),
    })
    const button = wrapper.findAll('button').find((item) => item.text().includes('标记这条已掌握'))
    expect(button?.exists()).toBe(true)
    await button?.trigger('click')
    await flushPromises()
    const post = stub.calls.find(
      (call) => call.method === 'POST' && call.url.includes('/learning-events/'),
    )
    expect(post?.url).toBe(`/api/v1/me/learning-events/${EVENT_ID}/resolve`)
    expect(post?.body).toEqual({ expected_version: 3 })
    expect(wrapper.text()).toContain('已把这条记录标记为已掌握')
  })

  it('未知结果时，行内恢复入口可见且可用（即使这一页只有一条）', async () => {
    const { wrapper, store } = await mountRecords({
      [LEARNING_PATHS.events]: () => jsonResponse(learningEventPage([learningEvent()])),
      [LEARNING_PATHS.eventAction(EVENT_ID, 'resolve')]: () => errorResponse(503, 'internal_error'),
    })
    await store.runAction(EVENT_ID, 'resolve')
    await flushPromises()
    expect(wrapper.text()).toContain('这次操作的结果还没确认')
    const reconcile = wrapper
      .findAll('button')
      .find((item) => item.text().includes('重新读取当前页核对'))
    expect(reconcile?.exists()).toBe(true)
    expect(reconcile?.attributes('disabled')).toBeUndefined()
  })

  it('空列表时，页面级错误/提示仍然可见（不被空态吞掉）', async () => {
    const { wrapper, store } = await mountRecords({
      [LEARNING_PATHS.events]: () => jsonResponse(learningEventPage([], { total: 0 })),
    })
    store.state.error = ''
    store.state.notice = '已删除这条学习记录（会话与提交不受影响）。'
    await flushPromises()
    expect(wrapper.text()).toContain('当前条件下还没有学习记录')
    expect(wrapper.text()).toContain('已删除这条学习记录')
  })

  it('教师页面上没有复习判断写入口', async () => {
    const { wrapper } = await mountRecords(
      {
        [LEARNING_PATHS.events]: () => jsonResponse(learningEventPage([learningEvent()])),
      },
      'teacher',
    )
    const labels = wrapper.findAll('button').map((item) => item.text().trim())
    // 注意：「标记这条已掌握」（事件生命周期）对教师是允许的；
    // 这里断的是**复习判断**的两个写入口（仅学生）。
    expect(labels).not.toContain('已掌握')
    expect(labels).not.toContain('需要复习')
  })

  it('无规范知识点时解释暂不能安排复习', async () => {
    const raw = learningEvent()
    delete raw['knowledge_point_id']
    const { wrapper } = await mountRecords({
      [LEARNING_PATHS.events]: () => jsonResponse(learningEventPage([raw])),
    })
    expect(wrapper.text()).toContain('还没有规范的知识点，暂时不能安排复习')
  })
})
