# JoveMage 控制台前端（React 19 + DawmUI）

> **阶段状态**：已完成全部 5 个视觉分组、13 个一级页面（概览、实时监控；账号管理、API 密钥、代理管理；图片管理、存储管理；调用日志、任务日志、单图检测；系统设置含 7 个 `/settings/*` 子栏目、备份恢复、接口文档）及旧 22 路径单跳兼容，并通过 OpenAPI 3.1 128/128 零 `pending` 严格契约门禁。已在 B3 阶段切换为 JoveMage 默认控制台入口（`defaultWebRoot` 与 `Dockerfile` 均指向本目录构建产物）；旧版 `web-vue/` 在 B4 单独获批退役前暂保留作为同二进制应急回退包（显式 `-web-root ./web-vue/dist`）。

## 一、环境要求与冻结安装

- Node.js `>= 22.12.0`
- pnpm `12.28.0`（通过 `packageManager` 声明，仓库内纳管 `pnpm-lock.yaml`）

在仓库根目录执行冻结安装（离线可复现，零外部 CDN 字体）：

```powershell
pnpm --dir frontend install --frozen-lockfile
```

## 二、日常开发联调

启动真实后端开发服务器（监听 `127.0.0.1:5173`，自动代理 `/api`、`/auth`、`/health`、`/images`、`/image-thumbnails`、`/v1` 至 `VITE_DEV_API_TARGET`，默认 `http://127.0.0.1:8000`，`changeOrigin: false` 保持同源）：

```powershell
pnpm --dir frontend run dev
```

生产构建入口唯一（`src/main.tsx`），并在 Vite 编译期严格阻断任何指向 `src/test/*` 测试夹具的导入。

## 三、契约门禁、质量检查与双基址候选构建

```powershell
# 离线 OpenAPI 3.1 类型生成与只读漂移检查
pnpm --dir frontend run api:generate
pnpm --dir frontend run api:check

# 类型检查、ESLint、单元/组件测试与契约测试
pnpm --dir frontend run typecheck
pnpm --dir frontend run lint
pnpm --dir frontend run test
pnpm --dir frontend run test:contract

# 构建真实候选包（根路径与 /jovemage/ 子路径，均输出至唯一空目录）
$run = Join-Path ([IO.Path]::GetTempPath()) ('jovemage-console-' + [guid]::NewGuid().ToString('N'))
pnpm --dir frontend run build --base / --outDir (Join-Path $run 'root')
pnpm --dir frontend run build --base /jovemage/ --outDir (Join-Path $run 'prefix')

# 核验真实候选构建产物零测试夹具与历史演示样本残留
pnpm --dir frontend run build:check-isolation (Join-Path $run 'root') --expect-mode=real
pnpm --dir frontend run build:check-isolation (Join-Path $run 'prefix') --expect-mode=real
```

## 四、核心依赖与字体许可追溯

本项目源码采用 **MIT** 许可独立实现，不复制任何 AGPL 定制源码。全套离线可变字体通过 Fontsource 官方包与本地 `src/assets/fonts/` 静态资源随构建打包，零外部 CDN 依赖：

| 类别 | 包 / 资源 | 版本 | 许可 |
|---|---|---:|---|
| 框架与类型 | `react` / `react-dom` / `react-is` / `typescript` | `19.3.1` / `19.3.1` / `19.3.1` / `6.0.3` | MIT / Apache-2.0 |
| 构建引擎 | `vite` / `@vitejs/plugin-react` / `@tanstack/router-plugin` | `8.4.6` / `6.4.0` / `1.170.3` | MIT |
| 样式与组件 | `tailwindcss` / `@tailwindcss/vite` / `radix-ui` / `lucide-react` / `sonner` | `4.3.5` / `4.3.5` / `1.10.1` / `1.96.0` / `2.0.8` | MIT / ISC |
| 样式组合工具 | `clsx` / `tailwind-merge` / `class-variance-authority` | `2.1.1` / `3.7.3` / `0.7.1` | MIT / Apache-2.0 |
| 路由与数据 | `@tanstack/react-router` / `@tanstack/react-query` / `@tanstack/react-table` | `1.172.1` / `5.109.0` / `8.21.3` | MIT |
| 表单、图表与契约 | `react-hook-form` / `@hookform/resolvers` / `zod` / `recharts` / `openapi-typescript` | `7.94.0` / `7.0.38` / `4.6.7` / `3.11.3` / `7.13.0` | MIT |
| 自托管可变字体（包） | `@fontsource-variable/plus-jakarta-sans` / `@fontsource-variable/geist-mono` | `6.0.1` / `6.0.1` | SIL OFL 1.1 |
| 自托管可变字体（本地） | `src/assets/fonts/`（IBM Plex Sans / Public Sans / Inter / JetBrains Mono Variable） | WOFF2 离线内嵌 | SIL OFL 1.1 |
| 品牌图标 | `public/logo.svg`、`src/components/ui/brand-mark.tsx` | 本仓原创 | MIT |
| 测试与检查 | `vitest` / `@testing-library/react` / `eslint` / `typescript-eslint` | `5.1.2` / `16.3.3` / `10.17.0` / `8.79.0` | MIT |
