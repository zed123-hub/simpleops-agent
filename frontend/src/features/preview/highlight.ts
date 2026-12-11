// 代码视图的语法高亮：只装运维常见的语言，按需加载（打开代码视图时才下载）。
// 颜色在 CodeView.vue 里按主题定义。highlight.js 输出的 HTML 已经转义过，可以直接放进页面。逐行高亮（跨行的注释、字符串可能颜色不全，不影响阅读）。

import hljs from 'highlight.js/lib/core'
import bash from 'highlight.js/lib/languages/bash'
import c from 'highlight.js/lib/languages/c'
import cpp from 'highlight.js/lib/languages/cpp'
import csharp from 'highlight.js/lib/languages/csharp'
import css from 'highlight.js/lib/languages/css'
import diff from 'highlight.js/lib/languages/diff'
import dockerfile from 'highlight.js/lib/languages/dockerfile'
import go from 'highlight.js/lib/languages/go'
import groovy from 'highlight.js/lib/languages/groovy'
import ini from 'highlight.js/lib/languages/ini'
import java from 'highlight.js/lib/languages/java'
import javascript from 'highlight.js/lib/languages/javascript'
import json from 'highlight.js/lib/languages/json'
import kotlin from 'highlight.js/lib/languages/kotlin'
import lua from 'highlight.js/lib/languages/lua'
import makefile from 'highlight.js/lib/languages/makefile'
import nginx from 'highlight.js/lib/languages/nginx'
import perl from 'highlight.js/lib/languages/perl'
import php from 'highlight.js/lib/languages/php'
import powershell from 'highlight.js/lib/languages/powershell'
import python from 'highlight.js/lib/languages/python'
import ruby from 'highlight.js/lib/languages/ruby'
import rust from 'highlight.js/lib/languages/rust'
import sql from 'highlight.js/lib/languages/sql'
import typescript from 'highlight.js/lib/languages/typescript'
import xml from 'highlight.js/lib/languages/xml'
import yaml from 'highlight.js/lib/languages/yaml'

const languages = { bash, c, cpp, csharp, css, diff, dockerfile, go, groovy, ini, java, javascript, json, kotlin, lua, makefile, nginx, perl, php, powershell, python, ruby, rust, sql, typescript, xml, yaml }
for (const [name, lang] of Object.entries(languages)) hljs.registerLanguage(name, lang)

/** 后端 docparse.LanguageOf 给的语言名 → highlight.js 的语言名 */
const aliases: Record<string, string> = {
  shell: 'bash', sh: 'bash', zsh: 'bash', crontab: 'bash', gitignore: 'bash', js: 'javascript', jsx: 'javascript',
  ts: 'typescript', tsx: 'typescript', toml: 'ini', properties: 'ini', hcl: 'ini', html: 'xml', vue: 'xml',
  bat: 'powershell', containerfile: 'dockerfile', jenkinsfile: 'groovy', scala: 'java', less: 'css', scss: 'css',
  gemfile: 'ruby', vagrantfile: 'ruby',
}

/** 逐行高亮，返回每行的 HTML；认不出的语言返回 null */
export async function highlightLines(lines: string[], language: string): Promise<string[] | null> {
  const name = aliases[language] ?? language
  if (!hljs.getLanguage(name)) return null
  return lines.map((line) => hljs.highlight(line, { language: name, ignoreIllegals: true }).value)
}
