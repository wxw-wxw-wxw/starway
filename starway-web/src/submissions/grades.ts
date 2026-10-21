import type { ManagedAttemptDetail, StudentAttempt } from '@/api/assignments/parse'

/**
 * 「学生能看到什么成绩」的唯一判定点。
 *
 * 后端契约：学生历史里**未发布**的 `score`/`feedback`/`graded_at`/`grade_published_at`
 * 会被整个省略，且 `status` 被强制成 `submitted`；发布之后 `status` 才是 `graded`。
 *
 * 所以这里不用「有没有分数」判断可见性，只用 `grade_published_at`：
 * 有无分数的作业可以只发评语（score 为 null 但确实已发布），
 * 而**未发布**的成绩哪怕带着分数也不许进入学生界面 —— 学生侧一律显示「未发布」，
 * 绝不显示 0 分，也不拿教师详情接口的字段来补全。
 */
export type StudentGrade =
  { kind: 'published'; score: string | null; feedback: string | null } | { kind: 'not-published' }

export function publishedGradeOf(attempt: StudentAttempt): StudentGrade {
  if (attempt.gradePublishedAt === null) {
    return { kind: 'not-published' }
  }
  return { kind: 'published', score: attempt.score, feedback: attempt.feedback }
}

/** 展示文案：未发布就说未发布；已发布但没有分数时说明只给了评语。 */
export function gradeTextOf(grade: StudentGrade): string {
  if (grade.kind === 'not-published') {
    return '未发布'
  }
  return grade.score === null ? '本次只有评语，没有分数' : `${grade.score} 分`
}

/**
 * 发布回执的文案：`published_count` 为 0 是**合法成功**（没有可发布的最新已评分次数），
 * 既不能报错，也不能假造一个数量出来。
 */
export function publishResultMessage(publishedCount: number): string {
  return publishedCount === 0
    ? '没有需要发布的最新已评分次数（0 也是成功）。'
    : `已发布 ${publishedCount} 条成绩。`
}

/**
 * 教师侧「这次是不是已评分」——用管理端 DTO 的真实字段（score/feedback 未评分时是 null），
 * 与「是否已发布」分开看：评分 ≠ 发布。
 */
export function isGradedAttempt(detail: ManagedAttemptDetail): boolean {
  return detail.attempt.status === 'graded'
}

export function isPublishedAttempt(detail: ManagedAttemptDetail): boolean {
  return detail.attempt.gradePublishedAt !== null
}
