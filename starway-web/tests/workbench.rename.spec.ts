import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { describe, expect, it } from 'vitest'
import { createAiApi } from '@/api/ai/aiApi'
import { sessionKey } from '@/auth/useSession'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import ConversationNav from '@/components/ai/ConversationNav.vue'
import { courseHarness } from './helpers/courseFixtures'
import {
  CONVERSATION_ID as C,
  CONVERSATION_ID_B as B,
  conversation,
  conversationPage,
  messagePage,
} from './helpers/aiFixtures'
import { createDeferred, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'

async function harness(
  options: { patch?: StubHandler; get?: StubHandler; list?: StubHandler } = {},
) {
  let stored = conversation({ title: null, version: 7 })
  const { session, stub } = await courseHarness('student', {
    '/messages': () => messagePage([]),
    '/pin': () => errorResponse(404, 'pin_not_found', ''),
    [`/api/v1/conversations/${C}`]: (call) => {
      if (call.method === 'PATCH') {
        if (options.patch) return options.patch(call)
        const input = call.body as { title: string; expected_version: number }
        stored = conversation({ title: input.title, version: input.expected_version + 1 })
        return jsonResponse(stored)
      }
      return options.get?.(call) ?? jsonResponse(stored)
    },
    [`/api/v1/conversations/${B}`]: () => jsonResponse(conversation({ id: B, title: '会话B' })),
    '/api/v1/conversations': (call) =>
      options.list?.(call) ?? conversationPage([stored, conversation({ id: B, title: '会话B' })]),
  })
  const wb = createWorkbench(session, createAiApi(session))
  wb.mount()
  await wb.loadConversations(true)
  await wb.selectConversation(C)
  return { session, stub, wb }
}

describe('会话重命名', () => {
  it('未命名会话按最新版本保存，重读仍有名称且不触碰草稿或模型', async () => {
    const { wb, stub } = await harness()
    wb.state.draftContent = '未发送的草稿'
    const latest = await wb.loadConversationForRename(C)
    expect(latest?.version).toBe(7)
    expect(await wb.renameConversation(C, '  导数专题  ', 7)).toBe(true)
    expect(stub.calls.find((c) => c.method === 'PATCH')?.body).toEqual({
      title: '导数专题',
      expected_version: 7,
    })
    await wb.loadConversations(true)
    expect(wb.state.conversations.find((c) => c.id === C)?.title).toBe('导数专题')
    expect(wb.state.draftContent).toBe('未发送的草稿')
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url.includes('/agent-runs')),
    ).toHaveLength(0)
  })

  it('真实组件入口能给未命名会话改名，侧栏与标题同时更新', async () => {
    const { wb, session, stub } = await harness()
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    // 会话列表已移到全局侧栏，仍对同一份状态做真实组件断言。
    const sidebar = mount(ConversationNav, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '重命名')!
      .trigger('click')
    await flushPromises()
    await wrapper.find('input[aria-label="会话名称"]').setValue('我的数学会话')
    await wrapper.find('form.ai-workbench__rename').trigger('submit')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(1)
    expect(wrapper.find('h2.ai-workbench__title').text()).toBe('我的数学会话')
    expect(sidebar.find('.ai-workbench__item-title').text()).toBe('我的数学会话')
    expect(wrapper.text()).toContain('会话名称已保存')
  })

  it('版本冲突保留输入，只在用户显式读取后更新基础版本', async () => {
    let version = 7
    const { wb, session, stub } = await harness({
      get: () => jsonResponse(conversation({ version, title: '服务器名称' })),
      patch: () => {
        version = 9
        return errorResponse(409, 'conversation_update_conflict', '')
      },
    })
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '重命名')!
      .trigger('click')
    await flushPromises()
    const input = wrapper.find('input[aria-label="会话名称"]')
    await input.setValue('保留这个草稿')
    await wrapper.find('form.ai-workbench__rename').trigger('submit')
    await flushPromises()
    expect((input.element as HTMLInputElement).value).toBe('保留这个草稿')
    expect(wrapper.text()).toContain('请读取最新版本')
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(1)
    expect(
      wrapper
        .findAll('button')
        .find((b) => b.text() === '保存名称')!
        .attributes('disabled'),
    ).toBeDefined()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '读取最新版本')!
      .trigger('click')
    await flushPromises()
    expect((input.element as HTMLInputElement).value).toBe('保留这个草稿')
    await wrapper.find('form.ai-workbench__rename').trigger('submit')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PATCH')[1]?.body).toEqual({
      title: '保留这个草稿',
      expected_version: 9,
    })
  })

  it('编辑前读取失败时不能发送改名请求', async () => {
    const { wb, session, stub } = await harness({
      get: () => errorResponse(503, 'internal_error', ''),
    })
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((b) => b.text() === '重命名')!
      .trigger('click')
    await flushPromises()
    await wrapper.find('input[aria-label="会话名称"]').setValue('新名称')
    await wrapper.find('form.ai-workbench__rename').trigger('submit')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(0)
    expect(wrapper.text()).toContain('读取会话名称失败')
  })

  it('空标题和超长中文标题零写请求', async () => {
    const { wb, stub } = await harness()
    expect(await wb.renameConversation(C, '   ', 7)).toBe(false)
    expect(await wb.renameConversation(C, '数'.repeat(201), 7)).toBe(false)
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(0)
  })

  it('在途重复点击只发一次，切换会话后只更新原会话', async () => {
    const held = createDeferred<StubResponse>()
    const { wb, stub } = await harness({ patch: () => held.promise })
    const saving = wb.renameConversation(C, '会话A', 7)
    await flushPromises()
    expect(await wb.renameConversation(C, '另一个名称', 7)).toBe(false)
    await wb.selectConversation(B)
    held.resolve(jsonResponse(conversation({ title: '会话A', version: 8 })))
    expect(await saving).toBe(true)
    expect(wb.state.currentConversationId).toBe(B)
    expect(wb.state.conversations.find((c) => c.id === C)?.title).toBe('会话A')
    expect(wb.state.conversations.find((c) => c.id === B)?.title).toBe('会话B')
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(1)
  })

  it.each([{ id: B }, { title: '错误名称' }, { version: 7 }, { version: 6 }])(
    '坏回执不报成功：%j',
    async (bad) => {
      const { wb } = await harness({
        patch: () => jsonResponse(conversation({ title: '新名称', version: 8, ...bad })),
      })
      expect(await wb.renameConversation(C, '新名称', 7)).toBe(false)
      expect(wb.state.conversations.find((c) => c.id === C)?.title).toBeNull()
      expect(wb.state.renameNotice).toContain('未确认')
    },
  )

  it('5xx 不自动重试，名称和草稿保持原状', async () => {
    const { wb, stub } = await harness({ patch: () => errorResponse(503, 'internal_error', '') })
    wb.state.draftContent = '仍未发送'
    expect(await wb.renameConversation(C, '新名称', 7)).toBe(false)
    expect(wb.state.renameNotice).toContain('未确认')
    expect(wb.state.draftContent).toBe('仍未发送')
    expect(stub.calls.filter((c) => c.method === 'PATCH')).toHaveLength(1)
  })

  it('迟到的旧列表不能把已保存的新名称覆盖回未命名', async () => {
    const old = createDeferred<StubResponse>()
    let reads = 0
    const { wb } = await harness({
      list: () =>
        ++reads === 1 ? conversationPage([conversation({ title: null, version: 7 })]) : old.promise,
    })
    const reading = wb.loadConversations(true)
    await flushPromises()
    expect(await wb.renameConversation(C, '新名称', 7)).toBe(true)
    old.resolve(conversationPage([conversation({ title: null, version: 7 })]))
    await reading
    expect(wb.state.conversations[0]?.title).toBe('新名称')
    expect(wb.state.conversations[0]?.version).toBe(8)
  })

  it('旧账号在途回执不能污染新认证状态', async () => {
    const held = createDeferred<StubResponse>()
    const { wb, session } = await harness({ patch: () => held.promise })
    const saving = wb.renameConversation(C, '旧账号名称', 7)
    await flushPromises()
    await session.login('new_student', 'a-valid-looking-password')
    held.resolve(jsonResponse(conversation({ title: '旧账号名称', version: 8 })))
    expect(await saving).toBe(false)
    expect(wb.state.conversations).toEqual([])
    expect(wb.state.renameNotice).toBe('')
    expect(wb.state.renamingId).toBeNull()
  })

  it('旧账号的 finally 不解除新账号正在保存的写锁', async () => {
    const first = createDeferred<StubResponse>()
    const second = createDeferred<StubResponse>()
    let writes = 0
    const { wb, session } = await harness({
      patch: () => (++writes === 1 ? first.promise : second.promise),
    })
    const old = wb.renameConversation(C, '旧名称', 7)
    await flushPromises()
    await session.login('new_student', 'a-valid-looking-password')
    wb.mount()
    await wb.loadConversations(true)
    await wb.selectConversation(C)
    const current = wb.renameConversation(C, '新名称', 7)
    await flushPromises()
    first.resolve(jsonResponse(conversation({ title: '旧名称', version: 8 })))
    expect(await old).toBe(false)
    expect(wb.state.renamingId).toBe(C)
    expect(await wb.renameConversation(C, '重复写', 7)).toBe(false)
    second.resolve(jsonResponse(conversation({ title: '新名称', version: 8 })))
    expect(await current).toBe(true)
    expect(wb.state.renamingId).toBeNull()
    expect(writes).toBe(2)
  })
})
