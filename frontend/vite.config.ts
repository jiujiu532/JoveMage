import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import { tanstackRouter } from '@tanstack/router-plugin/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const pkg = JSON.parse(
  readFileSync(path.resolve(__dirname, 'package.json'), 'utf8'),
) as { version: string }

export default defineConfig(({ command, mode }) => {
  // F0 硬门禁：非 demo 模式不允许构建出可误交付的静态产物
  if (command === 'build' && mode !== 'demo') {
    throw new Error(
      '[JoveMage F0 Guard] F0 阶段禁止非 demo 模式构建。请使用 `pnpm --dir frontend run build:demo`。',
    )
  }

  return {
    plugins: [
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
      __DEMO_MODE__: JSON.stringify(mode === 'demo'),
    },
    server: {
      host: '127.0.0.1',
      port: 5174,
      strictPort: true,
    },
    preview: {
      host: '127.0.0.1',
      port: 5174,
      strictPort: true,
    },
    build: {
      // 严禁清空既有输出路径，调用方须提供唯一空目录
      emptyOutDir: false,
      sourcemap: false,
    },
  }
})
