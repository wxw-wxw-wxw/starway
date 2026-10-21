<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'

import {
  validateCurrentPasswordForChange,
  validateNewPasswordForChange,
  validatePasswordConfirmation,
} from '@/api/fieldRules'
import { useSession } from '@/auth/useSession'
import AccountFacts from '@/components/AccountFacts.vue'
import NoticeBar from '@/components/NoticeBar.vue'

const router = useRouter()
const session = useSession()

const user = computed(() => session.state.user)
const pending = computed(() => session.state.logoutPending || session.state.securityPending)
const logoutNotice = computed(() =>
  session.state.phase === 'unconfirmed' && session.state.unconfirmedKind === 'logout'
    ? session.state.notice
    : '',
)

const currentPassword = ref('')
const newPassword = ref('')
const confirmPassword = ref('')
const currentPasswordError = ref('')
const newPasswordError = ref('')
const confirmPasswordError = ref('')
const passwordFeedback = ref('')
const logoutAllFeedback = ref('')
const confirmPasswordChange = ref(false)
const confirmLogoutAll = ref(false)

function clearPasswordForm(): void {
  currentPassword.value = ''
  newPassword.value = ''
  confirmPassword.value = ''
  currentPasswordError.value = ''
  newPasswordError.value = ''
  confirmPasswordError.value = ''
  confirmPasswordChange.value = false
}

function clearSensitiveForm(): void {
  clearPasswordForm()
  confirmLogoutAll.value = false
}

watch(session.generation, clearSensitiveForm)
onBeforeUnmount(clearSensitiveForm)

function validatePasswordForm(): boolean {
  currentPasswordError.value = validateCurrentPasswordForChange(currentPassword.value) ?? ''
  newPasswordError.value =
    validateNewPasswordForChange(currentPassword.value, newPassword.value) ?? ''
  confirmPasswordError.value =
    validatePasswordConfirmation(newPassword.value, confirmPassword.value) ?? ''
  return (
    currentPasswordError.value === '' &&
    newPasswordError.value === '' &&
    confirmPasswordError.value === ''
  )
}

function beginPasswordConfirmation(): void {
  passwordFeedback.value = ''
  if (validatePasswordForm()) {
    confirmPasswordChange.value = true
  }
}

async function finishSecurityAction(
  outcome: Awaited<ReturnType<typeof session.changePassword>>,
): Promise<void> {
  if (
    outcome.status === 'completed' ||
    outcome.status === 'unknown' ||
    outcome.status === 'reauthenticate'
  ) {
    clearSensitiveForm()
    await router.replace({ name: 'login' })
    return
  }
  if (outcome.status === 'rejected' || outcome.status === 'busy') {
    passwordFeedback.value =
      outcome.status === 'rejected' &&
      outcome.retryAfterSeconds !== null &&
      outcome.retryAfterSeconds > 0
        ? `${outcome.message}约 ${outcome.retryAfterSeconds} 秒后可再试。`
        : outcome.message
  }
}

async function confirmChangePassword(): Promise<void> {
  if (!confirmPasswordChange.value || pending.value || !validatePasswordForm()) {
    return
  }
  confirmPasswordChange.value = false
  const outcome = await session.changePassword(currentPassword.value, newPassword.value)
  await finishSecurityAction(outcome)
}

async function confirmLogoutAllDevices(): Promise<void> {
  if (!confirmLogoutAll.value || pending.value) {
    return
  }
  confirmLogoutAll.value = false
  logoutAllFeedback.value = ''
  const outcome = await session.logoutAll()
  if (
    outcome.status === 'completed' ||
    outcome.status === 'unknown' ||
    outcome.status === 'reauthenticate'
  ) {
    clearSensitiveForm()
    await router.replace({ name: 'login' })
  } else if (outcome.status === 'rejected' || outcome.status === 'busy') {
    logoutAllFeedback.value =
      outcome.status === 'rejected' &&
      outcome.retryAfterSeconds !== null &&
      outcome.retryAfterSeconds > 0
        ? `${outcome.message}约 ${outcome.retryAfterSeconds} 秒后可再试。`
        : outcome.message
  }
  // Explicit rejections remain on this page. The store keeps a fixed, safe notice.
}

async function onLogout(): Promise<void> {
  const outcome = await session.logout()
  if (outcome.status !== 'unconfirmed') {
    await router.replace({ name: 'login' })
  }
}
</script>

<template>
  <section>
    <h1 class="page-title">账号信息与安全</h1>
    <p class="page-subtitle">账号身份来自后端 <code>GET /api/v1/me</code>。</p>

    <NoticeBar v-if="logoutNotice !== ''" tone="warning" :message="logoutNotice" />
    <NoticeBar
      v-else-if="session.state.notice !== ''"
      :tone="session.state.phase === 'anonymous' ? 'info' : 'warning'"
      :message="session.state.notice"
    />

    <div v-if="user !== null" class="card">
      <h2 class="card__title">当前账号</h2>
      <AccountFacts :user="user" />
    </div>

    <div v-else class="card">
      <h2 class="card__title">当前账号</h2>
      <p class="page-subtitle">未能取得账号信息，请重新登录。</p>
    </div>

    <div class="card">
      <h2 class="card__title">修改密码</h2>
      <p class="page-subtitle">
        修改成功后，所有设备会话都会退出；当前设备也需要用新密码重新登录。
      </p>
      <form novalidate @submit.prevent="beginPasswordConfirmation">
        <label for="account-current-password">当前密码</label>
        <el-input
          id="account-current-password"
          v-model="currentPassword"
          type="password"
          autocomplete="current-password"
          show-password
          :disabled="pending"
          :aria-invalid="currentPasswordError !== '' ? 'true' : 'false'"
        />
        <p v-if="currentPasswordError" class="field-error">{{ currentPasswordError }}</p>

        <label for="account-new-password">新密码</label>
        <el-input
          id="account-new-password"
          v-model="newPassword"
          type="password"
          autocomplete="new-password"
          show-password
          :disabled="pending"
          :aria-invalid="newPasswordError !== '' ? 'true' : 'false'"
        />
        <p v-if="newPasswordError" class="field-error">{{ newPasswordError }}</p>

        <label for="account-confirm-password">确认新密码</label>
        <el-input
          id="account-confirm-password"
          v-model="confirmPassword"
          type="password"
          autocomplete="new-password"
          show-password
          :disabled="pending"
          :aria-invalid="confirmPasswordError !== '' ? 'true' : 'false'"
        />
        <p v-if="confirmPasswordError" class="field-error">{{ confirmPasswordError }}</p>

        <NoticeBar v-if="passwordFeedback !== ''" tone="error" :message="passwordFeedback" />
        <div class="auth-card__actions">
          <el-button
            v-if="!confirmPasswordChange"
            type="primary"
            native-type="submit"
            :disabled="pending"
          >
            继续修改密码
          </el-button>
          <template v-else>
            <p role="alert">请确认：修改密码将退出所有设备，当前设备也需重新登录。</p>
            <el-button
              type="danger"
              :loading="pending"
              :disabled="pending"
              @click="confirmChangePassword"
            >
              {{ pending ? '正在安全更新…' : '确认修改并退出所有设备' }}
            </el-button>
            <el-button :disabled="pending" @click="confirmPasswordChange = false"
              >返回修改</el-button
            >
          </template>
        </div>
      </form>
    </div>

    <div class="card">
      <h2 class="card__title">退出所有设备</h2>
      <p class="page-subtitle">
        会撤销当前账号的所有设备会话，包含当前设备。其他设备会在下次请求时发现会话失效。
      </p>
      <NoticeBar v-if="logoutAllFeedback !== ''" tone="error" :message="logoutAllFeedback" />
      <el-button
        v-if="!confirmLogoutAll"
        type="danger"
        plain
        :disabled="pending || user === null"
        @click="confirmLogoutAll = true"
      >
        退出所有设备…
      </el-button>
      <div v-else role="group" aria-label="确认退出所有设备">
        <p role="alert">确认撤销所有设备会话（包含当前设备）？此操作不能撤回。</p>
        <el-button
          type="danger"
          :loading="pending"
          :disabled="pending"
          @click="confirmLogoutAllDevices"
        >
          {{ pending ? '正在退出…' : '确认退出所有设备' }}
        </el-button>
        <el-button :disabled="pending" @click="confirmLogoutAll = false">取消</el-button>
      </div>
    </div>

    <div class="card">
      <h2 class="card__title">退出当前设备</h2>
      <p class="page-subtitle">只退出这台设备上的会话；不会退出其他设备，也不会修改密码。</p>
      <el-button
        type="primary"
        plain
        :loading="session.state.logoutPending"
        :disabled="pending"
        @click="onLogout"
      >
        {{ logoutNotice !== '' ? '重试退出当前设备' : '退出当前设备' }}
      </el-button>
    </div>
  </section>
</template>
