import {
  AlertOctagon,
  CheckCircle2,
  CircleDashed,
  ClockAlert,
} from 'lucide-react'
import { formatAccountStatusLabel } from '@/lib/formatters'
import type { AccountEffectiveStatus } from '@/lib/routes'
import { Badge } from './badge'

const STATUS_ICON: Record<AccountEffectiveStatus, typeof CheckCircle2> = {
  normal: CheckCircle2,
  limited: ClockAlert,
  abnormal: AlertOctagon,
  disabled: CircleDashed,
}

/**
 * DawmUI 三元组语义状态徽章：22px 无框柔底 + 13px 线性图标 + ≥4.5:1 深字，
 * 禁用态采用虚线圆清晰区别于异常与限流。
 */
export function AccountStatusBadge({
  status,
  className,
}: {
  status: AccountEffectiveStatus
  className?: string
}) {
  const Icon = STATUS_ICON[status]
  return (
    <Badge variant={status} className={className}>
      <Icon className="h-[13px] w-[13px] shrink-0" aria-hidden="true" />
      <span>{formatAccountStatusLabel(status)}</span>
    </Badge>
  )
}
