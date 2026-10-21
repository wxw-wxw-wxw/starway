import { describe, expect, it, vi } from 'vitest'

// 从交付审查（.claude/frontend-batch-b-review-20261016）迁入的边界用例。
// 只使用合成 fetch，不发真实请求、不写账号或数据库。
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createSessionStore } from '@/auth/sessionStore'
import { sessionKey } from '@/auth/useSession'
import { createAiApi } from '@/api/ai/aiApi'
import { httpOpenStream } from '@/api/http'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'
import { readRunStream } from '@/stream/runStream'
import { SseByteDecoder } from '@/stream/sseDecode'
import { parseStreamFrame, isPublishableMainResult } from '@/stream/events'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import {
  CONVERSATION_ID,
  REQUEST_ID,
  RUN_ID,
  conversation,
  conversationPage,
  message,
  messagePage,
  run,
  runFacts,
  turnResponse,
  answerMainResult,
  completedFrame,
  startedFrame,
  deltaFrame,
  errorFrame,
} from './helpers/aiFixtures'
import {
  createFetchStub,
  errorResponse,
  emptyResponse,
  sseResponse,
  controlledSse,
  createDeferred,
} from './helpers/fetchStub'
import type { RecordedCall, StubResponse } from './helpers/fetchStub'
import {
  PATHS,
  STUDENT_PROFILE,
  setCsrfCookie,
  tokenResponse,
  profileResponse,
} from './helpers/fixtures'

const LIST = '/api/v1/conversations'
const MSG = `${LIST}/${CONVERSATION_ID}/messages`

async function harness(
  hook: (call: RecordedCall) => StubResponse | Promise<StubResponse> | undefined = () => undefined,
) {
  setCsrfCookie()
  let login = 0
  const stub = createFetchStub((call) => {
    const custom = hook(call)
    if (custom !== undefined) return custom
    if (call.url === PATHS.login) return tokenResponse(++login === 1 ? 'review-A' : 'review-B')
    if (call.url === PATHS.me)
      return profileResponse({
        ...STUDENT_PROFILE,
        username: login === 1 ? 'review-A' : 'review-B',
      })
    if (call.url === PATHS.logout) return emptyResponse(204)
    if (call.url.includes('/stream')) return errorResponse(503, 'runtime_unavailable')
    if (call.url.startsWith(MSG) && call.method === 'GET') return messagePage([])
    if (call.url.startsWith(LIST) && call.method === 'GET')
      return conversationPage([conversation()])
    if (call.url.startsWith('/api/v1/agent-runs/')) return errorResponse(404, 'agent_run_not_found')
    throw new Error(`unplanned synthetic route: ${call.method} ${call.url}`)
  })
  const session = createSessionStore()
  expect((await session.login('review-A', 'synthetic-password')).ok).toBe(true)
  const api = createAiApi(session)
  const wb = createWorkbench(session, api)
  wb.mount()
  await wb.loadConversations(true)
  await wb.selectConversation(CONVERSATION_ID)
  return { session, api, wb, stub }
}

function posted(stub: ReturnType<typeof createFetchStub>, path: string) {
  return stub.calls.filter((c) => c.method === 'POST' && c.url.includes(path))
}

describe('B review: normal controls and ownership', () => {
  it('control: a valid main-result stream completes', async () => {
    const res = sseResponse([startedFrame() + completedFrame(answerMainResult())])
    expect(
      (await readRunStream(res.body!, { requestId: REQUEST_ID, runId: RUN_ID }, () => {}))?.kind,
    ).toBe('completed')
  })

  it('B1: singleton remount after login B must remove A data and obtain a fresh auth scope', async () => {
    const { session, wb, stub } = await harness()
    wb.state.draftContent = 'SYNTHETIC-PRIVATE-DRAFT-A'
    wb.state.messages.push({
      id: 'private-A',
      conversationId: CONVERSATION_ID,
      sequenceNumber: 1,
      role: 'user',
      content: 'SYNTHETIC-PRIVATE-MESSAGE-A',
      status: 'completed',
      version: 1,
      createdAt: '2026-10-16',
      updatedAt: '2026-10-16',
      images: [],
      visionAnalysis: null,
      vision: null,
      run: null,
    })
    const before = stub.calls.filter((c) => c.method === 'GET' && c.url.startsWith(LIST)).length
    await session.logout()
    wb.dispose()
    await session.login('review-B', 'synthetic-password')
    wb.mount()
    await wb.loadConversations(true)
    expect({
      privateMessage: wb.state.messages.some((m) => m.id === 'private-A'),
      draft: wb.state.draftContent,
      newReads:
        stub.calls.filter((c) => c.method === 'GET' && c.url.startsWith(LIST)).length - before,
    }).toEqual({ privateMessage: false, draft: '', newReads: 1 })
  })

  it('B2: an unresolved create must not be replaced by a new request_id on another send', async () => {
    const { wb, stub } = await harness((call) =>
      call.url === MSG && call.method === 'POST'
        ? errorResponse(503, 'run_outcome_unknown')
        : undefined,
    )
    wb.state.draftContent = 'synthetic question'
    await wb.send()
    expect(wb.state.run?.phase).toBe('unknown')
    await wb.send()
    expect(posted(stub, MSG)).toHaveLength(1)
  })

  it('B3: a failed image must not silently become a text-only question', async () => {
    const { session, wb, stub } = await harness((call) => {
      if (call.url === '/api/v1/ai-images') return errorResponse(503, 'object_storage_unavailable')
      if (call.url === MSG && call.method === 'POST')
        return errorResponse(409, 'conversation_has_active_run')
      return undefined
    })
    const scope = session.createScope()
    await wb.attachments.addFiles(
      [new File(['synthetic-image'], 'p.png', { type: 'image/png' })],
      scope,
    )
    expect(wb.attachments.drafts[0]?.status).toBe('failed')
    wb.state.draftContent = 'question requires this image'
    await wb.send()
    expect(posted(stub, MSG)).toHaveLength(0)
    expect(wb.attachments.drafts).toHaveLength(1)
    scope.dispose()
  })

  it('B4: a live image clarification must retain its real clarification_id and submit', async () => {
    const { wb, stub } = await harness((call) => {
      if (call.url === MSG && call.method === 'POST')
        return turnResponse(
          {
            run: run({ request_id: (call.body as any).request_id, status: 'pending' }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              sequence_number: 2,
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      if (call.url.endsWith('/stream')) {
        const id = call.url.split('/').at(-2)!
        return sseResponse([
          completedFrame(null, id, {
            vision_status: 'needs_clarification',
            next_action: 'answer_image_clarification',
            prompt: 'synthetic clarification',
            clarification_id: 'real-clarification-id',
          }),
        ])
      }
      if (call.url.includes('/image-clarifications/'))
        return errorResponse(503, 'run_outcome_unknown')
      return undefined
    })
    wb.state.draftContent = 'synthetic image question'
    await wb.send()
    expect(wb.visionOutcome.value?.clarificationId).toBe('real-clarification-id')
    wb.state.clarificationInput = 'synthetic reply'
    await wb.submitClarification()
    expect(posted(stub, '/image-clarifications/real-clarification-id/answers')).toHaveLength(1)
  })

  it('B5: a real-shaped 202 followed by an answer must display the answer, not just a release notice', async () => {
    const { session, wb } = await harness((call) => {
      if (call.url === MSG && call.method === 'POST')
        return turnResponse(
          {
            run: run({ request_id: (call.body as any).request_id, status: 'pending' }),
            assistant_message: message({
              id: 'msg-2',
              role: 'assistant',
              sequence_number: 2,
              content: '',
              status: 'pending',
            }),
          },
          202,
        )
      if (call.url.endsWith('/stream'))
        return sseResponse([
          completedFrame(
            answerMainResult({ body: 'SYNTHETIC-FORMAL-ANSWER-B5' }),
            call.url.split('/').at(-2)!,
          ),
        ])
      return undefined
    })
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    await flushPromises()
    wb.state.draftContent = 'synthetic question'
    await wb.send()
    await flushPromises()
    expect(wb.publishedAnswer.value?.body).toBe('SYNTHETIC-FORMAL-ANSWER-B5')
    expect(wrapper.text()).toContain('SYNTHETIC-FORMAL-ANSWER-B5')
  })

  it('B13: a failed retry acknowledgment must retain its new id instead of allowing another new retry', async () => {
    let request = REQUEST_ID
    const { wb, stub } = await harness((call) => {
      if (call.url === MSG && call.method === 'POST') {
        request = (call.body as any).request_id
        return turnResponse({ run: run({ request_id: request, status: 'pending' }) }, 202)
      }
      if (call.url.endsWith('/retries')) return errorResponse(503, 'run_outcome_unknown')
      if (call.url.startsWith('/api/v1/agent-runs/') && call.method === 'GET')
        return turnResponse({ run: run({ request_id: request, status: 'failed' }) })
      return undefined
    })
    wb.state.draftContent = 'synthetic question'
    await wb.send()
    expect(wb.state.run?.canRetry).toBe(true)
    await wb.retry()
    await wb.retry()
    expect(posted(stub, '/retries')).toHaveLength(1)
  })

  it('B14: image clarification with unknown acknowledgment retains the request id for lookup', async () => {
    const { wb, stub } = await harness((call) =>
      call.url.includes('/image-clarifications/')
        ? errorResponse(503, 'run_outcome_unknown')
        : undefined,
    )
    wb.state.clarificationId = 'synthetic-clarification'
    wb.state.clarificationInput = 'synthetic reply'
    await wb.submitClarification()
    const attempt = posted(stub, '/image-clarifications/')[0]!
    const newId = (attempt.body as any).request_id
    expect(wb.state.run?.requestId).toBe(newId)
    expect(
      stub.calls.some((c) => c.method === 'GET' && c.url.includes(`/agent-runs/${newId}`)),
    ).toBe(true)
  })

  it('B15: files cleared while upload one waits must not subsequently start upload two', async () => {
    const arrived = createDeferred<void>()
    const response = createDeferred<StubResponse>()
    let uploads = 0
    const { session, wb, stub } = await harness((call) => {
      if (call.url === '/api/v1/ai-images') {
        uploads++
        if (uploads === 1) {
          arrived.resolve()
          return response.promise
        }
        return errorResponse(503, 'object_storage_unavailable')
      }
      return undefined
    })
    const scope = session.createScope()
    const upload = wb.attachments.addFiles(
      [
        new File(['one'], 'one.png', { type: 'image/png' }),
        new File(['two'], 'two.png', { type: 'image/png' }),
      ],
      scope,
    )
    await arrived.promise
    wb.attachments.clear()
    response.resolve(errorResponse(503, 'object_storage_unavailable'))
    await upload
    expect(posted(stub, '/api/v1/ai-images')).toHaveLength(1)
    scope.dispose()
  })

  it('B16: a history clarification offers a continuation action after a page reload', async () => {
    const { session, wb } = await harness((call) => {
      if (call.url.startsWith(MSG) && call.method === 'GET')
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
      return undefined
    })
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: { [sessionKey as symbol]: session, [workbenchKey as symbol]: wb },
      },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('SYNTHETIC-HISTORY-CLARIFICATION')
    expect(wrapper.findAll('button').some((b) => /继续|补充/.test(b.text()))).toBe(true)
  })

  it('B17: a rejected complete sequence cannot leave an answer published when authoritative lookup is still running', async () => {
    let request = REQUEST_ID
    const { wb } = await harness((call) => {
      if (call.url === MSG && call.method === 'POST') {
        request = (call.body as any).request_id
        return turnResponse({ run: run({ request_id: request, status: 'pending' }) }, 202)
      }
      if (call.url.endsWith('/stream'))
        return sseResponse([
          completedFrame(answerMainResult({ body: 'SYNTHETIC-REJECTED-SEQUENCE-B17' }), request) +
            errorFrame('runtime_protocol_error', true, request),
        ])
      if (call.url.startsWith('/api/v1/agent-runs/') && call.method === 'GET')
        return turnResponse({
          run: run({ request_id: request, status: 'running' }),
          assistant_message: message({
            id: 'msg-2',
            role: 'assistant',
            content: '',
            status: 'pending',
          }),
        })
      return undefined
    })
    wb.state.draftContent = 'synthetic question'
    await wb.send()
    expect(wb.state.run?.status).toBe('running')
    expect(wb.publishedAnswer.value).toBeNull()
  })
})

describe('B review: complete sequence and publication contracts', () => {
  it('B6: valid legacy completed without main_result is accepted', async () => {
    const res = sseResponse([startedFrame() + deltaFrame('legacy draft') + completedFrame(null)])
    await expect(
      readRunStream(res.body!, { requestId: REQUEST_ID, runId: RUN_ID }, () => {}),
    ).resolves.toMatchObject({ kind: 'completed' })
  })

  it('B7: an error after a completed frame in a different chunk must be detected', async () => {
    const res = sseResponse([
      completedFrame(answerMainResult()),
      errorFrame('runtime_protocol_error'),
    ])
    await expect(
      readRunStream(res.body!, { requestId: REQUEST_ID, runId: RUN_ID }, () => {}),
    ).rejects.toBeDefined()
  })

  it('B8: a successful complete frame followed by partial trailing bytes is not complete', async () => {
    const res = sseResponse([completedFrame(answerMainResult()) + 'event: error\ndata: {'])
    await expect(
      readRunStream(res.body!, { requestId: REQUEST_ID, runId: RUN_ID }, () => {}),
    ).rejects.toBeDefined()
  })

  it('B9: the frame limit applies to fully delimited frames as well', () => {
    const decoder = new SseByteDecoder(64)
    expect(() =>
      decoder.push(new TextEncoder().encode('event: delta\ndata: ' + 'x'.repeat(100) + '\n\n')),
    ).toThrow()
  })

  it('B10: budget_exhausted cannot be published as an answer_released answer', () => {
    const decoder = new SseByteDecoder()
    const f = decoder.push(
      new TextEncoder().encode(
        completedFrame(answerMainResult({ termination_reason: 'budget_exhausted' })),
      ),
    )[0]!
    let released = false
    try {
      const event = parseStreamFrame(f, { requestId: REQUEST_ID, runId: RUN_ID }).event
      if (event?.kind === 'completed' && event.mainResult)
        released = isPublishableMainResult(event.mainResult)
    } catch {}
    expect(released).toBe(false)
  })

  it('B11: cancelling a reader must work even if the source does not cooperate with fetch abort', async () => {
    vi.useFakeTimers()
    const signal = new AbortController()
    const controlled = controlledSse()
    let settled = false
    const reading = readRunStream(
      controlled.response.body!,
      { requestId: REQUEST_ID, runId: RUN_ID },
      () => {},
      { signal: signal.signal },
    ).then(
      () => {
        settled = true
      },
      () => {
        settled = true
      },
    )
    signal.abort()
    await vi.advanceTimersByTimeAsync(1)
    const promptlySettled = settled
    controlled.close()
    await reading
    expect(promptlySettled).toBe(true)
  })

  it('B12: non-2xx error body reading remains bounded and cancellable', async () => {
    vi.useFakeTimers()
    const textArrived = createDeferred<void>()
    const textRelease = createDeferred<string>()
    const signal = new AbortController()
    const res = errorResponse(503, 'runtime_unavailable')
    res.text = () => {
      textArrived.resolve()
      return textRelease.promise
    }
    createFetchStub(() => res)
    let settled = false
    const opening = httpOpenStream('/api/v1/review-stream', {
      signal: signal.signal,
      headerTimeoutMs: 5,
    }).then(
      () => {
        settled = true
      },
      () => {
        settled = true
      },
    )
    await textArrived.promise
    signal.abort()
    await vi.advanceTimersByTimeAsync(60_000)
    const bounded = settled
    textRelease.resolve('{}')
    await opening
    expect(bounded).toBe(true)
  })
})
