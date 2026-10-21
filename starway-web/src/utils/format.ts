/**
 * 展示用格式化。只处理后端 DTO 里的值，不接收密码或令牌。
 */

/** RFC3339 时间串转本地可读文本；无法解析时给出明确说明而不是 Invalid Date。 */
export function formatDateTime(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) {
    return '时间格式无法识别'
  }
  return new Intl.DateTimeFormat('zh-CN', {
    dateStyle: 'medium',
    timeStyle: 'medium',
  }).format(date)
}
