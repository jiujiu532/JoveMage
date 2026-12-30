import { describe, expect, it } from 'vitest'
import {
  maskCredentialPreview,
  parseOptionalNonNegIntQuota,
  serializeProxyConfig,
} from './accountFormUtils'
import {
  parseAccessTokenLines,
  parseCookieChannelLines,
  parseCpaJsonFiles,
  parseSessionJsonInput,
} from './accountImportParsers'

describe('accountImportParsers 五种本地导入解析器', () => {
  it('access_token 模式：去空白、忽略空行与 # 注释行、精确去重，并区分 web(free) 与 codex(plus)', () => {
    const raw = [
      '  # 注释行应忽略  ',
      '',
      '  at_line_01_marker  ',
      'at_line_02_marker',
      'at_line_01_marker',
      '# 另一行注释',
      'at_line_03_marker',
    ].join('\n')

    const webRes = parseAccessTokenLines(raw, 'web')
    expect(webRes.ok).toBe(true)
    if (!webRes.ok) return
    expect(webRes.preview.totalRawCandidates).toBe(4)
    expect(webRes.preview.dedupedCount).toBe(1)
    expect(webRes.preview.items).toEqual([
      {
        accessToken: 'at_line_01_marker',
        channelId: 'chatgpt',
        sourceType: 'web',
        accountType: 'free',
      },
      {
        accessToken: 'at_line_02_marker',
        channelId: 'chatgpt',
        sourceType: 'web',
        accountType: 'free',
      },
      {
        accessToken: 'at_line_03_marker',
        channelId: 'chatgpt',
        sourceType: 'web',
        accountType: 'free',
      },
    ])

    const codexRes = parseAccessTokenLines('at_codex_only', 'codex')
    expect(codexRes.ok).toBe(true)
    if (!codexRes.ok) return
    expect(codexRes.preview.items[0]).toMatchObject({
      channelId: 'chatgpt',
      sourceType: 'codex',
      accountType: 'plus',
    })

    // 仅空行/注释行报错且不回显内容
    const emptyRes = parseAccessTokenLines('# secret_comment_marker\n   \n', 'web')
    expect(emptyRes.ok).toBe(false)
    if (!emptyRes.ok) {
      expect(emptyRes.error).not.toContain('secret_comment_marker')
    }
  })

  it('session_json 模式：支持单对象、数组与 accounts/items/data/results 容器，合并重复 Access 的后出现非空字段', () => {
    // 1. 单对象 camelCase + tokens 嵌套
    const singleJson = JSON.stringify({
      tokens: {
        accessToken: 'at_single_111',
        refreshToken: 'rt_single_111',
      },
      user: { email: 'single@example.com', id: 'u-1' },
      account: { planType: 'team' },
    })
    const singleRes = parseSessionJsonInput(singleJson, 'codex')
    expect(singleRes.ok).toBe(true)
    if (!singleRes.ok) return
    expect(singleRes.preview.items).toHaveLength(1)
    expect(singleRes.preview.withRefreshCount).toBe(1)
    expect(singleRes.preview.items[0]).toMatchObject({
      accessToken: 'at_single_111',
      refreshToken: 'rt_single_111',
      email: 'single@example.com',
      userId: 'u-1',
      accountType: 'team',
      sourceType: 'codex',
      channelId: 'chatgpt',
    })

    // 2. 容器数组按 access 去重并合并后出现的非空字段，忽略无 access 的无效条目
    const containerJson = JSON.stringify({
      accounts: [
        { access_token: 'at_dup_1', email: 'first@example.com' },
        { note: 'no_access_token_entry' },
      ],
      items: [
        {
          accessToken: 'at_dup_1',
          refresh_token: 'rt_merged_1',
          account_id: 'acct-merged',
        },
        { access_token: 'at_second_2' },
      ],
    })
    const mergedRes = parseSessionJsonInput(containerJson, 'web')
    expect(mergedRes.ok).toBe(true)
    if (!mergedRes.ok) return
    expect(mergedRes.preview.totalRawCandidates).toBe(3)
    expect(mergedRes.preview.dedupedCount).toBe(1)
    expect(mergedRes.preview.items).toHaveLength(2)
    expect(mergedRes.preview.items[0]).toMatchObject({
      accessToken: 'at_dup_1',
      refreshToken: 'rt_merged_1',
      email: 'first@example.com',
      accountId: 'acct-merged',
    })

    // 3. 坏 JSON 与无有效条目报错绝不回显凭据原文
    const badSecret = 'at_secret_should_not_echo_9988'
    const badSyntax = parseSessionJsonInput(`{"access_token": "${badSecret}"`, 'web')
    expect(badSyntax.ok).toBe(false)
    if (!badSyntax.ok) {
      expect(badSyntax.error).not.toContain(badSecret)
    }

    const noValid = parseSessionJsonInput(
      JSON.stringify({ data: [{ refresh_token: 'rt_secret_no_echo_7766' }] }),
      'web',
    )
    expect(noValid.ok).toBe(false)
    if (!noValid.ok) {
      expect(noValid.error).not.toContain('rt_secret_no_echo_7766')
    }
  })

  it('cpa_json 模式：多文件本地合并去重；任一空文件、坏 JSON 或无有效条目立即整次报错停止且不回显凭据', () => {
    const okRes = parseCpaJsonFiles(
      [
        {
          name: 'batch-a.json',
          text: JSON.stringify([{ access_token: 'at_cpa_1' }]),
        },
        {
          name: 'batch-b.json',
          text: JSON.stringify({
            results: [
              { access_token: 'at_cpa_1', refresh_token: 'rt_cpa_1' },
              { access_token: 'at_cpa_2' },
            ],
          }),
        },
      ],
      'codex',
    )
    expect(okRes.ok).toBe(true)
    if (!okRes.ok) return
    expect(okRes.preview.items).toHaveLength(2)
    expect(okRes.preview.dedupedCount).toBe(1)
    expect(okRes.preview.items[0]?.refreshToken).toBe('rt_cpa_1')

    // 空文件立即整次中止
    const emptyFileRes = parseCpaJsonFiles(
      [
        { name: 'good.json', text: JSON.stringify({ access_token: 'at_secret_ok_1' }) },
        { name: 'empty.json', text: '   ' },
      ],
      'web',
    )
    expect(emptyFileRes.ok).toBe(false)
    if (!emptyFileRes.ok) {
      expect(emptyFileRes.error).toContain('第 2 个文件（empty.json）')
      expect(emptyFileRes.error).toContain('空文件')
      expect(emptyFileRes.error).not.toContain('at_secret_ok_1')
    }

    // 坏 JSON 立即整次中止且绝不回显凭据
    const brokenFileRes = parseCpaJsonFiles(
      [
        { name: 'good.json', text: JSON.stringify({ access_token: 'at_secret_ok_2' }) },
        { name: 'broken.json', text: '{"access_token": "at_broken_secret_5544"' },
      ],
      'web',
    )
    expect(brokenFileRes.ok).toBe(false)
    if (!brokenFileRes.ok) {
      expect(brokenFileRes.error).toContain('第 2 个文件（broken.json）')
      expect(brokenFileRes.error).not.toContain('at_broken_secret_5544')
      expect(brokenFileRes.error).not.toContain('at_secret_ok_2')
    }

    // 单文件无有效条目立即整次中止
    const noEntryRes = parseCpaJsonFiles(
      [
        { name: 'good.json', text: JSON.stringify({ access_token: 'at_secret_ok_3' }) },
        { name: 'no-token.json', text: JSON.stringify({ items: [{ email: 'x@y.com' }] }) },
      ],
      'web',
    )
    expect(noEntryRes.ok).toBe(false)
    if (!noEntryRes.ok) {
      expect(noEntryRes.error).toContain('第 2 个文件（no-token.json）')
      expect(noEntryRes.error).not.toContain('at_secret_ok_3')
    }
  })

  it('vivify_credential 与 igly_credential 模式：自动识别 Cookie/Session、支持手动强制，且严格锁定渠道', () => {
    const mixedLines = [
      '# 注释',
      'sess_plain_token_001',
      '__Secure-session=cookie_val_002; cf_clearance=cf_002',
      'sid=single_kv_cookie_003',
      'sess_plain_token_001',
    ].join('\n')

    const vivifyAuto = parseCookieChannelLines(mixedLines, 'vivify', 'auto')
    expect(vivifyAuto.ok).toBe(true)
    if (!vivifyAuto.ok) return
    expect(vivifyAuto.preview.dedupedCount).toBe(1)
    expect(vivifyAuto.preview.sessionCount).toBe(1)
    expect(vivifyAuto.preview.cookieCount).toBe(2)
    expect(vivifyAuto.preview.items).toEqual([
      {
        sessionToken: 'sess_plain_token_001',
        channelId: 'vivify',
        sourceType: 'vivify',
        accountType: 'vivify',
      },
      {
        cookie: '__Secure-session=cookie_val_002; cf_clearance=cf_002',
        channelId: 'vivify',
        sourceType: 'vivify',
        accountType: 'vivify',
      },
      {
        cookie: 'sid=single_kv_cookie_003',
        channelId: 'vivify',
        sourceType: 'vivify',
        accountType: 'vivify',
      },
    ])

    // igly 手动强制按 session_token 写入且严格锁定 channelId/sourceType='igly'
    const iglyForced = parseCookieChannelLines(
      'sid=force_as_session_token',
      'igly',
      'session_token',
    )
    expect(iglyForced.ok).toBe(true)
    if (!iglyForced.ok) return
    expect(iglyForced.preview.items).toEqual([
      {
        sessionToken: 'sid=force_as_session_token',
        channelId: 'igly',
        sourceType: 'igly',
        accountType: 'igly',
      },
    ])

    // 手动强制按 cookie 写入
    const iglyForcedCookie = parseCookieChannelLines(
      'plain_value_forced_cookie',
      'igly',
      'cookie',
    )
    expect(iglyForcedCookie.ok).toBe(true)
    if (!iglyForcedCookie.ok) return
    expect(iglyForcedCookie.preview.items[0]).toMatchObject({
      cookie: 'plain_value_forced_cookie',
      channelId: 'igly',
      sourceType: 'igly',
    })
  })
})

describe('accountFormUtils 表单与安全遮罩校验', () => {
  it('空额度与明确 0 严格区分，拒绝负数/小数/非法字符', () => {
    expect(parseOptionalNonNegIntQuota('')).toEqual({ ok: true, value: undefined })
    expect(parseOptionalNonNegIntQuota('   ')).toEqual({ ok: true, value: undefined })
    expect(parseOptionalNonNegIntQuota('0')).toEqual({ ok: true, value: 0 })
    expect(parseOptionalNonNegIntQuota('42')).toEqual({ ok: true, value: 42 })
    expect(parseOptionalNonNegIntQuota('-1').ok).toBe(false)
    expect(parseOptionalNonNegIntQuota('1.5').ok).toBe(false)
    expect(parseOptionalNonNegIntQuota('abc').ok).toBe(false)
  })

  it('代理序列化严格区分 global("") / direct("direct") / group("group:<id>") / custom，并拦截遮罩代理', () => {
    expect(serializeProxyConfig('global', '', '')).toEqual({
      proxy: '',
      proxyGroupId: '',
    })
    expect(serializeProxyConfig('direct', '', '')).toEqual({
      proxy: 'direct',
      proxyGroupId: '',
    })
    expect(serializeProxyConfig('group', 'pg-hk', '')).toEqual({
      proxy: 'group:pg-hk',
      proxyGroupId: 'pg-hk',
    })
    expect(serializeProxyConfig('group', '', '').error).toBeTruthy()
    expect(
      serializeProxyConfig('custom', '', 'socks5h://127.0.0.1:1080'),
    ).toEqual({
      proxy: 'socks5h://127.0.0.1:1080',
      proxyGroupId: '',
    })
    expect(
      serializeProxyConfig('custom', '', 'http://user:[REDACTED]@10.0.0.1:8080')
        .error,
    ).toBeTruthy()
    expect(serializeProxyConfig('custom', '', 'ftp://127.0.0.1:21').error).toBeTruthy()
  })

  it('四类凭据遮罩规则：<=12 仅圆点，>12 首尾各 4 位，[REDACTED] 返回未配置', () => {
    expect(maskCredentialPreview('short_12char')).toBe('••••••••')
    expect(maskCredentialPreview('abcd123456789wxyz')).toBe('abcd••••wxyz')
    expect(maskCredentialPreview('[REDACTED]')).toBe('未配置')
    expect(maskCredentialPreview('')).toBe('未配置')
  })
})
