import type { AccountRouteLine } from '@/contracts/console'
import type { AccountChannel, AccountEffectiveStatus } from './routes'

export function formatChannelLabel(channel: AccountChannel): string {
  switch (channel) {
    case 'chatgpt':
      return 'ChatGPT'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
  }
}

export function formatRouteLineLabel(routeLine: AccountRouteLine): string {
  switch (routeLine) {
    case 'web':
      return 'Web'
    case 'codex':
      return 'Codex'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
  }
}

export function formatAccountStatusLabel(
  status: AccountEffectiveStatus,
): string {
  switch (status) {
    case 'normal':
      return '正常'
    case 'limited':
      return '限流'
    case 'abnormal':
      return '异常'
    case 'disabled':
      return '禁用'
  }
}
