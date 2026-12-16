// 知识库平台（SimpleOps Knowledge）网页的 Vite 配置：和 Agent 的网页共用 src 下的组件，单独打包到 dist-knowledge/，
// make web 再复制到 backend/internal/kbwebui/dist，编进 simpleops-knowledge。
//
// 两个页面：knowledge.html（打包后改名为 index.html）是知识库平台；viewer.html 是原件预览页（隔离 iframe）。
// 开发时：npx vite --config vite.knowledge.config.ts，/api 转给本机 18900 的知识库平台。
import { cpSync, renameSync } from 'node:fs'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'

const root = fileURLToPath(new URL('.', import.meta.url))
const outDir = resolve(root, 'dist-knowledge')

function finishKnowledgeBuild(): Plugin {
  return {
    name: 'finish-knowledge-build',
    apply: 'build',
    writeBundle() {
      // 后端按 index.html 找首页
      renameSync(resolve(outDir, 'knowledge.html'), resolve(outDir, 'index.html'))
      for (const dir of ['cmaps', 'standard_fonts']) {
        cpSync(resolve(root, 'node_modules/pdfjs-dist', dir), resolve(outDir, 'assets/pdfjs', dir), { recursive: true })
      }
    },
  }
}

export default defineConfig({
  plugins: [vue(), finishKnowledgeBuild()],
  build: {
    outDir,
    emptyOutDir: true,
    rollupOptions: {
      input: { main: resolve(root, 'knowledge.html'), viewer: resolve(root, 'viewer.html') },
    },
  },
  server: {
    port: 5174,
    open: '/knowledge.html',
    proxy: {
      '/api': 'http://127.0.0.1:18900',
      '/healthz': 'http://127.0.0.1:18900',
      '/mcp': 'http://127.0.0.1:18900',
    },
  },
})
