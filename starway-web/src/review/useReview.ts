import { inject, provide } from 'vue'
import type { InjectionKey } from 'vue'

import type { OverviewStore } from './overviewStore'
import type { PlanStore } from './planStore'
import type { SessionStoreView } from './sessionStore'

/**
 * 复习页面的状态注入。
 *
 * 页面创建自己的 store（计划/场次天然是**单资源**状态，不做全局单例），
 * 子组件只通过这里取，不各自去发请求。
 */
export const reviewOverviewKey: InjectionKey<OverviewStore> = Symbol('starway-review-overview')

export const reviewPlanKey: InjectionKey<PlanStore> = Symbol('starway-review-plan')

export const reviewSessionKey: InjectionKey<SessionStoreView> = Symbol('starway-review-session')

export function provideReviewOverview(store: OverviewStore): OverviewStore {
  provide(reviewOverviewKey, store)
  return store
}

export function provideReviewPlan(store: PlanStore): PlanStore {
  provide(reviewPlanKey, store)
  return store
}

export function provideReviewSession(store: SessionStoreView): SessionStoreView {
  provide(reviewSessionKey, store)
  return store
}

export function useReviewOverview(): OverviewStore | null {
  return inject(reviewOverviewKey, null)
}

export function useReviewPlan(): PlanStore | null {
  return inject(reviewPlanKey, null)
}

export function useReviewSession(): SessionStoreView | null {
  return inject(reviewSessionKey, null)
}
