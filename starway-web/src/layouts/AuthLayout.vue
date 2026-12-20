<script setup lang="ts">
import { Reading, School } from '@element-plus/icons-vue'
import SkyCredit from '@/components/SkyCredit.vue'

defineProps<{ mode: 'login' | 'register'; busy: boolean }>()
const role = defineModel<'student' | 'teacher'>({ required: true })
</script>

<template>
  <main class="auth-page">
    <div class="starway-brand"><img src="@/assets/starway.svg" alt="" />Starway</div>
    <section class="auth-card">
      <h1>{{ mode === 'login' ? '欢迎回来' : '创建账号' }}</h1>
      <p class="auth-card__subtitle">
        <template v-if="mode === 'login'">
          {{
            role === 'teacher'
              ? '登录 Starway，管理你的课程与作业'
              : '登录 Starway，继续你的学习之旅'
          }}
        </template>
        <template v-else>
          {{
            role === 'teacher'
              ? '注册为教师，创建课程并批改作业'
              : '注册为学生，加入课程并向 AI 提问'
          }}
        </template>
      </p>
      <fieldset
        class="auth-role-picker"
        :disabled="busy"
        :aria-label="mode === 'login' ? '选择登录入口' : '选择注册身份'"
      >
        <label>
          <input v-model="role" type="radio" :name="mode + '-role'" value="student" />
          <el-icon><Reading /></el-icon>我是学生
        </label>
        <label>
          <input v-model="role" type="radio" :name="mode + '-role'" value="teacher" />
          <el-icon><School /></el-icon>我是老师
        </label>
      </fieldset>
      <slot />
    </section>
    <SkyCredit />
  </main>
</template>

<style>
.auth-page {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: flex-end;
  min-height: 100dvh;
  padding: 32px clamp(48px, 10vw, 240px);
  background:
    linear-gradient(0deg, #060910cf, transparent 16%, transparent 84%, #0609108a),
    linear-gradient(90deg, #09102120, #060b1959 55%, #070c17a8),
    url('@/assets/milky-way.webp') 38% center / cover;
}
.auth-page .sky-credit {
  position: absolute;
  bottom: 3vh;
  left: 4vw;
}
.auth-page .starway-brand {
  position: absolute;
  left: 4vw;
  top: 4vh;
  font-size: 27px;
  text-shadow: 0 2px 12px #07102e;
}
.auth-card {
  width: min(436px, 100%);
  padding: 38px 40px 32px;
  background: #101622d9;
  backdrop-filter: blur(24px);
  border: 1px solid #e0e7f638;
  border-radius: 18px;
  box-shadow:
    0 24px 80px #03092366,
    inset 0 1px #e2ebff14;
}
.auth-card h1 {
  font-size: 29px;
  letter-spacing: 0.04em;
}
.auth-card__subtitle {
  margin: 4px 0 24px;
  color: #bac8e8;
}
.auth-role-picker {
  display: flex;
  padding: 4px;
  margin: 0 0 20px;
  border: 1px solid #b8caff26;
  background: #080e1982;
  border-radius: 13px;
  min-width: 0;
}
.auth-role-picker label {
  position: relative;
  display: flex;
  flex: 1;
  justify-content: center;
  align-items: center;
  gap: 8px;
  border-radius: 9px;
  height: 39px;
  color: #b7c6e2;
  cursor: pointer;
}
.auth-role-picker input {
  position: absolute;
  inset: 0;
  margin: 0;
  opacity: 0;
  cursor: inherit;
}
.auth-role-picker .el-icon {
  font-size: 18px;
}
.auth-role-picker label:has(:checked) {
  color: #fff;
  background: #38445c;
  box-shadow: inset 0 0 0 1px #c1d3ff33;
}
.auth-role-picker label:has(:focus-visible) {
  outline: 2px solid var(--sw-primary);
}
.auth-role-picker label:hover {
  color: white;
}
.auth-card__form label {
  display: block;
  margin: 18px 0 7px;
  color: #e0e8ff;
}
.auth-card__form .el-input {
  --el-input-bg-color: #0c111b88;
  --el-input-border-radius: 11px;
  --el-input-border-color: #afc5ff45;
  --el-input-placeholder-color: #96a7cf;
  --el-input-icon-color: #a6b9df;
  --el-input-text-color: white;
  height: 46px;
}
.auth-card__form .el-input__wrapper {
  padding: 0 15px;
}
.auth-card__form .el-input__icon {
  font-size: 17px;
}
.auth-card__actions {
  margin-top: 26px;
}
.auth-card__actions .el-button {
  width: 100%;
  height: 47px;
  font-size: 16px;
  font-weight: 600;
  border: none;
  border-radius: 11px;
  background: #e7edfa;
  color: #111a2e;
}
.auth-card__actions .el-button:not(:disabled):hover {
  filter: brightness(1.12);
}
.auth-card__footer {
  margin: 24px 0 0;
  color: #bac8e8;
  text-align: center;
}
.auth-card__footer a {
  margin-left: 5px;
  color: #adbeff;
  text-decoration: none;
}
.auth-card__footer a:hover {
  text-decoration: underline;
}
@media (max-width: 860px) {
  .auth-page {
    padding: 28px 18px;
    flex-direction: column;
    justify-content: center;
    gap: 28px;
    background-position: 36% center;
  }
  .auth-page .starway-brand,
  .auth-page .sky-credit {
    position: static;
    text-align: center;
  }
  .auth-card {
    padding: 24px;
  }
}
</style>
