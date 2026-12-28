import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import path from 'path'

const proxyTarget = process.env.VITE_DEV_API_TARGET || 'http://localhost:8000'

// https://vite.dev/config/
// 注意：后端管理端写接口启用严格 RFC 6454 同源检查（Origin.Host == Request.Host），
// 开发代理保持 changeOrigin: false 以透传浏览器原始 Host（localhost:5173），避免本地联调 403。
export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  build: {
    outDir: path.resolve(__dirname, 'dist'),
    emptyOutDir: true,
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: proxyTarget,
        changeOrigin: false,
      },
      '/auth': {
        target: proxyTarget,
        changeOrigin: false,
      },
      '/health': {
        target: proxyTarget,
        changeOrigin: false,
      },
      '/images': {
        target: proxyTarget,
        changeOrigin: false,
      },
      '/image-thumbnails': {
        target: proxyTarget,
        changeOrigin: false,
      },
      '/v1': {
        target: proxyTarget,
        changeOrigin: false,
      },
    },
  },
})
