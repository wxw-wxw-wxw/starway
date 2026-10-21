import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { describe, expect, it } from 'vitest'
import { createAiApi } from '@/api/ai/aiApi'
import { parseMessage, parseRun, parseRunFacts } from '@/api/ai/parse'
import { sessionKey } from '@/auth/useSession'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import { courseHarness } from './helpers/courseFixtures'
import {
  CONVERSATION_ID as C,
  CONVERSATION_ID_B as B,
  REQUEST_ID as P,
  RUN_ID,
  RUN_ID_B,
  conversation,
  conversationPage,
  sseFrame,
  message,
  messagePage,
  run,
  runFacts,
  turn,
} from './helpers/aiFixtures'
import {
  controlledSse,
  createDeferred,
  errorResponse,
  jsonResponse,
  sseResponse,
} from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'

const MSG = 'historical-failed-assistant'
const GET_PARENT = `/api/v1/agent-runs/${P}`
const RETRY = `${GET_PARENT}/retries`

function childError(requestId: string) {
  return sseFrame('error', {
    run_id: RUN_ID_B,
    request_id: requestId,
    code: 'agent_runtime_failed',
    retryable: false,
  })
}

function failedMessage() {
  return message({
    id: MSG,
    role: 'assistant',
    sequence_number: 2,
    status: 'failed',
    content: '',
    run: runFacts({
      status: 'failed',
      answer_mode: null,
      result_kind: null,
      execution_path: null,
      check_strength: null,
      termination_reason: null,
    }),
  })
}

function parent(overrides: Record<string, unknown> = {}) {
  return turn({
    run: run({ status: 'failed', assistant_message_id: MSG, answer_mode: null, ...overrides }),
    assistant_message: message({
      id: MSG,
      role: 'assistant',
      status: 'failed',
      sequence_number: 2,
      content: '',
    }),
  })
}

function child(requestId: string, overrides: Record<string, unknown> = {}) {
  return turn({
    run: run({
      id: RUN_ID_B,
      retry_of_run_id: RUN_ID,
      request_id: requestId,
      status: 'pending',
      assistant_message_id: 'child-assistant',
      answer_mode: null,
      ...overrides,
    }),
    user_message: message({ id: 'child-user', sequence_number: 3 }),
    assistant_message: message({
      id: 'child-assistant',
      role: 'assistant',
      status: 'pending',
      sequence_number: 4,
      content: '',
    }),
  })
}

async function harness(
  options: { get?: StubHandler; retry?: StubHandler; stream?: StubHandler } = {},
) {
  const { session, stub } = await courseHarness('student', {
    [`${C}/messages`]: () => messagePage([message(), failedMessage()]),
    [`${B}/messages`]: () => messagePage([]),
    '/pin': () => errorResponse(404, 'pin_not_found', ''),
    '/api/v1/conversations': () => conversationPage([conversation(), conversation({ id: B })]),
    '/api/v1/agent-runs/': (call) => {
      if (call.url.endsWith('/retries'))
        return (
          options.retry?.(call) ??
          jsonResponse(child((call.body as { request_id: string }).request_id), 202)
        )
      if (call.url.endsWith('/stream'))
        return options.stream?.(call) ?? sseResponse([childError(call.url.split('/').at(-2)!)])
      return options.get?.(call) ?? jsonResponse(parent())
    },
  })
  const wb = createWorkbench(session, createAiApi(session))
  wb.mount()
  await wb.loadConversations(true)
  await wb.selectConversation(C)
  return { wb, session, stub }
}

describe('历史失败消息的显式重试', () => {
  it('已有重试子运行的历史父消息不再提供按钮，刷新重建 store 后仍不提供', async () => {
    for (let refresh = 0; refresh < 2; refresh++) {
      const { wb, session, stub } = await harness()
      const old = failedMessage()
      old.run = runFacts({ status: 'failed', has_retry: true })
      wb.state.messages = [parseMessage(old)!]
      const wrapper = mount(AiWorkbenchView, {
        global: {
          plugins: [ElementPlus],
          provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
        },
      })
      await flushPromises()
      expect(wrapper.findAll('button').some((item) => item.text() === '重新尝试')).toBe(false)
      expect(wb.canRetryMessage(MSG)).toBe(false)
      await wb.retryMessage(MSG)
      expect(stub.callsTo(GET_PARENT)).toHaveLength(0)
      expect(stub.callsTo(RETRY)).toHaveLength(0)
      wrapper.unmount()
    }
  })

  it('本页创建过子运行后旧父消息立即失去重试资格，重载旧列表也不倒退', async () => {
    const { wb, stub } = await harness()
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(1)
    expect(wb.canRetryMessage(MSG)).toBe(false)
    await wb.reloadHistory()
    expect(wb.canRetryMessage(MSG)).toBe(false)
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(1)
  })

  it('其他页面已创建子运行而本页历史尚旧时，权威预检阻止再次 POST', async () => {
    const { wb, stub } = await harness({ get: () => jsonResponse(parent({ has_retry: true })) })
    expect(wb.canRetryMessage(MSG)).toBe(true)
    await wb.retryMessage(MSG)
    expect(wb.canRetryMessage(MSG)).toBe(false)
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    expect(wb.state.sendNotice).toContain('已经创建过一次重试')
  })

  it('未知的重试结果仍保留同号核对入口，不把未确认当成已用完', async () => {
    const { wb, stub } = await harness({
      retry: () => errorResponse(503, 'run_outcome_unknown', ''),
      get: (call) =>
        call.url === GET_PARENT
          ? jsonResponse(parent())
          : errorResponse(404, 'agent_run_not_found', ''),
    })
    await wb.retryMessage(MSG)
    expect(wb.state.pendingIntent?.parentRequestId).toBe(P)
    expect(wb.state.run?.unresolved).toBe(true)
    expect(stub.callsTo(RETRY)).toHaveLength(1)
  })

  it('后端重试存在性严格区分 true、false、缺失与坏类型', () => {
    expect(parseRun(run({ has_retry: true }))?.hasRetry).toBe(true)
    expect(parseRunFacts(runFacts({ has_retry: false }))?.hasRetry).toBe(false)
    const legacy = runFacts()
    delete legacy.has_retry
    expect(parseRunFacts(legacy)?.hasRetry).toBeNull()
    expect(parseRun(run({ has_retry: 'true' }))).toBeNull()
    expect(parseRunFacts(runFacts({ has_retry: 1 }))).toBeNull()
  })

  it('重新打开会话不自动请求模型，按钮点击才核对并创建新子运行', async () => {
    const { wb, session, stub } = await harness()
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    await flushPromises()
    expect(wb.state.run).toBeNull()
    expect(stub.callsTo('/api/v1/agent-runs/')).toHaveLength(0)
    const button = wrapper.findAll('button').find((item) => item.text() === '重新尝试')!
    expect(button.exists()).toBe(true)
    expect(wrapper.text()).toContain('可能产生模型费用')
    await button.trigger('click')
    await flushPromises()
    expect(stub.callsTo(RETRY)).toHaveLength(1)
    const retry = stub.callsTo(RETRY)[0]!
    expect(Object.keys(retry.body as object)).toEqual(['request_id'])
    const nextId = (retry.body as { request_id: string }).request_id
    expect(nextId).not.toBe(P)
    expect(stub.callsTo(GET_PARENT).find((call) => call.method === 'GET')).toBeDefined()
    expect(stub.callsTo(`/api/v1/agent-runs/${nextId}/stream`)).toHaveLength(1)
    expect(wb.state.messages.find((m) => m.id === MSG)?.status).toBe('failed')
    expect(wb.state.run?.requestId).toBe(nextId)
    expect(wb.state.run?.phase).toBe('settled')
    expect(wb.state.run?.unresolved).toBe(false)
  })

  it('重试原题不消费当前新草稿，也不把前端模式或图片发给后端', async () => {
    const { wb, stub } = await harness()
    wb.state.draftContent = '这是另一个尚未发送的问题'
    wb.state.answerMode = 'deep'
    await wb.retryMessage(MSG)
    expect(wb.state.draftContent).toBe('这是另一个尚未发送的问题')
    expect(Object.keys(stub.callsTo(RETRY)[0]!.body as object)).toEqual(['request_id'])
  })

  it('预检等待期间重复点击、发送和补问均不产生第二个动作', async () => {
    const waiting = createDeferred<StubResponse>()
    const { wb, stub } = await harness({ get: () => waiting.promise })
    const first = wb.retryMessage(MSG)
    await flushPromises()
    await wb.retryMessage(MSG)
    wb.state.draftContent = '新的问题'
    await wb.send()
    await wb.startFollowUp(RUN_ID, '补充')
    expect(stub.calls.filter((call) => call.method === 'POST')).toHaveLength(1) // 只有此前登录
    expect(stub.callsTo(GET_PARENT)).toHaveLength(1)
    waiting.resolve(jsonResponse(parent()))
    await first
    expect(stub.callsTo(RETRY)).toHaveLength(1)
  })

  it.each([
    ['运行编号', { id: RUN_ID_B }],
    ['请求编号', { request_id: 'wrong-request' }],
    ['会话', { conversation_id: B }],
    ['运行模式', { mode: 'side' }],
    ['助手关联', { assistant_message_id: 'some-other-message' }],
  ])('权威读取的%s不匹配时零重试', async (_, changes) => {
    const { wb, stub } = await harness({ get: () => jsonResponse(parent(changes)) })
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    expect(wb.state.sendNotice).toContain('不一致')
    expect(wb.state.run).toBeNull()
  })

  it('原运行已经完成时只刷新历史，不重跑', async () => {
    const done = parent({ status: 'completed' })
    done.assistant_message = message({
      id: MSG,
      role: 'assistant',
      status: 'completed',
      content: '已经完成的权威答案',
      sequence_number: 2,
    })
    const { wb, stub } = await harness({ get: () => jsonResponse(done) })
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    expect(wb.state.messages.find((m) => m.id === MSG)?.content).toBe('已经完成的权威答案')
    expect(wb.state.sendNotice).toContain('没有发起新运行')
  })

  it('核对失败明确不发送新运行，下一次可重新点', async () => {
    let reads = 0
    const { wb, stub } = await harness({
      get: () =>
        ++reads === 1 ? errorResponse(503, 'internal_error', '') : jsonResponse(parent()),
    })
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    expect(wb.state.retryPreparingMessageId).toBeNull()
    expect(wb.state.sendNotice).toContain('未发起重试')
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(1)
  })

  it('预检后离页/换会话，迟到结果不能再创建子运行', async () => {
    const waiting = createDeferred<StubResponse>()
    const { wb, stub } = await harness({ get: () => waiting.promise })
    const old = wb.retryMessage(MSG)
    await flushPromises()
    await wb.selectConversation(B)
    waiting.resolve(jsonResponse(parent()))
    await old
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    expect(wb.state.currentConversationId).toBe(B)
    expect(wb.state.retryPreparingMessageId).toBeNull()
  })

  it('A→B→A 时旧 finally 不解锁新预检', async () => {
    const first = createDeferred<StubResponse>()
    const second = createDeferred<StubResponse>()
    let reads = 0
    const { wb, stub } = await harness({
      get: () => (++reads === 1 ? first.promise : second.promise),
    })
    const old = wb.retryMessage(MSG)
    await flushPromises()
    await wb.selectConversation(B)
    await wb.selectConversation(C)
    const current = wb.retryMessage(MSG)
    await flushPromises()
    first.resolve(jsonResponse(parent()))
    await old
    expect(wb.state.retryPreparingMessageId).toBe(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    second.resolve(jsonResponse(parent()))
    await current
    expect(stub.callsTo(RETRY)).toHaveLength(1)
  })

  it('子运行在途或状态未知时禁止重复重试', async () => {
    const stream = controlledSse()
    const { wb, stub } = await harness({ stream: () => stream.response })
    const active = wb.retryMessage(MSG)
    await flushPromises()
    await wb.retryMessage(MSG)
    await wb.retry()
    expect(stub.callsTo(RETRY)).toHaveLength(1)
    stream.push(childError(wb.state.run!.requestId))
    stream.close()
    await active
  })

  it('重试 POST 结果未知时冻结新编号，不能再次生成新编号提交', async () => {
    const { wb, stub } = await harness({
      retry: () => errorResponse(503, 'run_outcome_unknown', ''),
      get: (call) =>
        call.url === GET_PARENT
          ? jsonResponse(parent())
          : errorResponse(404, 'agent_run_not_found', ''),
    })
    await wb.retryMessage(MSG)
    const frozen = wb.state.pendingIntent!.requestId
    expect(wb.state.run?.unresolved).toBe(true)
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(1)
    expect(wb.state.pendingIntent!.requestId).toBe(frozen)
  })

  it('没有真实运行事实、用户消息或成功消息没有重试入口', async () => {
    const { wb, stub } = await harness()
    wb.state.messages = [
      parseMessage(message())!,
      parseMessage(message({ id: 'failed-without-run', role: 'assistant', status: 'failed' }))!,
    ]
    expect(wb.canRetryMessage('msg-1')).toBe(false)
    expect(wb.canRetryMessage('failed-without-run')).toBe(false)
    await wb.retryMessage('failed-without-run')
    expect(stub.callsTo(RETRY)).toHaveLength(0)
  })

  it('换认证代次后的迟到预检不能复活账号私有状态或发起重试', async () => {
    const waiting = createDeferred<StubResponse>()
    const { wb, session, stub } = await harness({ get: () => waiting.promise })
    const pending = wb.retryMessage(MSG)
    await flushPromises()
    await session.login('student_new', 'a-valid-looking-password')
    waiting.resolve(jsonResponse(parent()))
    await pending
    expect(stub.callsTo(RETRY)).toHaveLength(0)
    expect(wb.state.messages).toHaveLength(0)
    expect(wb.state.retryPreparingMessageId).toBeNull()
  })

  it('202 回执属于别的运行时不启动流，保留自己的未确认编号', async () => {
    const { wb, stub } = await harness({
      retry: () => jsonResponse(child(P), 202),
      get: (call) =>
        call.url === GET_PARENT
          ? jsonResponse(parent())
          : errorResponse(404, 'agent_run_not_found', ''),
    })
    await wb.retryMessage(MSG)
    expect(stub.callsTo('/stream')).toHaveLength(0)
    expect(wb.state.pendingIntent?.requestId).not.toBe(P)
    expect(wb.state.run?.unresolved).toBe(true)
  })

  it('取消的父运行配失败的助手消息同样支持显式重试', async () => {
    const { wb, stub } = await harness({ get: () => jsonResponse(parent({ status: 'cancelled' })) })
    const failed = failedMessage()
    failed.run = runFacts({ status: 'cancelled' })
    wb.state.messages = [parseMessage(failed)!]
    await wb.retryMessage(MSG)
    expect(stub.callsTo(RETRY)).toHaveLength(1)
  })
})
