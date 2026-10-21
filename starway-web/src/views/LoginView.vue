<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import { validateLoginPassword, validateUsername } from '@/api/fieldRules'
import { useSession } from '@/auth/useSession'
import NoticeBar from '@/components/NoticeBar.vue'
import { resolvePostLoginPath } from '@/router/safeRedirect'

const router = useRouter()
const route = useRoute()
const session = useSession()
const entryRole = ref<'student' | 'teacher'>(route.query.role === 'teacher' ? 'teacher' : 'student')

// 注册成功后会把用户名带过来；密码绝不会经 URL 传递。
const username = ref(typeof route.query.username === 'string' ? route.query.username : '')
const password = ref('')
const usernameError = ref('')
const passwordError = ref('')
const formError = ref('')
const submitting = ref(false)

/**
 * 会话层留下的受控提示：启动恢复未确认（可显式重试），
 * 或退出时发现刷新凭据已明确失效（只做说明，不提供重试）。
 */
const sessionNotice = computed(() => session.state.notice)

const noticeNeedsRetry = computed(
  () => session.state.phase === 'unconfirmed' && session.state.unconfirmedKind === 'restore',
)

const busy = computed(() => submitting.value || session.state.phase === 'authenticating')

function validateForm(): boolean {
  usernameError.value = validateUsername(username.value) ?? ''
  passwordError.value = validateLoginPassword(password.value) ?? ''
  return usernameError.value === '' && passwordError.value === ''
}

async function onSubmit(): Promise<void> {
  if (busy.value) {
    // pending 时防重复提交，不产生第二次请求。
    return
  }
  formError.value = ''

  // 非法输入零请求。
  if (!validateForm()) {
    return
  }

  submitting.value = true
  try {
    const result = await session.login(username.value, password.value)
    if (!result.ok) {
      formError.value = result.message
      return
    }
    const role = session.state.user?.role
    if (role === undefined) {
      // 身份没发布就不会走到这里；真出现也绝不静默挑一个角色。
      formError.value = '登录成功但未能取得有效角色，已停止进入工作台。'
      return
    }
    password.value = ''
    await router.replace(resolvePostLoginPath(router, role, route.query.redirect))
  } finally {
    submitting.value = false
  }
}

async function onRetryRestore(): Promise<void> {
  await session.retryRestore()
}
</script>

<template>
  <div class="auth-page">
    <section class="auth-card">
      <div class="auth-card__brand">
        <h1>Starway</h1>
        <span>展示版</span>
      </div>
      <p class="auth-card__subtitle">
        {{
          entryRole === 'teacher'
            ? '教师登录，管理课程与作业。'
            : '学生登录，开始课程学习与 AI 提问。'
        }}
      </p>
      <fieldset class="auth-role-picker" :disabled="busy">
        <legend>选择登录入口</legend>
        <label
          ><input v-model="entryRole" type="radio" name="login-role" value="student" />
          我是学生</label
        >
        <label
          ><input v-model="entryRole" type="radio" name="login-role" value="teacher" />
          我是老师</label
        >
      </fieldset>
      <p class="field-hint">入口不改变账号权限，登录后以账号的真实角色进入对应工作台。</p>

      <template v-if="sessionNotice !== ''">
        <NoticeBar :tone="noticeNeedsRetry ? 'warning' : 'info'" :message="sessionNotice" />
        <el-button v-if="noticeNeedsRetry" :loading="busy" :disabled="busy" @click="onRetryRestore">
          重试恢复登录状态
        </el-button>
      </template>

      <NoticeBar v-if="formError !== ''" tone="error" :message="formError" />

      <form class="auth-card__form" novalidate @submit.prevent="onSubmit">
        <label for="login-username">用户名</label>
        <el-input
          id="login-username"
          v-model="username"
          name="username"
          autocomplete="username"
          placeholder="3～32 个字符"
          :disabled="busy"
          :aria-invalid="usernameError !== '' ? 'true' : 'false'"
          aria-describedby="login-username-error"
        />
        <p v-if="usernameError !== ''" id="login-username-error" class="field-error">
          {{ usernameError }}
        </p>

        <label for="login-password">密码</label>
        <el-input
          id="login-password"
          v-model="password"
          name="password"
          type="password"
          show-password
          autocomplete="current-password"
          placeholder="登录密码"
          :disabled="busy"
          :aria-invalid="passwordError !== '' ? 'true' : 'false'"
          aria-describedby="login-password-error"
        />
        <p v-if="passwordError !== ''" id="login-password-error" class="field-error">
          {{ passwordError }}
        </p>

        <div class="auth-card__actions">
          <el-button type="primary" native-type="submit" :loading="busy" :disabled="busy">
            {{ busy ? '正在登录…' : '登录' }}
          </el-button>
        </div>
      </form>

      <p class="auth-card__footer">
        还没有账号？<RouterLink :to="{ path: '/register', query: { role: entryRole } }"
          >前往注册</RouterLink
        >
      </p>
    </section>
  </div>
</template>
