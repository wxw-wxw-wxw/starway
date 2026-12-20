import { DOMWrapper, flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import ElementPlus from 'element-plus'
import { describe, expect, it } from 'vitest'
import AppShell from '@/layouts/AppShell.vue'
import { sessionKey } from '@/auth/useSession'
import { createAiApi } from '@/api/ai/aiApi'
import { parseMessage } from '@/api/ai/parse'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'
import { createPinStore } from '@/pin/store'
import { pinKey } from '@/pin/usePin'
import { createSideStore } from '@/side/store'
import { sideKey } from '@/side/useSide'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import { courseHarness } from './helpers/courseFixtures'
import {
  CONVERSATION_ID as C,
  CONVERSATION_ID_B as B,
  conversation,
  conversationPage,
  message,
  messagePage,
} from './helpers/aiFixtures'
import { pinResponse } from './helpers/sideFixtures'
import { createDeferred, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'

async function layout(
  options: { create?: StubHandler; pinned?: boolean; pinFailed?: boolean } = {},
) {
  const { session, stub } = await courseHarness('student', {
    [`${C}/messages`]: () =>
      messagePage([
        message({ id: 'question', content: '我想学习导数', role: 'user' }),
        message({
          id: 'answer',
          sequence_number: 2,
          content: '先理解变化率，再看导数。',
          role: 'assistant',
          version: 2,
        }),
      ]),
    [`${B}/messages`]: () => messagePage([]),
    [`${C}/pin`]: () =>
      options.pinFailed
        ? errorResponse(503, 'internal_error')
        : options.pinned
          ? jsonResponse(pinResponse({ conversation_id: C, message_id: 'answer' }))
          : errorResponse(404, 'conversation_pin_not_found'),
    [`${B}/pin`]: () => errorResponse(404, 'conversation_pin_not_found'),
    '/api/v1/conversations': (call) =>
      call.method === 'POST'
        ? (options.create?.(call) ?? jsonResponse(conversation({ id: B, title: '新话题' }), 201))
        : conversationPage([conversation({ title: '导数专题' })]),
  })
  const wb = createWorkbench(session, createAiApi(session))
  const pin = createPinStore(session)
  const side = createSideStore(session)
  wb.mount()
  await wb.loadConversations(true)
  await wb.selectConversation(C)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/app/ai', component: AiWorkbenchView },
      { path: '/app/student', component: defineComponent({ template: '<p>学习概览</p>' }) },
      { path: '/:pathMatch(.*)*', component: defineComponent({ template: '<p>其他页面</p>' }) },
    ],
  })
  await router.push('/app/ai')
  const wrapper = mount(AppShell, {
    attachTo: document.body,
    global: {
      plugins: [ElementPlus, router],
      provide: {
        [sessionKey as symbol]: session,
        [workbenchKey as symbol]: wb,
        [pinKey as symbol]: pin,
        [sideKey as symbol]: side,
      },
    },
  })
  await flushPromises()
  return { wrapper, wb, pin, side, stub, router, session }
}

function createForm() {
  return new DOMWrapper(document.body).find('form.new-conversation-form')
}

describe('AI 聊天布局', () => {
  it('列表归入导航，聊天区不再有第二个会话栏或常驻新建表单', async () => {
    const { wrapper } = await layout()
    expect(wrapper.find('.app-sidebar .conversation-nav').exists()).toBe(true)
    expect(wrapper.find('.ai-workbench .conversation-nav').exists()).toBe(false)
    expect(wrapper.find('.ai-workbench__list').exists()).toBe(false)
    expect(createForm().exists()).toBe(false)
    expect(wrapper.find('.app-sidebar button[aria-label="新建会话"]').exists()).toBe(true)
    expect(wrapper.find('.ai-pin-panel').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('当前会话还没有固定上下文')
  })

  it('新建弹窗必须先选学科与学段，重复提交只发一次；成功后关闭并进入新会话', async () => {
    const held = createDeferred<StubResponse>()
    const { wrapper, wb, stub } = await layout({ create: () => held.promise })
    await wrapper.find('.app-sidebar button[aria-label="新建会话"]').trigger('click')
    await flushPromises()
    expect(createForm().exists()).toBe(true)
    await createForm().trigger('submit')
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url === '/api/v1/conversations'),
    ).toHaveLength(0)
    wb.state.newSubject = 'physics'
    wb.state.newStage = 'high'
    wb.state.newTitle = '新话题'
    await createForm().trigger('submit')
    await createForm().trigger('submit')
    expect(wb.state.creating).toBe(true)
    expect(wb.state.newConversationOpen).toBe(true)
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url === '/api/v1/conversations'),
    ).toHaveLength(1)
    held.resolve(jsonResponse(conversation({ id: B, title: '新话题', subject: 'physics' }), 201))
    await flushPromises()
    expect(wb.state.newConversationOpen).toBe(false)
    expect(wb.state.currentConversationId).toBe(B)
    expect(wb.state.creating).toBe(false)
  })

  it('新建失败留在弹窗并保留填写内容，不自动重试', async () => {
    const { wb, wrapper, stub } = await layout({
      create: () => errorResponse(503, 'internal_error'),
    })
    await wrapper.find('.app-sidebar button[aria-label="新建会话"]').trigger('click')
    wb.state.newSubject = 'math'
    wb.state.newStage = 'high'
    wb.state.newTitle = '保留这份输入'
    await flushPromises()
    await createForm().trigger('submit')
    await flushPromises()
    expect(wb.state.newConversationOpen).toBe(true)
    expect(wb.state.newTitle).toBe('保留这份输入')
    expect(createForm().text()).toContain('创建会话结果未确认')
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url === '/api/v1/conversations'),
    ).toHaveLength(1)
  })

  it('旧账号的迟到新建结果不能关闭新账号弹窗或清输入', async () => {
    const held = createDeferred<StubResponse>()
    const { wb, wrapper, session } = await layout({ create: () => held.promise })
    await wrapper.find('.app-sidebar button[aria-label="新建会话"]').trigger('click')
    wb.state.newSubject = 'math'
    wb.state.newStage = 'high'
    await flushPromises()
    await createForm().trigger('submit')
    await session.login('new_student', 'a-valid-looking-password')
    wb.state.newConversationOpen = true
    wb.state.newTitle = '新账号的输入'
    held.resolve(jsonResponse(conversation({ id: B }), 201))
    await flushPromises()
    expect(wb.state.newConversationOpen).toBe(true)
    expect(wb.state.newTitle).toBe('新账号的输入')
    expect(wb.state.currentConversationId).toBeNull()
  })

  it('导航收起再展开只改布局，不重新挂载页面、不清草稿或增加请求', async () => {
    const { wrapper, wb, stub } = await layout()
    wb.state.draftContent = '我还没写完'
    const count = stub.calls.length
    const view = wrapper.findComponent(AiWorkbenchView).element
    await wrapper.find('button[aria-label="收起导航"]').trigger('click')
    expect(wrapper.classes()).toContain('app-shell--collapsed')
    expect(wb.state.draftContent).toBe('我还没写完')
    expect(wrapper.findComponent(AiWorkbenchView).element).toBe(view)
    await wrapper.find('button[aria-label="展开导航"]').trigger('click')
    expect(wrapper.classes()).not.toContain('app-shell--collapsed')
    expect(stub.calls).toHaveLength(count)
  })

  it('固定面板有内容才占位，收起不解除固定；解除后整列消失', async () => {
    const { wrapper, pin, stub, wb } = await layout({ pinned: true })
    expect(wrapper.find('.ai-pin-panel').exists()).toBe(true)
    const count = stub.calls.length
    const messages = wb.state.messages
    await wrapper.find('button[aria-label="收起固定上下文"]').trigger('click')
    expect(wrapper.find('.ai-workbench').classes()).toContain('ai-workbench--pin-collapsed')
    expect(pin.state.pin?.messageId).toBe('answer')
    expect(wb.state.messages).toBe(messages)
    expect(stub.calls).toHaveLength(count)
    await wrapper.find('button[aria-label="展开固定上下文"]').trigger('click')
    expect(wrapper.find('.pin-bar').text()).toContain('先理解变化率')
    pin.state.pin = null
    await flushPromises()
    expect(wrapper.find('.ai-pin-panel').exists()).toBe(false)
    expect(wrapper.find('.ai-workbench').classes()).not.toContain('ai-workbench--has-pin')
  })

  it('固定状态读取失败给出紧凑重读入口，不冒充没有固定', async () => {
    const { wrapper } = await layout({ pinFailed: true })
    expect(wrapper.find('.ai-pin-panel').exists()).toBe(false)
    expect(wrapper.find('.ai-pin-notice').exists()).toBe(true)
    expect(wrapper.find('.ai-pin-notice').text()).toContain('重读固定上下文')
    expect(wrapper.text()).not.toContain('当前会话还没有固定上下文')
  })

  it('用户与助手有独立左右布局类，状态中文化且运行事实默认折叠', async () => {
    const { wrapper, wb } = await layout()
    expect(wrapper.find('.ai-bubble-slot--user .ai-message--user').text()).toContain('我想学习导数')
    expect(wrapper.find('.ai-bubble-slot--assistant .ai-message--assistant').text()).toContain(
      '先理解变化率',
    )
    wb.state.messages.push(
      parseMessage(
        message({
          id: 'failed',
          role: 'assistant',
          status: 'failed',
          content: '',
          sequence_number: 3,
        }),
      )!,
    )
    await flushPromises()
    expect(wrapper.find('[data-message-id="failed"] .ai-message__status').text()).toBe('生成失败')
    expect(wrapper.find('[data-message-id="failed"]').text()).toContain('这次没有生成回答')
  })

  it('阅读旧消息时新内容不强制滚到底，允许显式跳到最新', async () => {
    const { wrapper, wb } = await layout()
    const messages = wrapper.find('.ai-workbench__thread')
    const element = messages.element as HTMLElement
    Object.defineProperties(element, {
      scrollHeight: { configurable: true, value: 1000 },
      clientHeight: { configurable: true, value: 200 },
    })
    element.scrollTop = 100
    await messages.trigger('scroll')
    wb.state.messages.push(
      parseMessage(message({ id: 'later', role: 'assistant', sequence_number: 3 }))!,
    )
    await flushPromises()
    expect(element.scrollTop).toBe(100)
    expect(wrapper.find('.ai-jump-latest').exists()).toBe(true)
    await wrapper.find('.ai-jump-latest').trigger('click')
    expect(element.scrollTop).toBe(1000)
  })

  it('去其他页面会话子列表收起，其他导航仍可用', async () => {
    const { router, wrapper } = await layout()
    await router.push('/app/student')
    await flushPromises()
    expect(wrapper.find('.conversation-nav').exists()).toBe(false)
    expect(wrapper.find('.app-sidebar').text()).toContain('Polaris')
    expect(wrapper.classes()).not.toContain('app-shell--ai')
  })

  it('顶部 Polaris 标志直接进入对话工作台，不弹出新建表单', async () => {
    const { router, wrapper } = await layout()
    await router.push('/app/student')
    await flushPromises()
    await wrapper.get('.app-header a[aria-label="进入 Polaris"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/app/ai')
    expect(wrapper.find('.ai-workbench').exists()).toBe(true)
    expect(createForm().exists()).toBe(false)
  })
})
