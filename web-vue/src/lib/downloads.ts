import {
  composePrivateMediaUrl,
  extractPrivateMediaLogicalPath,
  readBrowserPathRuntime,
} from './runtimePaths.ts'

const INLINE_IMAGE_URL_RE = /^(?:data:image\/|blob:)/i

function cleanString(value: unknown) {
  return String(value || '').trim()
}

export function resolveDownloadUrl(
  url: string,
  runtime = readBrowserPathRuntime(),
): { resolved: string; isPrivateMedia: boolean } {
  const value = cleanString(url)
  if (!value) return { resolved: '', isPrivateMedia: false }
  if (INLINE_IMAGE_URL_RE.test(value)) {
    return { resolved: value, isPrivateMedia: false }
  }

  const logical = extractPrivateMediaLogicalPath(value, runtime)
  if (logical) {
    const composed = composePrivateMediaUrl(logical, runtime)
    if (!composed) return { resolved: '', isPrivateMedia: true }
    if (/^https?:\/\//i.test(composed)) {
      return { resolved: composed, isPrivateMedia: true }
    }
    const base = runtime.trustedOrigin || (typeof window !== 'undefined' ? window.location.origin : '')
    return {
      resolved: base ? new URL(composed, base).toString() : composed,
      isPrivateMedia: true,
    }
  }

  if (/^https?:\/\//i.test(value)) {
    return { resolved: value, isPrivateMedia: false }
  }

  return { resolved: '', isPrivateMedia: false }
}

function filenameWithExtension(filename: string, blob: Blob, sourceUrl: string) {
  const cleanName = cleanString(filename) || 'image'
  if (/\.[a-z0-9]{2,5}$/i.test(cleanName)) return cleanName

  const typeExt = blob.type.includes('jpeg')
    ? 'jpg'
    : blob.type.includes('webp')
      ? 'webp'
      : blob.type.includes('gif')
        ? 'gif'
        : blob.type.includes('png')
          ? 'png'
          : ''
  if (typeExt) return `${cleanName}.${typeExt}`

  try {
    const ext = new URL(sourceUrl, window.location.origin).pathname.match(/\.([a-z0-9]{2,5})$/i)?.[1]
    if (ext) return `${cleanName}.${ext}`
  } catch {
    // 保留原始文件名
  }

  return cleanName
}

export function saveBlob(blob: Blob, filename: string, sourceUrl = '') {
  const blobUrl = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = blobUrl
  anchor.download = filenameWithExtension(filename, blob, sourceUrl)
  document.body.appendChild(anchor)
  anchor.click()
  document.body.removeChild(anchor)
  window.setTimeout(() => URL.revokeObjectURL(blobUrl), 1000)
}

function isSameOriginUrl(url: string): boolean {
  if (typeof window === 'undefined') return false
  try {
    const parsed = new URL(url, window.location.origin)
    return parsed.origin === window.location.origin
  } catch {
    return false
  }
}

async function fetchBlob(url: string) {
  const { resolved, isPrivateMedia } = resolveDownloadUrl(url)
  if (!resolved) {
    throw new Error('unsupported or untrusted image URL')
  }
  if (INLINE_IMAGE_URL_RE.test(resolved)) {
    const response = await fetch(resolved)
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    const blob = await response.blob()
    if (!blob.size) throw new Error('empty image payload')
    return blob
  }
  const sameOrigin = isPrivateMedia && isSameOriginUrl(resolved)
  const response = await fetch(resolved, {
    credentials: sameOrigin ? 'include' : 'omit',
    mode: 'cors',
  })
  if (!response.ok) throw new Error(`HTTP ${response.status}`)

  const blob = await response.blob()
  if (!blob.size) throw new Error('empty image payload')
  return blob
}

export async function downloadUrlAsFile(
  url: string,
  filename: string,
  _options: { localPath?: string } = {},
) {
  const value = cleanString(url)
  if (!value) throw new Error('missing image URL')

  try {
    const blob = await fetchBlob(value)
    saveBlob(blob, filename, value)
  } catch (error: any) {
    throw new Error(error?.message || 'image source is not readable by the browser')
  }
}
