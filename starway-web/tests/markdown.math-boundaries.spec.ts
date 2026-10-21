import { describe, expect, it } from 'vitest'
import { renderMarkdown } from '@/markdown/render'

function rendered(source: string): HTMLDivElement {
  const root = document.createElement('div')
  root.innerHTML = renderMarkdown(source)
  return root
}

function visibleText(root: HTMLDivElement): string {
  const clone = root.cloneNode(true) as HTMLDivElement
  // 隐藏的读屏 MathML 可能保留 TeX annotation；它不是截图中的可见原始命令。
  clone.querySelectorAll('.katex-mathml').forEach((node) => node.remove())
  return clone.textContent ?? ''
}

describe('模型公式的真实段落边界', () => {
  it('截图中的无空行写法：连续两块公式均渲染，不留下裸命令', () => {
    const root = rendered(String.raw`令
\[
f'(x)=0,
\]
得到
\[
x=0\quad \text{或}\quad e^x=2a.
\]`)
    expect(root.querySelectorAll('.katex-display')).toHaveLength(2)
    expect(root.querySelectorAll('.katex-error')).toHaveLength(0)
    expect(root.textContent).toContain('得到')
    expect(visibleText(root)).not.toContain('\\quad')
    expect(root.textContent).not.toContain('\\[')
    expect(root.textContent).not.toContain('\\]')
  })

  it('同行与独立公式都保留结束符后面的正文', () => {
    const root = rendered(String.raw`令 \[x=0\]，得到结论。

\[f'(x)=x(e^x-2a)\] 因此只有一个零点。`)
    expect(root.querySelectorAll('.katex-display')).toHaveLength(2)
    expect(root.textContent).toContain('，得到结论。')
    expect(root.textContent).toContain('因此只有一个零点。')
    expect(renderMarkdown(String.raw`令 \[x=0\]`)).not.toContain('<p class="katex-block">')
  })

  it.each([
    String.raw`> 令
> \[
> x=0
> \]
> 因此成立。`,
    String.raw`- 令
  \[
  x=0
  \]
  因此成立。`,
  ])('引用或列表内的数学不吞容器正文', (source) => {
    const root = rendered(source)
    expect(root.querySelectorAll('.katex-display')).toHaveLength(1)
    expect(root.textContent).toContain('因此成立。')
  })

  it('真实单调性表与盒装多行结论均可渲染', () => {
    const root = rendered(String.raw`列表讨论：
\[
\begin{array}{c|ccccc}
x & (-\infty,0) & 0 & (0,\ln(2a)) & \ln(2a) & (\ln(2a),+\infty)\\
\hline
f'(x) & + & 0 & - & 0 & +\\
f(x) & \nearrow & \text{极大} & \searrow & \text{极小} & \nearrow
\end{array}
\]
结论：
\[
\boxed{\begin{aligned}
a\le0 &: \quad (-\infty,0)\text{上递减};\\
a=\frac12 &: \quad f(x)\text{在}\mathbb R\text{上递增}.
\end{aligned}}
\]`)
    expect(root.querySelectorAll('.katex-display')).toHaveLength(2)
    expect(root.querySelector('.katex-error')).toBeNull()
    expect(root.textContent).toContain('结论')
    expect(visibleText(root)).not.toContain('\\begin')
  })

  it.each(['```tex\n\\[x=0\\]\n```', '`\\[x=0\\]`', '    \\[x=0\\]'])(
    '代码里的公式分隔符保持源码，不改成数学',
    (source) => {
      const root = rendered(source)
      expect(root.querySelector('.katex')).toBeNull()
      expect(root.querySelector('code')?.textContent).toContain('\\[x=0\\]')
    },
  )

  it('未闭合公式不跨空段落寻找结束符，也不吞后面的代码块', () => {
    const root = rendered('前文 \\[没有闭合\n\n```tex\n\\]\n```\n\n后文 \\[x=1\\] 仍保留。')
    expect(root.querySelectorAll('.katex-display')).toHaveLength(1)
    expect(root.querySelector('code')?.textContent).toContain('\\]')
    expect(root.textContent).toContain('没有闭合')
    expect(root.textContent).toContain('仍保留')
  })

  it('四种分隔符共存，展示公式仍禁止危险链接与脚本', () => {
    const root = rendered(String.raw`$a$ 与 \(b\)。
$$c$$
\[d\]
\[\href{javascript:alert(1)}{x}\]
<script>alert(2)</script>`)
    expect(root.querySelectorAll('.katex').length).toBeGreaterThanOrEqual(4)
    expect(root.querySelectorAll('.katex-display')).toHaveLength(3)
    expect(root.querySelector('script')).toBeNull()
    expect(root.querySelector('[href^="javascript:"]')).toBeNull()
  })
})
