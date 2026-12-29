import type { BadgeProps } from '@/components/ui/badge'

const FALLBACK_COLORS = [
  'var(--chart-1)',
  'var(--chart-4)',
  'var(--chart-2)',
  'var(--chart-6)',
  'var(--chart-5)',
] as const

const CHANNEL_COLOR_MAP: Record<string, string> = {
  chatgpt: 'var(--chart-1)',
  vivify: 'var(--chart-4)',
  igly: 'var(--chart-2)',
}

const CHANNEL_BADGE_MAP: Record<string, BadgeProps['variant']> = {
  chatgpt: 'primary',
  vivify: 'info',
  igly: 'normal',
}

export function getChannelColor(channel: string, fallbackIndex = 0): string {
  return (
    CHANNEL_COLOR_MAP[channel] ??
    FALLBACK_COLORS[fallbackIndex % FALLBACK_COLORS.length] ??
    'var(--primary)'
  )
}

export function getChannelBadgeVariant(
  channel: string,
): NonNullable<BadgeProps['variant']> {
  return CHANNEL_BADGE_MAP[channel] ?? 'neutral'
}
