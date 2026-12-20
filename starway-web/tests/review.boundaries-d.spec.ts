import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import ElementPlus from 'element-plus'

import { createPinStore } from '@/pin/store'
import { pinKey } from '@/pin/usePin'
import { createSideStore } from '@/side/store'
import { sideKey } from '@/side/useSide'
import { parseSideInteraction, parseSideThread } from '@/api/side/parse'
import { createAiApi } from '@/api/ai/aiApi'
import { sessionKey } from '@/auth/useSession'
import { createWorkbench } from '@/workbench/store'
import { workbenchKey } from '@/workbench/useWorkbench'
import SidePanel from '@/components/ai/SidePanel.vue'
import PinBar from '@/components/ai/PinBar.vue'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import { courseHarness } from './helpers/courseFixtures'
import { conversation, conversationPage, message, messagePage } from './helpers/aiFixtures'
import {
  createDeferred,
  emptyResponse,
  errorResponse,
  jsonResponse,
  sseResponse,
} from './helpers/fetchStub'
import type { RecordedCall, StubHandler, StubResponse } from './helpers/fetchStub'
import {
  CONVERSATION_ID_D as C,
  CONVERSATION_ID_E as C2,
  SIDE_INTERACTION_ID,
  SIDE_REQUEST_ID,
  SIDE_THREAD_ID as T,
  SIDE_THREAD_ID_B as T2,
  createdSideInteraction,
  sideErrorFrame,
  sideInteraction,
  sideInteractionPage,
  sideRunObject,
  sideRunQuery,
  sideThread,
  pinResponse,
} from './helpers/sideFixtures'

const TP = `/api/v1/conversations/${C}/side-threads`
const IP = `/api/v1/side-threads/${T}/interactions`
const PP = `/api/v1/conversations/${C}/pin`
const PP2 = `/api/v1/conversations/${C2}/pin`
const RUNS = '/api/v1/agent-runs/'
const ITEM = `/api/v1/side-interactions/${SIDE_INTERACTION_ID}`
const empty = () => jsonResponse(sideInteractionPage([]))

function panel(store: ReturnType<typeof createSideStore>) {
  return mount(SidePanel, {
    global: { plugins: [ElementPlus], provide: { [sideKey as symbol]: store } },
  })
}

const echo = (call: RecordedCall): string => (call.body as { request_id: string }).request_id

describe('D1 认证周期：页面级单例必须跟着身份走', () => {
  it('登录推进代次后，旁路仍可用（不是从此永久失效）', async () => {
    let opens = 0
    const { session } = await courseHarness('student', {
      [TP]: () => {
        opens += 1
        return jsonResponse(sideThread(), 201)
      },
      [IP]: empty,
    })
    const side = createSideStore(session)
    await session.login('stu_alice', 'a-valid-looking-password')
    await side.openThreadFor(C, 'msg-anchor-1')
    expect(opens).toBe(1)
    expect(side.state.thread?.id).toBe(T)
  })

  it('代次一变就立刻清掉已接纳的私有内容（Pin 与旁路）', async () => {
    const { session } = await courseHarness('student', {
      [PP]: () => jsonResponse(pinResponse()),
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: () =>
        jsonResponse(sideInteractionPage([sideInteraction({ answer_content: 'OLD_PRIVATE' })])),
    })
    const pin = createPinStore(session)
    const side = createSideStore(session)
    await pin.loadFor(C)
    await side.openThreadFor(C, 'msg-anchor-1')
    expect(side.state.interactions).toHaveLength(1)
    expect(pin.state.pin).not.toBeNull()

    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    expect(side.state.interactions).toHaveLength(0)
    expect(side.state.thread).toBeNull()
    expect(side.state.open).toBe(false)
    expect(pin.state.pin).toBeNull()
    expect(pin.state.resolved).toBe(false)
  })

  it('退出后换账号：新账号能正常用，且看不到上一个账号的私有内容', async () => {
    const { session } = await courseHarness('student', {
      [PP]: () => jsonResponse(pinResponse()),
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: () =>
        jsonResponse(sideInteractionPage([sideInteraction({ answer_content: 'OLD_PRIVATE' })])),
    })
    const side = createSideStore(session)
    const pin = createPinStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    await pin.loadFor(C)

    await session.logout()
    await flushPromises()
    expect(side.state.interactions).toHaveLength(0)
    expect(pin.state.pin).toBeNull()

    await session.login('stu_alice', 'a-valid-looking-password')
    await side.openThreadFor(C, 'msg-anchor-1')
    await pin.loadFor(C)
    expect(side.state.thread?.id).toBe(T)
    expect(pin.state.resolved).toBe(true)
  })

  it('组件本地草稿与确认态按同一身份清理', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: empty,
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    const wrapper = panel(side)
    await flushPromises()
    const box = wrapper.find('.side-panel__composer textarea')
    await box.setValue('这条草稿属于上一个人')
    expect((box.element as HTMLTextAreaElement).value).toBe('这条草稿属于上一个人')

    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    await side.openThreadFor(C, 'msg-anchor-1')
    await flushPromises()
    const after = wrapper.find('.side-panel__composer textarea')
    expect((after.element as HTMLTextAreaElement).value).toBe('')
  })

  it('登录推进代次后，Pin 读与写都还发得出去（清理不等于停摆）', async () => {
    let puts = 0
    const { session } = await courseHarness('student', {
      [PP]: (call) => {
        if (call.method === 'PUT') {
          puts += 1
          // 真实服务端会把提交的 message_version 原样带回（夹具默认值是 2，必须回显）。
          const sent = call.body as { message_version: number }
          return jsonResponse(
            pinResponse({
              message_id: 'AFTER_LOGIN',
              message_version: sent.message_version,
              version: 1,
            }),
            201,
          )
        }
        return errorResponse(404, 'conversation_pin_not_found')
      },
    })
    const pin = createPinStore(session)
    await session.login('stu_alice', 'a-valid-looking-password')
    await pin.loadFor(C)
    expect(pin.canCreate).toBe(true)
    await pin.pinMessage({ messageId: 'AFTER_LOGIN', messageVersion: 1 })
    expect(puts).toBe(1)
    expect(pin.state.pin?.messageId).toBe('AFTER_LOGIN')
  })

  it('Pin 的二次确认态不跨身份延续', async () => {
    const state = reactive({
      pin: {
        messageId: 'msg-anchor-1',
        messageVersion: 2,
        version: 1,
        driftCount: 0,
        updatedAt: '2026-10-16T09:00:00Z',
      },
      resolved: true,
      loading: false,
      error: '',
      notice: '',
      conflict: false,
      unconfirmed: false,
      driftNotice: '',
      busy: false,
      identity: 0,
    })
    const wrapper = mount(PinBar, {
      props: { messages: [], state, canCreate: false },
      global: { plugins: [ElementPlus] },
    })
    const button = wrapper.findAll('button').find((item) => item.text().includes('解除固定'))
    await button?.trigger('click')
    expect(wrapper.text()).toContain('确认解除固定')

    state.identity = 1
    await flushPromises()
    expect(wrapper.text()).not.toContain('确认解除固定')
  })
})

describe('D2 归属票据：会话 / 锚点 / 面板 / 线程都要一起冻结', () => {
  it('同会话里，旧的锚点 A 的回执不能顶掉新的锚点 B', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [TP]: (call) =>
        (call.body as { anchor_message_id: string }).anchor_message_id === 'A'
          ? gate.promise
          : jsonResponse(sideThread({ id: T2, anchor_message_id: 'B' }), 201),
      '/interactions': empty,
    })
    const side = createSideStore(session)
    const old = side.openThreadFor(C, 'A')
    await flushPromises()
    await side.openThreadFor(C, 'B')
    gate.resolve(jsonResponse(sideThread({ anchor_message_id: 'A' }), 201))
    await old
    expect(side.state.thread?.id).toBe(T2)
    expect(side.state.thread?.anchorMessageId).toBe('B')
  })

  it('重开别的锚点后，迟到的权威核对不能把 A 的答案注入进来', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      '/interactions': empty,
      [RUNS]: () => gate.promise,
      [ITEM]: () =>
        jsonResponse(
          sideInteraction(
            { answer_content: 'OLD_A_ANSWER' },
            sideRunObject({ status: 'completed' }),
          ),
        ),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    side.state.activeRequestId = SIDE_REQUEST_ID
    const old = side.reconcile()
    await flushPromises()
    await side.reopenThread(parseSideThread(sideThread({ id: T2, anchor_message_id: 'B' })))
    gate.resolve(jsonResponse(sideRunQuery({ status: 'completed' })))
    await old
    expect(side.state.thread?.id).toBe(T2)
    expect(side.publishedAnswer).toBeNull()
    expect(side.state.interactions).toHaveLength(0)
  })

  it('同锚点 A→B→A：最后那次打开的结果才落地', async () => {
    const firstA = createDeferred<StubResponse>()
    let aCalls = 0
    const { session } = await courseHarness('student', {
      [TP]: (call) => {
        const anchor = (call.body as { anchor_message_id: string }).anchor_message_id
        if (anchor === 'B') {
          return jsonResponse(sideThread({ id: T2, anchor_message_id: 'B' }), 201)
        }
        aCalls += 1
        return aCalls === 1
          ? firstA.promise
          : jsonResponse(sideThread({ id: T, anchor_message_id: 'A' }), 201)
      },
      '/interactions': empty,
    })
    const side = createSideStore(session)
    const stale = side.openThreadFor(C, 'A')
    await flushPromises()
    await side.openThreadFor(C, 'B')
    await side.openThreadFor(C, 'A')
    firstA.resolve(jsonResponse(sideThread({ id: T2, anchor_message_id: 'A' }), 201))
    await stale
    // 第一次 A 返回的是另一条线程；它属于已经作废的那一代面板，不许落地。
    expect(side.state.thread?.id).toBe(T)
  })

  it('关闭面板后，晚到的创建回执不会偷偷开一条看不见的流', async () => {
    const gate = createDeferred<StubResponse>()
    let streams = 0
    let posted = ''
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: (call) => {
        if (call.method === 'GET') {
          return empty()
        }
        posted = (call.body as { request_id: string }).request_id
        return gate.promise
      },
      [RUNS]: (call) => {
        if (call.url.endsWith('/stream')) {
          streams += 1
        }
        return errorResponse(404, 'agent_run_not_found')
      },
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    const sending = side.send('合成旁路问题')
    await flushPromises()
    side.close()
    gate.resolve(jsonResponse(createdSideInteraction({}, {}, { request_id: posted }), 202))
    await sending
    expect(side.state.open).toBe(false)
    expect(streams).toBe(0)
  })

  it('旧线程的删除回执不写进新线程的状态', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      '/interactions': empty,
      // 这个片段比 '/interactions' 长，会优先命中：必须按方法分流，
      // 否则连「读这条线程的历史」也会被挂到 gate 上。
      [`/api/v1/side-threads/${T}`]: (call) => (call.method === 'DELETE' ? gate.promise : empty()),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    const deleting = side.deleteThread()
    await flushPromises()
    await side.reopenThread(
      parseSideThread(sideThread({ id: T2, anchor_message_id: 'B', conversation_id: C })),
    )
    gate.resolve(jsonResponse(sideThread({ id: T })))
    await deleting
    expect(side.state.thread?.id).toBe(T2)
    expect(side.state.notice).not.toContain('已删除')
  })
})

describe('D3 回执绑定与恢复入口', () => {
  it('错号回执：不起流、也不把编号当成自己的', async () => {
    let streams = 0
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: (call) =>
        call.method === 'GET'
          ? empty()
          : jsonResponse(createdSideInteraction({}, {}, { request_id: 'WRONG_REQUEST' }), 202),
      [RUNS]: (call) => {
        if (call.url.endsWith('/stream')) {
          streams += 1
        }
        return errorResponse(404, 'agent_run_not_found')
      },
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    await side.send('合成旁路问题')
    expect(streams).toBe(0)
    expect(side.state.activeRequestId).not.toBe('WRONG_REQUEST')
  })

  it('同族负例：错 mode / 错线程 / 错轮次线程都不许起流', async () => {
    const cases: Array<[string, StubHandler]> = [
      [
        'mode=main',
        (call) =>
          jsonResponse(
            createdSideInteraction({}, {}, { request_id: echo(call), mode: 'main' }),
            202,
          ),
      ],
      [
        '线程不是这条',
        (call) =>
          jsonResponse(createdSideInteraction({ id: T2 }, {}, { request_id: echo(call) }), 202),
      ],
      [
        '轮次不属于这条线程',
        (call) =>
          jsonResponse(
            createdSideInteraction({}, { side_thread_id: T2 }, { request_id: echo(call) }),
            202,
          ),
      ],
    ]
    for (const [name, handler] of cases) {
      let streams = 0
      const { session } = await courseHarness('student', {
        [TP]: () => jsonResponse(sideThread(), 201),
        [IP]: (call) => (call.method === 'GET' ? empty() : handler(call)),
        [RUNS]: (call) => {
          if (call.url.endsWith('/stream')) {
            streams += 1
          }
          return errorResponse(404, 'agent_run_not_found')
        },
      })
      const side = createSideStore(session)
      await side.openThreadFor(C, 'msg-anchor-1')
      await side.send('合成旁路问题')
      expect(streams, name).toBe(0)
      expect(side.publishedAnswer, name).toBeNull()
    }
  })

  it('没有 interaction.id 时，恢复入口在历史列表之外仍然可用', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: (call) => (call.method === 'GET' ? empty() : errorResponse(503, 'internal_error')),
      [RUNS]: () => errorResponse(404, 'agent_run_not_found'),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    await side.send('合成旁路问题')
    expect(side.state.unresolved).toBe(true)
    expect(side.state.activeInteractionId).toBeNull()
    const wrapper = panel(side)
    await flushPromises()
    const recovery = wrapper.findAll('button').find((b) => b.text().includes('重新查询状态'))
    expect(recovery?.exists()).toBe(true)
    expect(recovery?.attributes('disabled')).toBeUndefined()
    expect(wrapper.text()).toContain('同号重放这次')
  })

  it('同号重放真的复用冻结编号（不换号）', async () => {
    const posted: string[] = []
    let failFirst = true
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: (call) => {
        if (call.method === 'GET') {
          return empty()
        }
        const id = (call.body as { request_id: string }).request_id
        posted.push(id)
        if (failFirst) {
          failFirst = false
          return errorResponse(503, 'internal_error')
        }
        return jsonResponse(
          createdSideInteraction({}, { id: SIDE_INTERACTION_ID }, { request_id: id }),
          202,
        )
      },
      [RUNS]: (call) =>
        call.url.endsWith('/stream')
          ? sseResponse([
              // 用错误终帧收口：本用例只关心「重放复用了同一个编号」，
              // 不必再铺一套权威核对的路由。
              sideErrorFrame('internal_error', true, call.url.split('/').at(-2) as string),
            ])
          : errorResponse(404, 'agent_run_not_found'),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    await side.send('合成旁路问题')
    await side.replayFrozen()
    expect(posted).toHaveLength(2)
    expect(posted[1]).toBe(posted[0])
  })

  it('失败终态的重试按钮是启用的', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: empty,
      [RUNS]: () => jsonResponse(sideRunQuery({ status: 'failed' })),
      [ITEM]: () => jsonResponse(sideInteraction({}, sideRunObject({ status: 'failed' }))),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    side.state.activeRequestId = SIDE_REQUEST_ID
    await side.reconcile()
    expect(side.state.canRetry).toBe(true)
    const wrapper = panel(side)
    await flushPromises()
    const retry = wrapper.findAll('button').find((b) => b.text().includes('重试这次'))
    expect(retry?.exists()).toBe(true)
    expect(retry?.attributes('disabled')).toBeUndefined()
  })

  it('本地明确拒绝时保留输入框内容（不假装已提交）', async () => {
    let posts = 0
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: (call) => {
        if (call.method === 'GET') {
          return empty()
        }
        posts += 1
        return errorResponse(503, 'internal_error')
      },
      [RUNS]: () => errorResponse(404, 'agent_run_not_found'),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    const wrapper = panel(side)
    await flushPromises()
    const tooLong = 'x'.repeat(5001)
    await wrapper.find('.side-panel__composer textarea').setValue(tooLong)
    const send = wrapper.findAll('button').find((b) => b.text().trim() === '追问')
    await send?.trigger('click')
    await flushPromises()
    expect(posts).toBe(0)
    expect(
      (wrapper.find('.side-panel__composer textarea').element as HTMLTextAreaElement).value,
    ).toBe(tooLong)
    expect(side.state.error).toContain('最多')
  })
})

describe('D4 发布判据：必须是这次请求自己的运行完成', () => {
  it('原请求运行失败时，不能把这一轮别的运行答案当成它的成功', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: empty,
      [RUNS]: () => jsonResponse(sideRunQuery({ status: 'failed' })),
      [ITEM]: () =>
        jsonResponse(
          sideInteraction(
            { answer_content: 'NEW_RUN_ANSWER' },
            sideRunObject({ request_id: 'OTHER_RUN', status: 'completed' }),
          ),
        ),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    side.state.activeRequestId = SIDE_REQUEST_ID
    await side.reconcile()
    expect(side.publishedAnswer).toBeNull()
    expect(side.state.unresolved).toBe(true)
  })

  it('正例对照：本次运行完成且关联一致时发布；latest_run 缺席无法证伪也发布', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: empty,
      [RUNS]: () => jsonResponse(sideRunQuery({ status: 'completed' })),
      [ITEM]: () => jsonResponse(sideInteraction({ answer_content: '本次答案' })),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    side.state.activeRequestId = SIDE_REQUEST_ID
    await side.reconcile()
    expect(side.publishedAnswer).toBe('本次答案')
  })
})

describe('D5 Pin 的操作代次与写入准入', () => {
  it('A-B-A 之后，旧 A 的写回执不能覆盖最新读到的 Pin', async () => {
    const gate = createDeferred<StubResponse>()
    let aReads = 0
    const { session } = await courseHarness('student', {
      [PP]: (call) =>
        call.method === 'PUT'
          ? gate.promise
          : jsonResponse(pinResponse({ version: ++aReads === 1 ? 1 : 9, message_id: 'LATEST_A' })),
      [PP2]: () => errorResponse(404, 'conversation_pin_not_found'),
    })
    const pin = createPinStore(session)
    await pin.loadFor(C)
    const old = pin.pinMessage({ messageId: 'OLD_A', messageVersion: 1 })
    await flushPromises()
    await pin.loadFor(C2)
    await pin.loadFor(C)
    expect(pin.state.pin?.version).toBe(9)
    gate.resolve(jsonResponse(pinResponse({ version: 2, message_id: 'OLD_A' })))
    await old
    expect(pin.state.pin?.messageId).toBe('LATEST_A')
    expect(pin.state.pin?.version).toBe(9)
  })

  it('同一意图在途时不再发第二次写', async () => {
    const gate = createDeferred<StubResponse>()
    let puts = 0
    const { session } = await courseHarness('student', {
      [PP]: (call) => {
        if (call.method === 'GET') {
          return errorResponse(404, 'conversation_pin_not_found')
        }
        puts += 1
        return gate.promise
      },
    })
    const pin = createPinStore(session)
    await pin.loadFor(C)
    const first = pin.pinMessage({ messageId: 'A', messageVersion: 1 })
    const second = pin.pinMessage({ messageId: 'A', messageVersion: 1 })
    await flushPromises()
    gate.resolve(jsonResponse(pinResponse(), 201))
    await Promise.all([first, second])
    expect(puts).toBe(1)
  })

  it('409 之后必须先显式重读，才允许再写（重读后可以再写）', async () => {
    let puts = 0
    const { session } = await courseHarness('student', {
      [PP]: (call) => {
        if (call.method === 'GET') {
          return jsonResponse(pinResponse({ version: 1 }))
        }
        puts += 1
        return puts === 1
          ? errorResponse(409, 'conversation_pin_version_conflict')
          : jsonResponse(pinResponse({ version: 2, message_id: 'TARGET' }), 200)
      },
    })
    const pin = createPinStore(session)
    await pin.loadFor(C)
    await pin.pinMessage({ messageId: 'TARGET', messageVersion: 1 })
    expect(pin.state.conflict).toBe(true)
    // 冲突未解决前，重复点击不再发写
    await pin.pinMessage({ messageId: 'TARGET', messageVersion: 1 })
    expect(puts).toBe(1)
    // 显式重读后才重新放行
    await pin.resolveConflict()
    expect(pin.state.conflict).toBe(false)
    await pin.pinMessage({ messageId: 'TARGET', messageVersion: 2 })
    expect(puts).toBe(2)
    expect(pin.state.pin?.version).toBe(2)
  })

  it('坏成功回执（固定的不是这条消息）按未确认处理，不冒充成功', async () => {
    const { session } = await courseHarness('student', {
      [PP]: (call) =>
        call.method === 'GET'
          ? errorResponse(404, 'conversation_pin_not_found')
          : jsonResponse(pinResponse({ message_id: 'OTHER_MESSAGE' }), 201),
    })
    const pin = createPinStore(session)
    await pin.loadFor(C)
    await pin.pinMessage({ messageId: 'TARGET', messageVersion: 1 })
    expect(pin.state.unconfirmed).toBe(true)
    expect(pin.state.notice).not.toContain('已固定')
    expect(pin.state.pin).toBeNull()
  })

  it('换会话后，旧会话的写回执不写进新会话', async () => {
    const gate = createDeferred<StubResponse>()
    const { session } = await courseHarness('student', {
      [PP]: (call) =>
        call.method === 'GET' ? jsonResponse(pinResponse({ version: 1 })) : gate.promise,
      [PP2]: () => errorResponse(404, 'conversation_pin_not_found'),
    })
    const pin = createPinStore(session)
    await pin.loadFor(C)
    const old = pin.pinMessage({ messageId: 'OLD_A', messageVersion: 1 })
    await flushPromises()
    await pin.loadFor(C2)
    gate.resolve(jsonResponse(pinResponse({ message_id: 'OLD_A' }), 201))
    await old
    expect(pin.state.pin).toBeNull()
    expect(pin.canCreate).toBe(true)
    expect(pin.state.notice).not.toContain('已固定')
  })

  it('正例对照：无 Pin 时用 0 创建、有 Pin 时用 Pin 的版本替换、204 解除', async () => {
    let puts = 0
    const { session } = await courseHarness('student', {
      [PP]: (call) => {
        if (call.method === 'GET') {
          return errorResponse(404, 'conversation_pin_not_found')
        }
        if (call.method === 'DELETE') {
          return emptyResponse(204)
        }
        puts += 1
        // 回显提交的 message_version（真实服务端就是这么回的）。
        const sent = call.body as { message_version: number }
        return jsonResponse(
          pinResponse({ message_id: 'FIRST', message_version: sent.message_version, version: 1 }),
          201,
        )
      },
    })
    const pin = createPinStore(session)
    await pin.loadFor(C)
    expect(pin.canCreate).toBe(true)
    await pin.pinMessage({ messageId: 'FIRST', messageVersion: 3 })
    expect(puts).toBe(1)
    expect(pin.state.pin?.messageId).toBe('FIRST')
    expect(pin.state.notice).toContain('已固定')
    await pin.release()
    expect(pin.state.pin).toBeNull()
    expect(pin.state.notice).toContain('已解除')
  })
})

describe('D6 分页与线程入口闭环', () => {
  it('正对照（整链）：真实工作台组件里点一次「固定为上下文」，只发一次写并落到 Pin', async () => {
    const gate = createDeferred<StubResponse>()
    let puts = 0
    const { session } = await courseHarness('student', {
      [PP]: (call) => {
        if (call.method === 'GET') {
          return errorResponse(404, 'conversation_pin_not_found')
        }
        puts += 1
        if (puts > 1) {
          return errorResponse(409, 'conversation_pin_version_conflict')
        }
        const sent = call.body as { message_id: string; message_version: number }
        return jsonResponse(
          pinResponse({ message_id: sent.message_id, message_version: sent.message_version }),
          201,
        )
      },
      [`/api/v1/conversations/${C}/messages`]: () =>
        messagePage([
          message({
            id: 'ELIGIBLE',
            conversation_id: C,
            role: 'assistant',
            content: 'SYNTHETIC',
            version: 1,
          }),
        ]),
      '/api/v1/conversations': () => conversationPage([conversation({ id: C })]),
    })
    const pin = createPinStore(session)
    const side = createSideStore(session)
    const workbench = createWorkbench(session, createAiApi(session))
    workbench.mount()
    await workbench.loadConversations(true)
    await workbench.selectConversation(C)
    const wrapper = mount(AiWorkbenchView, {
      global: {
        plugins: [ElementPlus],
        provide: {
          [sessionKey as symbol]: session,
          [workbenchKey as symbol]: workbench,
          [pinKey as symbol]: pin,
          [sideKey as symbol]: side,
        },
      },
    })
    await flushPromises()
    expect(pin.state.resolved).toBe(true)
    const button = wrapper.findAll('button').find((item) => item.text() === '固定为上下文')
    expect(button?.exists()).toBe(true)
    expect(button?.attributes('disabled')).toBeUndefined()
    await button?.trigger('click')
    await button?.trigger('click')
    await flushPromises()
    expect(puts).toBe(1)
    gate.resolve(jsonResponse(pinResponse()))
    await flushPromises()
    expect(pin.state.pin?.messageId).toBe('ELIGIBLE')
    expect(pin.state.notice).toContain('已固定')
  })

  it('加载更早之后，已经显示过的更新一轮仍在', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: (call) =>
        call.url.includes('offset=20')
          ? jsonResponse(
              sideInteractionPage([sideInteraction({ id: 'OLDER', turn_number: 1 })], {
                has_more: false,
                total: 21,
                offset: 20,
              }),
            )
          : jsonResponse(
              sideInteractionPage([sideInteraction({ id: 'NEWER', turn_number: 21 })], {
                has_more: true,
                total: 21,
              }),
            ),
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    await side.loadMoreHistory()
    expect(side.state.interactions.map((item) => item.id)).toEqual(['OLDER', 'NEWER'])
    expect(side.hasNewerHistory).toBe(true)
    await side.loadNewerHistory()
    expect(side.state.interactions.map((item) => item.id)).toEqual(['OLDER', 'NEWER'])
  })

  it('线程列表是可达的最小入口：能读、能切', async () => {
    const { session } = await courseHarness('student', {
      [TP]: (call) =>
        call.method === 'GET'
          ? jsonResponse({
              items: [sideThread({ id: T2 })],
              limit: 20,
              offset: 0,
              total: 1,
              has_more: false,
            })
          : jsonResponse(sideThread(), 201),
      [IP]: empty,
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    await side.loadThreads()
    expect(side.state.threads.map((item) => item.id)).toEqual([T2])
    const wrapper = panel(side)
    await flushPromises()
    expect(wrapper.text()).toContain('这条会话的线程列表')
  })

  it('新权威追问接纳后，显示已载入数量而不是旧分页快照的总数', async () => {
    const { session } = await courseHarness('student', {
      [TP]: () => jsonResponse(sideThread(), 201),
      [IP]: empty,
    })
    const side = createSideStore(session)
    await side.openThreadFor(C, 'msg-anchor-1')
    const wrapper = panel(side)
    // 当前运行读回了新轮次，但最近一次历史列表仍然是创建前的空快照。
    side.state.interactions = [parseSideInteraction(sideInteraction())]
    expect(side.state.historyTotal).toBe(0)
    await flushPromises()
    expect(wrapper.text()).toContain('已载入 1 条追问。')
    expect(wrapper.text()).not.toContain('共 0 条追问。')
    wrapper.unmount()
    side.dispose()
  })
})
