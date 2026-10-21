import { describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'

import { createEventsStore } from '@/learning/eventsStore'
import { createProfileStore } from '@/learning/profileStore'
import { profileKey } from '@/learning/useLearning'
import LearningProfileView from '@/views/LearningProfileView.vue'
import { courseHarness } from './helpers/courseFixtures'
import { createDeferred, emptyResponse, errorResponse, jsonResponse } from './helpers/fetchStub'
import type { StubResponse } from './helpers/fetchStub'
import {
  defaultLearningProfile,
  EVENT_ID as A,
  EVENT_ID_B as B,
  learningEvent,
  learningEventPage,
  learningProfile,
  PROFILE_PATH as P,
  EVENTS_PATH as L,
} from './helpers/learningFixtures'

const filters = (subject = '') => ({
  subject,
  educationStage: '',
  knowledgePointKey: '',
  status: '' as const,
})

/**
 * 批次 E 集中审查（E1–E5）的边界迁入本套件：
 * 这些用例照审查方的独立探针场景重写，并补同族正反对照。
 */

describe('E1 画像：回执核对、草稿保护与写锁归属', () => {
  it('200 但回执没有反映本次改动、版本也没前进 → 不得提示已保存', async () => {
    const { session } = await courseHarness('student', {
      [P]: () => jsonResponse(learningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', 'NEW_GOAL')
    await store.save()
    expect(store.state.notice).not.toBe('已保存学习偏好。')
    expect(store.state.unconfirmed || store.state.conflict).toBe(true)
    // 草稿不能被「假成功」清成旧值。
    expect(store.state.draft.learningGoal).toBe('NEW_GOAL')
  })

  it('对照：回执反映改动且版本前进 → 正常提示已保存', async () => {
    const { session } = await courseHarness('student', {
      [P]: (call) =>
        jsonResponse(
          learningProfile(
            call.method === 'PATCH'
              ? {
                  learning_goal: (call.body as { learning_goal: string }).learning_goal,
                  version: 3,
                }
              : {},
          ),
        ),
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', 'NEW')
    await store.save()
    expect(store.state.notice).toBe('已保存学习偏好。')
    expect(store.state.profile?.learningGoal).toBe('NEW')
  })

  it('冲突未确认时，页面上的普通「重新读取」也不会绕过草稿保护', async () => {
    let reads = 0
    const { session } = await courseHarness('student', {
      [P]: (call) => {
        if (call.method === 'PATCH') {
          return errorResponse(409, 'learning_profile_version_conflict')
        }
        reads += 1
        return jsonResponse(
          learningProfile({
            version: reads === 1 ? 2 : 9,
            learning_goal: reads === 1 ? 'BASE' : 'SERVER_NEW',
          }),
        )
      },
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', 'MY_DRAFT')
    await store.save()
    expect(store.state.conflict).toBe(true)

    const wrapper = mount(LearningProfileView, {
      global: { plugins: [ElementPlus], provide: { [profileKey as symbol]: store } },
    })
    await flushPromises()
    const direct = wrapper.findAll('button').find((item) => item.text() === '重新读取')
    if (direct !== undefined && direct.attributes('disabled') === undefined) {
      await direct.trigger('click')
      await flushPromises()
    }
    expect(store.state.draft.learningGoal).toBe('MY_DRAFT')
    expect(reads).toBe(1)
  })

  it('对照：显式「确认读取最新」才会覆盖草稿', async () => {
    let reads = 0
    const { session } = await courseHarness('student', {
      [P]: (call) => {
        if (call.method === 'PATCH') {
          return errorResponse(409, 'learning_profile_version_conflict')
        }
        reads += 1
        return jsonResponse(
          learningProfile({
            version: reads === 1 ? 2 : 9,
            learning_goal: reads === 1 ? 'BASE' : 'SERVER_NEW',
          }),
        )
      },
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', 'MY_DRAFT')
    await store.save()
    await store.overwriteWithLatest()
    expect(store.state.draft.learningGoal).toBe('SERVER_NEW')
    expect(store.state.conflict).toBe(false)
  })

  it('旧身份在途的保存不能拦住新身份保存自己的画像', async () => {
    const gate = createDeferred<StubResponse>()
    let writes = 0
    const { session } = await courseHarness('student', {
      [P]: (call) => {
        if (call.method === 'GET') {
          return jsonResponse(learningProfile())
        }
        writes += 1
        return writes === 1
          ? gate.promise
          : jsonResponse(learningProfile({ learning_goal: 'NEW', version: 3 }))
      },
    })
    const store = createProfileStore(session)
    await store.load()
    store.setText('learningGoal', 'OLD')
    const old = store.save()
    await flushPromises()

    await session.login('stu_alice', 'a-valid-looking-password')
    await store.load()
    store.setText('learningGoal', 'NEW')
    await store.save()
    const writesBeforeOldSettles = writes
    gate.resolve(jsonResponse(learningProfile({ learning_goal: 'OLD', version: 3 })))
    await old
    expect(writesBeforeOldSettles).toBe(2)
    expect(store.state.draft.learningGoal).toBe('NEW')
  })
})

describe('E2 列表：就绪只由被接纳结果推导 + 每个 await 后复核归属', () => {
  it('新筛选还没读回来时，旧行不能被当成新条件已生效而写入', async () => {
    const gate = createDeferred<StubResponse>()
    let posts = 0
    const { session } = await courseHarness('student', {
      [`${L}/${A}/resolve`]: () => {
        posts += 1
        return jsonResponse(learningEvent({ status: 'resolved_by_user', version: 2 }))
      },
      [L]: (call) =>
        new URL(call.url, 'http://local').searchParams.get('subject') === 'NEW'
          ? gate.promise
          : jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    const changing = store.setFilters(filters('NEW'))
    await flushPromises()
    await store.runAction(A, 'resolve')
    const postsWhilePending = posts
    gate.resolve(jsonResponse(learningEventPage([])))
    await changing
    expect(postsWhilePending).toBe(0)
    // 新结果被接纳后，旧行不再在页面上。
    expect(store.state.items).toHaveLength(0)
  })

  it('迟到的核对不能在换身份后重建旧行提示', async () => {
    const gate = createDeferred<StubResponse>()
    let reads = 0
    const { session } = await courseHarness('student', {
      [L]: () =>
        ++reads === 1 ? jsonResponse(learningEventPage([learningEvent()])) : gate.promise,
    })
    const store = createEventsStore(session)
    await store.load()
    const old = store.reconcile(A)
    await flushPromises()
    await session.login('stu_alice', 'a-valid-looking-password')
    expect(Object.keys(store.state.rows)).toHaveLength(0)
    gate.resolve(jsonResponse(learningEventPage([learningEvent()])))
    await old
    expect(Object.keys(store.state.rows)).toHaveLength(0)
  })
})

describe('E3 事件回执必须绑定原目标', () => {
  it('回执是另一个事件 → 不改任何行、不报成功、保持未确认', async () => {
    const { session } = await courseHarness('student', {
      [`${L}/${A}/resolve`]: () =>
        jsonResponse(learningEvent({ id: B, status: 'resolved_by_user', version: 2 })),
      [L]: () => jsonResponse(learningEventPage([learningEvent(), learningEvent({ id: B })])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(A, 'resolve')
    expect(store.state.items.find((item) => item.id === B)?.status).toBe('active')
    expect(store.state.rows[A]?.notice).not.toContain('已把这条记录标记为已掌握')
    expect(store.state.unresolved[A]?.action).toBe('resolve')
  })

  it('对照：目标事件 + 成功状态 → 正常更新那一行', async () => {
    const { session } = await courseHarness('student', {
      [`${L}/${A}/resolve`]: () =>
        jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 })),
      [L]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(A, 'resolve')
    expect(store.state.items[0]?.status).toBe('resolved_by_user')
    expect(store.state.rows[A]?.notice).toContain('已把这条记录标记为已掌握')
    expect(store.state.unresolved[A]).toBeUndefined()
  })
})

describe('E4 未知写：冻结记录与按动作语义核对', () => {
  it('复习判断 503 → 未确认；重读列表不能证明事务完成，继续保持未确认', async () => {
    const { session } = await courseHarness('student', {
      [`${L}/${A}/review-decision`]: () => errorResponse(503, 'internal_error'),
      [L]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.submitDecision(A, 'needs_review')
    expect(store.state.rows[A]?.unconfirmed).toBe('review-decision')
    await store.reconcile(A)
    expect(store.state.rows[A]?.unconfirmed).toBe('review-decision')
    expect(store.state.unresolved[A]?.decision).toBe('needs_review')
    expect(store.state.unresolved[A]?.baseVersion).toBe(3)
  })

  it('对照：resolve 未知 + 重读到目标状态 → 结算清除', async () => {
    let observed = learningEvent()
    const { session } = await courseHarness('student', {
      [`${L}/${A}/resolve`]: () => errorResponse(503, 'internal_error'),
      [L]: () => jsonResponse(learningEventPage([observed])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(A, 'resolve')
    expect(store.state.unresolved[A]?.action).toBe('resolve')
    observed = learningEvent({ status: 'resolved_by_user', version: 4 })
    await store.reconcile(A)
    expect(store.state.unresolved[A]).toBeUndefined()
    expect(store.state.notice).toContain('已确认这次操作生效')
  })

  it('delete 503 也是未知写：保留恢复标记，不当作普通拒绝', async () => {
    const { session } = await courseHarness('student', {
      [`${L}/${A}`]: () => errorResponse(503, 'internal_error'),
      [L]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.deleteEvent(A)
    expect(store.state.items).toHaveLength(1)
    expect(store.state.rows[A]?.unconfirmed).toBe('delete')
    expect(store.state.unresolved[A]?.action).toBe('delete')
  })

  it('未确认记录跨筛选/分页保留；换身份时清掉', async () => {
    const { session } = await courseHarness('student', {
      [`${L}/${A}/review-decision`]: () => errorResponse(503, 'internal_error'),
      [L]: (call) => {
        const subject = new URL(call.url, 'http://local').searchParams.get('subject')
        return jsonResponse(learningEventPage(subject === 'OTHER' ? [] : [learningEvent()]))
      },
    })
    const store = createEventsStore(session)
    await store.load()
    await store.submitDecision(A, 'needs_review')
    await store.setFilters(filters('OTHER'))
    expect(store.state.unresolved[A]?.action).toBe('review-decision')
    await store.setFilters(filters())
    expect(store.state.rows[A]?.unconfirmed).toBe('review-decision')

    await session.login('stu_alice', 'a-valid-looking-password')
    await flushPromises()
    expect(Object.keys(store.state.unresolved)).toHaveLength(0)
  })

  it('未确认未处理前，同一条记录的新写被拦下；显式放弃后才放行并说明风险', async () => {
    let posts = 0
    const { session } = await courseHarness('student', {
      [`${L}/${A}/resolve`]: () => {
        posts += 1
        return errorResponse(503, 'internal_error')
      },
      [L]: () => jsonResponse(learningEventPage([learningEvent()])),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(A, 'resolve')
    expect(posts).toBe(1)
    // 未确认挡着新写。
    await store.runAction(A, 'resolve')
    expect(posts).toBe(1)
    store.discardUnresolved(A)
    expect(store.state.unresolved[A]).toBeUndefined()
    expect(store.state.notice).toContain('服务端可能仍然保存了它')
  })
})

describe('E5 无状态筛选时删除末页，也能回到可用页', () => {
  it('第 2 页删掉最后一条 → 有界回退到第 1 页并有记录可看', async () => {
    let deleted = false
    const newer = Array.from({ length: 20 }, (_, n) =>
      learningEvent({ id: `e0000000-0000-4000-8000-${String(n + 100).padStart(12, '0')}` }),
    )
    const { session } = await courseHarness('student', {
      [`${L}/${A}`]: () => {
        deleted = true
        return emptyResponse(204)
      },
      [L]: (call) => {
        const offset = Number(new URL(call.url, 'http://local').searchParams.get('offset'))
        return jsonResponse(
          learningEventPage(offset === 0 ? newer : deleted ? [] : [learningEvent()], {
            offset,
            total: deleted ? 20 : 21,
            has_more: offset === 0 && !deleted,
          }),
        )
      },
    })
    const store = createEventsStore(session)
    await store.load()
    await store.nextPage()
    expect(store.state.offset).toBe(20)
    await store.deleteEvent(A)
    expect(store.state.offset).toBe(0)
    expect(store.state.items.length).toBeGreaterThan(0)
  })

  it('对照：首屏真的没有数据时仍是正常空态', async () => {
    const { session } = await courseHarness('student', {
      [L]: () => jsonResponse(learningEventPage([], { total: 0 })),
    })
    const store = createEventsStore(session)
    await store.load()
    expect(store.state.items).toHaveLength(0)
    expect(store.state.offset).toBe(0)
    expect(store.state.total).toBe(0)
  })
})

describe('E 画像默认值仍按服务端口径（对照组）', () => {
  it('默认画像 version=0 不被当成已保存', async () => {
    const { session } = await courseHarness('student', {
      [P]: () => jsonResponse(defaultLearningProfile()),
    })
    const store = createProfileStore(session)
    await store.load()
    expect(store.state.persisted).toBe(false)
    expect(store.state.profile?.version).toBe(0)
  })
})

describe('E 复核二：回执版本方向、删除核对、写在途归属', () => {
  it('回执版本倒退（3→2）不得覆盖已接纳的权威行，也不得报成功', async () => {
    const { session } = await courseHarness('student', {
      [L]: () => jsonResponse(learningEventPage([learningEvent({ version: 3 })])),
      [`${L}/${A}/resolve`]: () =>
        jsonResponse(learningEvent({ status: 'resolved_by_user', version: 2 })),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(A, 'resolve')
    expect(store.state.items[0]?.version).toBe(3)
    expect(store.state.items[0]?.status).toBe('active')
    expect(store.state.unresolved[A]?.action).toBe('resolve')
  })

  it('对照：回执版本等值（幂等返回）或更高都接受，不强制精确 +1', async () => {
    for (const version of [3, 4]) {
      const { session } = await courseHarness('student', {
        [L]: () => jsonResponse(learningEventPage([learningEvent({ version: 3 })])),
        [`${L}/${A}/resolve`]: () =>
          jsonResponse(learningEvent({ status: 'resolved_by_user', version })),
      })
      const store = createEventsStore(session)
      await store.load()
      await store.runAction(A, 'resolve')
      expect(store.state.items[0]?.version).toBe(version)
      expect(store.state.items[0]?.status).toBe('resolved_by_user')
      expect(store.state.unresolved[A]).toBeUndefined()
    }
  })

  it('删除后切到别的筛选、当前页找不到它，不等于全局删除成功', async () => {
    const { session } = await courseHarness('student', {
      [L]: (call) =>
        jsonResponse(
          learningEventPage(
            new URL(call.url, 'http://local').searchParams.get('subject') === 'OTHER'
              ? []
              : [learningEvent()],
          ),
        ),
      [`${L}/${A}`]: () => errorResponse(503, 'internal_error'),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.deleteEvent(A)
    expect(store.state.unresolved[A]?.action).toBe('delete')
    await store.setFilters(filters('OTHER'))
    await store.reconcile(A)
    expect(store.state.unresolved[A]?.action).toBe('delete')
    expect(store.state.notice).not.toContain('删除操作已生效')
  })

  it('核对读取失败时不得用旧空行推出去除结论', async () => {
    let failRead = false
    const { session } = await courseHarness('student', {
      [L]: (call) =>
        failRead
          ? errorResponse(503, 'internal_error')
          : jsonResponse(
              learningEventPage(
                new URL(call.url, 'http://local').searchParams.get('subject') === 'OTHER'
                  ? []
                  : [learningEvent()],
              ),
            ),
      [`${L}/${A}`]: () => errorResponse(503, 'internal_error'),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.deleteEvent(A)
    await store.setFilters(filters('OTHER'))
    failRead = true
    await store.reconcile(A)
    expect(store.state.ready).toBe(false)
    expect(store.state.unresolved[A]?.action).toBe('delete')
    expect(store.state.notice).not.toContain('删除操作已生效')
  })

  it.each(['resolve', 'delete', 'review-decision'] as const)(
    '写在途时刷新列表，随后收到 503 仍要登记未确认（%s），并拦住重复写',
    async (action) => {
      const gate = createDeferred<StubResponse>()
      let mutations = 0
      const endpoint = action === 'delete' ? `${L}/${A}` : `${L}/${A}/${action}`
      const { session } = await courseHarness('student', {
        [L]: () => jsonResponse(learningEventPage([learningEvent()])),
        [endpoint]: () => {
          mutations += 1
          return gate.promise
        },
      })
      const store = createEventsStore(session)
      await store.load()
      const pending =
        action === 'delete'
          ? store.deleteEvent(A)
          : action === 'review-decision'
            ? store.submitDecision(A, 'needs_review')
            : store.runAction(A, 'resolve')
      await flushPromises()
      expect(mutations).toBe(1)
      // 用户正常刷新（读 epoch 变化），不能把已发出的写结果抹掉。
      await store.refresh()
      gate.resolve(errorResponse(503, 'internal_error'))
      await pending
      expect(store.state.unresolved[A]?.action).toBe(action)
      // 未确认未处理前，重复写被拦。
      const replay =
        action === 'delete'
          ? store.deleteEvent(A)
          : action === 'review-decision'
            ? store.submitDecision(A, 'needs_review')
            : store.runAction(A, 'resolve')
      await replay
      expect(mutations).toBe(1)
    },
  )
})

describe('E 复核三：正常成功分支与并发列表快照', () => {
  it('DELETE 204 不得对已包含删除结果的新总数再次扣减', async () => {
    const ack = createDeferred<StubResponse>()
    let committed = false
    const { session } = await courseHarness('student', {
      [L]: () =>
        jsonResponse(
          learningEventPage(
            committed ? [learningEvent({ id: B })] : [learningEvent(), learningEvent({ id: B })],
          ),
        ),
      [`${L}/${A}`]: () => {
        committed = true
        return ack.promise
      },
    })
    const store = createEventsStore(session)
    await store.load()
    const deleting = store.deleteEvent(A)
    await flushPromises()
    // 用户在 204 回来之前刷新，看到的是「已提交、只剩 B、total=1」。
    await store.refresh()
    expect(store.state.total).toBe(1)
    ack.resolve(emptyResponse(204))
    await deleting
    expect(store.state.items.map((item) => item.id)).toEqual([B])
    expect(store.state.total).toBe(1)
  })

  it.each(['resolve', 'delete'] as const)(
    '提交前取好的列表快照在确认 %s 之后才送达，不得复活旧事实',
    async (action) => {
      const read = createDeferred<StubResponse>()
      const ack = createDeferred<StubResponse>()
      let gets = 0
      let committed = false
      const endpoint = action === 'delete' ? `${L}/${A}` : `${L}/${A}/resolve`
      const { session } = await courseHarness('student', {
        [L]: () =>
          ++gets === 2
            ? read.promise
            : jsonResponse(
                learningEventPage(
                  committed
                    ? action === 'delete'
                      ? []
                      : [learningEvent({ status: 'resolved_by_user', version: 4 })]
                    : [learningEvent({ version: 3 })],
                ),
              ),
        [endpoint]: () => ack.promise,
      })
      const store = createEventsStore(session)
      await store.load()
      const writing = action === 'delete' ? store.deleteEvent(A) : store.runAction(A, 'resolve')
      await flushPromises()
      const refreshing = store.refresh()
      await flushPromises()
      committed = true
      ack.resolve(
        action === 'delete'
          ? emptyResponse(204)
          : jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 })),
      )
      await flushPromises()
      // 旧快照（v3 / 已删除记录）现在才到。
      read.resolve(jsonResponse(learningEventPage([learningEvent({ version: 3 })])))
      await Promise.all([writing, refreshing])
      // 允许「旧数据显示为只读参考（ready=false）」，但绝不能当权威。
      if (store.state.ready) {
        if (action === 'delete') {
          expect(store.state.items).toHaveLength(0)
        } else {
          expect(store.state.items[0]?.version).toBe(4)
          expect(store.state.items[0]?.status).toBe('resolved_by_user')
        }
      }
      // 无论 ready 与否，旧快照都不能把记录改回 active/v3。
      expect(store.state.items.some((item) => item.id === A && item.version === 3)).toBe(false)
    },
  )

  it('对照：包含本次写的新快照被正常接纳（版本前进、非倒退）', async () => {
    const { session } = await courseHarness('student', {
      [L]: () =>
        jsonResponse(
          learningEventPage([learningEvent({ status: 'resolved_by_user', version: 4 })]),
        ),
      [`${L}/${A}/resolve`]: () =>
        jsonResponse(learningEvent({ status: 'resolved_by_user', version: 4 })),
    })
    const store = createEventsStore(session)
    await store.load()
    await store.runAction(A, 'resolve')
    await store.refresh()
    expect(store.state.ready).toBe(true)
    expect(store.state.items[0]?.version).toBe(4)
    expect(store.state.items[0]?.status).toBe('resolved_by_user')
  })
})
