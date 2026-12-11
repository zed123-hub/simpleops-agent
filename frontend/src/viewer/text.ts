// 原件预览页自己的几句界面文字（中文 / 英文）。
// 预览页在隔离 iframe 里，读不到主页面存的语言设置，所以主页面在地址里带 ?lang=en 告诉它。
// 主页面的翻译表在 src/locales，这里只有预览页用到的这几句，不走那套。

const english = new URLSearchParams(window.location.search).get('lang') === 'en'

export const viewerText = english
  ? {
      loading: 'Loading the preview…',
      rendering: 'Rendering the original…',
      unsupported: 'This file type cannot be shown as is',
      failed: (reason: string) => `Could not show the original: ${reason}. Switch to "Text" or download the original instead.`,
      citedPage: (n: number) => `Cited: page ${n}`,
      citedSlide: (n: number) => `Cited: slide ${n}`,
    }
  : {
      loading: '正在加载预览组件…',
      rendering: '正在显示原件…',
      unsupported: '这种文件不能按原样显示',
      failed: (reason: string) => `原样显示失败：${reason}。可以切到“文字版”或下载原件查看。`,
      citedPage: (n: number) => `引用：第 ${n} 页`,
      citedSlide: (n: number) => `引用：第 ${n} 张`,
    }

if (english) {
  document.documentElement.lang = 'en'
  document.title = 'Original preview'
}
