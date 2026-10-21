import markdownItKatexModule from '@vscode/markdown-it-katex'
import DOMPurify from 'dompurify'
import katex from 'katex'
import MarkdownIt from 'markdown-it'
import type Token from 'markdown-it/lib/token.mjs'

import 'katex/dist/katex.min.css'

/**
 * 取 CommonJS 插件的真正默认导出。
 *
 * 这个包是 CJS 的，经过 Vite 预打包后在浏览器里拿到的可能是**命名空间对象**
 * （函数挂在 `.default` 上），而不是函数本身。照着 `md.use(fn)` 直接调
 * 会在启动时就抛 `plugin.apply is not a function`，整个应用白屏 ——
 * 而 vitest 的互操作路径不同，单测反而发现不了。所以这里两种形状都接受。
 */
function resolveDefaultExport<T>(moduleValue: unknown, where: string): T {
  if (typeof moduleValue === 'function') {
    return moduleValue as T
  }
  const candidate = (moduleValue as { default?: unknown } | null)?.default
  if (typeof candidate === 'function') {
    return candidate as T
  }
  throw new Error(`${where} 的模块形状不认识：既不是函数也没有可用的 default 导出`)
}

/**
 * 模型与历史正文都是**不可信输入**。
 *
 * 因此这条链路是固定的：
 *   原文 → markdown-it（关闭原始 HTML）→ 受控渲染器 → 白名单清洗 → 才能交给 v-html。
 * 组件里绝不允许把 API 字符串直接绑到 v-html 上。
 */

const SAFE_PROTOCOLS = new Set(['http:', 'https:'])

/**
 * 只放行 http/https，以及本站的根相对路径。
 * `javascript:` / `data:` / `file:` / 协议相对 `//host` 一律拒绝。
 */
function isAllowedHref(href: string): boolean {
  if (href === '') {
    return false
  }
  if (href.startsWith('//')) {
    return false
  }
  if (href.startsWith('/')) {
    // 站内相对路径可以；带反斜杠的混淆写法不接受。
    return !href.includes('\\')
  }
  try {
    return SAFE_PROTOCOLS.has(new URL(href).protocol)
  } catch {
    return false
  }
}

/**
 * 把 KaTeX 包一层，收紧资源上限。
 *
 * `trust: false` 关掉 \href、\htmlClass 这类能注入行为的命令；
 * maxExpand/maxSize 限制宏展开与尺寸；throwOnError: false 让坏公式
 * 退化成可读的错误文本，而不是把整页炸掉。
 */
const boundedKatex = {
  ...katex,
  renderToString(tex: string, options?: katex.KatexOptions): string {
    return katex.renderToString(tex, {
      ...options,
      trust: false,
      strict: 'ignore',
      throwOnError: false,
      maxExpand: 1000,
      maxSize: 50,
    })
  },
}

function createRenderer(): MarkdownIt {
  const md = new MarkdownIt({
    // 关键：原始 HTML 一律当纯文本转义，绝不放行。
    html: false,
    // 不做自动链接：避免把正文里的裸串变成可点链接。
    linkify: false,
    typographer: false,
    breaks: true,
  })

  const katexPlugin = resolveDefaultExport<
    (md: MarkdownIt, options?: { katex?: unknown; throwOnError?: boolean }) => MarkdownIt
  >(markdownItKatexModule, '@vscode/markdown-it-katex')
  md.use(katexPlugin, { katex: boundedKatex, throwOnError: false })

  // 两种括号分隔符都在段落内部识别：模型经常不在正文与 \[ 之间留空行。
  // 输入限定在 Markdown 已划分的段落里，不跨代码块/空段落寻找闭合符。
  md.inline.ruler.before('escape', 'math_brackets_inline', (state, silent) => {
    const start = state.pos
    const opener = state.src.slice(start, start + 2)
    if (opener !== '\\(' && opener !== '\\[') {
      return false
    }
    const display = opener === '\\['
    const closer = display ? '\\]' : '\\)'
    let close = state.src.indexOf(closer, start + 2)
    // 双反斜杠是 TeX 换行或转义，不能把其中一半当成闭合符。
    while (close >= 0) {
      let slashes = 0
      for (let at = close - 1; at >= start + 2 && state.src[at] === '\\'; at -= 1) {
        slashes += 1
      }
      if (slashes % 2 === 0) break
      close = state.src.indexOf(closer, close + 2)
    }
    if (close < 0) {
      return false
    }
    if (!silent) {
      const token = state.push(display ? 'math_brackets_display' : 'math_inline', 'math', 0)
      token.markup = opener
      token.content = state.src.slice(start + 2, close)
    }
    state.pos = close + 2
    return true
  })

  // 用 span 包装展示公式，避免在普通段落里嵌套 p；不吞闭合符后面的正文。
  md.renderer.rules.math_brackets_display = (tokens, index) =>
    `<span class="math-display">${boundedKatex.renderToString(tokens[index]?.content ?? '', {
      displayMode: true,
    })}</span>`

  // 链接：只有通过协议白名单才保留，且外链必须带 noopener/noreferrer。
  md.renderer.rules.link_open = (tokens: Token[], idx: number, options, _env, self) => {
    const token = tokens[idx]
    const href = token?.attrGet('href') ?? ''
    if (token === undefined || !isAllowedHref(href)) {
      // 危险链接：连标签都不生成，正文退化成纯文本。
      return ''
    }
    token.attrSet('rel', 'noopener noreferrer')
    if (!href.startsWith('/')) {
      token.attrSet('target', '_blank')
    }
    return self.renderToken(tokens, idx, options)
  }

  md.renderer.rules.link_close = () => '</a>'

  // 图片：模型给的外部图片一律**不自动加载**（避免跟踪与泄露），
  // 用户自己的图片走授权预览组件，不经过 Markdown。
  md.renderer.rules.image = (tokens: Token[], idx: number) => {
    const token = tokens[idx]
    const alt = (token?.content ?? '').trim()
    const label = alt === '' ? '图片' : alt.slice(0, 120)
    return `<span class="md-image-blocked" data-blocked-image="1">[未加载外部图片：${escapeHtml(label)}]</span>`
  }

  return md
}

function escapeHtml(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
}

const renderer = createRenderer()

/**
 * 清洗器是最后一道：即使某个渲染规则将来写错，危险属性也进不了 DOM。
 *
 * 两个实测过的坑，都记在这里免得以后重犯：
 * - **不用** `USE_PROFILES`：它会覆盖 `ADD_ATTR`，把 rel/target 一并剥掉；
 *   DOMPurify 的默认白名单本身就含 MathML 与 SVG（KaTeX 需要）。
 * - **不覆盖** `ALLOWED_URI_REGEXP`：那个正则不仅校验 href/src，
 *   也会拿**非 URI 属性**的值去比对（`rel="noopener noreferrer"` 因此被整条剥掉）。
 *   协议白名单交给上面的链接渲染规则把关，这里用 DOMPurify 自带的默认正则
 *   （它本身就拒绝 javascript: 与 data:，只有 img 这类标签才放行 data:）。
 *
 * KaTeX 同时输出可视 HTML 和读屏 MathML；隐藏的 MathML 可能含原始 TeX，
 * 不能把 DOM.textContent 中的 annotation 误判为屏幕上漏渲染。这里不额外放宽白名单。
 */
const SANITIZE_CONFIG = {
  ADD_ATTR: ['target'],
}

/**
 * 对外暴露的最后一道清洗。
 *
 * 单独导出是为了能直接对它做正负对照：即使某个渲染规则将来写错，
 * 这里也必须把 script/onerror/危险协议挡在 DOM 之外。
 */
export function sanitizeHtml(html: string): string {
  const result = DOMPurify.sanitize(html, SANITIZE_CONFIG)
  // DOMPurify 的类型允许返回 TrustedHTML（配置了 RETURN_TRUSTED_TYPE 时），
  // 这里没开那个选项，运行时一定是字符串。
  return typeof result === 'string' ? result : String(result)
}

export function renderMarkdown(source: string): string {
  if (source === '') {
    return ''
  }
  return sanitizeHtml(renderer.render(source))
}

/** 渲染单行文本（提示、步骤说明等），不产生块级结构。 */
export function renderMarkdownInline(source: string): string {
  if (source === '') {
    return ''
  }
  return sanitizeHtml(renderer.renderInline(source))
}

export { isAllowedHref }
