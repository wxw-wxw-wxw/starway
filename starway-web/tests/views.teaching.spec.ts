import { describe, expect, it } from 'vitest'

import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { sessionKey } from '@/auth/useSession'
import AssignmentDetailView from '@/views/AssignmentDetailView.vue'
import TeachingAssignmentView from '@/views/TeachingAssignmentView.vue'
import TeachingCoursesView from '@/views/TeachingCoursesView.vue'
import TeachingCourseView from '@/views/TeachingCourseView.vue'
import { jsonResponse } from './helpers/fetchStub'
import type { StubHandler } from './helpers/fetchStub'
import {
  ASSIGNMENT_ID,
  ATTEMPT_ID,
  COURSE_ID,
  SUBMISSION_ID,
  assignment,
  attemptDetail,
  course,
  courseHarness,
  coursePage,
  lesson,
  lessonList,
  managedAttempt,
  managedList,
  managedListItem,
  submissionHistory,
} from './helpers/courseFixtures'

const COURSES = '/api/v1/courses'
const COURSE = `${COURSES}/${COURSE_ID}`
const ASSIGNMENT = `/api/v1/assignments/${ASSIGNMENT_ID}`

async function mountView(
  component: unknown,
  role: 'student' | 'teacher',
  path: string,
  routes: Record<string, StubHandler>,
) {
  const { session, stub } = await courseHarness(role, routes)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path, component: component as never }],
  })
  await router.push(path.replace(':courseId', COURSE_ID).replace(':assignmentId', ASSIGNMENT_ID))
  await router.isReady()
  const wrapper = mount(component as never, {
    global: { plugins: [ElementPlus, router], provide: { [sessionKey as symbol]: session } },
  })
  await flushPromises()
  return { wrapper, stub }
}

describe('教师侧页面：真实形状下能渲染并给出真实操作入口', () => {
  it('教学管理：创建课程表单与「我的课程」列表（含发布/归档入口）', async () => {
    const { wrapper } = await mountView(TeachingCoursesView, 'teacher', '/app/teaching', {
      [COURSES]: () => jsonResponse(coursePage([course({ status: 'draft' })])),
    })

    expect(wrapper.text()).toContain('创建课程')
    expect(wrapper.text()).toContain('合成课程')
    expect(wrapper.text()).toContain('草稿')
    // 草稿课程允许发布与归档（归档要二次确认，所以文案带省略号）。
    expect(wrapper.findAll('button').some((item) => item.text().includes('发布课程'))).toBe(true)
    expect(wrapper.findAll('button').some((item) => item.text().includes('归档'))).toBe(true)
    // 归档课程不能再出现发布入口。
    expect(wrapper.findAll('button').some((item) => item.text().includes('恢复发布'))).toBe(false)
  })

  it('课程维护页：资料表单用服务端原始时间戳做并发令牌，并列出课时与作业', async () => {
    const { wrapper } = await mountView(
      TeachingCourseView,
      'teacher',
      '/app/teaching/courses/:courseId',
      {
        [`${COURSE}/assignments`]: () =>
          jsonResponse({ items: [assignment({ status: 'draft' })], limit: 20, offset: 0 }),
        [`${COURSE}/lessons`]: () => jsonResponse(lessonList([lesson()])),
        [COURSE]: () => jsonResponse(course({ status: 'published' })),
      },
    )

    expect(wrapper.text()).toContain('课程资料')
    // 并发令牌是原始字符串，页面上直接可见，便于核对「回传的就是它」。
    expect(wrapper.text()).toContain('2026-10-16T09:12:34.123456Z')
    expect(wrapper.text()).toContain('合成课时')
    expect(wrapper.text()).toContain('添加课时')
    expect(wrapper.text()).toContain('合成作业')
    expect(wrapper.text()).toContain('新建作业')
  })

  it('已归档课程：不显示会失败的保存与加课时入口', async () => {
    const { wrapper } = await mountView(
      TeachingCourseView,
      'teacher',
      '/app/teaching/courses/:courseId',
      {
        [`${COURSE}/assignments`]: () => jsonResponse({ items: [], limit: 20, offset: 0 }),
        [`${COURSE}/lessons`]: () => jsonResponse(lessonList([])),
        [COURSE]: () => jsonResponse(course({ status: 'archived' })),
      },
    )

    expect(wrapper.text()).toContain('课程已归档，不能再修改资料')
    expect(wrapper.text()).toContain('课程已归档，不能再添加课时')
    const saveButtons = wrapper
      .findAll('button')
      .filter(
        (item) => item.text().includes('保存资料') && item.attributes('disabled') === undefined,
      )
    expect(saveButtons).toHaveLength(0)
  })

  it('作业管理页：提交列表用真实字段渲染，并给出发布成绩入口', async () => {
    const { wrapper } = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100.00' })),
        [`${ASSIGNMENT}/submissions`]: () =>
          jsonResponse(
            managedList([
              managedListItem({
                latest_attempt_status: 'graded',
                grade_published: false,
                score: '88',
              }),
            ]),
          ),
      },
    )

    expect(wrapper.text()).toContain('学生提交')
    expect(wrapper.text()).toContain('stu_alice')
    expect(wrapper.text()).toContain('已评分')
    expect(wrapper.text()).toContain('未发布')
    expect(wrapper.findAll('button').some((item) => item.text().includes('发布成绩'))).toBe(true)
  })

  it('作业管理页：查看某次提交后能打开评分表单，并说明「评分不等于发布」', async () => {
    const { wrapper } = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [`/api/v1/submission-attempts/${ATTEMPT_ID}`]: () => jsonResponse(attemptDetail()),
        [`/api/v1/submissions/${SUBMISSION_ID}/attempts`]: () =>
          jsonResponse(submissionHistory([managedAttempt()])),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100.00' })),
        [`${ASSIGNMENT}/submissions`]: () => jsonResponse(managedList([managedListItem()])),
      },
    )

    const viewButton = wrapper.findAll('button').find((item) => item.text().includes('查看次数'))
    await viewButton?.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('给第 1 次评分')
    expect(wrapper.text()).toContain('评分不等于发布')
    expect(wrapper.findAll('button').some((item) => item.text().includes('保存评分'))).toBe(true)
  })

  it('历次记录「最新在前」时仍默认选中权威认定的最新次数（不按数组位置猜）', async () => {
    const OLD_ATTEMPT = 't0000000-0000-4000-8000-000000000009'
    const { wrapper } = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [`/api/v1/submission-attempts/${OLD_ATTEMPT}`]: () =>
          jsonResponse(attemptDetail({ id: OLD_ATTEMPT, attempt_number: 1, version: 2 })),
        [`/api/v1/submission-attempts/${ATTEMPT_ID}`]: () =>
          jsonResponse(attemptDetail({ attempt_number: 2, version: 1 })),
        [`/api/v1/submissions/${SUBMISSION_ID}/attempts`]: () =>
          // 真实接口是 attempt_number DESC：最新（第 2 次）在前。
          jsonResponse(
            submissionHistory(
              [
                managedAttempt({ attempt_number: 2, version: 1 }),
                managedAttempt({ id: OLD_ATTEMPT, attempt_number: 1, version: 2 }),
              ],
              { latest_attempt_number: 2 },
            ),
          ),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100.00' })),
        [`${ASSIGNMENT}/submissions`]: () =>
          jsonResponse(managedList([managedListItem({ latest_attempt_number: 2 })])),
      },
    )

    const viewButton = wrapper.findAll('button').find((item) => item.text().includes('查看次数'))
    await viewButton?.trigger('click')
    await flushPromises()

    // 默认选中的必须是第 2 次（最新），而不是数组第一位之外的猜测结果。
    expect(wrapper.text()).toContain('给第 2 次评分')
    expect(wrapper.text()).toContain('最新')
    const saveButton = wrapper.findAll('button').find((item) => item.text().includes('保存评分'))
    expect(saveButton?.attributes('disabled')).toBeUndefined()

    // 手动切到旧次数：必须给出提示并禁用评分（后端也会 409 拒绝）。
    const oldRowButton = wrapper
      .findAll('button')
      .filter((item) => item.text().includes('查看/评分'))
      .at(-1)
    await oldRowButton?.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('给第 1 次评分')
    expect(wrapper.text()).toContain('这不是这名学生的最新一次提交')
    const blockedButton = wrapper.findAll('button').find((item) => item.text().includes('保存评分'))
    expect(blockedButton?.attributes('disabled')).toBeDefined()
  })

  it('评分成功后成功提示要真的留在页面上（不能被保存触发的重渲染清掉）', async () => {
    const { wrapper, stub } = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [`/api/v1/submission-attempts/${ATTEMPT_ID}/grade`]: () =>
          jsonResponse(
            attemptDetail({
              status: 'graded',
              score: '88.50',
              feedback: '不错',
              graded_at: '2026-10-16T11:00:00.000001Z',
              version: 2,
            }),
          ),
        [`/api/v1/submission-attempts/${ATTEMPT_ID}`]: () => jsonResponse(attemptDetail()),
        [`/api/v1/submissions/${SUBMISSION_ID}/attempts`]: () =>
          jsonResponse(submissionHistory([managedAttempt()])),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100.00' })),
        [`${ASSIGNMENT}/submissions`]: () => jsonResponse(managedList([managedListItem()])),
      },
    )

    const viewButton = wrapper.findAll('button').find((item) => item.text().includes('查看次数'))
    await viewButton?.trigger('click')
    await flushPromises()

    const scoreInput = wrapper.find('input[placeholder="例如 85.5"]')
    await scoreInput.setValue('88.5')
    // 这个按钮是表单里的 submit：jsdom 不会因为程序化点击就提交表单，
    // 所以这里直接派发表单的 submit 事件（真实浏览器里点按钮即可）。
    const gradeForm = scoreInput.element.closest('form')
    expect(gradeForm).not.toBeNull()
    gradeForm?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()

    const trace = stub.calls.map((call) => `${call.method} ${call.url}`).join(' | ')
    expect(trace).toContain('PUT')
    expect(`${wrapper.text()} ||| ${trace}`).toContain('已保存评分')
    expect(wrapper.text()).toContain('学生此时还看不到')
  })

  it('评分同步历次列表，发布后重读并撤销未发布提示', async () => {
    let graded = false
    let published = false
    const current = () =>
      managedAttempt({
        status: graded ? 'graded' : 'submitted',
        score: graded ? '88.50' : null,
        feedback: graded ? '不错' : null,
        graded_at: graded ? '2026-10-16T11:00:00.000001Z' : null,
        grade_published_at: published ? '2026-10-16T12:00:00.000001Z' : null,
        version: published ? 3 : graded ? 2 : 1,
      })
    const { wrapper } = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [`/api/v1/submission-attempts/${ATTEMPT_ID}/grade`]: () => {
          graded = true
          return jsonResponse(attemptDetail(current()))
        },
        [`/api/v1/submission-attempts/${ATTEMPT_ID}`]: () => jsonResponse(attemptDetail(current())),
        [`/api/v1/submissions/${SUBMISSION_ID}/attempts`]: () =>
          jsonResponse(submissionHistory([current()])),
        [`${ASSIGNMENT}/grades/publish`]: () => {
          published = true
          return jsonResponse({ published_count: 1 })
        },
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100.00' })),
        [`${ASSIGNMENT}/submissions`]: () =>
          jsonResponse(
            managedList([
              managedListItem({
                latest_attempt_status: graded ? 'graded' : 'submitted',
                score: graded ? '88.50' : null,
                grade_published: published,
              }),
            ]),
          ),
      },
    )
    await wrapper
      .findAll('button')
      .find((button) => button.text().includes('查看次数'))
      ?.trigger('click')
    await flushPromises()
    const input = wrapper.find('input[placeholder="例如 85.5"]')
    await input.setValue('88.5')
    input.element
      .closest('form')
      ?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(wrapper.find('.attempt-list').text()).toContain('v2')
    expect(wrapper.find('.data-table').text()).toContain('88.50')
    expect(wrapper.text()).toContain('学生此时还看不到')
    await wrapper
      .findAll('button')
      .find((button) => button.text() === '发布成绩…')
      ?.trigger('click')
    await wrapper
      .findAll('button')
      .find((button) => button.text() === '确认发布当前最新已评分次数')
      ?.trigger('click')
    await flushPromises()
    expect(wrapper.find('.attempt-list').text()).toContain('v3')
    expect(wrapper.find('.data-table').text()).toContain('已发布')
    expect(wrapper.text()).not.toContain('学生此时还看不到')
  })

  it('草稿作业：给出保存入口；已发布作业：不显示会失败的编辑保存', async () => {
    const draft = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'draft' })),
        [`${ASSIGNMENT}/submissions`]: () => jsonResponse(managedList([])),
      },
    )
    expect(draft.wrapper.text()).toContain('保存（用 v1 作为期望版本）')

    const published = await mountView(
      TeachingAssignmentView,
      'teacher',
      '/app/teaching/assignments/:assignmentId',
      {
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published' })),
        [`${ASSIGNMENT}/submissions`]: () => jsonResponse(managedList([])),
      },
    )
    expect(published.wrapper.text()).toContain('已发布的作业不能修改内容')
  })
})

describe('学生提交页：真实提交表单', () => {
  it('可提交的作业显示正文、附件输入与期望版本说明', async () => {
    const { wrapper } = await mountView(
      AssignmentDetailView,
      'student',
      '/app/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions/mine`]: () => jsonResponse(submissionHistory([])),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'published', max_score: '100' })),
      },
    )

    expect(wrapper.text()).toContain('提交作业')
    expect(wrapper.find('input[type="file"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('正文最多 100000 字')
    expect(wrapper.text()).toContain('本次提交的期望版本：0')
  })

  it('未发布的作业不给提交入口', async () => {
    const { wrapper } = await mountView(
      AssignmentDetailView,
      'student',
      '/app/assignments/:assignmentId',
      {
        [`${ASSIGNMENT}/submissions/mine`]: () => jsonResponse(submissionHistory([])),
        [ASSIGNMENT]: () => jsonResponse(assignment({ status: 'draft' })),
      },
    )

    expect(wrapper.text()).toContain('不接受提交')
    expect(wrapper.find('input[type="file"]').exists()).toBe(false)
  })
})
