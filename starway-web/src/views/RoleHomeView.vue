<script setup lang="ts">
import { computed } from 'vue'
import { Clock, Compass, Notebook, Right, SetUp, TopRight } from '@element-plus/icons-vue'
import { roleLabelFor } from '@/auth/roles'
import { useSession } from '@/auth/useSession'
import AccountFacts from '@/components/AccountFacts.vue'
import PolarisMark from '@/components/PolarisMark.vue'
import SkyCredit from '@/components/SkyCredit.vue'

const props = defineProps<{ role: 'student' | 'teacher' }>()
const session = useSession()
const user = computed(() => session.state.user)
const isStudent = computed(() => props.role === 'student')
const shortcuts = [
  {
    to: '/app/courses',
    icon: Compass,
    title: '课程广场',
    description: '浏览课程，选择感兴趣的内容',
    role: 'student',
  },
  {
    to: '/app/ai',
    icon: PolarisMark,
    title: 'Polaris',
    description: '输入问题或上传图片，获取讲解',
  },
  {
    to: '/app/reviews',
    icon: Clock,
    title: '复习中心',
    description: '查看复习计划，巩固知识点',
    role: 'student',
  },
  {
    to: '/app/learning-records',
    icon: Notebook,
    title: '学习记录',
    description: '回顾提问和学习历程',
  },
  {
    to: '/app/learning-profile',
    icon: SetUp,
    title: '学习偏好',
    description: '调整 AI 的讲解风格',
    role: 'teacher',
  },
]
const visibleShortcuts = computed(() =>
  shortcuts.filter((item) => !item.role || item.role === props.role),
)
</script>

<template>
  <section v-if="user" class="home">
    <div class="home-welcome">
      <h1><img src="@/assets/starway.svg" alt="" />{{ roleLabelFor(role) }}工作台</h1>
      <p>欢迎回来，{{ user.username }}</p>
      <RouterLink
        :to="isStudent ? '/app/my-courses' : '/app/teaching'"
        :title="isStudent ? '从这里进入课程' : '从这里开始教学'"
      >
        {{ isStudent ? '我的课程' : '教学管理' }} <el-icon><Right /></el-icon>
      </RouterLink>
      <SkyCredit />
    </div>
    <h2>快捷入口</h2>
    <div class="home-links">
      <RouterLink v-for="item in visibleShortcuts" :key="item.to" :to="item.to">
        <el-icon class="home-links__icon"><component :is="item.icon" /></el-icon>
        <el-icon class="home-links__arrow"><TopRight /></el-icon>
        <strong>{{ item.title }}</strong>
        <span>{{ item.description }}</span>
      </RouterLink>
    </div>
    <details class="home-account">
      <summary>当前登录账号</summary>
      <AccountFacts :user="user" />
    </details>
  </section>
</template>

<style scoped>
.home {
  max-width: 1360px;
  margin: 0 auto;
}
.home-welcome {
  position: relative;
  isolation: isolate;
  overflow: hidden;
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  justify-content: center;
  min-height: clamp(280px, 38vh, 412px);
  padding: clamp(24px, 4vw, 68px);
  border: 1px solid #879ee952;
  border-radius: 20px;
  background: #0e193d;
}
.home-welcome::before {
  content: '';
  position: absolute;
  inset: 0;
  z-index: -1;
  background:
    linear-gradient(90deg, #090e20f7, #0e162bbf 32%, #080d1933 75%),
    linear-gradient(0deg, #040811af, transparent 24%),
    url('@/assets/milky-way.webp') center 36% / cover;
}
.home-welcome .sky-credit {
  position: absolute;
  right: 18px;
  bottom: 12px;
  left: 18px;
  text-align: right;
}
.home-welcome h1 {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 15px;
  font-weight: 500;
  letter-spacing: 0.12em;
  color: #ccd9ff;
}
.home-welcome img {
  width: 24px;
}
.home-welcome p {
  margin: 12px 0 28px;
  max-width: 70%;
  overflow-wrap: anywhere;
  font-size: clamp(26px, 2.6vw, 42px);
  line-height: 1.35;
  font-weight: 600;
  text-shadow: 0 3px 12px #0b143b7d;
}
.home a {
  text-decoration: none;
}
.home-welcome a {
  display: inline-flex;
  align-items: center;
  gap: 20px;
  padding: 10px 20px;
  font-weight: 600;
  border-radius: 10px;
  color: #15265c;
  background: #eef2ff;
}
.home-welcome a:hover {
  background: #cddaff;
}
.home h2 {
  margin: 30px 0 16px;
  font-size: 19px;
}
.home-links {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(206px, 100%), 1fr));
  gap: 16px;
}
.home-links a {
  --accent: #91b5ff;
  position: relative;
  display: flex;
  align-items: flex-start;
  flex-direction: column;
  border: 1px solid var(--sw-border);
  background:
    radial-gradient(
      ellipse at top left,
      color-mix(in srgb, var(--accent) 12%, transparent),
      transparent 72%
    ),
    var(--sw-surface);
  border-radius: 16px;
  padding: 22px;
  color: var(--sw-text-muted);
  font-size: 13px;
}
.home-links a:nth-child(2) {
  --accent: #c1a1ff;
}
.home-links a:nth-child(3) {
  --accent: #7bdcd7;
}
.home-links a:nth-child(4) {
  --accent: #f7bb96;
}
.home-links a:hover {
  border-color: var(--accent);
}
.home-links strong {
  font-size: 17px;
  margin: 14px 0 5px;
  color: var(--sw-text);
}
.home-links__icon {
  color: var(--accent);
  background: color-mix(in srgb, var(--accent) 14%, transparent);
  font-size: 24px;
  width: 44px;
  height: 44px;
  border-radius: 12px;
}
.home-links__arrow {
  position: absolute;
  top: 22px;
  right: 22px;
  font-size: 17px;
}
.home-account {
  margin-top: 30px;
  border-top: 1px solid var(--sw-border);
  color: var(--sw-text-muted);
}
.home-account summary {
  padding: 18px 0;
  cursor: pointer;
}
@media (max-width: 800px) {
  .home-welcome {
    padding-bottom: 64px;
  }
  .home-welcome .sky-credit {
    inset-inline: 10px;
    text-align: center;
  }
  .home-welcome::before {
    background-position: 25% center;
    opacity: 0.7;
  }
  .home-welcome p {
    max-width: 100%;
  }
  .home-links a {
    padding: 16px 34px 16px 68px;
  }
  .home-links strong {
    margin: 0;
  }
  .home-links__icon {
    position: absolute;
    left: 12px;
    top: 18px;
  }
  .home-links__arrow {
    right: 12px;
  }
  .home-account :deep(.info-grid) {
    grid-template-columns: auto minmax(0, 1fr);
  }
}
</style>
