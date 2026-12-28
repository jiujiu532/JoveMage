import { ref } from 'vue'

type ConfirmOptions = {
  title?: string
  message: string
  confirmText?: string
  cancelText?: string
}

interface PendingConfirm {
  options: ConfirmOptions
  resolve: (value: boolean) => void
}

// 全局单例状态：所有调用方共用同一个确认弹层实例，通过显式队列串行化并发请求。
const open = ref(false)
const title = ref('确认操作')
const message = ref('')
const confirmText = ref('确定')
const cancelText = ref('取消')
let activeResolver: ((value: boolean) => void) | null = null
const pendingQueue: PendingConfirm[] = []

function openNext() {
  if (activeResolver) return
  const next = pendingQueue.shift()
  if (!next) {
    open.value = false
    return
  }
  title.value = next.options.title || '确认操作'
  message.value = next.options.message
  confirmText.value = next.options.confirmText || '确定'
  cancelText.value = next.options.cancelText || '取消'
  activeResolver = next.resolve
  open.value = true
}

export function useConfirmDialog() {
  const ask = (options: ConfirmOptions) =>
    new Promise<boolean>((resolve) => {
      pendingQueue.push({ options, resolve })
      openNext()
    })

  const confirm = () => {
    open.value = false
    const resolve = activeResolver
    activeResolver = null
    resolve?.(true)
    openNext()
  }

  /**
   * 取消当前挂起的确认弹层并返回 false。
   * 当 clearPending 为 true（如 AppShell 卸载或登出）时，同时清空队列中所有等待项，
   * 避免卸载后 Promise 永久挂起或重新登录后残留旧确认框。
   */
  const cancel = (clearPending = false) => {
    open.value = false
    const resolve = activeResolver
    activeResolver = null
    resolve?.(false)
    if (clearPending) {
      while (pendingQueue.length > 0) {
        const queued = pendingQueue.shift()
        queued?.resolve(false)
      }
      return
    }
    openNext()
  }

  return {
    open,
    title,
    message,
    confirmText,
    cancelText,
    ask,
    confirm,
    cancel,
  }
}
