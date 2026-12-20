import { beforeEach, describe, expect, it, vi } from 'vitest'
import { REVIEW_RECOVERY_KEY } from '@/auth/privateRecovery'

const USER = 'student-recovery'
const PLAN = 'b0000000-0000-4000-8000-000000000001'
const SESSION = 'e0000000-0000-4000-8000-000000000001'
const REQUEST = 'review_generate_00000000-0000-4000-8000-000000000001_1'
async function fresh() {
  vi.resetModules()
  return import('@/review/pendingIntents')
}

describe('tab-scoped unknown-write persistence', () => {
  beforeEach(() => window.sessionStorage.clear())

  it.each([false, true])(
    'real bootstrap and plan store recover a frozen start, block a new ID and explicitly replay the old ID; temporary restore failure=%s',
    async (temporaryFailure) => {
      await fresh()
      const { createSessionStore } = await import('@/auth/sessionStore')
      const { createPlanStore } = await import('@/review/planStore')
      const { REVIEW_PATHS: P } = await import('@/api/review/reviewApi')
      const { createFetchStub, jsonResponse, errorResponse } = await import('./helpers/fetchStub')
      const { PATHS, STUDENT_PROFILE, dispatch, setCsrfCookie, tokenResponse, profileResponse } =
        await import('./helpers/fixtures')
      const { reviewPlan, sessionSummaryPage } = await import('./helpers/reviewFixtures')
      setCsrfCookie()
      sessionStorage.setItem(
        REVIEW_RECOVERY_KEY,
        JSON.stringify({
          version: 1,
          accountId: STUDENT_PROFILE.id,
          rows: [
            {
              key: `plan:${PLAN}`,
              value: {
                kind: 'start',
                identity: 9,
                requestId: REQUEST,
                allowEarly: true,
                baseVersion: 3,
                at: Date.now(),
              },
            },
          ],
        }),
      )
      const sent: unknown[] = []
      let refreshCalls = 0
      createFetchStub(
        dispatch({
          [PATHS.refresh]: () =>
            temporaryFailure && ++refreshCalls === 1
              ? errorResponse(503, 'auth_unavailable')
              : tokenResponse('synthetic-restored'),
          [PATHS.me]: () => profileResponse(STUDENT_PROFILE),
          [P.planSessions(PLAN)]: (call) => {
            if (call.method === 'GET') return jsonResponse(sessionSummaryPage([]))
            sent.push(call.body)
            return errorResponse(503, 'service_unavailable')
          },
          [P.plan(PLAN)]: () => jsonResponse(reviewPlan()),
        }),
      )
      const session = createSessionStore()
      await session.bootstrap()
      if (temporaryFailure) {
        expect(sessionStorage.getItem(REVIEW_RECOVERY_KEY)).not.toBeNull()
        await session.retryRestore()
      }
      const store = createPlanStore(session, PLAN)
      try {
        await store.load()
        expect(session.isAuthenticated.value).toBe(true)
        expect(store.state.intentPhase).toBe('unresolved')
        expect(store.state.unresolved).toMatchObject({ requestId: REQUEST, allowEarly: true })
        expect(store.canStart).toBe(false)
        await store.start()
        expect(sent).toEqual([])
        await store.replayStart()
        expect(sent).toEqual([{ request_id: REQUEST, allow_early: true }])
        expect(store.state.unresolved).toMatchObject({ requestId: REQUEST })
      } finally {
        store.dispose()
        session.dispose?.()
      }
    },
  )

  it('rehydrates inflight start after reload as unresolved, preserving original request', async () => {
    let registry = await fresh()
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    expect(
      registry.saveReviewIntent(`plan:${PLAN}`, epoch, registry.nextReviewOpId(), 'inflight', {
        kind: 'start',
        identity: epoch,
        requestId: REQUEST,
        allowEarly: true,
        baseVersion: 4,
        at: Date.now(),
      }),
    ).toBe(true)
    registry = await fresh()
    const restoredEpoch = registry.reviewIntentsEpoch({}, 0, USER)
    const entry = registry.loadReviewIntent<{
      requestId: string
      allowEarly: boolean
      identity: number
    }>(`plan:${PLAN}`)
    expect(entry?.phase).toBe('unresolved')
    expect(entry?.value).toMatchObject({
      requestId: REQUEST,
      allowEarly: true,
      baseVersion: 4,
      identity: restoredEpoch,
    })
    expect(
      registry.saveReviewIntent(
        `plan:${PLAN}`,
        restoredEpoch,
        registry.nextReviewOpId(),
        'inflight',
        {
          kind: 'start',
          identity: restoredEpoch,
          requestId: 'new-request',
          allowEarly: false,
          baseVersion: 4,
          at: Date.now(),
        },
      ),
    ).toBe(false)
  })

  it('retains frozen answer and separate failed parent, not tokens or drafts', async () => {
    let registry = await fresh()
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    const answer = {
      kind: 'answer',
      identity: epoch,
      sessionId: SESSION,
      itemId: 'item-1',
      requestId: REQUEST,
      answer: '冻结答案：4',
      baseVersion: 2,
      at: Date.now(),
    }
    expect(registry.saveReviewIntent(`session:${SESSION}`, epoch, 1, 'unresolved', answer)).toBe(
      true,
    )
    expect(
      registry.saveReviewIntent(`session:${SESSION}:failed`, epoch, 2, 'unresolved', {
        sessionId: SESSION,
        identity: epoch,
        requestId: 'parent-request',
        runId: 'run-1',
        mode: 'review_evaluate',
        retryable: true,
      }),
    ).toBe(true)
    registry = await fresh()
    registry.reviewIntentsEpoch({}, 0, USER)
    expect(registry.loadReviewIntent<{ answer: string }>(`session:${SESSION}`)?.value.answer).toBe(
      '冻结答案：4',
    )
    expect(
      registry.loadReviewIntent<{ requestId: string }>(`session:${SESSION}:failed`)?.value
        .requestId,
    ).toBe('parent-request')
    const raw = sessionStorage.getItem(REVIEW_RECOVERY_KEY) ?? ''
    expect(raw).not.toMatch(/accessToken|password|cookie|draft/)
  })

  it('another account never receives the previous account recovery', async () => {
    let registry = await fresh()
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'unresolved', {
      kind: 'start',
      identity: epoch,
      requestId: REQUEST,
      allowEarly: false,
      baseVersion: 1,
      at: Date.now(),
    })
    registry = await fresh()
    registry.reviewIntentsEpoch({}, 0, 'other-student')
    expect(registry.loadReviewIntent(`plan:${PLAN}`)).toBeNull()
    expect(sessionStorage.getItem(REVIEW_RECOVERY_KEY)).toBeNull()
  })

  it('identity reset clears storage even without a mounted page; old callback cannot resurrect it', async () => {
    const registry = await fresh()
    const { clearPrivateRecovery } = await import('@/auth/privateRecovery')
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    const fact = {
      kind: 'start',
      identity: epoch,
      requestId: REQUEST,
      allowEarly: false,
      baseVersion: 1,
      at: Date.now(),
    }
    registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'inflight', fact)
    clearPrivateRecovery()
    expect(registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'unresolved', fact)).toBe(false)
    expect(registry.loadReviewIntent(`plan:${PLAN}`)).toBeNull()
    expect(sessionStorage.getItem(REVIEW_RECOVERY_KEY)).toBeNull()
  })

  it('a settled operation is absent after reload; no permanent inflight lock', async () => {
    let registry = await fresh()
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'inflight', {
      kind: 'start',
      identity: epoch,
      requestId: REQUEST,
      allowEarly: false,
      baseVersion: 1,
      at: Date.now(),
    })
    expect(registry.clearReviewIntent(`plan:${PLAN}`, epoch, 999)).toBe(false)
    expect(registry.clearReviewIntent(`plan:${PLAN}`, epoch, 1)).toBe(true)
    registry = await fresh()
    registry.reviewIntentsEpoch({}, 0, USER)
    expect(registry.loadReviewIntent(`plan:${PLAN}`)).toBeNull()
  })

  it.each([
    '{broken',
    JSON.stringify({
      version: 1,
      accountId: USER,
      rows: [{ key: `plan:${PLAN}`, value: { kind: 'start', evil: true } }],
    }),
  ])('corrupt records block a new write until explicit abandonment', async (raw) => {
    sessionStorage.setItem(REVIEW_RECOVERY_KEY, raw)
    const registry = await fresh()
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    const fact = {
      kind: 'start',
      identity: epoch,
      requestId: REQUEST,
      allowEarly: false,
      baseVersion: 1,
      at: Date.now(),
    }
    expect(registry.reviewRecoveryError()).not.toBe('')
    expect(registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'inflight', fact)).toBe(false)
    registry.discardBrokenReviewRecovery()
    expect(registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'inflight', fact)).toBe(true)
  })

  it('storage denial returns false before the caller can issue its write', async () => {
    const registry = await fresh()
    const epoch = registry.reviewIntentsEpoch({}, 0, USER)
    const spy = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota')
    })
    try {
      expect(
        registry.saveReviewIntent(`plan:${PLAN}`, epoch, 1, 'inflight', {
          kind: 'start',
          identity: epoch,
          requestId: REQUEST,
          allowEarly: false,
          baseVersion: 1,
          at: Date.now(),
        }),
      ).toBe(false)
      expect(registry.loadReviewIntent(`plan:${PLAN}`)).toBeNull()
    } finally {
      spy.mockRestore()
    }
  })
})
