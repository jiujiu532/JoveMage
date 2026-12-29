# JoveMage 控制台前端（F0 交互样板）

> **声明**：当前目录为 **F0 阶段交互样板（模拟预览）**，仅用于离线验证新版控制台视觉、双主题、响应式布局与核心操作流。**不包含真实后端接口、不包含真实凭据或生产发布产物**；普通 `pnpm run build` 已设置硬阻断以防误交付。

## 一、环境要求与冻结安装

- Node.js `>= 22.12.0`（本机实测 `v26.15.0`）
- pnpm `12.28.0`（通过 `packageManager` 声明，仓库内纳管 `pnpm-lock.yaml`）

在仓库根目录执行冻结安装（不依赖参考仓、Vue、Go 服务、数据库或外部 CDN 字体）：

```powershell
pnpm --dir frontend install --frozen-lockfile
```

## 二、日常本地启动与停止

1. **启动开发预览**（固定本地回环 `127.0.0.1:5174`，端口被占用直接报错，不静默飘移）：

   ```powershell
   pnpm --dir frontend run demo
   ```

2. 浏览器访问 `http://127.0.0.1:5174/`：
   - 模拟登录密码为公开示例值 **`demo`**（不请求后端、不写入本地持久化）。
   - 顶栏右侧「模拟预览」菜单可随时切换：`默认正常`、`慢速读取（900ms 延迟骨架）`、`下一次读取失败`、`下次刷新模拟缺行` 与 `恢复默认`。

3. **停止预览**：在运行终端按 `Ctrl+C` 即可停止服务并退出预览，不留下后台进程或修改原 v1.0.0 控制台数据。

## 三、质量门禁与双基址静态验证

```powershell
# 类型检查、代码规范、单元与组件测试
pnpm --dir frontend run typecheck
pnpm --dir frontend run lint
pnpm --dir frontend run test

# 构建根路径与 /jovemage/ 子路径两份不可发布样板（必须使用唯一空目录，严禁清空既有路径）
$run = Join-Path ([IO.Path]::GetTempPath()) ('jovemage-f0-' + [guid]::NewGuid().ToString('N'))
$rootOut = Join-Path $run 'root'
$prefixOut = Join-Path $run 'prefix'
pnpm --dir frontend run build:demo --base / --outDir $rootOut
pnpm --dir frontend run build:demo --base /jovemage/ --outDir $prefixOut

# 串行静态预览（每次仅运行一条，验证后 Ctrl+C 停止再运行下一条）
pnpm --dir frontend run preview:demo --host 127.0.0.1 --port 5174 --strictPort --base / --outDir $rootOut
pnpm --dir frontend run preview:demo --host 127.0.0.1 --port 5174 --strictPort --base /jovemage/ --outDir $prefixOut
```

> 说明：执行 `pnpm --dir frontend run build` 会触发 `scripts/guard-prod-build.mjs` 报错退出，防止 F0 模拟样板被误当成正式版本交付。

## 四、推荐交互走读路线（A3–A9）

1. **登录与安全回跳**：直接访问 `http://127.0.0.1:5174/accounts?channel=vivify&status=limited` → 自动跳至登录页 → 尝试空输入与错误密码（观察报错清空并回焦）→ 输入 `demo` 登录自动回到目标筛选页；或从首页 `/` 进入。
2. **概览与异常下钻**：账号总数及四态合在第一格，另四格显示选期调用次数、成功率、失败/限流、活跃模型。打开日历选择近 7/30/90 天、本月、近 24 小时或自选范围并确认。切换不会改变号池；点击趋势图例可单独查看一个序列。下方「渠道账号」和「渠道余额」各自滚动，不跨单位相加。
3. **账号范围与详情回焦**：点「渠道账号」Vivify 行的限流数字 1 → 核对「筛选 1 / 渠道 2 / 已选 0」 → 点眼睛图标打开详情 → `Esc` 关闭回焦 → 后退回原分析区间。
4. **筛选、分页与本页选择**：清除条件查看全池 24 条（默认 20 + 4 两页）。桌面只滚表体，标题、工具栏、表头与分页保持可见。点刷新图标原位重读，后台读取不驱动图标。勾选后可核对范围，视图切换保留勾选，翻页或改条件清空。
5. **故障演练与响应式**：在「模拟预览」演练慢读、失败和缺行。日月键直切亮暗，跟随系统与退出在管理员菜单。宽度 ≤960px 使用导航抽屉；宽度 ≤640px 或高度 ≤400px 时改用卡片流和底部筛选面板。

## 五、核心依赖与字体许可追溯

本项目源码采用 **MIT** 许可独立实现，不复制任何 AGPL 定制源码。离线字体通过上游 Fontsource 官方包随构建打包至本地静态资源，零外部 CDN 依赖：

| 类别 | 包 / 资源 | 版本 | 许可 |
|---|---|---:|---|
| 框架与类型 | `react` / `react-dom` / `react-is` / `typescript` | `19.3.1` / `19.3.1` / `19.3.1` / `6.0.3` | MIT / Apache-2.0 |
| 构建引擎 | `vite` / `@vitejs/plugin-react` / `@tanstack/router-plugin` | `8.4.6` / `6.4.0` / `1.170.3` | MIT |
| 样式与组件 | `tailwindcss` / `@tailwindcss/vite` / `radix-ui` / `lucide-react` / `sonner` | `4.3.5` / `4.3.5` / `1.10.1` / `1.96.0` / `2.0.8` | MIT / ISC |
| 样式组合工具 | `clsx` / `tailwind-merge` / `class-variance-authority` | `2.1.1` / `3.7.3` / `0.7.1` | MIT / Apache-2.0 |
| 路由与数据 | `@tanstack/react-router` / `@tanstack/react-query` / `@tanstack/react-table` | `1.172.1` / `5.109.0` / `8.21.3` | MIT |
| 表单与图表 | `react-hook-form` / `@hookform/resolvers` / `zod` / `recharts` | `7.94.0` / `7.0.38` / `4.6.7` / `3.11.3` | MIT |
| 自托管可变字体 | `@fontsource-variable/plus-jakarta-sans` / `@fontsource-variable/geist-mono` | `6.0.1` / `6.0.1` | SIL OFL 1.1 |
| 品牌图标 | `public/logo.svg`、`src/components/ui/brand-mark.tsx` | 本仓原创 | MIT |
| 测试与检查 | `vitest` / `@testing-library/react` / `eslint` / `typescript-eslint` | `5.1.2` / `16.3.3` / `10.17.0` / `8.79.0` | MIT |
