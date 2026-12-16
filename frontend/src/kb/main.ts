// 知识库平台（SimpleOps Knowledge）网页的入口：和 Agent 的网页共用组件，单独打包（vite.knowledge.config.ts）。
import { createApp } from 'vue'
import { initLocale } from '../shared/i18n'
import { knowledgeLink } from '../shared/knowledgeLink'
import { initTheme } from '../shared/theme'
import '../styles/main.css'
import KbApp from './KbApp.vue'

// 这个网页就是知识库平台自己：文档里“在知识库中打开”直接切地址栏
knowledgeLink.inPlatform = true
initTheme()
initLocale()
createApp(KbApp).mount('#app')
