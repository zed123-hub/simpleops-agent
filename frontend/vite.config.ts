// Vite 配置：开发时把 /api 请求转发给本机的 Go 后端，前后端可以分别启动。
//
// 两个页面：index.html 是 Agent 工作台；viewer.html 是原件预览页（只在隔离 iframe 里打开，见 src/viewer）。
// 构建时把 pdf.js 的 CMap 和标准字体复制到 dist/assets/pdfjs/（中文 PDF 没嵌字体时要用）。
import { cpSync } from 'node:fs'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'

const root = fileURLToPath(new URL('.', import.meta.url))

function copyPdfjsAssets(): Plugin {
  return {
    name: 'copy-pdfjs-assets',
    apply: 'build',
    writeBundle(options) {
      const out = options.dir ?? resolve(root, 'dist')
      for (const dir of ['cmaps', 'standard_fonts']) {
        cpSync(resolve(root, 'node_modules/pdfjs-dist', dir), resolve(out, 'assets/pdfjs', dir), { recursive: true })
      }
    },
  }
}

export default defineConfig({
  plugins: [vue(), copyPdfjsAssets()],
  build: {
    rollupOptions: {
      input: { main: resolve(root, 'index.html'), viewer: resolve(root, 'viewer.html') },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:18800',
      '/healthz': 'http://127.0.0.1:18800',
    },
  },
})
