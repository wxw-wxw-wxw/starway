/// <reference types="vite/client" />

/**
 * 浏览器可见的构建期变量。
 *
 * 禁止把 JWT 密钥、共享密钥、数据库连接串、对象存储凭据或任何密码放进 VITE_*。
 * 批次 A 实际不需要任何 VITE_* 取值；此接口仅用于显式声明可选项，
 * 避免在页面里散落未校验的 import.meta.env 读取。
 */
interface ImportMetaEnv {
  readonly VITE_API_BASE?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}
