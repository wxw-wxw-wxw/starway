import { fileURLToPath, URL } from 'node:url'

import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vitest/config'

/**
 * 开发入口固定为 http://localhost:5173。
 *
 * - 不设置 server.host，沿用 Vite 默认的 loopback 绑定（不监听所有网卡）。
 * - strictPort：端口被占用直接失败，绝不自动跳端口，否则浏览器 Origin 与
 *   后端 AUTH_PUBLIC_ORIGIN 会失配。
 * - /api 代理直接转发到 Go 后端，不重写路径、不注入伪造 Origin（changeOrigin 保持 false），
 *   浏览器发出的 Origin 原样到达后端接受校验。
 */
export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/health': { target: 'http://127.0.0.1:8080', changeOrigin: false },
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
      },
    },
  },
  test: {
    environment: 'jsdom',
    include: ['tests/**/*.spec.ts'],
    // 明确禁止「没有测试文件也算通过」。
    passWithNoTests: false,
    globals: false,
    restoreMocks: true,
    setupFiles: ['./tests/setup.ts'],
  },
})
