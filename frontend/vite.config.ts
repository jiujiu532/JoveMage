import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import { tanstackRouter } from '@tanstack/router-plugin/vite'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin } from 'vite'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const pkg = JSON.parse(
  readFileSync(path.resolve(__dirname, 'package.json'), 'utf8'),
) as { version: string }

const TEST_DIR_PREFIX = path
  .resolve(__dirname, 'src', 'test')
  .replace(/\\/g, '/')
  .toLowerCase()

function createTestFixtureIsolationPlugin(): Plugin {
  return {
    name: 'jovemage-console-test-isolation',
    enforce: 'pre',
    async resolveId(source, importer, options) {
      // 生产构建硬门禁：编译/打包期彻底阻断任何指向 src/test/ 夹具的导入
      const normalizedSource = source.replace(/\\/g, '/')
      if (
        normalizedSource === '@/test' ||
        normalizedSource.startsWith('@/test/')
      ) {
        throw new Error(
          `[JoveMage Isolation Guard] 生产构建禁止导入测试夹具模块：${source}（来源：${importer ?? 'entry'}）`,
        )
      }

      const resolved = await this.resolve(source, importer, {
        ...options,
        skipSelf: true,
      })
      if (resolved) {
        const cleanId = resolved.id
          .split('?', 1)[0]!
          .replace(/\\/g, '/')
          .toLowerCase()
        if (
          cleanId === TEST_DIR_PREFIX ||
          cleanId.startsWith(`${TEST_DIR_PREFIX}/`)
        ) {
          throw new Error(
            `[JoveMage Isolation Guard] 生产构建检测到测试夹具落入依赖图：${resolved.id}（来源：${importer ?? 'entry'}）`,
          )
        }
      }
      return resolved
    },
  }
}

export default defineConfig(() => {
  const devApiTarget =
    process.env.VITE_DEV_API_TARGET?.trim() || 'http://127.0.0.1:8000'

  // 本地开发代理保持 changeOrigin: false，防止同源校验把本地代理请求判为跨源 403
  const devProxy = {
    '/api': { target: devApiTarget, changeOrigin: false },
    '/auth': { target: devApiTarget, changeOrigin: false },
    '/health': { target: devApiTarget, changeOrigin: false },
    '/images': { target: devApiTarget, changeOrigin: false },
    '/image-thumbnails': { target: devApiTarget, changeOrigin: false },
    '/v1': { target: devApiTarget, changeOrigin: false },
  }

  return {
    plugins: [
      createTestFixtureIsolationPlugin(),
      tanstackRouter({
        target: 'react',
        autoCodeSplitting: true,
        routesDirectory: './src/routes',
        generatedRouteTree: './src/routeTree.gen.ts',
      }),
      react(),
      tailwindcss(),
    ],
    resolve: {
      alias: {
        '@': path.resolve(__dirname, 'src'),
      },
    },
    define: {
      __APP_VERSION__: JSON.stringify(pkg.version),
    },
    server: {
      host: '127.0.0.1',
      port: 5173,
      strictPort: true,
      proxy: devProxy,
    },
    preview: {
      host: '127.0.0.1',
      port: 5173,
      strictPort: true,
    },
    build: {
      // 严禁清空既有输出路径，调用方须提供唯一空目录
      emptyOutDir: false,
      sourcemap: false,
    },
  }
})
