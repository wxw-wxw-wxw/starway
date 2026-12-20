import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import { createAiApi } from '@/api/ai/aiApi'
import { createSessionStore } from '@/auth/sessionStore'
import RunPanel from '@/components/ai/RunPanel.vue'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'

import {
  CONVERSATION_ID,
  CONVERSATION_ID_B,
  IMAGE_ID,
  RUN_ID,
  answerMainResult,
  completedFrame,
  conversation,
  conversationPage,
  deltaFrame,
  message,
  messagePage,
  run,
  startedFrame,
  stepFrame,
  turnResponse,
  uploadResponse,
} from './helpers/aiFixtures'
import {
  controlledSse,
  createDeferred,
  createFetchStub,
  emptyResponse,
  errorResponse,
  jsonResponse,
} from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'
import { PATHS, dispatch, profileResponse, setCsrfCookie, tokenResponse } from './helpers/fixtures'

type RouteValue = StubHandler | StubResponse

const tick = async (): Promise<void> => {
  await flushPromises()
}

const LIST = '/api/v1/conversations'
const MESSAGES = `/api/v1/conversations/${CONVERSATION_ID}/messages`
const MESSAGES_B = `/api/v1/conversations/${CONVERSATION_ID_B}/messages`
/** 工作台自己生成 request_id，所以运行相关只能按**前缀**路由。 */
const RUNS = '/api/v1/agent-runs/'
const IMAGES = '/api/v1/ai-images'
const CLARIFICATIONS = '/api/v1/image-clarifications/'

/**
 * 按**从具体到宽泛**的顺序拼路由表：dispatch 取第一个子串命中，
 * 所以 /stream 与 /retries 必须排在 /api/v1/agent-runs/ 之前。
 */
function routeTable(parts: {
  conversations?: RouteValue
  messages?: RouteValue
  messagesB?: RouteValue
  stream?: RouteValue
  retries?: RouteValue
  run?: RouteValue
  images?: RouteValue
  clarifications?: RouteValue
}): Record<string, RouteValue> {
  const table: Record<string, RouteValue> = {}
  if (parts.messagesB !== undefined) table[MESSAGES_B] = parts.messagesB
  if (parts.messages !== undefined) table[MESSAGES] = parts.messages
  if (parts.stream !== undefined) table['/stream'] = parts.stream
  if (parts.retries !== undefined) table['/retries'] = parts.retries
  if (parts.run !== undefined) table[RUNS] = parts.run
  if (parts.images !== undefined) table[IMAGES] = parts.images
  if (parts.clarifications !== undefined) table[CLARIFICATIONS] = parts.clarifications
  if (parts.conversations !== undefined) table[LIST] = parts.conversations
  return table
}

interface Harness {
  session: ReturnType<typeof createSessionStore>
  workbench: ReturnType<typeof createWorkbench>
  stub: ReturnType<typeof createFetchStub>
}

async function createHarness(routes: Record<string, RouteValue>): Promise<Harness> {
  setCsrfCookie()
  const stub = createFetchStub(
    dispatch({
      [PATHS.login]: tokenResponse('ai-access-token'),
      [PATHS.me]: profileResponse(),
      [PATHS.logout]: emptyResponse(204),
      ...routes,
    }),
  )
  const session = createSessionStore()
  await session.login('stu_alice', 'a-valid-looking-password')
  const api = createAiApi(session)
  const workbench = createWorkbench(session, api)
  workbench.mount()
  return { session, workbench, stub }
}

async function readyHarness(
  routes: Record<string, RouteValue>,
  conversationId = CONVERSATION_ID,
): Promise<Harness> {
  const harness = await createHarness(routes)
  await harness.workbench.loadConversations(true)
  await harness.workbench.selectConversation(conversationId)
  return harness
}

/**
 * 核对接到的运行编号必须与请求一致：从 URL 里回显它，模拟真实后端的语义。
 * 顺带按「已完成」的权威形状给出助手正文 —— 真实完成后这一轮就是这么返回的。
 */
function echoRunTurn(call: { url: string }): ReturnType<typeof turnResponse> {
  const requested = call.url.split('/').at(-1) ?? ''
  return turnResponse({
    run: run({ request_id: requested }),
    assistant_message: message({
      id: 'msg-2',
      role: 'assistant',
      sequence_number: 2,
      content: '正式答案正文',
      status: 'completed',
    }),
  })
}

function posts(stub: Harness['stub'], fragment: string): number {
  return stub.callsTo(fragment).filter((call) => call.method === 'POST').length
}

/** 从实际发出的提问请求里取回工作台自己生成的 request_id。 */
function askedRequestId(stub: Harness['stub']): string {
  const call = stub
    .callsTo(MESSAGES)
    .filter((item) => item.method === 'POST')
    .at(-1)
  return String((call?.body as Record<string, unknown> | undefined)?.['request_id'] ?? '')
}

describe('会话列表与创建', () => {
  it('列表按服务端分页加载', async () => {
    const { workbench, stub } = await createHarness(
      routeTable({ conversations: conversationPage([conversation()]) }),
    )
    await workbench.loadConversations(true)

    expect(stub.callsTo(LIST).filter((call) => call.method === 'GET')).toHaveLength(1)
    expect(workbench.state.conversations).toHaveLength(1)
  })

  it('连点两次新建只会创建一次', async () => {
    const { workbench, stub } = await createHarness(
      routeTable({
        conversations: (call) =>
          call.method === 'POST' ? jsonResponse(conversation(), 201) : conversationPage([]),
        messages: messagePage([]),
      }),
    )

    await Promise.all([workbench.createConversation(), workbench.createConversation()])

    expect(posts(stub, LIST)).toBe(1)
    expect(workbench.state.creating).toBe(false)
  })

  it('创建成功后自动选中该会话', async () => {
    const { workbench, stub } = await createHarness(
      routeTable({
        conversations: (call) =>
          call.method === 'POST' ? jsonResponse(conversation(), 201) : conversationPage([]),
        messages: messagePage([]),
      }),
    )

    await workbench.createConversation()

    expect(posts(stub, LIST)).toBe(1)
    expect(workbench.state.currentConversationId).toBe(CONVERSATION_ID)
  })
})

describe('提问的幂等与未知结果', () => {
  it('连点两次发送只会提交一次，并且只开一条流', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({
        messages: turnResponse({}, 202),
        stream: stream.response,
      }),
    )

    workbench.state.draftContent = '第一个问题'
    const first = workbench.send()
    const second = workbench.send()
    await tick()

    expect(posts(stub, MESSAGES)).toBe(1)
    expect(stub.callsTo('/stream')).toHaveLength(1)

    stream.close()
    await Promise.all([first, second])
  })

  it('提交回执丢失时保留原 request_id，只做只读核对，不自动重发', async () => {
    const { workbench, stub } = await readyHarness(
      routeTable({
        messages: () => {
          throw new TypeError('network down')
        },
        run: echoRunTurn,
      }),
    )

    workbench.state.draftContent = '会失败的问题'
    await workbench.send()

    // 只提交过一次；核对走的是 GET。
    expect(posts(stub, MESSAGES)).toBe(1)
    const reconcileCalls = stub.callsTo(RUNS)
    expect(reconcileCalls).toHaveLength(1)
    expect(reconcileCalls[0]?.method).toBe('GET')

    // 意图被保留，编号就是刚才发出去的那一个，正文也原样留着。
    const intent = workbench.state.pendingIntent
    expect(intent?.requestId).toBe(askedRequestId(stub))
    expect(intent?.content).toBe('会失败的问题')
    expect(workbench.state.draftContent).toBe('会失败的问题')
  })

  it('核对到服务端其实已完成时，按权威事实收口并合并消息', async () => {
    const { workbench, stub } = await readyHarness(
      routeTable({
        messages: () => {
          throw new TypeError('response lost')
        },
        run: echoRunTurn,
      }),
    )

    workbench.state.draftContent = '问题'
    await workbench.send()

    expect(posts(stub, MESSAGES)).toBe(1)
    expect(workbench.state.run?.phase).toBe('settled')
    expect(workbench.state.messages.map((item) => item.id)).toEqual(['msg-1', 'msg-2'])
    expect(workbench.state.messages[1]?.content).toBe('正式答案正文')
  })

  it('核对查不到运行时不宣称「一定没提交」', async () => {
    const { workbench } = await readyHarness(
      routeTable({
        messages: () => {
          throw new TypeError('network down')
        },
        run: errorResponse(404, 'agent_run_not_found'),
      }),
    )

    workbench.state.draftContent = '问题'
    await workbench.send()

    expect(workbench.state.run?.phase).toBe('unknown')
    expect(workbench.state.run?.message).toContain('不代表提问没有提交')
    expect(workbench.state.pendingIntent).not.toBeNull()
  })
})

describe('事件流与正式发布', () => {
  it('合法 main_result 进入正式答案区；步骤与草稿不参与正文', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )

    workbench.state.draftContent = '问题'
    const sending = workbench.send()
    await tick()
    await tick()

    const requestId = askedRequestId(stub)
    stream.push(startedFrame(requestId))
    stream.push(deltaFrame('草稿片段', requestId))
    stream.push(stepFrame(1, requestId))
    await tick()

    expect(workbench.state.run?.draft).toBe('草稿片段')
    expect(workbench.state.run?.steps).toHaveLength(1)
    // 还没有终帧，就没有任何正式答案。
    expect(workbench.publishedAnswer.value).toBeNull()

    stream.push(completedFrame(answerMainResult({ body: '正式答案A' }), requestId))
    stream.close()
    await sending

    expect(workbench.publishedAnswer.value?.body).toBe('正式答案A')
    expect(workbench.state.run?.phase).toBe('settled')
  })

  it('不合法的主结果不进正式答案区（发布守卫）', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )

    workbench.state.draftContent = '问题'
    const sending = workbench.send()
    await tick()
    await tick()

    // answer 却给 simple_workflow + semantic：不满足任何合法组合。
    stream.push(
      completedFrame(
        answerMainResult({ execution_path: 'simple_workflow', check_strength: 'semantic' }),
        askedRequestId(stub),
      ),
    )
    stream.close()
    await sending

    expect(workbench.publishedAnswer.value).toBeNull()
    expect(workbench.hasIllegalResult.value).toBe(true)
  })

  it.each(['clarification', 'reupload'] as const)('%s 显示下一步，且没有正式答案', async (outcome) => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )
    const view = mount(RunPanel, { global: { provide: { [workbenchKey as symbol]: workbench } } })
    try {
      workbench.state.draftContent = '请根据现有条件继续。'
      const sending = workbench.send()
      await tick()
      const requestId = askedRequestId(stub)
      stream.push(startedFrame(requestId))
      stream.push(outcome === 'clarification'
        ? completedFrame(answerMainResult({
          result_kind: 'clarification', check_strength: null, termination_reason: 'clarification_released',
          body: '需要补充条件后才能继续',
        }), requestId)
        : completedFrame(null, requestId, {
          vision_status: 'needs_reupload', next_action: 'reupload_image', prompt: '题图过于模糊',
        }))
      stream.close()
      await sending
      await tick()

      expect(workbench.publishedAnswer.value).toBeNull()
      if (outcome === 'clarification') {
        expect(view.find('textarea[placeholder="回答助手的追问"]').exists()).toBe(true)
      } else {
        expect(view.text()).toContain('请重新选择并上传图片后再提问')
        expect(view.find('textarea').exists()).toBe(false)
      }
    } finally {
      stream.close()
      view.unmount()
      workbench.dispose()
    }
  })

  it('断流后自动做一次只读核对，不重连 stream', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response, run: echoRunTurn }),
    )

    workbench.state.draftContent = '问题'
    const sending = workbench.send()
    await tick()
    await tick()
    stream.push(startedFrame(askedRequestId(stub)))
    await tick()
    stream.fail(new Error('socket hang up'))
    await sending

    expect(stub.callsTo('/stream')).toHaveLength(1)
    // 前缀 /api/v1/agent-runs/ 也会命中 stream 那条，所以只数 GET 的核对。
    expect(stub.callsTo(RUNS).filter((call) => call.method === 'GET')).toHaveLength(1)
    expect(workbench.state.run?.phase).toBe('settled')
  })

  it('停止接收只取消本地读取并核对，措辞不冒充「已取消服务端运行」', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({
        messages: turnResponse({}, 202),
        stream: stream.response,
        run: (call) =>
          turnResponse({
            run: run({
              request_id: call.url.split('/').at(-1) ?? '',
              status: 'running',
              result_kind: null,
              check_strength: null,
            }),
          }),
      }),
    )

    workbench.state.draftContent = '问题'
    void workbench.send()
    await tick()
    await tick()
    stream.push(startedFrame(askedRequestId(stub)))
    await tick()

    await workbench.stopReceiving()

    expect(workbench.state.run?.status).toBe('running')
    expect(workbench.state.run?.message).not.toContain('已取消服务端运行')
    expect(workbench.state.run?.message).toContain('已停止接收')
  })
})

describe('跨会话与账号隔离', () => {
  it('切会话会中止上一个会话的在途流，迟到事件不落进新会话', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({
        messages: turnResponse({}, 202),
        messagesB: messagePage([message({ id: 'b-1', conversation_id: CONVERSATION_ID_B })]),
        stream: stream.response,
      }),
    )

    workbench.state.draftContent = 'A 的问题'
    void workbench.send()
    await tick()
    await tick()
    const requestId = askedRequestId(stub)
    stream.push(startedFrame(requestId))
    await tick()

    await workbench.selectConversation(CONVERSATION_ID_B)
    // 迟到的帧：已经不属于任何当前页面。
    stream.push(completedFrame(answerMainResult({ body: 'A 的答案' }), requestId))
    await tick()

    expect(workbench.state.currentConversationId).toBe(CONVERSATION_ID_B)
    expect(workbench.state.run).toBeNull()
    expect(workbench.state.messages.map((item) => item.id)).toEqual(['b-1'])
  })

  it('退出登录后，在途的运行结果不会恢复任何状态', async () => {
    const stream = controlledSse()
    const { workbench, session, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )

    workbench.state.draftContent = '问题'
    void workbench.send()
    await tick()
    await tick()
    const requestId = askedRequestId(stub)
    stream.push(startedFrame(requestId))
    await tick()

    await session.logout()
    stream.push(completedFrame(answerMainResult({ body: '不该出现的答案' }), requestId))
    await tick()

    expect(session.isAuthenticated.value).toBe(false)
    // 代次变化会清空账号私有数据，所以这里既可能是 null，也可能整个 run 都没了。
    expect(workbench.state.run?.completed ?? null).toBeNull()
    expect(workbench.publishedAnswer.value).toBeNull()
  })
})

describe('主动重试', () => {
  function failedRun() {
    return {
      requestId: 'p'.repeat(36),
      runId: RUN_ID,
      assistantMessageId: null,
      selectedAnswerMode: null,
      unresolved: false,
      phase: 'settled' as const,
      draft: '',
      steps: [],
      notices: [],
      lastStage: null,
      completed: null,
      publication: 'none' as const,
      error: null,
      status: 'failed' as const,
      message: '失败',
      autoReconciled: false,
      canRetry: true,
    }
  }

  it('重试只发新的 request_id，正文/模式/来源/图片一个都不带', async () => {
    const retryStream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({
        retries: (call) =>
          turnResponse(
            {
              run: run({
                request_id: (call.body as { request_id: string }).request_id,
                status: 'pending',
                assistant_message_id: 'msg-2',
              }),
            },
            202,
          ),
        stream: retryStream.response,
      }),
    )

    workbench.state.run = failedRun()
    void workbench.retry()
    await tick()

    const call = stub.callsTo('/retries')[0]
    expect(call?.method).toBe('POST')
    const body = call?.body as Record<string, unknown>
    expect(Object.keys(body)).toEqual(['request_id'])
    expect(typeof body['request_id']).toBe('string')
    expect(stub.callsTo('/stream')).toHaveLength(1)

    retryStream.close()
    await tick()
  })

  it('不满足条件的运行不会被重试', async () => {
    const { workbench, stub } = await readyHarness(routeTable({}))
    workbench.state.run = { ...failedRun(), status: 'completed', canRetry: false }

    await workbench.retry()

    expect(stub.callsTo('/retries')).toHaveLength(0)
    expect(workbench.state.sendNotice).toContain('不满足主动重试')
  })
})

describe('图片', () => {
  function imageFile(name = 'p.png', type = 'image/png', size = 100): File {
    const file = new File(['xxxx'], name, { type })
    Object.defineProperty(file, 'size', { value: size })
    return file
  }

  it('一次选四张时零请求，也不留下草稿', async () => {
    const { workbench, session, stub } = await readyHarness(routeTable({}))
    const scope = session.createScope()

    const result = await workbench.attachments.addFiles(
      [imageFile(), imageFile(), imageFile(), imageFile()],
      scope,
    )

    expect(result.ok).toBe(false)
    expect(result.message).toContain('最多只能带 3 张')
    expect(stub.callsTo(IMAGES)).toHaveLength(0)
    expect(workbench.attachments.drafts).toHaveLength(0)
  })

  it('不支持的类型零请求', async () => {
    const { workbench, session, stub } = await readyHarness(routeTable({}))
    const scope = session.createScope()

    const result = await workbench.attachments.addFiles(
      [imageFile('a.svg', 'image/svg+xml')],
      scope,
    )

    expect(result.ok).toBe(false)
    expect(stub.callsTo(IMAGES)).toHaveLength(0)
    expect(workbench.attachments.drafts).toHaveLength(0)
  })

  it('上传的 FormData 恰好只有 request_id 与 file 两个字段', async () => {
    const { workbench, session, stub } = await readyHarness(
      routeTable({ images: uploadResponse() }),
    )
    const scope = session.createScope()

    await workbench.attachments.addFiles([imageFile()], scope)

    const call = stub.callsTo(IMAGES)[0]
    expect(call?.method).toBe('POST')
    expect(call?.formFields).toEqual(['request_id', 'file'])
    expect(call?.formFileNames).toEqual(['p.png'])
    // 不能手设 Content-Type：那会破坏 multipart 的 boundary。
    expect(call?.headers['Content-Type']).toBeUndefined()
    expect(workbench.attachments.readyImageIds()).toEqual([IMAGE_ID])
  })

  it('上传失败保留同一个上传意图，显式重试用的是同一个编号', async () => {
    let attempt = 0
    const { workbench, session, stub } = await readyHarness(
      routeTable({
        images: () => {
          attempt += 1
          return attempt === 1 ? errorResponse(503, 'object_storage_unavailable') : uploadResponse()
        },
      }),
    )
    const scope = session.createScope()

    await workbench.attachments.addFiles([imageFile()], scope)
    const failed = workbench.attachments.drafts[0]
    expect(failed?.status).toBe('failed')
    const intentId = failed?.uploadRequestId

    await workbench.attachments.retryUpload(failed?.localId ?? '', scope)

    expect(stub.callsTo(IMAGES)).toHaveLength(2)
    // 重试用的是同一个上传意图编号，而不是换号再造一个对象。
    expect(workbench.attachments.drafts[0]?.uploadRequestId).toBe(intentId)
    expect(workbench.attachments.drafts[0]?.status).toBe('uploaded')
  })

  it('上传还没完成时不允许发送', async () => {
    const uploadDeferred = createDeferred<StubResponse>()
    const { workbench, session, stub } = await readyHarness(
      routeTable({
        images: () => uploadDeferred.promise,
        messages: turnResponse({}, 202),
      }),
    )
    const scope = session.createScope()

    void workbench.attachments.addFiles([imageFile()], scope)
    await tick()
    expect(workbench.attachments.busy).toBe(true)

    workbench.state.draftContent = '带上图片的问题'
    await workbench.send()

    // 没有把「缺一张图」的问题偷偷发出去。
    expect(posts(stub, MESSAGES)).toBe(0)
    expect(workbench.state.sendNotice).toContain('图片还在上传')

    uploadDeferred.resolve(uploadResponse())
    await tick()
    expect(workbench.attachments.busy).toBe(false)
  })

  it('切会话会清掉草稿并撤销本地 ObjectURL', async () => {
    const { workbench, session } = await readyHarness(
      routeTable({ images: uploadResponse(), messagesB: messagePage([]) }),
      CONVERSATION_ID,
    )
    const scope = session.createScope()

    await workbench.attachments.addFiles([imageFile()], scope)
    expect(workbench.attachments.drafts).toHaveLength(1)

    await workbench.selectConversation(CONVERSATION_ID_B)

    expect(workbench.attachments.drafts).toHaveLength(0)
    expect(URL.revokeObjectURL).toHaveBeenCalled()
  })
})

describe('通用补问与图片澄清', () => {
  it('通用补问带的是来源 run.id，且不带 image_ids（表示继承来源图组）', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )

    // 不能 await 整个流程：它会一直等到流结束，而流要等我们放行才结束。
    void workbench.startFollowUp(RUN_ID, '补充说明')
    await tick()
    await tick()

    const call = stub
      .callsTo(MESSAGES)
      .filter((item) => item.method === 'POST')
      .at(-1)
    const body = call?.body as Record<string, unknown>
    expect(body['source_run_id']).toBe(RUN_ID)
    // 不是 request_id，而且缺省 image_ids 就等于「继承来源的图组」。
    expect(body['source_run_id']).not.toBe(body['request_id'])
    expect('image_ids' in body).toBe(false)
    expect(body['content']).toBe('补充说明')

    stream.close()
    await tick()
  })

  it('图片澄清走专用入口，请求体只有 request_id 与 content', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({
        clarifications: jsonResponse(
          {
            clarification: {
              id: 'clar-1',
              conversation_id: CONVERSATION_ID,
              source_message_id: 'msg-2',
              question_content: '请问是求什么？',
              answer_content: null,
              status: 'resolved',
              resolved_at: null,
              version: 1,
              created_at: '2026-10-16T02:03:00Z',
              updated_at: '2026-10-16T02:04:00Z',
            },
            continuation: turnResponseBody(),
            replayed: false,
          },
          201,
        ),
        stream: stream.response,
      }),
    )

    workbench.state.clarificationId = 'clar-1'
    workbench.state.clarificationInput = '求最大值'
    void workbench.submitClarification()
    await tick()

    const call = stub.callsTo(CLARIFICATIONS)[0]
    expect(call?.method).toBe('POST')
    expect(Object.keys(call?.body as Record<string, unknown>).sort()).toEqual([
      'content',
      'request_id',
    ])
    expect((call?.body as Record<string, unknown>)['content']).toBe('求最大值')

    stream.close()
    await tick()
  })

  function turnResponseBody(): Record<string, unknown> {
    return {
      user_message: message({ id: 'c-1', role: 'user', sequence_number: 3 }),
      assistant_message: message({ id: 'c-2', role: 'assistant', sequence_number: 4 }),
      run: run({ id: RUN_ID, request_id: 'c'.repeat(36) }),
    }
  }
})

describe('输入与草稿', () => {
  it('成功登记后清掉草稿，发出去的是 trim 过的正文', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )

    workbench.state.draftContent = ' 带空格的草稿 '
    void workbench.send()
    await tick()
    await tick()

    expect(posts(stub, MESSAGES)).toBe(1)
    const body = stub.callsTo(MESSAGES).filter((call) => call.method === 'POST')[0]?.body as
      Record<string, unknown> | undefined
    expect(body?.['content']).toBe('带空格的草稿')
    expect(workbench.state.draftContent).toBe('')

    stream.close()
    await tick()
  })

  it('正文与图片编号不会出现在 URL 上', async () => {
    const stream = controlledSse()
    const { workbench, stub } = await readyHarness(
      routeTable({ messages: turnResponse({}, 202), stream: stream.response }),
    )

    workbench.state.draftContent = 'CANARY-QUESTION-9f3a'
    void workbench.send()
    await tick()
    await tick()
    stream.close()
    await tick()

    expect(stub.calls.length).toBeGreaterThan(0)
    expect(stub.calls.every((call) => !call.url.includes('CANARY-QUESTION-9f3a'))).toBe(true)
  })
})
