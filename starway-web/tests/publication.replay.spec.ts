import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { describe, expect, it, vi } from 'vitest'

import { createAiApi } from '@/api/ai/aiApi'
import { createSessionStore } from '@/auth/sessionStore'
import MessageBubble from '@/components/ai/MessageBubble.vue'
import RunPanel from '@/components/ai/RunPanel.vue'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'

import { conversation, conversationPage, messagePage } from './helpers/aiFixtures'
import { controlledSse, createDeferred, createFetchStub, emptyResponse, jsonResponse } from './helpers/fetchStub'
import { dispatch, PATHS, profileResponse, setCsrfCookie, tokenResponse } from './helpers/fixtures'

interface SavedMessage extends Record<string, unknown> {
  id: string
  conversation_id: string
  content: string
}

interface SavedRequest {
  method: string
  path: string
  status: number
  request?: { request_id?: string }
  response: {
    user_message?: SavedMessage
    assistant_message?: SavedMessage
    run?: { id: string; request_id: string; status: string }
    items?: SavedMessage[]
  }
}

interface SavedFrame {
  event: string
  data: {
    request_id: ReturnType<Crypto['randomUUID']>
    run_id: string
    step?: { role: string; stage: string; status: string }
    main_result?: { body: string; execution_path: string; revision_count?: number }
  }
}

type SavedStreamEntry = SavedFrame | { event: 'message'; data: null }

const archive = process.env.STARWAY_PUBLICATION_REPLAY_DIR

describe.skipIf(!archive)('Archive replay through the current workbench and components', () => {
  it.each([
    ['simple', 'sse-memory-first.json', 'simple_workflow', false, 'clean'],
    ['revision', 'sse-memory-cross-fixed.json', 'agent', true, 'clean'],
    ['disconnect after commit', 'sse-memory-first.json', 'simple_workflow', false, 'drop'],
    ['duplicate final frame', 'sse-memory-first.json', 'simple_workflow', false, 'duplicate'],
    ['partial final frame', 'sse-memory-first.json', 'simple_workflow', false, 'partial'],
  ] as const)('%s publishes one answer whose body matches recorded history', async (_sample, filename, path, revised, delivery) => {
    const entries = JSON.parse(readFileSync(join(archive!, filename), 'utf-8')) as SavedStreamEntry[]
    // The archive stores comment-only heartbeats as a default message with null data.
    const frames = entries.filter((entry): entry is SavedFrame => entry.data !== null)
    const terminal = frames.at(-1)!
    const result = terminal.data.main_result!
    const { request_id: requestId, run_id: runId } = terminal.data
    expect(terminal.event).toBe('completed')
    expect(result.execution_path).toBe(path)
    expect((result.revision_count ?? 0) > 0).toBe(revised)
    expect(frames.filter((frame) => frame.event === 'completed')).toHaveLength(1)
    expect(frames.filter((frame) => frame.event === 'delta')).toHaveLength(0)
    expect(frames.every((frame) => frame.data.request_id === requestId && frame.data.run_id === runId)).toBe(true)

    const requests = readFileSync(join(archive!, 'live-requests.jsonl'), 'utf-8').split(/\r?\n/)
    const related = requests.filter((line) => line.includes(requestId)).map((line) => JSON.parse(line) as SavedRequest)
    const accepted = related.find((entry) => entry.method === 'POST' && entry.request?.request_id === requestId)!
    const authority = related.filter((entry) => entry.method === 'GET' && entry.path === `/api/v1/agent-runs/${requestId}`).at(-1)!
    const assistant = authority.response.assistant_message!
    const user = authority.response.user_message!
    const messagesPath = `/api/v1/conversations/${assistant.conversation_id}/messages`
    const history = requests.filter((line) => line.includes(messagesPath))
      .map((line) => JSON.parse(line) as SavedRequest)
      .filter((entry) => entry.method === 'GET' && entry.response.items?.some((item) => item.id === assistant.id))
      .at(-1)!
    const historyAnswer = history.response.items!.find((item) => item.id === assistant.id)!
    expect(authority.response.run).toMatchObject({ id: runId, request_id: requestId, status: 'completed' })
    expect(historyAnswer.content).toBe(assistant.content)
    expect(assistant.content).toBe(result.body)

    setCsrfCookie()
    const stream = controlledSse()
    const authorityResponse = jsonResponse(authority.response, authority.status)
    const authorityGate = createDeferred<typeof authorityResponse>()
    const runPath = `/api/v1/agent-runs/${requestId}`
    let committed = false
    const stub = createFetchStub(dispatch({
      [PATHS.login]: tokenResponse('publication-replay-token'),
      [PATHS.me]: profileResponse(),
      [PATHS.logout]: emptyResponse(204),
      [`${runPath}/stream`]: stream.response,
      [runPath]: () => authorityGate.promise,
      [messagesPath]: (call) => call.method === 'POST'
        ? jsonResponse(accepted.response, accepted.status)
        : messagePage(committed ? [user, historyAnswer] : []),
      '/api/v1/conversations': conversationPage([conversation({ id: assistant.conversation_id })]),
    }))
    const session = createSessionStore()
    await session.login('stu_alice', 'a-valid-looking-password')
    const api = createAiApi(session)
    const workbench = createWorkbench(session, api)
    workbench.mount()
    await workbench.loadConversations(true)
    await workbench.selectConversation(assistant.conversation_id)

    const view = mount(defineComponent({
      setup: () => () => h('div', [
        h(RunPanel),
        ...workbench.state.messages.filter((entry) => entry.role === 'assistant').map((entry) =>
          h(MessageBubble, {
            key: entry.id,
            message: entry,
            liveBody: entry.id === assistant.id ? workbench.publishedAnswer.value?.body : undefined,
          }),
        ),
      ]),
    }), { global: { provide: { [workbenchKey as symbol]: workbench } } })

    const uuid = vi.spyOn(globalThis.crypto, 'randomUUID').mockReturnValue(requestId)
    try {
      workbench.state.draftContent = user.content
      const sending = workbench.send()
      await flushPromises()
      const frameText = ({ event, data }: SavedFrame) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
      frames.slice(0, -1).forEach((frame) => stream.push(frameText(frame)))
      await flushPromises()

      expect(view.text()).toContain('核查')
      if (revised) expect(view.text()).toContain('修订')
      expect(workbench.publishedAnswer.value).toBeNull()
      expect(view.findAll('.ai-message__body')).toHaveLength(0)

      committed = true
      if (delivery === 'clean' || delivery === 'duplicate') stream.push(frameText(terminal))
      if (delivery === 'duplicate') stream.push(frameText(terminal))
      if (delivery === 'partial') stream.push('event: completed\ndata: {"run_id":')
      stream.close()
      if (delivery !== 'clean') {
        await flushPromises()
        expect(workbench.publishedAnswer.value).toBeNull()
        expect(view.findAll('.ai-message__body')).toHaveLength(0)
        expect(stub.callsTo(runPath).filter((call) => !call.url.endsWith('/stream'))).toHaveLength(1)
        authorityGate.resolve(authorityResponse)
      }
      await sending
      await flushPromises()
      expect(workbench.publishedAnswer.value?.body).toBe(delivery === 'clean' ? assistant.content : undefined)
      expect(view.findAll('.ai-message__body')).toHaveLength(1)
      const liveHtml = view.get('.ai-message__body').html()

      await workbench.reloadHistory()
      await flushPromises()
      expect(workbench.state.messages.filter((entry) => entry.role === 'assistant').map((entry) => entry.content)).toEqual([assistant.content])
      expect(view.findAll('.ai-message__body')).toHaveLength(1)
      expect(view.get('.ai-message__body').html()).toBe(liveHtml)
      expect(stub.callsTo(messagesPath).filter((call) => call.method === 'POST')).toHaveLength(1)
      expect(stub.callsTo('/stream')).toHaveLength(1)
    } finally {
      authorityGate.resolve(authorityResponse)
      uuid.mockRestore()
      stream.close()
      view.unmount()
      workbench.dispose()
    }
  })
})
