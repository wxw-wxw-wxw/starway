import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { compileTemplate, parse } from 'vue/compiler-sfc'
import { describe, expect, it } from 'vitest'

describe('课时进度的浏览器可见性编译契约', () => {
  it('不能把进度表单编译进原生 inert template 元素', () => {
    const source = readFileSync(resolve(process.cwd(), 'src/views/CourseLearnView.vue'), 'utf8')
    const { descriptor } = parse(source)
    const compiled = compileTemplate({
      source: descriptor.template!.content,
      filename: 'CourseLearnView.vue',
      id: 'course-progress-visibility',
    })
    expect(compiled.errors).toEqual([])
    expect(compiled.code).toContain('保存进度')
    expect(compiled.code).not.toMatch(/_createElement(?:VNode|Block)\(\s*["']template["']/)
  })
})
