/**
 * 课程 / 作业 / 提交的前端**可见校验**。
 *
 * 这些规则与后端的分界很清楚：前端只做「明显不合规就别发请求」的提示，
 * 真正的裁决永远是服务端（标题长度、容量上界、分数范围、文件真实类型…）。
 * 所以这里的返回是「给用户看的一句话」，而不是权限或安全结论。
 */

export interface RuleResult {
  ok: boolean
  message: string
}

const OK: RuleResult = { ok: true, message: '' }

function fail(message: string): RuleResult {
  return { ok: false, message }
}

/** 后端按 rune 计：1..120。 */
export function validateTitle(title: string): RuleResult {
  const trimmed = title.trim()
  if (trimmed === '') {
    return fail('标题不能为空。')
  }
  if ([...trimmed].length > 120) {
    return fail('标题最多 120 个字符。')
  }
  return OK
}

export function validateCapacity(raw: string): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return OK
  }
  if (!/^\d+$/.test(trimmed)) {
    return fail('容量必须是正整数；不填表示不限人数。')
  }
  const value = Number.parseInt(trimmed, 10)
  if (value <= 0) {
    return fail('容量必须大于 0；不填表示不限人数。')
  }
  return OK
}

/** 课时序号：后端要求整数且 > 0。 */
export function validatePosition(raw: string): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return fail('课时序号不能为空。')
  }
  if (!/^\d+$/.test(trimmed)) {
    return fail('课时序号必须是正整数。')
  }
  if (Number.parseInt(trimmed, 10) <= 0) {
    return fail('课时序号必须大于 0。')
  }
  return OK
}

export function validateDuration(raw: string): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return OK
  }
  if (!/^\d+$/.test(trimmed)) {
    return fail('时长必须是正整数秒数；不填表示不设置时长。')
  }
  if (Number.parseInt(trimmed, 10) <= 0) {
    return fail('时长必须大于 0 秒；不填表示不设置时长。')
  }
  return OK
}

/**
 * 满分：后端接受 `^\d+(\.\d{1,2})?$`、整数部分最多 6 位、范围 0.01..999999.99。
 * 空字符串表示「不设满分」——**不是** 0。
 */
export function validateMaxScore(raw: string): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return OK
  }
  if (!/^\d+(\.\d{1,2})?$/.test(trimmed)) {
    return fail('满分最多两位小数，例如 100 或 100.00。')
  }
  const [intPart] = trimmed.split('.')
  if (intPart.replace(/^0+/, '').length > 6) {
    return fail('满分的整数部分最多 6 位。')
  }
  const value = Number(trimmed)
  if (!(value >= 0.01 && value <= 999999.99)) {
    return fail('满分必须在 0.01 到 999999.99 之间。')
  }
  return OK
}

/**
 * 分数：必须是十进制字符串（传数字会被后端拒绝），最多两位小数，
 * 范围 0..999999.99。空字符串表示「清空分数」。
 */
export function validateScore(raw: string, maxScore: string | null): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    if (maxScore !== null) {
      return fail('这份作业设置了满分，必须给出分数（不能只写评语）。')
    }
    return OK
  }
  if (!/^\d+(\.\d{1,2})?$/.test(trimmed)) {
    return fail('分数必须是数字，最多两位小数。')
  }
  const value = Number(trimmed)
  if (!(value >= 0 && value <= 999999.99)) {
    return fail('分数必须在 0 到 999999.99 之间。')
  }
  if (maxScore === null) {
    // 没设满分的作业只能写评语；这里先拦下，避免一次注定 400 的请求。
    return fail('这份作业没有设置满分，不能给分数，只能写评语。')
  }
  if (value > Number(maxScore)) {
    return fail(`分数不能超过满分 ${maxScore}。`)
  }
  return OK
}

export function validateFeedback(raw: string): RuleResult {
  if ([...raw].length > 10_000) {
    return fail('评语最多 10000 个字符。')
  }
  return OK
}

/** 截止时间：留空表示不设；填写时必须是能被解析的本地时间。 */
export function validateDueAt(raw: string): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return OK
  }
  const parsed = new Date(trimmed)
  if (Number.isNaN(parsed.getTime())) {
    return fail('截止时间格式无法识别。')
  }
  const year = parsed.getFullYear()
  if (year < 1 || year > 9999) {
    return fail('截止时间的年份超出行范围。')
  }
  return OK
}

/** 显示用：把 `datetime-local` 的值转成后端要的 RFC3339。 */
export function localInputToRfc3339(raw: string): string | undefined {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return undefined
  }
  const parsed = new Date(trimmed)
  if (Number.isNaN(parsed.getTime())) {
    return undefined
  }
  return parsed.toISOString()
}

/** RFC3339 → `datetime-local` 输入框的值（本地时区展示，不改写时刻）。 */
export function rfc3339ToLocalInput(value: string | null): string {
  if (value === null) {
    return ''
  }
  const parsed = new Date(value)
  if (Number.isNaN(parsed.getTime())) {
    return ''
  }
  const pad = (n: number): string => String(n).padStart(2, '0')
  return `${parsed.getFullYear()}-${pad(parsed.getMonth() + 1)}-${pad(parsed.getDate())}T${pad(
    parsed.getHours(),
  )}:${pad(parsed.getMinutes())}`
}

/** 提交正文：去首尾后按 Unicode 字符计，1..100000。 */
export function validateSubmissionContent(raw: string): RuleResult {
  const trimmed = raw.trim()
  if ([...trimmed].length > 100_000) {
    return fail('正文最多 100000 个字符。')
  }
  return OK
}

/**
 * 学习进度秒数：非负整数。
 *
 * 刻意**不复用**课时的 duration 规则：进度 0 是合法事实
 * （“标记完成但还没记录时长”），而课时时长必须 > 0。
 */
export function validateProgressSeconds(raw: string): RuleResult {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return fail('请填写已学习的秒数（可以是 0）。')
  }
  if (!/^\d+$/.test(trimmed)) {
    return fail('进度必须是 0 或正整数秒数。')
  }
  if (Number.parseInt(trimmed, 10) > 1_000_000_000) {
    return fail('进度秒数过大。')
  }
  return OK
}

export interface FileCheck {
  ok: boolean
  message: string
}

/** 文件数量/大小/单文件非空的本地预检（真实类型与内容由后端裁决）。 */
export function validateSubmissionFiles(
  files: File[],
  limits: { maxCount: number; maxFileBytes: number; maxTotalBytes: number },
): FileCheck {
  if (files.length > limits.maxCount) {
    return { ok: false, message: `最多只能带 ${limits.maxCount} 个附件。` }
  }
  let total = 0
  for (const file of files) {
    if (file.size <= 0) {
      return { ok: false, message: `「${file.name}」是空文件，不能作为附件。` }
    }
    if (file.size > limits.maxFileBytes) {
      return { ok: false, message: `「${file.name}」超过单个附件上限 20MiB。` }
    }
    total += file.size
  }
  if (total > limits.maxTotalBytes) {
    return { ok: false, message: '附件总大小超过 100MiB。' }
  }
  return { ok: true, message: '' }
}

/** 正文或附件至少一种。 */
export function validateSubmissionIsNotEmpty(content: string, files: File[]): FileCheck {
  if (content.trim() === '' && files.length === 0) {
    return { ok: false, message: '正文和附件至少要有一个。' }
  }
  return { ok: true, message: '' }
}
