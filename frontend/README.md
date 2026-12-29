# JoveMage 控制台前端（React 19 + DawmUI）

> **阶段状态**：当前已完成 **F0 交互样板** 与 **F1 真实管理端入口**（本地 OpenAPI 3.1 契约与离线生成/漂移检查、首次安装向导 `/setup`、真实登录/改密/会话/CSRF、安全路由与旧 Hash 迁移、以及真实后端驱动的概览与只读账号台账）。原 `web-vue/` 生产入口与发布链保持不变，F1 产物作为独立候选包通过 `-web-root` 验证。

## 一、环境要求与冻结安装

- Node.js `>= 22.12.0`（本机实测 `v26.15.0`）
- pnpm `12.28.0`（通过 `packageManager` 声明，仓库内纳管 `pnpm-lock.yaml`）

在仓库根目录执行冻结安装（离线可复现，零外部 CDN 字体）：

```powershell
pnpm --dir frontend install --frozen-lockfile
```

## 二、日常开发与双模式入口

1. **真实后端开发联调**（监听 `127.0.0.1:5173`，自动代理 `/api`、`/auth`、`/health`、`/images`、`/image-thumbnails`、`/v1` 至 `VITE_DEV_API_TARGET`，默认 `http://127.0.0.1:8000`，`changeOrigin: false` 保同源）：

   ```powershell
   pnpm --dir frontend run dev
   ```

2. **F0 离线交互样板预览**（监听 `127.0.0.1:5174`，仅本地模拟数据，演示密码 `demo`）：

   ```powershell
   pnpm --dir frontend run demo
   ```

3. 两种模式在 Vite 编译期与入口文件（`src/main.tsx` vs `src/main.demo.tsx`）严格隔离，真实候选构建禁止导入 `src/demo/*`。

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

# 构建真实候选包（根路径与 /jovemage/ 子路径）及 F0 演示包（均输出至唯一空目录）
$run = Join-Path ([IO.Path]::GetTempPath()) ('jovemage-f1-' + [guid]::NewGuid().ToString('N'))
pnpm --dir frontend run build --base / --outDir (Join-Path $run 'root')
pnpm --dir frontend run build --base /jovemage/ --outDir (Join-Path $run 'prefix')
pnpm --dir frontend run build:demo --base / --outDir (Join-Path $run 'demo')

# 核验真实候选构建产物零演示模块/样本残留
pnpm --dir frontend run build:check-isolation (Join-Path $run 'root') --expect-mode=real
pnpm --dir frontend run build:check-isolation (Join-Path $run 'prefix') --expect-mode=real
pnpm --dir frontend run build:check-isolation (Join-Path $run 'demo') --expect-mode=demo
```

## 四、核心依赖与字体许可追溯

本项目源码采用 **MIT** 许可独立实现，不复制任何 AGPL 定制源码。离线字体通过上游 Fontsource 官方包随构建打包至本地静态资源，零外部 CDN 依赖：

| 类别 | 包 / 资源 | 版本 | 许可 |
|---|---|---:|---|
| 框架与类型 | `react` / `react-dom` / `react-is` / `typescript` | `19.3.1` / `19.3.1` / `19.3.1` / `6.0.3` | MIT / Apache-2.0 |
| 构建引擎 | `vite` / `@vitejs/plugin-react` / `@tanstack/router-plugin` | `8.4.6` / `6.4.0` / `1.170.3` | MIT |
| 样式与组件 | `tailwindcss` / `@tailwindcss/vite` / `radix-ui` / `lucide-react` / `sonner` | `4.3.5` / `4.3.5` / `1.10.1` / `1.96.0` / `2.0.8` | MIT / ISC |
| 样式组合工具 | `clsx` / `tailwind-merge` / `class-variance-authority` | `2.1.1` / `3.7.3` / `0.7.1` | MIT / Apache-2.0 |
| 路由与数据 | `@tanstack/react-router` / `@tanstack/react-query` / `@tanstack/react-table` | `1.172.1` / `5.109.0` / `8.21.3` | MIT |
| 表单、图表与契约 | `react-hook-form` / `@hookform/resolvers` / `zod` / `recharts` / `openapi-typescript` | `7.94.0` / `7.0.38` / `4.6.7` / `3.11.3` / `7.13.0` | MIT |
| 自托管可变字体 | `@fontsource-variable/plus-jakarta-sans` / `@fontsource-variable/geist-mono` | `6.0.1` / `6.0.1` | SIL OFL 1.1 |
| 品牌图标 | `public/logo.svg`、`src/components/ui/brand-mark.tsx` | 本仓原创 | MIT |
| 测试与检查 | `vitest` / `@testing-library/react` / `eslint` / `typescript-eslint` | `5.1.2` / `16.3.3` / `10.17.0` / `8.79.0` | MIT |
