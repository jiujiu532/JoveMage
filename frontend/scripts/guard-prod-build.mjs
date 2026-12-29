// F0 阶段阻止普通生产构建误产出演示样板包
console.error(
  [
    '[JoveMage F0 Guard] 已阻止普通生产构建（pnpm run build）。',
    '当前处于 F0 交互样板阶段，仅包含本地模拟数据，尚未接入 F1 真实管理端契约与鉴权。',
    '如需构建不可发布的交互样板包，请显式运行：',
    '  pnpm --dir frontend run build:demo --base / --outDir <empty-dir>',
  ].join('\n'),
)
process.exit(1)
