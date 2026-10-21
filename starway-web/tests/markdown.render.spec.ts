import katex from 'katex'
import { describe, expect, it } from 'vitest'

import { renderMarkdown, renderMarkdownInline, sanitizeHtml } from '@/markdown/render'

/**
 * 渲染安全的正负对照。
 *
 * 这里断言的是「不可信文本经过这条链路之后能变成什么」：
 * 一定要有正向证据（公式/表格真的渲染出来了），否则「没有 script 标签」
 * 可能只是因为整段渲染早早就失败了。
 */
describe('Markdown 正向能力', () => {
  it('段落、列表、代码、表格都能渲染', () => {
    const html = renderMarkdown(
      [
        '第一段',
        '',
        '- 一',
        '- 二',
        '',
        '| 列 | 值 |',
        '| --- | --- |',
        '| a | 1 |',
        '',
        '```ts',
        'const x = 1',
        '```',
      ].join('\n'),
    )
    expect(html).toContain('<p>第一段</p>')
    expect(html).toContain('<li>一</li>')
    expect(html).toContain('<table>')
    expect(html).toContain('<code')
    expect(html).toContain('const x = 1')
  })

  it('行内公式 $...$ 渲染成 KaTeX', () => {
    const html = renderMarkdown('设 $x^2 + 1$ 为…')
    expect(html).toContain('katex')
    expect(html).not.toContain('$x^2')
  })

  it('块公式 $$...$$ 渲染成 KaTeX 展示态', () => {
    const html = renderMarkdown('$$\n\\int_0^1 x dx\n$$')
    expect(html).toContain('katex-display')
  })

  it('兼容 \\(...\\) 与 \\[...\\] 两种常见写法', () => {
    const inline = renderMarkdown('这是 \\(a+b\\) 的写法')
    expect(inline).toContain('katex')
    const block = renderMarkdown('\\[\n a^2 + b^2 = c^2\n\\]')
    expect(block).toContain('katex-display')
  })
})

describe('Markdown 安全负向对照', () => {
  it('原始 HTML 与 script/onerror 一律转义，不进 DOM', () => {
    const html = renderMarkdown('<script>alert(1)</script>\n\n<img src=x onerror="alert(2)">')

    // 以 DOM 为准断言：不能只做字符串包含判断，否则「转义后的纯文本」会误判成泄露。
    const container = document.createElement('div')
    container.innerHTML = html
    expect(container.querySelector('script')).toBeNull()
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('[onerror]')).toBeNull()
    expect(container.querySelector('[onclick]')).toBeNull()

    // 同时要有正向证据：原文以转义文本形式可见，说明是被转义而不是整段丢弃。
    expect(html).toContain('&lt;script&gt;')
    expect(html).toContain('&lt;img')
  })

  it('危险协议的链接不生成 a 标签', () => {
    for (const href of [
      'javascript:alert(1)',
      'data:text/html,<b>x</b>',
      'file:///etc/passwd',
      '//evil.example/x',
    ]) {
      const html = renderMarkdown(`[点我](${href})`)
      expect(html).not.toContain('href')
      // 文字保留，链接能力被拿掉。
      expect(html).toContain('点我')
    }
  })

  it('安全的 http/https 链接保留，并带 noopener/noreferrer', () => {
    const html = renderMarkdown('[例子](https://example.com/a)')
    expect(html).toContain('href="https://example.com/a"')
    expect(html).toContain('rel="noopener noreferrer"')
    expect(html).toContain('target="_blank"')
  })

  it('模型给的外部图片不自动加载', () => {
    const html = renderMarkdown('![说明](https://tracker.example/pixel.png)')
    expect(html).not.toContain('<img')
    expect(html).not.toContain('tracker.example')
    expect(html).toContain('未加载外部图片')
  })

  it('代码块里的 $ 不当公式处理', () => {
    const html = renderMarkdown('```sh\necho "$HOME and $PATH"\n```')
    expect(html).toContain('$HOME')
    expect(html).not.toContain('katex')
  })

  it('行内代码里的 $ 同样不当公式', () => {
    const html = renderMarkdown('价格写作 `$100` 元')
    expect(html).toContain('$100')
    expect(html).not.toContain('katex')
  })

  it('坏公式退化成可读文本，不抛异常也不清空整段', () => {
    let html = ''
    expect(() => {
      html = renderMarkdown('前面 $\\frac{1}{$ 后面')
    }).not.toThrow()
    expect(html).toContain('前面')
    expect(html).toContain('后面')
  })

  it('KaTeX 的 trust 关闭：\\href 之类不会变成真链接', () => {
    const html = renderMarkdown('$\\href{javascript:alert(1)}{x}$')
    expect(html).not.toContain('href="javascript')
    expect(html).not.toContain('<script')
  })

  it('不受控的宏展开有上限，不会把页面拖死', () => {
    const bomb = '$\\def\\x{\\x\\x}\\x$'
    let html = ''
    expect(() => {
      html = renderMarkdown(bomb)
    }).not.toThrow()
    // 展开被 maxExpand 截断：要么是可读的错误文本，要么是有限输出，总之不是死循环。
    expect(html.length).toBeLessThan(200_000)
  })

  it('行内渲染不产生块级结构', () => {
    const html = renderMarkdownInline('**粗** 与 `码`')
    expect(html).toContain('<strong>粗</strong>')
    expect(html).not.toContain('<p>')
  })
})

/**
 * 单独对最后一道清洗做正负对照。
 *
 * 这一层要能在「渲染规则将来写错」时仍然挡住危险内容，
 * 所以直接喂它一段原始 HTML，而不是绕经 markdown-it。
 */
describe('最后一道清洗', () => {
  it('剥掉 script、事件处理属性和危险协议', () => {
    const dirty =
      '<p>ok</p><script>alert(1)</script><img src=x onerror="alert(2)"><a href="javascript:alert(3)">x</a>'
    const container = document.createElement('div')
    container.innerHTML = sanitizeHtml(dirty)

    expect(container.querySelector('script')).toBeNull()
    expect(container.querySelector('[onerror]')).toBeNull()
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull()
    // 正向对照：正常段落必须留下来，否则「拦住了」可能只是因为整段被丢了。
    expect(container.querySelector('p')?.textContent).toBe('ok')
  })

  it('保留 KaTeX 需要的 MathML 与安全链接属性', () => {
    const math = katex.renderToString('x^2', { throwOnError: false })
    const kept = sanitizeHtml(math)
    expect(kept).toContain('<math')
    expect(kept).toContain('class="katex"')

    const link = sanitizeHtml(
      '<a href="https://example.com/a" rel="noopener noreferrer" target="_blank">t</a>',
    )
    expect(link).toContain('target="_blank"')
    expect(link).toContain('rel="noopener noreferrer"')
  })
})
