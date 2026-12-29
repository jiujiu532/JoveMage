import { describe, expect, it } from 'vitest'
import {
  CrossOriginAdminApiError,
  RESERVED_BACKEND_PREFIXES,
  buildAdminApiUrl,
  isReservedBackendPath,
  joinMountBase,
  mountBasePrefix,
  normalizeMountBase,
  readBrowserRuntimePathEnv,
  resolveSameOriginApiBase,
  stripMountBase,
} from './runtimePaths'

describe('runtimePaths 挂载基址、保留命名空间与同源 API 基址校验', () => {
  it('规范化根路径、子路径与多段挂载基址，并将非法 BASE_URL 安全回落至 /', () => {
    expect(normalizeMountBase('/')).toBe('/')
    expect(normalizeMountBase('')).toBe('/')
    expect(normalizeMountBase(null)).toBe('/')
    expect(normalizeMountBase(undefined)).toBe('/')
    expect(normalizeMountBase('.')).toBe('/')
    expect(normalizeMountBase('./')).toBe('/')
    expect(normalizeMountBase('/jovemage')).toBe('/jovemage/')
    expect(normalizeMountBase('/jovemage/')).toBe('/jovemage/')
    expect(normalizeMountBase('jovemage')).toBe('/jovemage/')
    expect(normalizeMountBase('/jovemage//console/')).toBe(
      '/jovemage/console/',
    )
    expect(normalizeMountBase('/ops/jovemage')).toBe('/ops/jovemage/')
    expect(normalizeMountBase('ops/jovemage/')).toBe('/ops/jovemage/')

    const invalidBases = [
      'https://evil.test/jovemage',
      'http://evil.test/',
      'javascript:alert(1)',
      '//evil.test/jovemage',
      '///jovemage///',
      '/jovemage\\evil',
      '/jovemage?foo=1',
      '/jovemage#hash',
      '/jovemage/../etc',
      '/jovemage/./a',
      '/jovemage/%2e%2e/etc',
      '/jovemage/%2f/a',
      '/jovemage/%5c/a',
      '/jovemage/%00',
      '/jovemage/%7f',
      '/jovemage/\n/evil',
      '/jovemage/\x00/evil',
    ]
    for (const raw of invalidBases) {
      expect(normalizeMountBase(raw), `应安全回落: ${raw}`).toBe('/')
    }

    expect(mountBasePrefix('/')).toBe('')
    expect(mountBasePrefix('/jovemage/')).toBe('/jovemage')
    expect(mountBasePrefix('/ops/jovemage')).toBe('/ops/jovemage')
    expect(mountBasePrefix('https://evil.test/x')).toBe('')
  })

  it('stripMountBase 与 joinMountBase 遵守严格路径边界且仅剥离单次前缀', () => {
    expect(stripMountBase('/accounts', '/')).toEqual({
      matched: true,
      appPath: '/accounts',
    })
    expect(stripMountBase('accounts', '/')).toEqual({
      matched: true,
      appPath: '/accounts',
    })
    expect(stripMountBase('', '/')).toEqual({
      matched: true,
      appPath: '/',
    })

    expect(stripMountBase('/jovemage', '/jovemage/')).toEqual({
      matched: true,
      appPath: '/',
    })
    expect(stripMountBase('/jovemage/', '/jovemage/')).toEqual({
      matched: true,
      appPath: '/',
    })
    expect(stripMountBase('/jovemage/accounts', '/jovemage/')).toEqual({
      matched: true,
      appPath: '/accounts',
    })
    // 双前缀只剥离一次，留待路由校验拒绝
    expect(stripMountBase('/jovemage/jovemage/accounts', '/jovemage/')).toEqual(
      {
        matched: true,
        appPath: '/jovemage/accounts',
      },
    )
    // 严格路径边界：/jovemage2 不得命中 /jovemage/
    expect(stripMountBase('/jovemage2/accounts', '/jovemage/')).toEqual({
      matched: false,
      appPath: '/jovemage2/accounts',
    })
    expect(stripMountBase('/other', '/jovemage/')).toEqual({
      matched: false,
      appPath: '/other',
    })

    expect(joinMountBase('/', '/')).toBe('/')
    expect(joinMountBase('/accounts?page=2', '/')).toBe('/accounts?page=2')
    expect(joinMountBase('accounts', '/')).toBe('/accounts')
    expect(joinMountBase('/', '/jovemage/')).toBe('/jovemage/')
    expect(joinMountBase('/accounts?page=2', '/jovemage/')).toBe(
      '/jovemage/accounts?page=2',
    )
    expect(joinMountBase('/setup', '/ops/jovemage/')).toBe('/ops/jovemage/setup')
  })

  it('isReservedBackendPath 对保留命名空间大小写不敏感且遵守路径边界', () => {
    expect(RESERVED_BACKEND_PREFIXES).toEqual([
      '/v1',
      '/api',
      '/auth',
      '/health',
      '/public',
      '/version',
      '/images',
      '/image-thumbnails',
    ])

    const reservedCases = [
      '/v1',
      '/v1/models',
      '/V1/images/generations',
      '/api',
      '/api/accounts',
      '/API/Setup',
      '/auth',
      '/auth/login',
      '/AUTH/status',
      '/health',
      '/HEALTH',
      '/public',
      '/public/logo.svg',
      '/version',
      '/VERSION',
      '/images',
      '/images/2026/a.png',
      '/IMAGES/a.png',
      '/image-thumbnails',
      '/image-thumbnails/2026/a.webp',
      '/IMAGE-THUMBNAILS/a.webp',
    ]
    for (const p of reservedCases) {
      expect(isReservedBackendPath(p), `应判定保留路径: ${p}`).toBe(true)
    }

    const nonReservedCases = [
      '/',
      '/setup',
      '/login',
      '/accounts',
      '/v10',
      '/api-docs',
      '/auth-check',
      '/healthz',
      '/public-info',
      '/versions',
      '/images2/a.png',
      '/image-thumbnails2/a.webp',
      'api/accounts',
      '',
    ]
    for (const p of nonReservedCases) {
      expect(isReservedBackendPath(p), `不应误判保留路径: ${p}`).toBe(false)
    }
  })

  it('resolveSameOriginApiBase 默认跟随 mountBase、接受相对路径与同源绝对地址，并拒绝跨源或非法配置', () => {
    // 1. 空默认跟随 mountBase
    expect(resolveSameOriginApiBase({ mountBase: '/' })).toBe('')
    expect(resolveSameOriginApiBase({ mountBase: '/jovemage/' })).toBe(
      '/jovemage',
    )
    expect(
      resolveSameOriginApiBase({ envApiUrl: '   ', mountBase: '/ops/jm/' }),
    ).toBe('/ops/jm')

    // 2. 相对路径通过
    expect(resolveSameOriginApiBase({ envApiUrl: '/' })).toBe('')
    expect(resolveSameOriginApiBase({ envApiUrl: '/jovemage/' })).toBe(
      '/jovemage',
    )
    expect(resolveSameOriginApiBase({ envApiUrl: '/proxy-api' })).toBe(
      '/proxy-api',
    )
    expect(resolveSameOriginApiBase({ envApiUrl: 'proxy-api/v2/' })).toBe(
      '/proxy-api/v2',
    )

    // 3. 严格同源绝对 URL 通过
    expect(
      resolveSameOriginApiBase({
        envApiUrl: 'https://console.example',
        currentOrigin: 'https://console.example',
      }),
    ).toBe('')
    expect(
      resolveSameOriginApiBase({
        envApiUrl: 'https://console.example/',
        currentOrigin: 'https://console.example',
      }),
    ).toBe('')
    expect(
      resolveSameOriginApiBase({
        envApiUrl: 'https://console.example/jovemage/',
        currentOrigin: 'https://console.example',
      }),
    ).toBe('/jovemage')
    expect(
      resolveSameOriginApiBase({
        envApiUrl: 'http://127.0.0.1:8000/ops/',
        currentOrigin: 'http://127.0.0.1:8000',
      }),
    ).toBe('/ops')

    // 4. 跨源、跨协议、跨端口、userinfo、query/hash、非 http 协议与穿越一律抛出 CrossOriginAdminApiError
    const rejectedConfigs: Array<{
      label: string
      envApiUrl: string
      currentOrigin?: string
    }> = [
      {
        label: '跨协议',
        envApiUrl: 'http://console.example/jovemage',
        currentOrigin: 'https://console.example',
      },
      {
        label: '跨主机',
        envApiUrl: 'https://evil.example/jovemage',
        currentOrigin: 'https://console.example',
      },
      {
        label: '跨端口',
        envApiUrl: 'https://console.example:8443/jovemage',
        currentOrigin: 'https://console.example',
      },
      {
        label: '缺少同源上下文',
        envApiUrl: 'https://console.example/jovemage',
        currentOrigin: '',
      },
      {
        label: '非 http 协议 javascript:',
        envApiUrl: 'javascript:alert(1)',
        currentOrigin: 'https://console.example',
      },
      {
        label: '非 http 协议 ftp:',
        envApiUrl: 'ftp://console.example/api',
        currentOrigin: 'https://console.example',
      },
      {
        label: '非 http 协议 ws:',
        envApiUrl: 'ws://console.example/api',
        currentOrigin: 'http://console.example',
      },
      {
        label: '包含 userinfo',
        envApiUrl: 'https://admin:secret@console.example/jovemage',
        currentOrigin: 'https://console.example',
      },
      {
        label: '包含 query',
        envApiUrl: 'https://console.example/jovemage?x=1',
        currentOrigin: 'https://console.example',
      },
      {
        label: '包含 hash',
        envApiUrl: 'https://console.example/jovemage#frag',
        currentOrigin: 'https://console.example',
      },
      {
        label: '协议相对 //',
        envApiUrl: '//console.example/jovemage',
        currentOrigin: 'https://console.example',
      },
      {
        label: '相对路径含反斜杠',
        envApiUrl: '/jovemage\\evil',
      },
      {
        label: '相对路径含 query',
        envApiUrl: '/jovemage?token=1',
      },
      {
        label: '相对路径含 hash',
        envApiUrl: '/jovemage#frag',
      },
      {
        label: '相对路径点段穿越',
        envApiUrl: '/jovemage/../etc',
      },
      {
        label: '相对路径编码穿越 %2e',
        envApiUrl: '/jovemage/%2e%2e/api',
      },
      {
        label: '同源绝对路径编码分隔符 %2f',
        envApiUrl: 'https://console.example/jovemage/%2f/api',
        currentOrigin: 'https://console.example',
      },
      {
        label: '同源绝对路径未折叠点段穿越',
        envApiUrl: 'https://console.example/jovemage/../api',
        currentOrigin: 'https://console.example',
      },
      {
        label: '同源绝对路径包含双斜杠',
        envApiUrl: 'https://console.example/jovemage//api',
        currentOrigin: 'https://console.example',
      },
      {
        label: '相对路径包含双斜杠',
        envApiUrl: '/jovemage//api',
      },
      {
        label: '包含控制字符',
        envApiUrl: '/jovemage\n/evil',
      },
    ]

    for (const item of rejectedConfigs) {
      expect(
        () =>
          resolveSameOriginApiBase({
            envApiUrl: item.envApiUrl,
            currentOrigin: item.currentOrigin,
          }),
        `应拒绝 ${item.label}: ${item.envApiUrl}`,
      ).toThrowError(CrossOriginAdminApiError)
    }
  })

  it('buildAdminApiUrl 正确拼接同源路径与查询参数，且绝不重复拼接挂载前缀', () => {
    expect(buildAdminApiUrl('/api/accounts', { mountBase: '/' })).toBe(
      '/api/accounts',
    )
    expect(buildAdminApiUrl('/api/accounts', { mountBase: '/jovemage/' })).toBe(
      '/jovemage/api/accounts',
    )
    // 尾部斜杠归一
    expect(
      buildAdminApiUrl('/api/accounts/', { mountBase: '/jovemage/' }),
    ).toBe('/jovemage/api/accounts')
    // 已含基址前缀时不再重复拼接
    expect(
      buildAdminApiUrl('/jovemage/api/accounts', { mountBase: '/jovemage/' }),
    ).toBe('/jovemage/api/accounts')
    expect(
      buildAdminApiUrl('/jovemage/auth/status', { apiBase: '/jovemage' }),
    ).toBe('/jovemage/auth/status')
    // 显式同源 VITE_API_URL
    expect(
      buildAdminApiUrl('/auth/login', {
        envApiUrl: 'https://console.example/jovemage/',
        currentOrigin: 'https://console.example',
      }),
    ).toBe('/jovemage/auth/login')
    // 查询参数过滤空值并保留 0 / false
    expect(
      buildAdminApiUrl('/api/accounts', {
        mountBase: '/jovemage/',
        query: {
          channel: 'vivify',
          page: 2,
          offset: 0,
          compact: false,
          empty: '',
          nil: null,
          undef: undefined,
        },
      }),
    ).toBe('/jovemage/api/accounts?channel=vivify&page=2&offset=0&compact=false')

    // 非法 API 路径与跨源地址拒绝
    expect(() => buildAdminApiUrl('api/accounts')).toThrowError(
      CrossOriginAdminApiError,
    )
    expect(() => buildAdminApiUrl('//evil.test/api/accounts')).toThrowError(
      CrossOriginAdminApiError,
    )
    expect(() => buildAdminApiUrl('/api\\accounts')).toThrowError(
      CrossOriginAdminApiError,
    )
    expect(() =>
      buildAdminApiUrl('/api/accounts', {
        envApiUrl: 'https://evil.example',
        currentOrigin: 'https://console.example',
      }),
    ).toThrowError(CrossOriginAdminApiError)
  })

  it('readBrowserRuntimePathEnv 返回规范化的运行期环境快照', () => {
    const env = readBrowserRuntimePathEnv()
    expect(env.mountBase.startsWith('/')).toBe(true)
    expect(env.mountBase.endsWith('/')).toBe(true)
    expect(typeof env.envApiUrl).toBe('string')
    expect(env.currentOrigin).toBe(window.location.origin)
  })
})
