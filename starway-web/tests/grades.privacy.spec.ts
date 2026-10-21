import { describe, expect, it } from 'vitest'

import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { sessionKey } from '@/auth/useSession'
import AssignmentDetailView from '@/views/AssignmentDetailView.vue'
import { gradeTextOf, publishResultMessage, publishedGradeOf } from '@/submissions/grades'
import { parseStudentAttempt } from '@/api/assignments/parse'
import { messageForApiError } from '@/api/errors'
import { ApiError } from '@/api/errors'
import { jsonResponse } from './helpers/fetchStub'
import type { StubHandler } from './helpers/fetchStub'
import {
  ASSIGNMENT_ID,
  assignment,
  courseHarness,
  studentHistory,
  submissionAttempt,
} from './helpers/courseFixtures'

function attemptFrom(overrides: Record<string, unknown>) {
  return parseStudentAttempt(submissionAttempt(overrides))
}

describe('成绩可见性：未发布不进学生界面', () => {
  it('未发布（grade_published_at 为 null）就是未发布', () => {
    const attempt = attemptFrom({ status: 'submitted' })
    expect(publishedGradeOf(attempt)).toEqual({ kind: 'not-published' })
    expect(gradeTextOf(publishedGradeOf(attempt))).toBe('未发布')
  })

  it('哪怕报文里带着分数，只要没发布，学生侧仍然显示未发布（防错用教师端字段）', () => {
    // 真实学生接口不会这么给；这条守住的是「有人把管理端 DTO 接进学生界面」这类缺陷：
    // 可见性只认 grade_published_at，不认「有没有分数」。
    const attempt = attemptFrom({ score: '85', feedback: '写得不错', status: 'graded' })
    const grade = publishedGradeOf(attempt)
    expect(grade.kind).toBe('not-published')
    expect(gradeTextOf(grade)).toBe('未发布')
  })

  it('已发布才显示分数与评语', () => {
    const attempt = attemptFrom({
      status: 'graded',
      score: '85.5',
      feedback: '不错',
      graded_at: '2026-10-16T11:00:00.000001Z',
      grade_published_at: '2026-10-16T11:05:00.000001Z',
    })
    const grade = publishedGradeOf(attempt)
    expect(grade.kind).toBe('published')
    expect(gradeTextOf(grade)).toBe('85.5 分')
    expect(grade.kind === 'published' ? grade.feedback : null).toBe('不错')
  })

  it('0 分是合法分数，不能被当成「未发布」或空', () => {
    const attempt = attemptFrom({
      status: 'graded',
      score: '0',
      grade_published_at: '2026-10-16T11:05:00.000001Z',
    })
    expect(gradeTextOf(publishedGradeOf(attempt))).toBe('0 分')
  })

  it('已发布但没有分数（作业未设满分，只给评语）时说清楚，而不是显示 0 分', () => {
    const attempt = attemptFrom({
      status: 'graded',
      score: null,
      feedback: '这次只看思路',
      grade_published_at: '2026-10-16T11:05:00.000001Z',
    })
    expect(gradeTextOf(publishedGradeOf(attempt))).toBe('本次只有评语，没有分数')
  })

  it('发布数量为 0 是合法成功，不报错也不假造数量', () => {
    expect(publishResultMessage(0)).toContain('0 也是成功')
    expect(publishResultMessage(3)).toContain('3 条')
  })

  it('评分冲突有可读文案（不会把后端字段名直接甩给用户）', () => {
    const message = messageForApiError(
      new ApiError({
        reason: 'http',
        status: 409,
        code: 'submission_grade_conflict',
        message: 'x',
      }),
    )
    expect(message).toContain('最新一次')
  })
})

describe('学生提交页的渲染：未发布绝不显示成分数', () => {
  async function mountStudentView(routes: Record<string, StubHandler>) {
    const { session } = await courseHarness('student', routes)
    // 详情页必须能从 URL 参数自己恢复（刷新后也成立），所以这里给它一个真的路由。
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/app/assignments/:assignmentId', component: AssignmentDetailView }],
    })
    await router.push(`/app/assignments/${ASSIGNMENT_ID}`)
    await router.isReady()
    const wrapper = mount(AssignmentDetailView, {
      global: {
        plugins: [ElementPlus, router],
        provide: { [sessionKey as symbol]: session },
      },
    })
    await flushPromises()
    return wrapper
  }

  it('未发布的评语与分数都不出现在页面上', async () => {
    const wrapper = await mountStudentView({
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions/mine`]: () =>
        jsonResponse(studentHistory([submissionAttempt({ score: '85', status: 'graded' })])),
      [`/api/v1/assignments/${ASSIGNMENT_ID}`]: () =>
        jsonResponse(assignment({ status: 'published' })),
    })

    expect(wrapper.text()).toContain('未发布')
    expect(wrapper.text()).not.toContain('85')
    expect(wrapper.text()).toContain('教师评分后还需要发布')
  })

  it('发布之后同一页面显示分数与评语（刷新就读到真实数据）', async () => {
    const wrapper = await mountStudentView({
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions/mine`]: () =>
        jsonResponse(
          studentHistory([
            submissionAttempt({
              status: 'graded',
              score: '92',
              feedback: '步骤清楚',
              graded_at: '2026-10-16T11:00:00.000001Z',
              grade_published_at: '2026-10-16T11:05:00.000001Z',
            }),
          ]),
        ),
      [`/api/v1/assignments/${ASSIGNMENT_ID}`]: () =>
        jsonResponse(assignment({ status: 'published' })),
    })

    expect(wrapper.text()).toContain('92 分')
    expect(wrapper.text()).toContain('步骤清楚')
  })

  it('没有任何提交记录（404 submission_not_found）是空态，不是错误', async () => {
    const wrapper = await mountStudentView({
      [`/api/v1/assignments/${ASSIGNMENT_ID}/submissions/mine`]: () => ({
        ok: false,
        status: 404,
        headers: { get: () => 'application/json' },
        text: () => Promise.resolve(JSON.stringify({ code: 'submission_not_found', message: '' })),
        body: null,
      }),
      [`/api/v1/assignments/${ASSIGNMENT_ID}`]: () =>
        jsonResponse(assignment({ status: 'published' })),
    })

    expect(wrapper.text()).toContain('还没有提交记录')
    expect(wrapper.text()).not.toContain('提交记录读取失败')
  })
})
