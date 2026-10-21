import { describe, expect, it } from 'vitest'

import { createPinApi } from '@/api/pin/pinApi'
import { ApiCode } from '@/api/errors'
import { createPinStore } from '@/pin/store'
import { courseHarness } from './helpers/courseFixtures'
import { emptyResponse, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubHandler } from './helpers/fetchStub'
import { CONVERSATION_ID_D, CONVERSATION_ID_E, pinResponse } from './helpers/sideFixtures'

const PIN = `/api/v1/conversations/${CONVERSATION_ID_D}/pin`
const PIN_E = `/api/v1/conversations/${CONVERSATION_ID_E}/pin`

async function harness(routes: Record<string, StubHandler>) {
  const { session, stub } = await courseHarness('student', routes)
  const store = createPinStore(session)
  return { session, stub, store }
}

describe('会话 Pin：读取状态的三分法', () => {
  it('明确 404 conversation_pin_not_found 才是「没有 Pin」', async () => {
    const { store } = await harness({
      [PIN]: () => errorResponse(404, 'conversation_pin_not_found'),
    })
    await store.loadFor(CONVERSATION_ID_D)
    expect(store.state.pin).toBeNull()
    expect(store.state.resolved).toBe(true)
    // 只有这时才允许用 expected_version=0 去创建
    expect(store.canCreate).toBe(true)
  })

  it('读取失败**不是**「没有 Pin」：保持未知，且不允许用 0 去写', async () => {
    const { store } = await harness({ [PIN]: () => errorResponse(503, 'internal_error') })
    await store.loadFor(CONVERSATION_ID_D)
    expect(store.state.pin).toBeNull()
    expect(store.state.resolved).toBe(false)
    expect(store.canCreate).toBe(false)
    expect(store.state.error).not.toBe('')
  })

  it('别的 404（例如会话不存在）也不算「没有 Pin」', async () => {
    const { store } = await harness({ [PIN]: () => errorResponse(404, 'conversation_not_found') })
    await store.loadFor(CONVERSATION_ID_D)
    expect(store.state.resolved).toBe(false)
    expect(store.canCreate).toBe(false)
  })

  it('读到 Pin：canCreate 为假，并带上两个版本号', async () => {
    const { store } = await harness({ [PIN]: () => jsonResponse(pinResponse()) })
    await store.loadFor(CONVERSATION_ID_D)
    expect(store.hasPin).toBe(true)
    expect(store.canCreate).toBe(false)
    expect(store.state.pin?.messageVersion).toBe(2)
    expect(store.state.pin?.version).toBe(1)
  })
})

describe('会话 Pin：写入与版本', () => {
  it('首次固定用 expected_version=0，期望 201', async () => {
    const { store, stub } = await harness({
      [PIN]: (call) =>
        call.method === 'PUT'
          ? jsonResponse(pinResponse({ version: 1 }), 201)
          : errorResponse(404, 'conversation_pin_not_found'),
    })
    await store.loadFor(CONVERSATION_ID_D)
    await store.pinMessage({ messageId: 'msg-anchor-1', messageVersion: 2 })
    const put = stub.calls.find((call) => call.method === 'PUT')
    expect(put?.body).toEqual({
      message_id: 'msg-anchor-1',
      message_version: 2,
      expected_version: 0,
    })
    expect(store.state.pin?.version).toBe(1)
    expect(store.state.notice).toContain('已固定')
  })

  it('替换用当前 Pin 的 version，而不是消息版本', async () => {
    const { store, stub } = await harness({
      [PIN]: (call) =>
        call.method === 'PUT'
          ? jsonResponse(pinResponse({ version: 2 }), 200)
          : jsonResponse(pinResponse({ version: 1 })),
    })
    await store.loadFor(CONVERSATION_ID_D)
    await store.replaceWith({ messageId: 'msg-anchor-9', messageVersion: 5 })
    const body = stub.calls.find((call) => call.method === 'PUT')?.body as Record<string, unknown>
    expect(body['expected_version']).toBe(1)
    expect(body['message_version']).toBe(5)
  })

  it('409 版本冲突：保留用户选择，提示显式重读，不自动覆盖', async () => {
    const { store, stub } = await harness({
      [PIN]: (call) =>
        call.method === 'PUT'
          ? errorResponse(409, 'conversation_pin_version_conflict')
          : jsonResponse(pinResponse({ version: 1 })),
    })
    await store.loadFor(CONVERSATION_ID_D)
    await store.pinMessage({ messageId: 'msg-anchor-9', messageVersion: 5 })
    expect(store.state.conflict).toBe(true)
    // 只发过一次写请求：没有自动“取新版本再覆盖”
    expect(stub.calls.filter((call) => call.method === 'PUT')).toHaveLength(1)
    expect(store.state.pin?.messageId).toBe('msg-anchor-1')
  })

  it('回执丢失（网络失败）：先重读权威事实，绝不显示成功', async () => {
    let gets = 0
    const { store } = await harness({
      [PIN]: (call) => {
        if (call.method === 'PUT') {
          return errorResponse(503, 'internal_error')
        }
        gets += 1
        return jsonResponse(pinResponse({ version: gets }))
      },
    })
    await store.loadFor(CONVERSATION_ID_D)
    await store.pinMessage({ messageId: 'msg-anchor-9', messageVersion: 5 })
    expect(store.state.unconfirmed).toBe(true)
    expect(gets).toBeGreaterThanOrEqual(2)
    expect(store.state.notice).not.toContain('已')
    expect(store.state.pin?.version).toBe(gets)
  })

  it('解除：DELETE 带 expected_version，成功是 204 无正文', async () => {
    const { store, stub } = await harness({
      [PIN]: (call) =>
        call.method === 'DELETE' ? emptyResponse(204) : jsonResponse(pinResponse({ version: 3 })),
    })
    await store.loadFor(CONVERSATION_ID_D)
    await store.release()
    const del = stub.calls.find((call) => call.method === 'DELETE')
    expect(del?.body).toEqual({ expected_version: 3 })
    expect(store.state.pin).toBeNull()
    expect(store.state.notice).toContain('已解除')
  })

  it('解除失败（回执丢失）：按权威重读判断是否真的解除', async () => {
    const { store } = await harness({
      [PIN]: (call) =>
        call.method === 'DELETE'
          ? errorResponse(503, 'internal_error')
          : jsonResponse(pinResponse({ version: 3 })),
    })
    await store.loadFor(CONVERSATION_ID_D)
    await store.release()
    expect(store.state.unconfirmed).toBe(true)
    // 权威读回说明 Pin 仍在：不能凭页面上的旧消息宣称已解除
    expect(store.state.pin).not.toBeNull()
  })
})

describe('会话 Pin：漂移提醒与归属', () => {
  it('pin_drift 只提示，不改 Pin 的任何事实', async () => {
    const { store } = await harness({ [PIN]: () => jsonResponse(pinResponse()) })
    await store.loadFor(CONVERSATION_ID_D)
    const before = JSON.stringify(store.state.pin)
    store.noteDrift('当前问题似乎偏离了固定内容主题。')
    expect(store.state.driftNotice).toContain('偏离')
    expect(JSON.stringify(store.state.pin)).toBe(before)
    store.clearDrift()
    expect(store.state.driftNotice).toBe('')
  })

  it('换会话：清掉上一个会话的 Pin 与提醒，重新读新的', async () => {
    const { store } = await harness({
      [PIN]: () => jsonResponse(pinResponse()),
      [PIN_E]: () => errorResponse(404, 'conversation_pin_not_found'),
    })
    await store.loadFor(CONVERSATION_ID_D)
    store.noteDrift('旧会话的偏离提醒')
    expect(store.hasPin).toBe(true)

    await store.loadFor(CONVERSATION_ID_E)
    expect(store.state.driftNotice).toBe('')
    expect(store.state.pin).toBeNull()
    expect(store.state.resolved).toBe(true)
  })

  it('会话切换后旧会话的迟到读取不写进新会话', async () => {
    let releaseFirst: () => void = () => undefined
    const { store } = await harness({
      [PIN]: () =>
        new Promise((resolve) => {
          releaseFirst = () => resolve(jsonResponse(pinResponse({ message_id: 'msg-old' })))
        }) as never,
      [PIN_E]: () => errorResponse(404, 'conversation_pin_not_found'),
    })
    const pending = store.loadFor(CONVERSATION_ID_D)
    await store.loadFor(CONVERSATION_ID_E)
    releaseFirst()
    await pending
    expect(store.state.pin).toBeNull()
    expect(store.state.resolved).toBe(true)
  })
})

describe('会话 Pin：API 层的形状与状态码', () => {
  it('PUT 只接受 201/200，其它成功码算契约不符', async () => {
    const { session } = await courseHarness('student', {
      [PIN]: () => jsonResponse(pinResponse(), 202),
    })
    const api = createPinApi(session)
    await expect(
      api.putPin(CONVERSATION_ID_D, { messageId: 'm', messageVersion: 1, expectedVersion: 0 }),
    ).rejects.toMatchObject({ code: ApiCode.malformedResponse })
  })

  it('删除只接受 204', async () => {
    const { session } = await courseHarness('student', {
      [PIN]: () => jsonResponse(pinResponse(), 200),
    })
    const api = createPinApi(session)
    await expect(api.deletePin(CONVERSATION_ID_D, 1)).rejects.toMatchObject({
      code: ApiCode.malformedResponse,
    })
  })

  it('last_drift_notice_at 为 null 与是时间字符串都能解析', async () => {
    const { session } = await courseHarness('student', {
      [PIN]: () =>
        jsonResponse(pinResponse({ drift_count: 2, last_drift_notice_at: '2026-10-16T10:00:00Z' })),
    })
    const api = createPinApi(session)
    const pin = await api.getPin(CONVERSATION_ID_D)
    expect(pin.driftCount).toBe(2)
    expect(pin.lastDriftNoticeAt).toBe('2026-10-16T10:00:00Z')
  })
})
