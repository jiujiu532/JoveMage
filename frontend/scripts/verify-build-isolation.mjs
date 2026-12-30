import { readdirSync, readFileSync, statSync } from 'node:fs'
import path from 'node:path'

/**
 * 核查真实候选构建产物（pnpm run build）的模块与内容隔离性：
 * 1. 确认 index.html 标记为 jovemage-console 且不含未替换占位符；
 * 2. 递归扫描全部 JS/HTML/CSS 产物，断言零命中测试夹具或历史演示样本特征。
 *
 * 用法：node scripts/verify-build-isolation.mjs <outDir> [--expect-mode=real]
 */

const FORBIDDEN_IN_REAL_BUILD = [
  'f0-interactive-demo-non-releasable',
  'mockConsoleServices',
  'vivify-burst-02',
  'acc-vvfy-02',
  'acc-cgpt-01',
  '模拟读取',
  '模拟预览',
  '本地合成数据',
  '本地合成样本',
  'F0 样板',
  '合成账号',
  '模拟账号',
  '演示密码不正确',
  'jm-f0:theme-mode',
  'bootstrapDemoConsoleServices',
  'createDemoServices',
  'armDropOneOnNextRefresh',
  'dropOneOnNextRefresh',
  '2026-12-29',
  '近 24 小时',
  'F1 当前提供只读',
  '将在 F2',
]

function collectFiles(dir, out = []) {
  for (const entry of readdirSync(dir)) {
    const full = path.join(dir, entry)
    const stat = statSync(full)
    if (stat.isDirectory()) {
      collectFiles(full, out)
    } else if (/\.(?:html|js|mjs|css)$/i.test(entry)) {
      out.push(full)
    }
  }
  return out
}

const args = process.argv.slice(2)
let outDir = ''
let expectMode = 'real'

for (const arg of args) {
  if (arg.startsWith('--expect-mode=')) {
    expectMode = arg.slice('--expect-mode='.length)
  } else if (!outDir) {
    outDir = arg
  }
}

if (!outDir) {
  console.error('用法：node scripts/verify-build-isolation.mjs <outDir> [--expect-mode=real]')
  process.exit(1)
}

const resolvedDir = path.resolve(outDir)
const indexPath = path.join(resolvedDir, 'index.html')
const indexHtml = readFileSync(indexPath, 'utf8')

const unresolvedPlaceholders = indexHtml.match(/__CONSOLE_[A-Z_]+__/g)
if (unresolvedPlaceholders) {
  console.error(`[build:check-isolation] FAIL: index.html 存在未替换占位符: ${unresolvedPlaceholders.join(', ')}`)
  process.exit(1)
}

if (expectMode === 'real') {
  if (!indexHtml.includes('content="jovemage-console"')) {
    console.error('[build:check-isolation] FAIL: 生产构建 index.html 缺少 jovemage-console 标记')
    process.exit(1)
  }
  const files = collectFiles(resolvedDir)
  const violations = []
  for (const file of files) {
    const content = readFileSync(file, 'utf8')
    for (const marker of FORBIDDEN_IN_REAL_BUILD) {
      if (content.includes(marker)) {
        violations.push(`${path.relative(resolvedDir, file)} 包含禁用演示特征: ${marker}`)
      }
    }
  }
  if (violations.length > 0) {
    console.error('[build:check-isolation] FAIL: 检测到演示模块或样本泄露至真实候选构建：')
    for (const v of violations) console.error(`  - ${v}`)
    process.exit(1)
  }
  console.log(`[build:check-isolation] OK (real): 已扫描 ${files.length} 个构建文件，零演示模块与样本残留。`)
} else {
  console.error(`[build:check-isolation] FAIL: 未知 expect-mode=${expectMode}`)
  process.exit(1)
}
