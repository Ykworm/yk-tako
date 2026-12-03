import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// dev 期 /api 穿透到引擎。目标可用 TAKO_ENGINE 覆盖（U5 要 -batch-window 3 的引擎才验得出截断）。
const engine = process.env.TAKO_ENGINE ?? 'http://127.0.0.1:8901'

export default defineConfig({
  plugins: [vue()],
  server: {
    proxy: {
      // **必须对象形式 + changeOrigin:false**：字符串简写会被 Vite 硬编码成 changeOrigin:true，
      // Host 被改写成引擎地址——引擎的 Origin 校验（origin.go：Origin 必须与 Host 同源，
      // doc/16 §2c 登录态双轨行）会把浏览器的每个 POST 判成跨站 403 111106。
      // 保持浏览器 Host 原样转发，Origin 与 Host 才一致。生产反代同理：必须透传原始 Host。
      '/api': { target: engine, changeOrigin: false },
    },
  },
})
