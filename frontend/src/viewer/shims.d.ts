// pdf.js 的 worker 模块没有类型声明；预览页只把它挂到 globalThis.pdfjsWorker 上，不直接调用。
declare module 'pdfjs-dist/build/pdf.worker.mjs'
