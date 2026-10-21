import { describe, expect, it, vi } from 'vitest'
import { createHash } from 'node:crypto'

// 从批次 C 第三次复核（.claude/frontend-batch-c-review-20261016）迁入的窄修用例：
// 读状态归属（过期读取不得替新选择开门）与操作票据结算（A→B→A 不混淆）。
// 全部使用合成请求与确定性屏障：不登录、不连数据库、不访问外部服务。
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createRouter, createMemoryHistory } from 'vue-router'
import CourseLearnView from '@/views/CourseLearnView.vue'
import { sessionKey } from '@/auth/useSession'
import { httpDownload } from '@/api/http'
import {
  courseHarness,
  course,
  lesson,
  lessonList,
  lessonProgress,
  COURSE_ID,
  LESSON_ID,
} from './helpers/courseFixtures'
import { createPendingRegistry } from '@/courses/pendingOps'
import { createDeferred, jsonResponse, errorResponse } from './helpers/fetchStub'
import type { StubHandler, StubResponse } from './helpers/fetchStub'

const B = '11111111-1111-4111-8111-111111111119'
const COURSE = `/api/v1/courses/${COURSE_ID}`
async function learn(first: StubHandler, second: StubHandler) {
  const { session, stub } = await courseHarness('student', {
    [`${COURSE}/assignments`]: () => jsonResponse({ items: [], limit: 20, offset: 0 }),
    [`${COURSE}/lessons`]: () =>
      jsonResponse(
        lessonList([lesson({ title: 'A' }), lesson({ id: B, title: 'B', position: 2 })]),
      ),
    [COURSE]: () => jsonResponse(course({ status: 'published' })),
    [`/api/v1/lessons/${LESSON_ID}/progress`]: first,
    [`/api/v1/lessons/${B}/progress`]: second,
  })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/app/my-courses/:courseId', component: CourseLearnView }],
  })
  await router.push(`/app/my-courses/${COURSE_ID}`)
  await router.isReady()
  const wrapper = mount(CourseLearnView, {
    global: { plugins: [ElementPlus, router], provide: { [sessionKey as symbol]: session } },
  })
  await flushPromises()
  return { wrapper, stub }
}

/** 读输入框当前值：`.element` 是 VueNode<Element>，按正式类型收窄而不是用 any。 */
function inputValue(
  wrapper: { find: (selector: string) => { element: unknown } },
  selector: string,
): string {
  const node = wrapper.find(selector).element
  return node instanceof HTMLInputElement ? node.value : ''
}

describe('批次 C 第三次复核：读状态归属与操作票据结算', () => {
  it('C2: a discarded old read must not mark the still-unread new lesson ready', async () => {
    const old = createDeferred<StubResponse>()
    const current = createDeferred<StubResponse>()
    const { wrapper, stub } = await learn(
      () => old.promise,
      (c) =>
        c.method === 'GET'
          ? current.promise
          : jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 0 })),
    )
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    const before = wrapper.findAll('button').find((x) => x.text() === '保存进度')!
    expect(before.attributes('disabled')).not.toBeUndefined()
    old.resolve(jsonResponse(lessonProgress({ progress_seconds: 10 })))
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((x) => x.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    const prematureWrites = stub.calls.filter((x) => x.method === 'PUT' && x.url.includes(B)).length
    current.resolve(jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 20 })))
    await flushPromises()
    expect(prematureWrites).toBe(0)
  })

  it('C2: A-to-B-to-A must not let old A finally clear a newer A operation', async () => {
    const aOld = createDeferred<StubResponse>()
    const aNew = createDeferred<StubResponse>()
    const bPending = createDeferred<StubResponse>()
    let aWrites = 0
    const { wrapper } = await learn(
      (c) => {
        if (c.method === 'GET') return jsonResponse(lessonProgress({ progress_seconds: 10 }))
        aWrites += 1
        return aWrites === 1 ? aOld.promise : aNew.promise
      },
      (c) =>
        c.method === 'GET'
          ? jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 20 }))
          : bPending.promise,
    )
    const save = () => wrapper.findAll('button').find((x) => x.text() === '保存进度')!
    await save().trigger('click')
    await flushPromises()
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    await save().trigger('click')
    await flushPromises()
    await wrapper.findAll('button.lesson-list__btn')[0]!.trigger('click')
    await flushPromises()
    // Either keep the original A operation pending, or permit a new A generation;
    // both designs are valid, but a still-running new A cannot be cleared by old A.
    const blockedOld = save().attributes('disabled') !== undefined
    if (!blockedOld) {
      await save().trigger('click')
      await flushPromises()
    }
    const newStarted = aWrites === 2
    aOld.resolve(jsonResponse(lessonProgress({ progress_seconds: 11 })))
    await flushPromises()
    const prematurelyEnabled = newStarted && save().attributes('disabled') === undefined
    bPending.resolve(jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 21 })))
    aNew.resolve(jsonResponse(lessonProgress({ progress_seconds: 12 })))
    await flushPromises()
    expect(blockedOld || newStarted).toBe(true)
    expect(prematurelyEnabled).toBe(false)
  })

  it.each(['unavailable', 'throws'] as const)(
    'C6: registered digest is not silently bypassed when WebCrypto %s',
    async (failure) => {
      const original = '{"answer":"ORIGINAL"}'
      const changed = '{"answer":"TAMPERED"}'
      expect(changed.length).toBe(original.length)
      const expected = createHash('sha256').update(original).digest('hex')
      const bytes = new TextEncoder().encode(changed)
      vi.stubGlobal('crypto', {
        subtle:
          failure === 'unavailable'
            ? undefined
            : {
                digest: async () => {
                  throw new Error('synthetic digest failure')
                },
              },
      })
      vi.stubGlobal(
        'fetch',
        vi.fn(
          async () =>
            new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
        ),
      )
      let silentlyAccepted = false
      try {
        await httpDownload('/api/v1/submission-attachments/synthetic/download', {
          expected: { sizeBytes: bytes.length, contentType: 'application/json', sha256: expected },
        })
        silentlyAccepted = true
      } catch {
        /* controlled verification failure is expected */
      }
      expect(silentlyAccepted).toBe(false)
    },
  )

  it('control: a verified JSON source file containing code remains downloadable', async () => {
    const bytes = new TextEncoder().encode('{"code":"synthetic-source"}')
    const hash = createHash('sha256').update(bytes).digest('hex')
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    expect(
      (
        await httpDownload('/api/v1/submission-attachments/synthetic/download', {
          expected: { sizeBytes: bytes.length, contentType: 'application/json', sha256: hash },
        })
      ).byteLength,
    ).toBe(bytes.length)
  })

  it('control: after the current lesson own read settles, its save is usable', async () => {
    const { wrapper } = await learn(
      () => jsonResponse(lessonProgress({ progress_seconds: 10 })),
      () => jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 20 })),
    )
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    expect(inputValue(wrapper, 'input[placeholder="例如 300"]')).toBe('20')
    expect(
      wrapper
        .findAll('button')
        .find((x) => x.text() === '保存进度')!
        .attributes('disabled'),
    ).toBeUndefined()
  })
})

describe('批次 C 第三次复核：同族对照与后续动作', () => {
  it('C2：旧读取「明确无记录(404)」也不能替新选择开门', async () => {
    const oldRead = createDeferred<StubResponse>()
    const currentRead = createDeferred<StubResponse>()
    const { wrapper, stub } = await learn(
      () => oldRead.promise,
      (c) =>
        c.method === 'GET'
          ? currentRead.promise
          : jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 0 })),
    )
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    // 旧课时返回“没有记录”（权威 404）：它属于旧选择，不能替 B 开门
    oldRead.resolve(errorResponse(404, 'lesson_progress_not_found'))
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((x) => x.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PUT' && c.url.includes(B))).toHaveLength(0)
    // B 自己的权威结论（这里是“无记录”）到达后正常开放
    currentRead.resolve(errorResponse(404, 'lesson_progress_not_found'))
    await flushPromises()
    expect(wrapper.text()).toContain('尚无进度记录')
    expect(
      wrapper
        .findAll('button')
        .find((x) => x.text() === '保存进度')!
        .attributes('disabled'),
    ).toBeUndefined()
    await wrapper
      .findAll('button')
      .find((x) => x.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PUT' && c.url.includes(B))).toHaveLength(1)
  })

  it('C2：旧读取「失败」也不能替新选择开门或关门', async () => {
    const oldRead = createDeferred<StubResponse>()
    const { wrapper, stub } = await learn(
      () => oldRead.promise,
      () => jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 20 })),
    )
    await wrapper.findAll('button.lesson-list__btn')[1]!.trigger('click')
    await flushPromises()
    oldRead.resolve(errorResponse(500, 'internal_error'))
    await flushPromises()
    // B 自己已经读到权威值：旧失败不该影响它
    expect(wrapper.text()).not.toContain('进度读取失败')
    expect(
      wrapper
        .findAll('button')
        .find((x) => x.text() === '保存进度')!
        .attributes('disabled'),
    ).toBeUndefined()
    await wrapper
      .findAll('button')
      .find((x) => x.text() === '保存进度')!
      .trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'PUT' && c.url.includes(B))).toHaveLength(1)
  })

  it('C2：同键的旧操作结算后，同键的新操作仍保持禁用直到自己结算', async () => {
    const first = createDeferred<StubResponse>()
    const second = createDeferred<StubResponse>()
    let writes = 0
    const { wrapper } = await learn(
      (c) => {
        if (c.method === 'GET') return jsonResponse(lessonProgress({ progress_seconds: 10 }))
        writes += 1
        return writes === 1 ? first.promise : second.promise
      },
      () => jsonResponse(lessonProgress({ lesson_id: B, progress_seconds: 20 })),
    )
    const save = () => wrapper.findAll('button').find((x) => x.text() === '保存进度')!
    await save().trigger('click')
    await flushPromises()
    // 同一课时上再点一次（第二张票）
    await save().trigger('click')
    await flushPromises()
    expect(writes).toBe(1)
    // 第一张票结算后，第二张（若已开始）不能被误解锁
    first.resolve(jsonResponse(lessonProgress({ progress_seconds: 11 })))
    await flushPromises()
    const stillPending = writes === 2 ? save().attributes('disabled') !== undefined : true
    expect(stillPending).toBe(true)
    second.resolve(jsonResponse(lessonProgress({ progress_seconds: 12 })))
    await flushPromises()
    expect(save().attributes('disabled')).toBeUndefined()
  })

  it('C6 对照：没有登记摘要时，长度相符的普通文件仍按原样接受', async () => {
    const bytes = new TextEncoder().encode('{"ok":true}')
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    const result = await httpDownload('/x/download', {
      expected: { sizeBytes: bytes.length, contentType: 'application/json' },
    })
    expect(result.byteLength).toBe(bytes.length)
    vi.unstubAllGlobals()
  })

  it('C6：无法校验摘要时给出的是**可识别**的受控错误（不是静默成功）', async () => {
    const bytes = new TextEncoder().encode('{"answer":"TAMPERED"}')
    vi.stubGlobal('crypto', { subtle: undefined })
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(bytes, { status: 200, headers: { 'Content-Type': 'application/json' } }),
      ),
    )
    const error = await httpDownload('/x/download', {
      expected: {
        sizeBytes: bytes.length,
        contentType: 'application/json',
        sha256: 'a'.repeat(64),
      },
    }).catch((e: unknown) => e)
    expect(error).toBeDefined()
    expect((error as { code?: string }).code).toBe('download_not_verified')
    vi.unstubAllGlobals()
  })
})

describe('批次 C 第三次复核：在途操作登记器（票据身份）', () => {
  it('同一个键下两张票：结算一张不会解锁，结算完才解锁', () => {
    const registry = createPendingRegistry()
    const key = 'course:A'
    const first = registry.begin(key)
    const second = registry.begin(key)
    expect(registry.isPending(key)).toBe(true)
    registry.end(key, first)
    // 只结算自己那一张：同键的新操作仍在途
    expect(registry.isPending(key)).toBe(true)
    registry.end(key, second)
    expect(registry.isPending(key)).toBe(false)
  })

  it('结算不属于自己的票不动别人的标记，也不误删别的键', () => {
    const registry = createPendingRegistry()
    const a = registry.begin('course:A')
    const b = registry.begin('course:B')
    registry.end('course:A', b)
    expect(registry.isPending('course:A')).toBe(true)
    registry.end('course:B', a)
    expect(registry.isPending('course:B')).toBe(true)
    registry.end('course:A', a)
    registry.end('course:B', b)
    expect(registry.isPending('course:A')).toBe(false)
    expect(registry.isPending('course:B')).toBe(false)
  })
})
