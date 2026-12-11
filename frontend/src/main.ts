// 前端入口：应用外观和界面语言设置，创建 Vue 应用并挂载到 index.html 里的 #app。
import { createApp } from 'vue'
import App from './App.vue'
import { initLocale } from './shared/i18n'
import { initTheme } from './shared/theme'
import './styles/main.css'

initTheme()
initLocale()
createApp(App).mount('#app')
