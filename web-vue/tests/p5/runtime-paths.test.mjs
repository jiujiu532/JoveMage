import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { registerHooks } from 'node:module'
import {
  composePrivateMediaUrl,
  extractPrivateMediaLogicalPath,
  isPrivateMediaLogicalPath,
  isReservedBackendPath,
  joinMountBase,
  mountBasePrefix,
  normalizeMountBase,
  resolveRuntimeApiBase,
  stripMountBase,
} from '../../src/lib/runtimePaths.ts'
import { resolveDownloadUrl } from '../../src/lib/downloads.ts'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const srcRoot = path.resolve(__dirname, '../../src')

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('@/')) {
      const rel = specifier.slice(2)
      for (const candidate of [path.join(srcRoot, rel), path.join(srcRoot, `${rel}.ts`)]) {
        if (fs.existsSync(candidate) && fs.statSync(candidate).isFile()) {
          return { url: pathToFileURL(candidate).href, shortCircuit: true }
        }
      }
    }
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.startsWith('file:')) {
      const parentDir = path.dirname(fileURLToPath(context.parentURL))
      if (!path.extname(specifier)) {
        const tsCandidate = path.resolve(parentDir, `${specifier}.ts`)
        if (fs.existsSync(tsCandidate) && fs.statSync(tsCandidate).isFile()) {
          return { url: pathToFileURL(tsCandidate).href, shortCircuit: true }
        }
      }
    }
    return nextResolve(specifier, context)
  },
})

const { settingsApi } = await import('../../src/api/settings.ts')
const { relativeUrl } = await import('../../src/api/gallery.ts')
const { normalizeSystemLogRow } = await import('../../src/api/logs.ts')

test('mount base normalization, stripping, and joining enforce strict path boundaries', () => {
  assert.equal(normalizeMountBase('/'), '/')
  assert.equal(normalizeMountBase(''), '/')
  assert.equal(normalizeMountBase('/jovemage'), '/jovemage/')
  assert.equal(normalizeMountBase('/jovemage/'), '/jovemage/')
  assert.equal(normalizeMountBase('jovemage/console'), '/jovemage/console/')
  assert.equal(normalizeMountBase('https://evil.com/x'), '/')
  assert.equal(normalizeMountBase('/jovemage/../etc'), '/')

  assert.equal(mountBasePrefix('/'), '')
  assert.equal(mountBasePrefix('/jovemage/'), '/jovemage')

  assert.deepEqual(stripMountBase('/jovemage', '/jovemage/'), { matched: true, appPath: '/' })
  assert.deepEqual(stripMountBase('/jovemage/', '/jovemage/'), { matched: true, appPath: '/' })
  assert.deepEqual(stripMountBase('/jovemage/accounts', '/jovemage/'), { matched: true, appPath: '/accounts' })
  assert.deepEqual(stripMountBase('/jovemage2/accounts', '/jovemage/'), { matched: false, appPath: '/jovemage2/accounts' })

  assert.equal(joinMountBase('/accounts?page=2', '/'), '/accounts?page=2')
  assert.equal(joinMountBase('/', '/jovemage/'), '/jovemage/')
  assert.equal(joinMountBase('/accounts?page=2', '/jovemage/'), '/jovemage/accounts?page=2')
})

test('runtime API base follows mount base by default and honors explicit VITE_API_URL without double prefixing', () => {
  assert.equal(resolveRuntimeApiBase({ mountBase: '/' }), '')
  assert.equal(resolveRuntimeApiBase({ mountBase: '/jovemage/' }), '/jovemage')
  assert.equal(
    resolveRuntimeApiBase({ envApiUrl: 'https://api.example.com/', mountBase: '/jovemage/' }),
    'https://api.example.com',
  )
})

test('private media path validation rejects arbitrary external origins and traversal, composes trusted same-origin base', () => {
  assert.equal(isPrivateMediaLogicalPath('/images/2026/a.png'), true)
  assert.equal(isPrivateMediaLogicalPath('/image-thumbnails/2026/a.webp'), true)
  assert.equal(isPrivateMediaLogicalPath('/images/../secret.png'), false)
  assert.equal(isPrivateMediaLogicalPath('/images/%2e%2e/secret.png'), false)
  assert.equal(isPrivateMediaLogicalPath('/images/a%5cb.png'), false)
  assert.equal(isPrivateMediaLogicalPath('//evil.com/images/a.png'), false)
  assert.equal(isPrivateMediaLogicalPath('/api/accounts'), false)

  // 任意外链绝不视为私有媒体
  assert.equal(
    extractPrivateMediaLogicalPath('https://evil.example/images/a.png', {
      mountBase: '/',
      trustedOrigin: 'https://console.example',
    }),
    '',
  )

  // 同源绝对地址允许提取逻辑路径并按挂载基址重建
  assert.equal(
    extractPrivateMediaLogicalPath('https://console.example/jovemage/images/2026/a.png?v=1', {
      mountBase: '/jovemage/',
      trustedOrigin: 'https://console.example',
    }),
    '/images/2026/a.png?v=1',
  )

  // 根路径与前缀路径组合私图地址
  assert.equal(
    composePrivateMediaUrl('/images/2026/a.png', { mountBase: '/' }),
    '/images/2026/a.png',
  )
  assert.equal(
    composePrivateMediaUrl('/images/2026/a.png', { mountBase: '/jovemage/' }),
    '/jovemage/images/2026/a.png',
  )
  assert.equal(
    composePrivateMediaUrl('/jovemage/image-thumbnails/2026/a.webp', { mountBase: '/jovemage/' }),
    '/jovemage/image-thumbnails/2026/a.webp',
  )
  // 外链被拒绝时，可按受控 fallbackLogicalPath 回落
  assert.equal(
    composePrivateMediaUrl('https://evil.example/images/stolen.png', {
      mountBase: '/jovemage/',
      trustedOrigin: 'https://console.example',
      fallbackLogicalPath: '/images/2026/safe.png',
    }),
    '/jovemage/images/2026/safe.png',
  )
})

test('reserved backend namespaces are strictly detected', () => {
  for (const path of ['/v1', '/v1/models', '/api/logs', '/auth/login', '/health', '/public/x', '/version', '/images/a.png', '/image-thumbnails/a.png']) {
    assert.equal(isReservedBackendPath(path), true, `expected reserved: ${path}`)
  }
  for (const path of ['/', '/accounts', '/keys', '/settings/security', '/v10', '/api-docs']) {
    assert.equal(isReservedBackendPath(path), false, `expected non-reserved: ${path}`)
  }
})

test('resolveDownloadUrl composes trusted private media paths under root and prefixed bases without treating external URLs as private media', () => {
  const rootRes = resolveDownloadUrl('/images/2026/a.png', {
    mountBase: '/',
    envApiUrl: '',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(rootRes, {
    resolved: 'https://console.example/images/2026/a.png',
    isPrivateMedia: true,
  })

  const prefixedRes = resolveDownloadUrl('/images/2026/a.png', {
    mountBase: '/jovemage/',
    envApiUrl: '',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(prefixedRes, {
    resolved: 'https://console.example/jovemage/images/2026/a.png',
    isPrivateMedia: true,
  })

  // 已带前缀不重复拼接
  const alreadyPrefixed = resolveDownloadUrl('/jovemage/images/2026/a.png', {
    mountBase: '/jovemage/',
    envApiUrl: '',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(alreadyPrefixed, {
    resolved: 'https://console.example/jovemage/images/2026/a.png',
    isPrivateMedia: true,
  })

  // 外部 URL 绝不标记为 isPrivateMedia（确保 fetch 不附带 Cookie）
  const externalRes = resolveDownloadUrl('https://cdn.other.example/images/a.png', {
    mountBase: '/jovemage/',
    envApiUrl: '',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(externalRes, {
    resolved: 'https://cdn.other.example/images/a.png',
    isPrivateMedia: false,
  })

  // 非法相对路径被拒绝
  const rejected = resolveDownloadUrl('/api/accounts', {
    mountBase: '/',
    envApiUrl: '',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(rejected, { resolved: '', isPrivateMedia: false })

  // 相对 VITE_API_URL（如 /proxy-api）二次解析不误拒且不双拼前缀（含相对路径与同源绝对 URL）
  const relApiRes = resolveDownloadUrl('/proxy-api/images/2026/a.png', {
    mountBase: '/',
    envApiUrl: '/proxy-api',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(relApiRes, {
    resolved: 'https://console.example/proxy-api/images/2026/a.png',
    isPrivateMedia: true,
  })
  const absRelApiRes = resolveDownloadUrl('https://console.example/proxy-api/images/2026/a.png', {
    mountBase: '/',
    envApiUrl: '/proxy-api',
    trustedOrigin: 'https://console.example',
  })
  assert.deepEqual(absRelApiRes, {
    resolved: 'https://console.example/proxy-api/images/2026/a.png',
    isPrivateMedia: true,
  })
})

test('W-1, W-2, W-4 & N-5 regressions: backupDownloadUrl prefixing, unencoded #/? private media fallback, multi-segment log preview extraction, and strict data:image/ check', () => {
  // W-1: backupDownloadUrl 自动拼接运行时挂载前缀与显式 VITE_API_URL
  assert.equal(
    settingsApi.backupDownloadUrl('bk 2026#1.tar.gz', { mountBase: '/' }),
    '/api/backups/bk%202026%231.tar.gz/download',
  )
  assert.equal(
    settingsApi.backupDownloadUrl('bk-01.tar.gz', { mountBase: '/jovemage/' }),
    '/jovemage/api/backups/bk-01.tar.gz/download',
  )
  assert.equal(
    settingsApi.backupDownloadUrl('bk-01.tar.gz', { mountBase: '/ops/jovemage/' }),
    '/ops/jovemage/api/backups/bk-01.tar.gz/download',
  )
  assert.equal(
    settingsApi.backupDownloadUrl('bk-01.tar.gz', { envApiUrl: 'https://api.example.com/', mountBase: '/jovemage/' }),
    'https://api.example.com/api/backups/bk-01.tar.gz/download',
  )

  // W-2: isPrivateMediaLogicalPath 校验受支持图片扩展名，防止含 #/? 的未编码文件名被截断后错误放行
  assert.equal(isPrivateMediaLogicalPath('/images/2026/a'), false)
  assert.equal(isPrivateMediaLogicalPath('/image-thumbnails/2026/a'), false)
  assert.equal(isPrivateMediaLogicalPath('/images/2026/a.svg'), false)
  assert.equal(isPrivateMediaLogicalPath('/images/2026/a.html'), false)
  for (const okPath of [
    '/images/2026/a.png',
    '/images/2026/a.jpg',
    '/images/2026/a.JPEG',
    '/images/2026/a.webp',
    '/images/2026/a.gif',
    '/images/2026/a.bmp',
    '/images/2026/a.avif',
    '/images/2026/a%231.png',
    '/image-thumbnails/2026/a%3F1.png',
  ]) {
    assert.equal(isPrivateMediaLogicalPath(okPath), true, `expected valid image path: ${okPath}`)
  }

  assert.equal(extractPrivateMediaLogicalPath('/images/2026/a#1.png', { mountBase: '/' }), '')
  assert.equal(extractPrivateMediaLogicalPath('/images/2026/a?1.png', { mountBase: '/' }), '')

  // gallery relativeUrl 自动编码回落至受控路径（原图与缩略图均不截断）
  assert.equal(
    relativeUrl('/images/2026/a#1.png', '2026/a#1.png', { mountBase: '/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/images/2026/a%231.png',
  )
  assert.equal(
    relativeUrl('/image-thumbnails/2026/a#1.png', '2026/a#1.png', {
      mountBase: '/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
      fallbackPrefix: '/image-thumbnails/',
    }),
    '/image-thumbnails/2026/a%231.png',
  )
  assert.equal(
    relativeUrl('/images/2026/a?1.png', '2026/a?1.png', { mountBase: '/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/images/2026/a%3F1.png',
  )
  assert.equal(
    relativeUrl('/image-thumbnails/2026/a?1.png', '2026/a?1.png', {
      mountBase: '/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
      fallbackPrefix: '/image-thumbnails/',
    }),
    '/image-thumbnails/2026/a%3F1.png',
  )

  // W-4: 多段子路径前缀（如 /ops/jovemage/）下的日志 Markdown 图片链接正确提取并规范化
  const logRow = normalizeSystemLogRow(
    {
      id: 'log-multi-prefix',
      type: 'call',
      detail: {
        channel: 'chatgpt',
        status: 'success',
        raw_upstream_message: '生成完成：![preview](/ops/jovemage/images/2026/cat.png) 与 ![thumb](/ops/jovemage/image-thumbnails/2026/cat.webp)',
      },
    },
    0,
    {
      mountBase: '/ops/jovemage/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
    },
  )
  assert.deepEqual(logRow.urls, [
    '/ops/jovemage/images/2026/cat.png',
    '/ops/jovemage/image-thumbnails/2026/cat.webp',
  ])
  assert.deepEqual(logRow.imageUrls, [
    '/ops/jovemage/images/2026/cat.png',
    '/ops/jovemage/image-thumbnails/2026/cat.webp',
  ])

  // N-5: resolveDownloadUrl 严格拒绝 data:text/html 等非图片 data URI，保留 data:image/* 与 blob:
  assert.deepEqual(
    resolveDownloadUrl('data:text/html,<script>alert(1)</script>', {
      mountBase: '/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
    }),
    { resolved: '', isPrivateMedia: false },
  )
  assert.deepEqual(
    resolveDownloadUrl('data:application/javascript,alert(1)', {
      mountBase: '/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
    }),
    { resolved: '', isPrivateMedia: false },
  )
  assert.deepEqual(
    resolveDownloadUrl('data:image/png;base64,iVBORw0KGgo=', {
      mountBase: '/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
    }),
    { resolved: 'data:image/png;base64,iVBORw0KGgo=', isPrivateMedia: false },
  )
  assert.deepEqual(
    resolveDownloadUrl('blob:https://console.example/550e8400-e29b-41d4-a716-446655440000', {
      mountBase: '/',
      envApiUrl: '',
      trustedOrigin: 'https://console.example',
    }),
    { resolved: 'blob:https://console.example/550e8400-e29b-41d4-a716-446655440000', isPrivateMedia: false },
  )
})
