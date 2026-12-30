import { describe, expect, it } from 'vitest'
import {
  buildPrivateMediaLogicalPathFromRel,
  composePrivateMediaUrl,
  extractControlledMarkdownImageUrls,
  extractPrivateMediaLogicalPath,
  isPrivateMediaLogicalPath,
  isSafeInlineImageDataUrl,
} from './mediaPaths'

describe('mediaPaths 同源私图路径解析与安全校验', () => {
  it('isPrivateMediaLogicalPath 仅允许受支持光栅图扩展名的 /images/ 与 /image-thumbnails/ 路径', () => {
    const validPaths = [
      '/images/2026/a.png',
      '/images/2026/a.jpg',
      '/images/2026/a.JPEG',
      '/images/2026/a.webp',
      '/images/2026/a.gif',
      '/images/2026/a.bmp',
      '/images/2026/a.avif',
      '/images/2026/a%231.png',
      '/images/2026/%E5%9B%BE%201.png',
      '/image-thumbnails/2026/a.webp',
      '/image-thumbnails/2026/a%3F1.png',
    ]
    for (const p of validPaths) {
      expect(isPrivateMediaLogicalPath(p), `应放行合法私图路径: ${p}`).toBe(true)
    }

    const rejectedPaths = [
      '',
      '/images/',
      '/image-thumbnails/',
      '/images/2026/a',
      '/image-thumbnails/2026/a',
      '/images/2026/.png',
      '/images/2026/a.svg',
      '/images/2026/a.SVG',
      '/images/2026/a.html',
      '/images/2026/a.txt',
      '/api/accounts',
      '/v1/images/a.png',
      '//evil.example/images/a.png',
      '/images//a.png',
      '/images/2026//a.png',
      '/images/./a.png',
      '/images/../secret.png',
      '/images/2026/../secret.png',
      '/images/a\\b.png',
      '/images/a\x00.png',
      '/images/a\n.png',
      '/images/a\x7f.png',
      // 编码分隔符、穿越与控制字符
      '/images/%2e%2e/secret.png',
      '/images/%2E/a.png',
      '/images/a%2fb.png',
      '/images/a%2Fb.png',
      '/images/a%5cb.png',
      '/images/a%5Cb.png',
      '/images/a%00.png',
      '/images/a%0a.png',
      '/images/a%1f.png',
      '/images/a%7f.png',
      // 非法/不完整 % 转义与无效 UTF-8
      '/images/a%.png',
      '/images/a%2.png',
      '/images/a%ZZ.png',
      '/images/%c0%af/a.png',
      // 二次编码歧义
      '/images/%252e%252e/secret.png',
      '/images/a%252fb.png',
      '/images/a%252Fb.png',
      '/images/a%255cb.png',
      '/images/a%2500.png',
      '/images/a%257f.png',
      '/images/a%25252f.png',
      '/images/a%2520b.png',
      '/images/a%252.png',
      '/images/a%25ZZ.png',
      '/images/a%25.png',
    ]
    for (const p of rejectedPaths) {
      expect(isPrivateMediaLogicalPath(p), `应拒绝非法路径: ${p}`).toBe(false)
    }
  })

  it('extractPrivateMediaLogicalPath 先检查原始地址，拒绝外站、协议相对、userinfo、穿越与双前缀', () => {
    const opts = {
      mountBase: '/jovemage/',
      envApiUrl: '',
      currentOrigin: 'https://console.example',
    }

    // 合法同源与相对路径
    expect(
      extractPrivateMediaLogicalPath('images/2026/a.png', { mountBase: '/' }),
    ).toBe('/images/2026/a.png')
    expect(
      extractPrivateMediaLogicalPath('image-thumbnails/2026/a.webp?v=1', {
        mountBase: '/',
      }),
    ).toBe('/image-thumbnails/2026/a.webp?v=1')
    expect(
      extractPrivateMediaLogicalPath(
        'https://console.example/jovemage/images/2026/a.png?v=1#frag',
        opts,
      ),
    ).toBe('/images/2026/a.png?v=1')
    expect(
      extractPrivateMediaLogicalPath(
        '/jovemage/image-thumbnails/2026/a.webp',
        opts,
      ),
    ).toBe('/image-thumbnails/2026/a.webp')

    // 相对 VITE_API_URL 前缀仅剥离一次
    expect(
      extractPrivateMediaLogicalPath(
        'https://console.example/proxy-api/images/2026/a.png',
        {
          mountBase: '/',
          envApiUrl: '/proxy-api',
          currentOrigin: 'https://console.example',
        },
      ),
    ).toBe('/images/2026/a.png')

    // 未编码 #/? 导致截断成无扩展名路径 -> 必须拒绝
    expect(
      extractPrivateMediaLogicalPath('/images/2026/a#1.png', { mountBase: '/' }),
    ).toBe('')
    expect(
      extractPrivateMediaLogicalPath('/images/2026/a?1.png', { mountBase: '/' }),
    ).toBe('')

    // 在 new URL() 折叠之前即拦截外站、userinfo、穿越、双斜杠、反斜杠、双前缀、非 http 协议
    const rejected = [
      'https://evil.example/images/2026/a.png',
      'http://console.example/images/2026/a.png',
      'https://console.example:8443/images/2026/a.png',
      '//console.example/images/2026/a.png',
      '//evil.example/images/2026/a.png',
      'file-service://file-abc/a.png',
      'javascript:alert(1)',
      'data:image/png;base64,iVBORw0KGgo=',
      'blob:https://console.example/550e8400-e29b-41d4-a716-446655440000',
      'https://user:pass@console.example/images/2026/a.png',
      'https://admin@console.example/jovemage/images/2026/a.png',
      'https://console.example/jovemage/../images/2026/a.png',
      'https://console.example/images/2026/../secret.png',
      'https://console.example/images/./a.png',
      'https://console.example/images//2026/a.png',
      'https://console.example\\images\\2026\\a.png',
      'https://console.example/jovemage/jovemage/images/2026/a.png',
      '/jovemage/jovemage/images/2026/a.png',
      '/jovemage2/images/2026/a.png',
      '/jovemage/../images/2026/a.png',
      '/jovemage//images/2026/a.png',
      '/images/2026/a%252fb.png',
      'https://console.example/images/2026/%252e%252e/secret.png',
      '/images/2026/a.png\n',
      '/images/2026/a.png\x00',
    ]
    for (const raw of rejected) {
      expect(
        extractPrivateMediaLogicalPath(raw, opts),
        `应拒绝危险地址: ${raw}`,
      ).toBe('')
    }

    // 显式置空 currentOrigin 时拒绝所有绝对 URL
    expect(
      extractPrivateMediaLogicalPath(
        'https://console.example/images/2026/a.png',
        { mountBase: '/', currentOrigin: '' },
      ),
    ).toBe('')
  })

  it('严格拦截携带凭据或令牌查询参数的私图链接，仅允许无害查询参数', () => {
    const opts = {
      mountBase: '/',
      envApiUrl: '',
      currentOrigin: 'https://console.example',
    }
    expect(
      extractPrivateMediaLogicalPath('/images/2026/a.png?v=2&size=thumb', opts),
    ).toBe('/images/2026/a.png?v=2&size=thumb')

    const forbiddenKeys = [
      'key',
      'api_key',
      'api-key',
      'x-api-key',
      'x.api.key',
      'apikey',
      'token',
      'access_token',
      'access-token',
      'refresh_token',
      'refresh-token',
      'session_token',
      'session-token',
      'resolution_token',
      'resolution-token',
      'csrf',
      'csrf_token',
      'x-csrf-token',
      'cookie',
      'x-cookie-jar',
      'authorization',
      'password',
      'user-pass',
      'secret',
      'client-secret',
      'auth',
      'x.auth.mode',
      'x-bearer',
      'cred.id',
      'x-session-id',
      'API_KEY',
      'Token',
      '%74oken',
      'api%2dkey',
      'x%2dcsrf%2dtoken',
      '%2574oken',
    ]
    for (const k of forbiddenKeys) {
      expect(
        extractPrivateMediaLogicalPath(`/images/2026/a.png?v=1&${k}=leak`, opts),
        `应拦截查询凭据参数: ${k}`,
      ).toBe('')
      expect(
        extractPrivateMediaLogicalPath(
          `https://console.example/images/2026/a.png?${k}=leak`,
          opts,
        ),
        `应拦截绝对地址中的查询凭据参数: ${k}`,
      ).toBe('')
    }

    // 查询参数值携带凭据形态（原始与单次解码后）一律拒绝整条 URL
    const forbiddenQueryValues = [
      'sk-proj-abcdef123456',
      'jm_live_9876543210',
      'rtok_v1_abcdef1234',
      'Bearer%20secret-token-xyz',
      'Bearer+secret-token-xyz',
      'Basic%20dXNlcjpwYXNz',
      'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ.sig9876',
      'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ',
      'sid%3Dabc%3B%20path%3D%2F',
      '__Host-session%3Dsecret123',
      'cf_clearance%3Dtoken123',
      'http%3A%2F%2Fuser%3Apass%40proxy.internal%3A8080',
      '%3A%2F%2Fuser%3Apass%40proxy.internal',
      'Authorization%3A%20Bearer%20abc',
      'Bearer%2520double-encoded-secret',
    ]
    for (const val of forbiddenQueryValues) {
      expect(
        extractPrivateMediaLogicalPath(`/images/2026/a.png?v=${val}`, opts),
        `应拦截含凭据形态的查询值: ${val}`,
      ).toBe('')
      expect(
        extractPrivateMediaLogicalPath(
          `https://console.example/images/2026/a.png?ref=${val}`,
          opts,
        ),
        `应拦截绝对地址中含凭据形态的查询值: ${val}`,
      ).toBe('')
    }

    // 无等号独立查询段携带凭据形态同样拒绝
    expect(
      extractPrivateMediaLogicalPath('/images/2026/a.png?jm_live_987654', opts),
    ).toBe('')
    expect(
      extractPrivateMediaLogicalPath(
        '/images/2026/a.png?eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0',
        opts,
      ),
    ).toBe('')
  })

  it('buildPrivateMediaLogicalPathFromRel 分段转义并保证缩略图绝不追加 .png', () => {
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/a.png', '/images/'),
    ).toBe('/images/2026/a.png')
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/a#1.png', '/images/'),
    ).toBe('/images/2026/a%231.png')
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/a?1.png', '/images/'),
    ).toBe('/images/2026/a%3F1.png')
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/猫 图 1.jpeg', '/images/'),
    ).toBe('/images/2026/%E7%8C%AB%20%E5%9B%BE%201.jpeg')

    // 缩略图沿用原始相对名，绝不追加 .png
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/a.webp', '/image-thumbnails/'),
    ).toBe('/image-thumbnails/2026/a.webp')
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/a#1.jpg', '/image-thumbnails/'),
    ).toBe('/image-thumbnails/2026/a%231.jpg')
    expect(
      buildPrivateMediaLogicalPathFromRel('2026/a?1.png', '/image-thumbnails/'),
    ).toBe('/image-thumbnails/2026/a%3F1.png')

    // 拒绝非法 rel（空、穿越、前导/双斜杠、反斜杠、控制字符、不支持扩展名、已含 % 二次编码风险）
    const invalidRels = [
      '',
      '   ',
      ' 2026/a.png',
      '/2026/a.png',
      '2026/a.png/',
      '2026//a.png',
      '../secret.png',
      '2026/../secret.png',
      '2026/./a.png',
      '2026\\a.png',
      '2026/a\x00.png',
      '2026/a.svg',
      '2026/a.html',
      '2026/noext',
      '2026/a%231.png',
    ]
    for (const rel of invalidRels) {
      expect(
        buildPrivateMediaLogicalPathFromRel(rel, '/images/'),
        `应拒绝非法 rel: ${JSON.stringify(rel)}`,
      ).toBe('')
    }
  })

  it('composePrivateMediaUrl 在根路径、单段及多段前缀下拼装同源地址，绝不双拼前缀或跨源', () => {
    expect(
      composePrivateMediaUrl('/images/2026/a.png', { mountBase: '/' }),
    ).toBe('/images/2026/a.png')

    expect(
      composePrivateMediaUrl('/images/2026/a.png', { mountBase: '/jovemage/' }),
    ).toBe('/jovemage/images/2026/a.png')

    expect(
      composePrivateMediaUrl('/jovemage/image-thumbnails/2026/a.webp', {
        mountBase: '/jovemage/',
      }),
    ).toBe('/jovemage/image-thumbnails/2026/a.webp')

    expect(
      composePrivateMediaUrl('/images/2026/cat.png', {
        mountBase: '/ops/jovemage/',
      }),
    ).toBe('/ops/jovemage/images/2026/cat.png')

    expect(
      composePrivateMediaUrl('/ops/jovemage/images/2026/cat.png', {
        mountBase: '/ops/jovemage/',
      }),
    ).toBe('/ops/jovemage/images/2026/cat.png')

    // 同源绝对 VITE_API_URL 允许归一化拼装
    expect(
      composePrivateMediaUrl('/images/2026/a.png', {
        mountBase: '/',
        envApiUrl: 'https://console.example/proxy-api/',
        currentOrigin: 'https://console.example',
      }),
    ).toBe('/proxy-api/images/2026/a.png')

    // 跨源 VITE_API_URL 一律 fail-closed 返回空串
    expect(
      composePrivateMediaUrl('/images/2026/a.png', {
        mountBase: '/jovemage/',
        envApiUrl: 'https://evil.example/',
        currentOrigin: 'https://console.example',
      }),
    ).toBe('')

    // 外链或未编码 # 被拒绝时按受控 fallbackLogicalPath 安全回落
    expect(
      composePrivateMediaUrl('https://evil.example/images/stolen.png', {
        mountBase: '/jovemage/',
        currentOrigin: 'https://console.example',
        fallbackLogicalPath: '/images/2026/safe.png',
      }),
    ).toBe('/jovemage/images/2026/safe.png')

    expect(
      composePrivateMediaUrl('/images/2026/a#1.png', {
        mountBase: '/ops/jovemage/',
        fallbackLogicalPath: buildPrivateMediaLogicalPathFromRel(
          '2026/a#1.png',
          '/images/',
        ),
      }),
    ).toBe('/ops/jovemage/images/2026/a%231.png')
  })

  it('isSafeInlineImageDataUrl 仅允许光栅图 base64 data URL，拒绝 svg/html/空载荷', () => {
    for (const mime of [
      'png',
      'jpeg',
      'jpg',
      'webp',
      'gif',
      'bmp',
      'avif',
      'PNG',
    ]) {
      expect(
        isSafeInlineImageDataUrl(`data:image/${mime};base64,iVBORw0KGgo=`),
        `应允许 data:image/${mime}`,
      ).toBe(true)
    }

    const rejected = [
      '',
      'data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=',
      'data:image/svg+xml,<svg onload=alert(1)>',
      'data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==',
      'data:text/html,<script>alert(1)</script>',
      'data:application/javascript,alert(1)',
      'data:image/png,raw-not-base64',
      'data:image/png;base64,',
      'data:image/png;base64,===',
      'data:image/png;base64,abc<script>',
      'data:image/png;base64,abc\n123',
      'data:image/png;base64,iVBORw0KGgo=\n',
      'https://console.example/images/2026/a.png',
    ]
    for (const raw of rejected) {
      expect(isSafeInlineImageDataUrl(raw), `应拒绝内联地址: ${raw}`).toBe(
        false,
      )
    }
  })

  it('extractControlledMarkdownImageUrls 在多段前缀下提取并过滤所有危险 Markdown 图片链接', () => {
    const markdown = [
      '生成完成：![preview](/ops/jovemage/images/2026/cat.png) 与 ![thumb](/ops/jovemage/image-thumbnails/2026/cat.webp)',
      '重复链接：![dup](/images/2026/cat.png "title")',
      '外链：![evil](https://evil.example/images/stolen.png)',
      '凭据泄漏：![leak](/ops/jovemage/images/2026/secret.png?token=abc)',
      '穿越：![trav](/images/%2e%2e/secret.png)',
      '脚本：![xss](javascript:alert(1))',
      '协议：![fs](file-service://file-123)',
    ].join('\n')

    expect(
      extractControlledMarkdownImageUrls(markdown, {
        mountBase: '/ops/jovemage/',
        envApiUrl: '',
        currentOrigin: 'https://console.example',
      }),
    ).toEqual([
      '/ops/jovemage/images/2026/cat.png',
      '/ops/jovemage/image-thumbnails/2026/cat.webp',
    ])
  })
})
