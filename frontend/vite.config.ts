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

const DEMO_DIR_PREFIX = path
  .resolve(__dirname, 'src', 'demo')
  .replace(/\\/g, '/')
  .toLowerCase()
const DEMO_MAIN_FILE = path
  .resolve(__dirname, 'src', 'main.demo.tsx')
  .replace(/\\/g, '/')
  .toLowerCase()

function createConsoleModeIsolationPlugin(isDemo: boolean): Plugin {
  return {
    name: 'jovemage-console-mode-isolation',
    enforce: 'pre',
    async resolveId(source, importer, options) {
      if (isDemo) return null

      // 非 demo 模式硬门禁：编译/打包期彻底阻断任何指向 src/demo/ 或 main.demo.tsx 的导入
      const normalizedSource = source.replace(/\\/g, '/')
      if (
        normalizedSource === '@/demo' ||
        normalizedSource.startsWith('@/demo/') ||
        normalizedSource.endsWith('/main.demo') ||
        normalizedSource.endsWith('/main.demo.tsx')
      ) {
        throw new Error(
          `[JoveMage Isolation Guard] 正式候选构建禁止导入演示模块：${source}（来源：${importer ?? 'entry'}）`,
        )
      }

      const resolved = await this.resolve(source, importer, {
        ...options,
        skipSelf: true,
      })
      if (resolved) {
        const cleanId = resolved.id.split('?', 1)[0]!.replace(/\\/g, '/').toLowerCase()
        if (
          cleanId === DEMO_MAIN_FILE ||
          cleanId === DEMO_DIR_PREFIX ||
          cleanId.startsWith(`${DEMO_DIR_PREFIX}/`)
        ) {
          throw new Error(
            `[JoveMage Isolation Guard] 正式候选构建检测到演示模块落入依赖图：${resolved.id}（来源：${importer ?? 'entry'}）`,
          )
        }
      }
      return resolved
    },
    transformIndexHtml: {
      order: 'pre',
      handler(html) {
        const entrySrc = isDemo ? '/src/main.demo.tsx' : '/src/main.tsx'
        const title = isDemo
          ? 'JoveMage · 控制台样板（模拟预览）'
          : 'JoveMage · 管理控制台'
        const buildKind = isDemo
          ? 'f0-interactive-demo-non-releasable'
          : 'f1-console-candidate'
        const themeStorageKey = isDemo
          ? 'jm-f0:theme-mode'
          : 'jm-console:theme-mode'

        return html
          .replace('__CONSOLE_ENTRY__', entrySrc)
          .replace('__CONSOLE_TITLE__', title)
          .replace('__CONSOLE_BUILD_KIND__', buildKind)
          .replace('__CONSOLE_THEME_KEY__', themeStorageKey)
      },
    },
  }
}

export default defineConfig(({ mode }) => {
  const isDemo = mode === 'demo'
  const devApiTarget =
    process.env.VITE_DEV_API_TARGET?.trim() || 'http://127.0.0.1:8000'

  // 真实开发模式保持 changeOrigin: false，防止同源校验把本地代理请求判为跨源 403
  const devProxy = isDemo
    ? undefined
    : {
        '/api': { target: devApiTarget, changeOrigin: false },
        '/auth': { target: devApiTarget, changeOrigin: false },
        '/health': { target: devApiTarget, changeOrigin: false },
        '/images': { target: devApiTarget, changeOrigin: false },
        '/image-thumbnails': { target: devApiTarget, changeOrigin: false },
        '/v1': { target: devApiTarget, changeOrigin: false },
      }

  return {
    plugins: [
      createConsoleModeIsolationPlugin(isDemo),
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
      __DEMO_MODE__: JSON.stringify(isDemo),
    },
    server: {
      host: '127.0.0.1',
      port: isDemo ? 5174 : 5173,
      strictPort: true,
      proxy: devProxy,
    },
    preview: {
      host: '127.0.0.1',
      port: isDemo ? 5174 : 5173,
      strictPort: true,
    },
    build: {
      // 严禁清空既有输出路径，调用方须提供唯一空目录
      emptyOutDir: false,
      sourcemap: false,
    },
  }
})
