import { cn } from '@/lib/utils'

/**
 * JoveMage 自有矢量品牌标志（MIT），适配暖棉纸与黑曜石石墨双主题。
 */
export function BrandMark({
  className,
  size = 24,
}: {
  className?: string
  size?: number
}) {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="0 0 64 64"
      fill="none"
      aria-hidden="true"
      className={cn('shrink-0', className)}
    >
      <rect
        width="64"
        height="64"
        rx="16"
        className="fill-[var(--card)] stroke-[var(--border-strong)]"
        strokeWidth="2.5"
      />
      <rect x="13" y="13" width="16" height="16" rx="4" fill="var(--primary)" />
      <rect
        x="35"
        y="13"
        width="16"
        height="16"
        rx="4"
        fill="var(--foreground)"
        fillOpacity="0.16"
        stroke="var(--foreground)"
        strokeOpacity="0.48"
        strokeWidth="1.75"
      />
      <rect
        x="13"
        y="35"
        width="16"
        height="16"
        rx="4"
        fill="var(--foreground)"
        fillOpacity="0.16"
        stroke="var(--foreground)"
        strokeOpacity="0.48"
        strokeWidth="1.75"
      />
      <path
        d="M35 42.5L40.5 37L44.5 41L49.5 35.5V48.5C49.5 49.3284 48.8284 50 48 50H36C35.1716 50 34.5 49.3284 34.5 48.5V43.2L35 42.5Z"
        fill="var(--primary)"
      />
    </svg>
  )
}
