import * as React from 'react'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'

export interface ShortcutsHelpDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

interface ShortcutRow {
  readonly keys: readonly string[]
  readonly description: string
}

interface ShortcutSection {
  readonly title: string
  readonly rows: readonly ShortcutRow[]
}

const SHORTCUT_SECTIONS: readonly ShortcutSection[] = [
  {
    title: '全局导航与浮层',
    rows: [
      { keys: ['Ctrl / ⌘', 'K'], description: '打开或关闭命令面板' },
      { keys: ['['], description: '折叠或展开桌面侧栏' },
      { keys: ['?'], description: '打开快捷键与帮助说明' },
      { keys: ['Esc'], description: '逐层关闭顶层浮层或取消列表勾选' },
    ],
  },
  {
    title: '命令面板',
    rows: [
      { keys: ['↑', '↓'], description: '上下移动候选页面或命令' },
      { keys: ['Enter'], description: '跳转目标页面或执行当前命令' },
    ],
  },
  {
    title: '台账、抽屉与图库',
    rows: [
      {
        keys: ['Alt', '↑ / ↓'],
        description: '抽屉内切换本页上一条或下一条记录',
      },
      { keys: ['Shift', '点击'], description: '在支持多选的列表页中连续勾选范围行' },
      { keys: ['← / →'], description: '在图片灯箱中切换上一张或下一张图片' },
      { keys: ['方向键'], description: '在日期选择日历中按日或按周移动焦点' },
    ],
  },
] as const

export function ShortcutsHelpDialog({
  open,
  onOpenChange,
}: ShortcutsHelpDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        data-shell-dialog="shortcuts-help"
        className="w-[min(480px,calc(100vw-24px))] overflow-hidden p-0"
      >
        <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
          <DialogTitle>快捷键与帮助</DialogTitle>
          <DialogDescription className="mt-1">
            控制台常用键盘快捷操作；焦点位于输入框或编辑区域时，单键快捷键会自动停用。
          </DialogDescription>
        </div>

        <div className="console-scroll max-h-[min(70dvh,460px)] space-y-5 overflow-y-auto px-5 py-4">
          {SHORTCUT_SECTIONS.map((section) => (
            <section key={section.title} aria-label={section.title}>
              <h2 className="mb-1.5 text-[11.5px] font-semibold tracking-[0.02em] text-[var(--subtle-foreground)]">
                {section.title}
              </h2>
              <ul className="divide-y divide-[var(--border)]/70">
                {section.rows.map((row) => (
                  <li
                    key={row.description}
                    className="flex items-center justify-between gap-4 py-2 text-[13px]"
                  >
                    <span className="text-[var(--foreground)]">
                      {row.description}
                    </span>
                    <span className="flex shrink-0 items-center gap-1">
                      {row.keys.map((keyLabel, idx) => (
                        <React.Fragment key={keyLabel}>
                          {idx > 0 && (
                            <span
                              aria-hidden="true"
                              className="text-[11px] text-[var(--subtle-foreground)]"
                            >
                              +
                            </span>
                          )}
                          <kbd className="font-mono-tech inline-flex min-w-[22px] items-center justify-center rounded-[5px] border border-[var(--border-strong)] bg-[var(--canvas)] px-1.5 py-0.5 text-[11px] leading-tight font-medium text-[var(--foreground)]">
                            {keyLabel}
                          </kbd>
                        </React.Fragment>
                      ))}
                    </span>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </div>
      </DialogContent>
    </Dialog>
  )
}
