import { describe, expect, it } from 'vitest'

// 从交付审查第二次复核（.claude/frontend-batch-b-review-20261016/review_increment_02.md）
// 的探针 second-pass.review.spec.ts 迁入，并补上同族的集成断言。
// 只使用合成 fetch：不发真实请求、不建账号、不碰数据库。
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createSessionStore } from '@/auth/sessionStore'
import { sessionKey } from '@/auth/useSession'
import { createAiApi } from '@/api/ai/aiApi'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import RunPanel from '@/components/ai/RunPanel.vue'
import {
  CONVERSATION_ID,
  RUN_ID,
  runFacts,
  conversation,
  conversationPage,
  message,
  messagePage,
  run,
  turnResponse,
  answerMainResult,
  completedFrame,
  deltaFrame,
  errorFrame,
  uploadResponse,
} from './helpers/aiFixtures'
import {
  createFetchStub,
  createDeferred,
  errorResponse,
  emptyResponse,
  sseResponse,
  controlledSse,
} from './helpers/fetchStub'
import type { RecordedCall, StubResponse } from './helpers/fetchStub'
import { PATHS, setCsrfCookie, tokenResponse, profileResponse } from './helpers/fixtures'

const LIST = '/api/v1/conversations'
const MSG = `${LIST}/${CONVERSATION_ID}/messages`
const RUNS = '/api/v1/agent-runs/'
const IMAGES = '/api/v1/ai-images'
const CLARIFICATIONS = '/api/v1/image-clarifications/'

async function ready(
  hook: (call: RecordedCall) => StubResponse | Promise<StubResponse> | undefined,
) {
  setCsrfCookie()
  const stub = createFetchStub((call) => {
    const custom = hook(call)
    if (custom !== undefined) {
      return custom
    }
    if (call.url === PATHS.login) {
      return tokenResponse('synthetic-access')
    }
    if (call.url === PATHS.me) {
      return profileResponse()
    }
    if (call.url === PATHS.logout) {
      return emptyResponse(204)
    }
    if (call.method === 'GET' && call.url.startsWith(MSG)) {
      return messagePage([])
    }
    if (call.method === 'GET' && call.url.startsWith(LIST)) {
      return conversationPage([conversation()])
    }
    if (call.url.startsWith(RUNS)) {
      return errorResponse(404, 'agent_run_not_found')
    }
    throw new Error('unplanned synthetic request')
  })
  const session = createSessionStore()
  await session.login('synthetic-student', 'synthetic-password')
  const wb = createWorkbench(session, createAiApi(session))
  wb.mount()
  await wb.loadConversations(true)
  await wb.selectConversation(CONVERSATION_ID)
  return { session, wb, stub }
}

function readCount(stub: ReturnType<typeof createFetchStub>): number {
  return stub.calls.filter((call) => call.method === 'GET' && call.url.startsWith(RUNS)).length
}

/** 提问写请求：只数发到消息入口的 POST（登录、事件流都不算「重新提问」）。 */
function askWrites(stub: ReturnType<typeof createFetchStub>): number {
  return stub.calls.filter((call) => call.method === 'POST' && call.url === MSG).length
}

describe('第二重复核：收口整合与共用图片守卫', () => {
  it('对照：合法的 dual_path 完整闭合流，答案仍然正常发布', async () => {
    const { wb } = await ready((call) => {
      if (call.url === MSG && call.method === 'POST') {
        return turnResponse(
          {
            run: run({
              request_id: (call.body as Record<string, string>)['request_id'] as string,
              status: 'pending',
            }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        return sseResponse([
          completedFrame(
            answerMainResult({ body: 'SYNTHETIC-VALID-CONTROL' }),
            call.url.split('/').at(-2) as string,
          ),
        ])
      }
      return undefined
    })
    wb.state.draftContent = 'synthetic question'
    await wb.send()
    expect(wb.publishedAnswer.value?.body).toBe('SYNTHETIC-VALID-CONTROL')
  })

  it('B18: 合法 legacy 收口必须用权威事实把 pending 助手消息回填成最终正文', async () => {
    const { wb, stub } = await ready((call) => {
      if (call.url === MSG && call.method === 'POST') {
        return turnResponse(
          {
            run: run({
              request_id: (call.body as Record<string, string>)['request_id'] as string,
              status: 'pending',
              answer_mode: null,
            }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        const id = call.url.split('/').at(-2) as string
        return sseResponse([deltaFrame('SYNTHETIC-LEGACY-FINAL', id) + completedFrame(null, id)])
      }
      if (call.method === 'GET' && call.url.startsWith(RUNS)) {
        return turnResponse({
          run: run({ request_id: call.url.split('/').at(-1) as string, answer_mode: null }),
          assistant_message: message({
            id: 'msg-2',
            role: 'assistant',
            content: 'SYNTHETIC-LEGACY-FINAL',
            status: 'completed',
          }),
        })
      }
      return undefined
    })
    wb.state.draftContent = 'synthetic default question'
    await wb.send()
    const assistant = wb.state.messages.find((item) => item.id === 'msg-2')
    expect({
      authoritativeReads: readCount(stub),
      status: assistant?.status,
      content: assistant?.content,
    }).toEqual({ authoritativeReads: 1, status: 'completed', content: 'SYNTHETIC-LEGACY-FINAL' })
    // 回填的是**权威正文**，delta 草稿只是草稿，且不产生附加写请求。
    expect(wb.state.run?.draft).toBe('SYNTHETIC-LEGACY-FINAL')
    expect(askWrites(stub)).toBe(1)
    expect(
      stub.calls.filter((call) => call.method === 'POST' && call.url.endsWith('/stream')),
    ).toHaveLength(1)
    expect(wb.state.run?.phase).toBe('settled')
  })

  it('B18: 权威读取失败时停在可核对的受控状态，不假定完成、不新建写请求', async () => {
    const { wb, stub } = await ready((call) => {
      if (call.url === MSG && call.method === 'POST') {
        return turnResponse(
          {
            run: run({
              request_id: (call.body as Record<string, string>)['request_id'] as string,
              status: 'pending',
              answer_mode: null,
            }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        const id = call.url.split('/').at(-2) as string
        return sseResponse([deltaFrame('SYNTHETIC-DRAFT-ONLY', id) + completedFrame(null, id)])
      }
      if (call.method === 'GET' && call.url.startsWith(RUNS)) {
        return errorResponse(503, 'agent_run_unavailable')
      }
      return undefined
    })
    wb.state.draftContent = 'synthetic default question'
    await wb.send()
    const assistant = wb.state.messages.find((item) => item.id === 'msg-2')
    expect({
      authoritativeReads: readCount(stub),
      asks: askWrites(stub),
      status: assistant?.status,
      content: assistant?.content,
      phase: wb.state.run?.phase,
      unresolved: wb.state.run?.unresolved,
    }).toEqual({
      authoritativeReads: 1,
      // 只有最初那一次提问：核对失败不触发重发或重新提问。
      asks: 1,
      status: 'pending',
      content: '',
      phase: 'unknown',
      unresolved: true,
    })
    // 正文必须来自权威事实：delta 草稿留在草稿区，不冒充最终答案，也不进正式结果区。
    expect(wb.state.run?.draft).toBe('SYNTHETIC-DRAFT-ONLY')
    expect(wb.publishedAnswer.value).toBeNull()
    expect(wb.state.run?.message).not.toBeNull()
  })

  it('B19: 尾部校验还在进行时，主结果不得作为正式答案出现', async () => {
    const controlled = controlledSse()
    const opened = createDeferred<void>()
    let request = ''
    const { wb } = await ready((call) => {
      if (call.url === MSG && call.method === 'POST') {
        request = (call.body as Record<string, string>)['request_id'] as string
        return turnResponse(
          {
            run: run({ request_id: request, status: 'pending' }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        opened.resolve()
        return controlled.response
      }
      if (call.method === 'GET' && call.url.startsWith(RUNS)) {
        return turnResponse({
          run: run({ request_id: request, status: 'running' }),
          assistant_message: message({
            id: 'msg-2',
            role: 'assistant',
            content: '',
            status: 'pending',
          }),
        })
      }
      return undefined
    })
    wb.state.draftContent = 'synthetic question'
    const sending = wb.send()
    await opened.promise
    controlled.push(
      completedFrame(answerMainResult({ body: 'SYNTHETIC-NOT-YET-VALIDATED' }), request),
    )
    await flushPromises()
    const prematurelyPublished = wb.publishedAnswer.value
    const beforePhase = wb.state.run?.phase
    controlled.push(errorFrame('runtime_protocol_error', true, request))
    controlled.close()
    await sending
    expect({ published: prematurelyPublished !== null, phase: beforePhase }).toEqual({
      published: false,
      phase: 'streaming',
    })
    // 非法尾部之后也**始终**没有正式发布。
    expect(wb.publishedAnswer.value).toBeNull()
    expect(wb.hasIllegalResult.value).toBe(false)
  })

  it('B19: 尾部校验进行时，澄清的可提交入口与答案受同一道门槛', async () => {
    const controlled = controlledSse()
    const opened = createDeferred<void>()
    let request = ''
    const { wb, stub } = await ready((call) => {
      if (call.url === MSG && call.method === 'POST') {
        request = (call.body as Record<string, string>)['request_id'] as string
        return turnResponse(
          {
            run: run({ request_id: request, status: 'pending' }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        opened.resolve()
        return controlled.response
      }
      if (call.url.startsWith(CLARIFICATIONS)) {
        return errorResponse(503, 'run_outcome_unknown')
      }
      return undefined
    })
    wb.state.draftContent = 'synthetic image question'
    const sending = wb.send()
    await opened.promise
    controlled.push(
      completedFrame(null, request, {
        vision_status: 'needs_clarification',
        next_action: 'answer_image_clarification',
        prompt: 'synthetic clarification',
        clarification_id: 'real-clarification-id',
      }),
    )
    await flushPromises()
    wb.state.clarificationInput = 'synthetic reply'
    await wb.submitClarification()
    const duringWindow = {
      id: wb.state.clarificationId,
      posts: stub.calls.filter((call) => call.url.startsWith(CLARIFICATIONS)).length,
      vision: wb.visionOutcome.value,
    }
    controlled.close()
    await sending
    expect(duringWindow).toEqual({ id: '', posts: 0, vision: null })
    // 确认之后入口才出现，提交才真的发出去。
    expect(wb.state.clarificationId).toBe('real-clarification-id')
    await wb.submitClarification()
    expect(stub.calls.filter((call) => call.url.startsWith(CLARIFICATIONS))).toHaveLength(1)
  })

  it('B19: 取消接收后，未验完的候选不会因为权威「已完成」而冒充正式答案', async () => {
    const controlled = controlledSse()
    const opened = createDeferred<void>()
    let request = ''
    const { wb } = await ready((call) => {
      if (call.url === MSG && call.method === 'POST') {
        request = (call.body as Record<string, string>)['request_id'] as string
        return turnResponse(
          {
            run: run({ request_id: request, status: 'pending' }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        opened.resolve()
        return controlled.response
      }
      if (call.method === 'GET' && call.url.startsWith(RUNS)) {
        return turnResponse({
          run: run({ request_id: request, status: 'completed' }),
          assistant_message: message({
            id: 'msg-2',
            role: 'assistant',
            content: 'AUTHORITATIVE-BODY',
            status: 'completed',
          }),
        })
      }
      return undefined
    })
    wb.state.draftContent = 'synthetic question'
    const sending = wb.send()
    await opened.promise
    controlled.push(completedFrame(answerMainResult({ body: 'CANDIDATE-BODY' }), request))
    await flushPromises()
    await wb.stopReceiving()
    controlled.close()
    await sending
    // 权威正文照常落到气泡上，但**流里那份没验完的候选**不作为正式答案发布。
    expect(wb.state.messages.find((item) => item.id === 'msg-2')?.content).toBe(
      'AUTHORITATIVE-BODY',
    )
    expect(wb.publishedAnswer.value).toBeNull()
    expect(wb.state.run?.phase).toBe('settled')
    expect(wb.state.run?.unresolved).toBe(false)
  })

  it('B20: 补问继续必须共用失败图片守卫，不能悄悄继承原图组', async () => {
    const { session, wb, stub } = await ready((call) => {
      if (call.url === IMAGES) {
        return errorResponse(503, 'object_storage_unavailable')
      }
      if (call.url === MSG && call.method === 'POST') {
        return errorResponse(409, 'conversation_has_active_run')
      }
      return undefined
    })
    const scope = session.createScope()
    await wb.attachments.addFiles(
      [new File(['synthetic-image'], 'replacement.png', { type: 'image/png' })],
      scope,
    )
    expect(wb.attachments.drafts[0]?.status).toBe('failed')
    await wb.startFollowUp(RUN_ID, 'synthetic reply', wb.attachments.readyImageIds())
    expect(stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)).toHaveLength(0)
    expect(wb.state.sendNotice).toContain('上传失败')
    scope.dispose()
  })

  it('B20: 上传中的图片同样零写请求', async () => {
    const pending = createDeferred<StubResponse>()
    const { session, wb, stub } = await ready((call) => {
      if (call.url === IMAGES) {
        return pending.promise
      }
      return undefined
    })
    const scope = session.createScope()
    void wb.attachments.addFiles(
      [new File(['synthetic-image'], 'slow.png', { type: 'image/png' })],
      scope,
    )
    await flushPromises()
    expect(wb.attachments.busy).toBe(true)
    await wb.startFollowUp(RUN_ID, 'synthetic reply')
    expect(stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)).toHaveLength(0)
    expect(wb.state.sendNotice).toContain('还在上传')
    pending.resolve(errorResponse(503, 'object_storage_unavailable'))
    await flushPromises()
    scope.dispose()
  })

  it('B20: 明确移除失败图之后，补问才允许合法继承来源图组', async () => {
    const { session, wb, stub } = await ready((call) => {
      if (call.url === IMAGES) {
        return errorResponse(503, 'object_storage_unavailable')
      }
      if (call.url === MSG && call.method === 'POST') {
        return turnResponse(
          {
            run: run({
              request_id: (call.body as Record<string, string>)['request_id'] as string,
              status: 'pending',
            }),
            assistant_message: message({
              id: 'msg-9',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        return sseResponse([
          completedFrame(
            answerMainResult({ body: 'FOLLOW-UP-ANSWER' }),
            call.url.split('/').at(-2) as string,
          ),
        ])
      }
      return undefined
    })
    const scope = session.createScope()
    await wb.attachments.addFiles(
      [new File(['synthetic-image'], 'replacement.png', { type: 'image/png' })],
      scope,
    )
    const failed = wb.attachments.drafts[0]
    await wb.startFollowUp(RUN_ID, 'synthetic reply', wb.attachments.readyImageIds())
    expect(stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)).toHaveLength(0)

    wb.attachments.removeDraft(failed?.localId ?? '')
    await wb.startFollowUp(RUN_ID, 'synthetic reply', wb.attachments.readyImageIds())
    const asks = stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)
    expect(asks).toHaveLength(1)
    // 继承：请求体里不带 image_ids，由服务端按来源运行重建原图组。
    expect((asks[0]?.body as Record<string, unknown>)['image_ids']).toBeUndefined()
    scope.dispose()
  })

  it('B20: 上传成功的新图组按整组顺序替换，实时与历史入口行为一致', async () => {
    const uploaded: string[] = []
    const { session, wb, stub } = await ready((call) => {
      if (call.url === IMAGES) {
        // 每次上传回一个**不同**的图片编号：整组替换必须保持用户选择的顺序。
        const imageId = `img-${uploaded.length + 1}`
        uploaded.push(imageId)
        return uploadResponse({ id: imageId })
      }
      if (call.url === MSG && call.method === 'POST') {
        return turnResponse(
          {
            run: run({
              request_id: (call.body as Record<string, string>)['request_id'] as string,
              status: 'pending',
            }),
            assistant_message: message({
              id: 'msg-9',
              role: 'assistant',
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      }
      if (call.url.endsWith('/stream')) {
        return sseResponse([
          completedFrame(
            answerMainResult({ body: 'FOLLOW-UP-ANSWER' }),
            call.url.split('/').at(-2) as string,
          ),
        ])
      }
      return undefined
    })
    const scope = session.createScope()
    await wb.attachments.addFiles(
      [
        new File(['a'], 'a.png', { type: 'image/png' }),
        new File(['b'], 'b.png', { type: 'image/png' }),
      ],
      scope,
    )
    expect(wb.attachments.readyImageIds()).toEqual(['img-1', 'img-2'])

    await wb.startFollowUp(RUN_ID, 'synthetic reply', wb.attachments.readyImageIds())
    const asks = stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)
    expect(asks).toHaveLength(1)
    expect((asks[0]?.body as Record<string, unknown>)['image_ids']).toEqual(['img-1', 'img-2'])
    scope.dispose()
  })
})

// 本轮改了补问的两个调用端（实时 RunPanel 与历史入口），所以补上定向的组件交互证据：
// 两条路都要把**当前**选中的图组作为替换意图传下去。
describe('第二重复核：补问入口的组件交互', () => {
  const ANSWERED = answerMainResult({ body: 'FOLLOW-UP-ANSWER' })

  function provided(session: unknown, wb: unknown) {
    return {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    }
  }

  async function uploadTwo(
    wb: ReturnType<typeof createWorkbench>,
    session: ReturnType<typeof createSessionStore>,
  ) {
    const scope = session.createScope()
    await wb.attachments.addFiles(
      [
        new File(['a'], 'a.png', { type: 'image/png' }),
        new File(['b'], 'b.png', { type: 'image/png' }),
      ],
      scope,
    )
    return scope
  }

  /** 上传替身：第一次成功，之后依次给 img-1、img-2……；`failFirst` 时第一次直接失败。 */
  function uploadHook(counter: { n: number }, failFirst = false) {
    return (call: RecordedCall): StubResponse | undefined => {
      if (call.url === IMAGES) {
        counter.n += 1
        if (failFirst && counter.n === 1) {
          return errorResponse(503, 'object_storage_unavailable')
        }
        return uploadResponse({ id: `img-${counter.n - (failFirst ? 1 : 0)}` })
      }
      return undefined
    }
  }

  function followUpHook(call: RecordedCall): StubResponse | undefined {
    if (call.url === MSG && call.method === 'POST') {
      return turnResponse(
        {
          run: run({
            request_id: (call.body as Record<string, string>)['request_id'] as string,
            status: 'pending',
          }),
          assistant_message: message({
            id: 'msg-9',
            role: 'assistant',
            content: '',
            status: 'pending',
          }),
        },
        202,
      )
    }
    if (call.url.endsWith('/stream')) {
      return sseResponse([completedFrame(ANSWERED, call.url.split('/').at(-2) as string)])
    }
    return undefined
  }

  it('历史的「补充并继续这一问」：失败图零写请求，替换成功才整组有序传下去', async () => {
    const counter = { n: 0 }
    const { session, wb, stub } = await ready((call) => {
      const upload = uploadHook(counter, true)(call)
      if (upload !== undefined) {
        return upload
      }
      if (call.url.startsWith(MSG) && call.method === 'GET') {
        return messagePage([
          message({
            role: 'assistant',
            content: 'SYNTHETIC-HISTORY-CLARIFICATION',
            run: runFacts({
              result_kind: 'clarification',
              check_strength: null,
              termination_reason: 'clarification_released',
            }),
          }),
        ])
      }
      return followUpHook(call)
    })
    const scope = session.createScope()
    await wb.attachments.addFiles([new File(['x'], 'broken.png', { type: 'image/png' })], scope)
    const failed = wb.attachments.drafts[0]
    expect(failed?.status).toBe('failed')

    const wrapper = mount(AiWorkbenchView, provided(session, wb))
    await flushPromises()
    const input = wrapper.find('textarea[placeholder="补充说明后继续这一问"]')
    expect(input.exists()).toBe(true)
    await input.setValue('synthetic reply')
    const button = wrapper
      .findAll('button')
      .find((item) => item.text().includes('补充并继续这一问'))
    expect(button).toBeDefined()

    // ① 选中的替换图上传失败：这个入口一步也不能发出去。
    await button?.trigger('click')
    await flushPromises()
    expect(stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)).toHaveLength(0)
    expect(wb.state.sendNotice).toContain('上传失败')

    // ② 用户显式移除失败图，换成两张成功的新图 → 整组按顺序替换。
    wb.attachments.removeDraft(failed?.localId ?? '')
    await uploadTwo(wb, session)
    await input.setValue('synthetic reply')
    await button?.trigger('click')
    await flushPromises()

    const asks = stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)
    expect(asks).toHaveLength(1)
    const body = asks[0]?.body as Record<string, unknown>
    expect(body['image_ids']).toEqual(['img-1', 'img-2'])
    expect(body['source_run_id']).toBe(RUN_ID)
    scope.dispose()
  })

  it('实时的「提交并继续这一问」同样带上当前图组，两个入口行为一致', async () => {
    const counter = { n: 0 }
    const streams = { n: 0 }
    const { session, wb, stub } = await ready((call) => {
      const upload = uploadHook(counter)(call)
      if (upload !== undefined) {
        return upload
      }
      if (call.url.endsWith('/stream')) {
        streams.n += 1
        const id = call.url.split('/').at(-2) as string
        // 第一轮要收口成**澄清**（补问不带答案强度），后续补问才是答案。
        return sseResponse([
          completedFrame(
            streams.n === 1
              ? answerMainResult({
                  result_kind: 'clarification',
                  termination_reason: 'clarification_released',
                  check_strength: null,
                  body: 'CLARIFICATION-REQUEST-BODY',
                })
              : ANSWERED,
            id,
          ),
        ])
      }
      return followUpHook(call)
    })
    // 先跑完一轮，让实时面板拿到已确认的澄清结果与来源运行号。
    const scope = session.createScope()
    wb.state.draftContent = 'synthetic image question'
    await wb.send()
    expect(wb.publishedClarification.value).not.toBeNull()
    expect(wb.state.run?.runId).toBe(RUN_ID)

    const uploadScope = await uploadTwo(wb, session)
    const wrapper = mount(RunPanel, provided(session, wb))
    await flushPromises()

    const input = wrapper.find('textarea[placeholder="回答助手的追问"]')
    expect(input.exists()).toBe(true)
    await input.setValue('synthetic reply')
    const button = wrapper
      .findAll('button')
      .find((item) => item.text().includes('提交并继续这一问'))
    expect(button).toBeDefined()
    await button?.trigger('click')
    await flushPromises()

    const asks = stub.calls.filter((call) => call.method === 'POST' && call.url === MSG)
    // 第一次是本轮的提问，第二次才是这次补问。
    expect(asks).toHaveLength(2)
    const body = asks[1]?.body as Record<string, unknown>
    expect(body['image_ids']).toEqual(['img-1', 'img-2'])
    expect(body['source_run_id']).toBe(RUN_ID)
    scope.dispose()
    uploadScope.dispose()
  })
})
