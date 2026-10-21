<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import {
  REGISTER_PASSWORD_MIN_LENGTH,
  USERNAME_MAX_LENGTH,
  USERNAME_MIN_LENGTH,
  normalizeUsername,
  validatePasswordConfirmation,
  validateRegisterPassword,
  validateUsername,
} from '@/api/fieldRules'
import { useSession } from '@/auth/useSession'
import NoticeBar from '@/components/NoticeBar.vue'

const router = useRouter()
const session = useSession()
const route = useRoute()
const registrationRole = ref<'student' | 'teacher'>(
  route.query.role === 'teacher' ? 'teacher' : 'student',
)

const username = ref('')
const password = ref('')
const confirmation = ref('')
const usernameError = ref('')
const passwordError = ref('')
const confirmationError = ref('')
const formError = ref('')
const submitting = ref(false)

const busy = computed(() => submitting.value)

function validateForm(): boolean {
  usernameError.value = validateUsername(username.value) ?? ''
  passwordError.value = validateRegisterPassword(password.value) ?? ''
  confirmationError.value = validatePasswordConfirmation(password.value, confirmation.value) ?? ''
  return usernameError.value === '' && passwordError.value === '' && confirmationError.value === ''
}

async function onSubmit(): Promise<void> {
  if (busy.value) {
    return
  }
  formError.value = ''

  // 非法输入零请求。确认密码只在这里比对，永不提交给后端。
  if (!validateForm()) {
    return
  }

  submitting.value = true
  try {
    const role = registrationRole.value
    const result = await session.register(username.value, password.value, role)
    if (!result.ok) {
      formError.value = result.message
      return
    }

    // 注册成功不等于登录：只带用户名回登录页，绝不带密码，也不自动发布身份。
    const backToLogin = normalizeUsername(username.value)
    password.value = ''
    confirmation.value = ''
    await router.replace({ name: 'login', query: { username: backToLogin, role } })
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="auth-page">
    <section class="auth-card">
      <div class="auth-card__brand">
        <h1>注册账号</h1>
        <span>展示版</span>
      </div>
      <p class="auth-card__subtitle">
        选择你的使用身份；教师可以创建课程、维护作业与评分，学生可以选课和提交作业。注册成功后请登录。
      </p>
      <fieldset class="auth-role-picker" :disabled="busy">
        <legend>选择注册身份</legend>
        <label
          ><input v-model="registrationRole" type="radio" name="register-role" value="student" />
          我是学生</label
        >
        <label
          ><input v-model="registrationRole" type="radio" name="register-role" value="teacher" />
          我是老师</label
        >
      </fieldset>

      <NoticeBar v-if="formError !== ''" tone="error" :message="formError" />

      <form class="auth-card__form" novalidate @submit.prevent="onSubmit">
        <label for="register-username">用户名</label>
        <el-input
          id="register-username"
          v-model="username"
          name="username"
          autocomplete="username"
          :placeholder="`${USERNAME_MIN_LENGTH}～${USERNAME_MAX_LENGTH} 个字符`"
          :disabled="busy"
        />
        <p v-if="usernameError !== ''" class="field-error">{{ usernameError }}</p>

        <label for="register-password">密码</label>
        <el-input
          id="register-password"
          v-model="password"
          name="password"
          type="password"
          show-password
          autocomplete="new-password"
          :placeholder="`至少 ${REGISTER_PASSWORD_MIN_LENGTH} 个字符`"
          :disabled="busy"
        />
        <p v-if="passwordError !== ''" class="field-error">{{ passwordError }}</p>
        <p v-else class="field-hint">密码按原样提交，不做去空白或 Unicode 规范化。</p>

        <label for="register-confirmation">确认密码</label>
        <el-input
          id="register-confirmation"
          v-model="confirmation"
          name="password-confirmation"
          type="password"
          show-password
          autocomplete="new-password"
          placeholder="再次输入密码"
          :disabled="busy"
        />
        <p v-if="confirmationError !== ''" class="field-error">{{ confirmationError }}</p>

        <div class="auth-card__actions">
          <el-button type="primary" native-type="submit" :loading="busy" :disabled="busy">
            {{ busy ? '正在提交…' : '提交注册' }}
          </el-button>
        </div>
      </form>

      <p class="auth-card__footer">已有账号？<RouterLink to="/login">返回登录</RouterLink></p>
    </section>
  </div>
</template>
