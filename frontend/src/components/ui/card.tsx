import * as React from 'react'
import { Slot } from 'radix-ui'
import { cn } from '@/lib/utils'

export function Card({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="card"
      className={cn(
        'rounded-xl border border-[var(--border)] bg-[var(--card)] text-[var(--card-foreground)] shadow-[var(--elevation-sm)]',
        className,
      )}
      {...props}
    />
  )
}

export function CardHeader({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="card-header"
      className={cn(
        '@container/card-header grid auto-rows-min grid-rows-[auto_auto] items-start gap-1.5 px-5 pt-4 pb-2.5 has-data-[slot=card-action]:grid-cols-[1fr_auto] [.border-b]:pb-3.5',
        className,
      )}
      {...props}
    />
  )
}

export function CardTitle({
  className,
  asChild = false,
  ...props
}: React.HTMLAttributes<HTMLHeadingElement> & { asChild?: boolean }) {
  // asChild 允许调用方传入真实标题层级（例如登录/首装页使用 <h1>）
  const Comp = asChild ? Slot.Root : 'h2'
  return (
    <Comp
      data-slot="card-title"
      className={cn(
        'text-[14px] leading-snug font-semibold tracking-[-0.01em] text-[var(--foreground)]',
        className,
      )}
      {...props}
    />
  )
}

export function CardDescription({
  className,
  ...props
}: React.HTMLAttributes<HTMLParagraphElement>) {
  return (
    <p
      data-slot="card-description"
      className={cn(
        'text-[12.5px] leading-relaxed text-[var(--muted-foreground)]',
        className,
      )}
      {...props}
    />
  )
}

export function CardAction({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="card-action"
      className={cn(
        'col-start-2 row-span-2 row-start-1 self-start justify-self-end',
        className,
      )}
      {...props}
    />
  )
}

export function CardContent({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="card-content"
      className={cn('px-5 pb-4', className)}
      {...props}
    />
  )
}

export function CardFooter({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="card-footer"
      className={cn(
        'flex items-center px-5 pb-4 [.border-t]:pt-3.5',
        className,
      )}
      {...props}
    />
  )
}
