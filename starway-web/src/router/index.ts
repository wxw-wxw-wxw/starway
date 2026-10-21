import { createRouter, createWebHistory } from 'vue-router'
import type { RouteRecordRaw, Router } from 'vue-router'

import { homePathForRole } from '@/auth/roles'
import type { SessionStore } from '@/auth/sessionStore'
import AccountView from '@/views/AccountView.vue'
import AdminNoticeView from '@/views/AdminNoticeView.vue'
import AiWorkbenchView from '@/views/AiWorkbenchView.vue'
import AssignmentDetailView from '@/views/AssignmentDetailView.vue'
import CourseLearnView from '@/views/CourseLearnView.vue'
import CourseSquareView from '@/views/CourseSquareView.vue'
import ForbiddenView from '@/views/ForbiddenView.vue'
import LearningProfileView from '@/views/LearningProfileView.vue'
import LearningRecordsView from '@/views/LearningRecordsView.vue'
import LoginView from '@/views/LoginView.vue'
import MyCoursesView from '@/views/MyCoursesView.vue'
import NotFoundView from '@/views/NotFoundView.vue'
import RegisterView from '@/views/RegisterView.vue'
import ReviewPlanView from '@/views/ReviewPlanView.vue'
import ReviewsView from '@/views/ReviewsView.vue'
import ReviewSessionView from '@/views/ReviewSessionView.vue'
import RoleHomeView from '@/views/RoleHomeView.vue'
import TeachingAssignmentView from '@/views/TeachingAssignmentView.vue'
import TeachingCourseView from '@/views/TeachingCourseView.vue'
import TeachingCoursesView from '@/views/TeachingCoursesView.vue'
import SystemStatusView from '@/views/SystemStatusView.vue'
import AppShell from '@/layouts/AppShell.vue'

import './meta'
import { sanitizeRedirectQuery } from './safeRedirect'

const routes: RouteRecordRaw[] = [
  { path: '/', redirect: { name: 'app-home' } },
  { path: '/login', name: 'login', component: LoginView, meta: { public: true } },
  { path: '/register', name: 'register', component: RegisterView, meta: { public: true } },
  {
    path: '/app',
    name: 'app-home',
    component: AppShell,
    children: [
      {
        path: 'student',
        name: 'app-student',
        component: RoleHomeView,
        props: { role: 'student' },
        meta: { roles: ['student'] },
      },
      {
        path: 'teacher',
        name: 'app-teacher',
        component: RoleHomeView,
        props: { role: 'teacher' },
        meta: { roles: ['teacher'] },
      },
      {
        path: 'admin',
        name: 'app-admin',
        component: AdminNoticeView,
        meta: { roles: ['admin'] },
      },
      {
        path: 'account',
        name: 'app-account',
        component: AccountView,
      },
      { path: 'system-status', name: 'app-system-status', component: SystemStatusView },
      {
        // 只有学生与教师能进；管理员看到的是说明页，不会因为这里没写就被当成放行。
        path: 'ai',
        name: 'app-ai',
        component: AiWorkbenchView,
        meta: { roles: ['student', 'teacher'] },
      },
      // —— 学习画像与学习记录：学生与教师本人（不是管理他人的后台） ——
      {
        path: 'learning-profile',
        name: 'app-learning-profile',
        component: LearningProfileView,
        meta: { roles: ['student', 'teacher'] },
      },
      {
        path: 'learning-records',
        name: 'app-learning-records',
        component: LearningRecordsView,
        meta: { roles: ['student', 'teacher'] },
      },
      // —— 学生：复习中心（教师/管理员没有入口；直达路由受角色保护，最终授权在后端） ——
      {
        path: 'reviews',
        name: 'app-reviews',
        component: ReviewsView,
        meta: { roles: ['student'] },
      },
      {
        path: 'reviews/plans/:planId',
        name: 'app-review-plan',
        component: ReviewPlanView,
        meta: { roles: ['student'] },
      },
      {
        path: 'reviews/sessions/:sessionId',
        name: 'app-review-session',
        component: ReviewSessionView,
        meta: { roles: ['student'] },
      },
      // —— 学生：课程广场 / 我的课程 / 学习 / 作业提交 ——
      {
        path: 'courses',
        name: 'app-course-square',
        component: CourseSquareView,
        meta: { roles: ['student'] },
      },
      {
        path: 'my-courses',
        name: 'app-my-courses',
        component: MyCoursesView,
        meta: { roles: ['student'] },
      },
      {
        // 详情路由刷新后自己从服务端恢复，不依赖上一页面的内存。
        path: 'my-courses/:courseId',
        name: 'app-course-learn',
        component: CourseLearnView,
        meta: { roles: ['student'] },
      },
      {
        path: 'assignments/:assignmentId',
        name: 'app-assignment',
        component: AssignmentDetailView,
        meta: { roles: ['student'] },
      },
      // —— 教师：教学管理 / 课程维护 / 作业管理 ——
      {
        path: 'teaching',
        name: 'app-teaching',
        component: TeachingCoursesView,
        meta: { roles: ['teacher'] },
      },
      {
        path: 'teaching/courses/:courseId',
        name: 'app-teaching-course',
        component: TeachingCourseView,
        meta: { roles: ['teacher'] },
      },
      {
        path: 'teaching/assignments/:assignmentId',
        name: 'app-teaching-assignment',
        component: TeachingAssignmentView,
        meta: { roles: ['teacher'] },
      },
    ],
  },
  { path: '/403', name: 'forbidden', component: ForbiddenView, meta: { public: true } },
  { path: '/404', name: 'not-found', component: NotFoundView, meta: { public: true } },
  { path: '/:pathMatch(.*)*', redirect: { name: 'not-found' } },
]

/**
 * 路由只负责「体验层」的边界：等 bootstrap 完成、按角色放行或拒绝、拒绝恶意回跳。
 * 真正的授权永远在后端 —— 界面隐藏入口不等于权限。
 */
export function createAppRouter(session: SessionStore): Router {
  const router = createRouter({
    history: createWebHistory(),
    routes,
  })

  router.beforeEach(async (to) => {
    // 每个应用启动只真正初始化一次；恢复期间不放行任何受保护内容。
    await session.bootstrap()

    if (to.meta.public === true) {
      const role = session.state.user?.role
      if (
        session.isAuthenticated.value &&
        role !== undefined &&
        (to.name === 'login' || to.name === 'register')
      ) {
        return { path: homePathForRole(role) }
      }
      return true
    }

    if (!session.isAuthenticated.value) {
      return { name: 'login', query: { redirect: sanitizeRedirectQuery(to.fullPath) } }
    }

    if (to.name === 'app-home') {
      const role = session.state.user?.role
      // 拿不到合法角色就拒绝，绝不静默塞一个默认角色进去。
      if (role === undefined) {
        return { name: 'forbidden' }
      }
      return { path: homePathForRole(role) }
    }

    const required = to.meta.roles
    if (required !== undefined) {
      const role = session.state.user?.role
      if (role === undefined || !required.includes(role)) {
        return { name: 'forbidden' }
      }
    }

    return true
  })

  return router
}
