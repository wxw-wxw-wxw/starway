import { enableAutoUnmount } from '@vue/test-utils'
import { afterEach, beforeEach, vi } from 'vitest'

// 挂载到 document.body 的组件必须逐个卸载，否则测试之间会互相看到对方的 DOM。
enableAutoUnmount(afterEach)

function clearAllCookies(): void {
  for (const segment of document.cookie.split(';')) {
    const name = segment.split('=')[0]?.trim()
    if (name !== undefined && name !== '') {
      document.cookie = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/`
    }
  }
}

// jsdom 缺少这两个浏览器 API；Element Plus 的部分组件会引用它们。
if (typeof globalThis.ResizeObserver === 'undefined') {
  class ResizeObserverStub {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  }
  vi.stubGlobal('ResizeObserver', ResizeObserverStub)
}

beforeEach(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }))
  }
})

/**
 * jsdom 没有实现 ObjectURL。
 *
 * 这里装上**确定性的替身**（而不是让它在运行时随机报错），
 * 好让「离开/切会话/卸载时是否真的 revoke 了」可以断言。
 */
const createdObjectUrls: string[] = []
let objectUrlCounter = 0

Object.defineProperty(URL, 'createObjectURL', {
  writable: true,
  configurable: true,
  value: (): string => {
    objectUrlCounter += 1
    const url = `blob:starway-test/${objectUrlCounter}`
    createdObjectUrls.push(url)
    return url
  },
})

Object.defineProperty(URL, 'revokeObjectURL', {
  writable: true,
  configurable: true,
  value: vi.fn(),
})

export function createdObjectUrlCount(): number {
  return createdObjectUrls.length
}

beforeEach(() => {
  clearAllCookies()
  window.localStorage.clear()
  window.sessionStorage.clear()
  createdObjectUrls.length = 0
  objectUrlCounter = 0
  vi.mocked(URL.revokeObjectURL).mockClear()
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})
