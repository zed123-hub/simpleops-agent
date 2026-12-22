// 前端入口：应用外观和界面语言设置，创建 Vue 应用并挂载到 index.html 里的 #app。
import { createApp } from 'vue'
import App from './App.vue'
import { registerCollab } from './features/collab/register'
import { registerMemoryPanel } from './features/memory/memory'
import { initLocale } from './shared/i18n'
import { initTheme } from './shared/theme'
import './styles/main.css'

initTheme()
initLocale()
// 右侧面板的“记忆”页签：对话里的记忆压缩、记一笔、用到记忆等小字提示点开都去这里
registerMemoryPanel()
// 右侧面板的“协作”页签：子 Agent 派活、往来消息、询问卡片这些小字提示点开都去这里
registerCollab()
createApp(App).mount('#app')
