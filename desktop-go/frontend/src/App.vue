<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { GetAgentStatus, GetDesktopInfo, StartAgentServer, StopAgentServer } from '../wailsjs/go/main/App'
import { EventsOff, EventsOn } from '../wailsjs/runtime/runtime'
import type { AgentStatus, DesktopInfo } from './types'

const info = ref<DesktopInfo | null>(null)
const status = ref<AgentStatus>({ running: false, shared: false, message: '正在读取本地服务状态…' })
const busy = ref(false)
const error = ref('')
const lastEvent = ref('等待 Go 宿主事件…')
const hostAvailable = computed(() => typeof window !== 'undefined' && Boolean(window.runtime))
let statusTimer: ReturnType<typeof setInterval> | undefined

async function refreshStatus() {
  try {
    status.value = await GetAgentStatus()
    error.value = ''
  } catch (e) {
    error.value = String(e)
  }
}

async function toggleServer() {
  busy.value = true
  error.value = ''
  try {
    if (status.value.running) {
      await StopAgentServer()
      status.value = await GetAgentStatus()
    } else {
      status.value = await StartAgentServer()
    }
  } catch (e) {
    error.value = String(e)
  } finally {
    busy.value = false
  }
}

onMounted(async () => {
  try { info.value = await GetDesktopInfo() } catch (_) { info.value = null }
  await refreshStatus()
  EventsOn('agent-server-status', (...args) => {
    lastEvent.value = String(args[0] ?? 'Agent 服务状态已更新')
    void refreshStatus()
  })
  statusTimer = setInterval(() => void refreshStatus(), 5000)
})

onUnmounted(() => {
  if (statusTimer) clearInterval(statusTimer)
  EventsOff('agent-server-status')
})
</script>

<template>
  <main class="shell">
    <aside class="rail">
      <div class="brand-mark">A</div>
      <div class="rail-caption">ADMX</div>
      <div class="rail-divider"></div>
      <button class="rail-item active" aria-label="概览"><span>⌂</span></button>
      <button class="rail-item" aria-label="Agent"><span>✳</span></button>
      <div class="rail-spacer"></div>
      <button class="rail-item" aria-label="设置"><span>⚙</span></button>
      <div class="avatar">A</div>
    </aside>

    <section class="workspace">
      <header class="topbar">
        <div class="breadcrumb"><span>工作台</span><i>/</i><strong>运行概览</strong></div>
        <div class="topbar-right">
          <span class="host-pill"><span class="host-dot"></span>{{ info?.runtime ?? 'Go · WebView' }}</span>
          <span class="version">{{ info?.version ? `v${info.version}` : '迁移阶段 0' }}</span>
        </div>
      </header>

      <div class="content">
        <div class="eyebrow"><span class="eyebrow-line"></span>DESKTOP RUNTIME</div>
        <div class="hero-row">
          <div>
            <h1>桌面运行时</h1>
            <p class="subtitle">Go 宿主管理 WebView 与本地 Agent 服务。前端由 Vue 3 驱动。</p>
          </div>
          <button class="refresh-button" :disabled="busy" @click="refreshStatus"><span>↻</span> 刷新状态</button>
        </div>

        <div class="status-card">
          <div class="status-main">
            <div class="status-icon" :class="{ online: status.running }"><span>{{ status.running ? '✓' : '◌' }}</span></div>
            <div class="status-copy">
              <div class="status-label">AGENT SERVER <span class="status-tag" :class="status.running ? 'tag-online' : 'tag-offline'">{{ status.running ? (status.shared ? '共享服务' : '运行中') : '未运行' }}</span></div>
              <div class="status-title">{{ status.running ? '本地 Agent 服务已就绪' : '本地 Agent 服务尚未启动' }}</div>
              <div class="status-detail">{{ status.message }}</div>
            </div>
            <button class="primary-button" :class="{ stop: status.running }" :disabled="busy || !hostAvailable || status.shared" @click="toggleServer">
              <span v-if="busy" class="spinner"></span>
              <span v-else>{{ status.running ? '停止服务' : '启动 Agent 服务' }}</span>
            </button>
          </div>
          <div class="status-meta">
            <div><span class="meta-label">进程标识</span><strong>{{ status.pid ? `PID ${status.pid}` : '—' }}</strong></div>
            <div><span class="meta-label">传输方式</span><strong>本地 Named Pipe / Unix Socket</strong></div>
            <div><span class="meta-label">事件通道</span><strong>{{ lastEvent }}</strong></div>
          </div>
        </div>

        <div v-if="error" class="error-banner"><span>!</span>{{ error }}</div>
        <div v-if="!hostAvailable" class="preview-banner">当前运行于浏览器预览，Go 桌面桥接仅在宿主进程内可用。</div>

        <div class="section-heading"><div><h2>迁移进度</h2><p>新宿主已接入，现有业务功能将按模块迁移。</p></div><span class="phase-chip">PHASE 01 / 04</span></div>

        <div class="migration-grid">
          <article class="migration-card complete">
            <div class="card-top"><span class="card-index">01</span><span class="card-state">已接入</span></div>
            <h3>Go 桌面宿主</h3>
            <p>Wails WebView、Go 方法绑定、前端事件总线与内嵌 Agent 子进程。</p>
            <div class="card-footer"><span class="mini-check">✓</span> 生命周期可控</div>
          </article>
          <article class="migration-card active-card">
            <div class="card-top"><span class="card-index">02</span><span class="card-state">进行中</span></div>
            <h3>Vue 3 前端</h3>
            <p>已建立 Vue 3 + Vite + TypeScript 新入口；下一步迁移现有页面与调用契约。</p>
            <div class="progress-track"><span></span></div>
            <div class="card-footer">新前端骨架已构建</div>
          </article>
          <article class="migration-card">
            <div class="card-top"><span class="card-index">03</span><span class="card-state muted">待开始</span></div>
            <h3>功能与 IPC 迁移</h3>
            <p>逐项替换桌面系统能力、更新器与现有业务视图。</p>
            <div class="card-footer muted-footer">当前 UI 仅为宿主验证页</div>
          </article>
        </div>

        <footer class="footnote"><span class="footnote-icon">i</span><span>这是 Go + WebView 替代宿主的第一阶段切片。当前完整业务 UI 仍在既有应用中，尚未迁移。</span></footer>
      </div>
    </section>
  </main>
</template>
