import { AlertTriangle, Check, CircleCheck, Clock, FlaskConical, ListMinus, RotateCcw } from 'lucide-react'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { useDemoControls } from '@/hooks/useDemoControls'
import { cn } from '@/lib/utils'

export function ScenarioMenu({ className }: { className?: string }) {
  // 真实候选构建编译期剪枝，彻底排除演示菜单逻辑与文案
  if (!__DEMO_MODE__) return null
  return <ScenarioMenuContent className={className} />
}

function ScenarioMenuContent({ className }: { className?: string }) {
  const { controls, state } = useDemoControls()
  if (!controls || !state) return null

  // 缺行与读取模式可叠加，切换回正常读取不应隐藏尚未触发的缺行。
  const scenarios = [
    {
      label: '默认正常', icon: CircleCheck,
      active: state.mode === 'normal', action: () => controls.setMode('normal'),
    },
    {
      label: '慢速读取', icon: Clock, tag: '慢速',
      active: state.mode === 'slow', action: () => controls.setMode('slow'),
    },
    {
      label: '下一次读取失败', icon: AlertTriangle, tag: '下一次失败',
      active: state.failNextArmed, action: controls.armFailNext,
    },
    {
      label: '下次刷新模拟缺行', icon: ListMinus, tag: '下次缺行',
      active: state.dropOneOnNextRefresh, action: controls.armDropOneOnNextRefresh,
    },
  ]
  const tags = scenarios.flatMap(({ active, tag }) => active && tag ? [tag] : [])
  const summary = tags.length ? tags.join(' · ') : '默认正常'
  const rowClass = 'flex min-h-9 w-full cursor-pointer items-center gap-2 rounded-md px-2.5 text-[13px] transition-colors hover:bg-[var(--hover)] pointer-coarse:min-h-10'

  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={`模拟预览场景设置，当前状态：${summary}`}
          title={summary}
          className={cn(
            'inline-flex h-[34px] shrink-0 cursor-pointer items-center gap-1.5 rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors hover:bg-[var(--hover)] pointer-coarse:h-10',
            tags.length ? 'text-[var(--status-limited)]' : 'text-[var(--primary-text)]',
            className,
          )}
        >
          <FlaskConical className="size-4" aria-hidden="true" />
          模拟预览
          {tags.length > 0 && (
            <span className="text-[11px]">
              <span className="hidden sm:inline">· {summary}</span>
              <span className="sm:hidden">+{tags.length}</span>
            </span>
          )}
        </button>
      </PopoverTrigger>
      <PopoverContent
        aria-label="模拟预览场景"
        collisionPadding={12}
        className="console-scroll max-h-[var(--radix-popover-content-available-height)] w-56 max-w-[calc(100vw-24px)] overflow-y-auto p-1.5"
      >
        <p className="px-2.5 py-2 text-xs text-[var(--muted-foreground)]">
          仅使用本地合成数据
        </p>
        {scenarios.map(({ label, icon: Icon, active, action }) => (
          <button
            key={label}
            type="button"
            aria-pressed={active}
            onClick={action}
            className={cn(rowClass, active && 'text-[var(--primary-text)]')}
          >
            <Icon className="size-4" aria-hidden="true" />
            {label}
            {active && <Check className="ml-auto size-4" aria-hidden="true" />}
          </button>
        ))}
        <div className="mt-1 border-t pt-1">
          <button type="button" onClick={controls.reset} className={rowClass}>
            <RotateCcw className="size-4" aria-hidden="true" />
            恢复默认
          </button>
        </div>
      </PopoverContent>
    </Popover>
  )
}
