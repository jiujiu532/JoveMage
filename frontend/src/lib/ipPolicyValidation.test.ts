import { describe, expect, it } from 'vitest'
import {
  areIpListsEqual,
  formatIpListToText,
  isValidGeneration,
  normalizeIpTextareaForCompare,
  parseAndValidateIpListText,
  validateSingleIpOrCidr,
} from './ipPolicyValidation'

describe('isValidGeneration', () => {
  it('接受 0 及非负安全整数', () => {
    expect(isValidGeneration(0)).toBe(true)
    expect(isValidGeneration(1)).toBe(true)
    expect(isValidGeneration(42)).toBe(true)
    expect(isValidGeneration(Number.MAX_SAFE_INTEGER)).toBe(true)
  })

  it('拒绝负数、小数、NaN、Infinity、非安全整数、字符串及非数字值', () => {
    const invalidValues: unknown[] = [
      -1,
      -100,
      0.5,
      1.5,
      Number.NaN,
      Number.POSITIVE_INFINITY,
      Number.NEGATIVE_INFINITY,
      Number.MAX_SAFE_INTEGER + 1,
      Number.MIN_SAFE_INTEGER - 1,
      '0',
      '1',
      '',
      null,
      undefined,
      true,
      false,
      {},
      [],
      0n,
    ]
    for (const value of invalidValues) {
      expect(isValidGeneration(value)).toBe(false)
    }
  })
})

describe('validateSingleIpOrCidr', () => {
  it('接受合法 IPv4 与 IPv4 CIDR（0–32）', () => {
    expect(validateSingleIpOrCidr('0.0.0.0')).toEqual({
      valid: true,
      family: 'ipv4',
      isCidr: false,
    })
    expect(validateSingleIpOrCidr('192.168.1.1')).toEqual({
      valid: true,
      family: 'ipv4',
      isCidr: false,
    })
    expect(validateSingleIpOrCidr('255.255.255.255')).toEqual({
      valid: true,
      family: 'ipv4',
      isCidr: false,
    })
    expect(validateSingleIpOrCidr('0.0.0.0/0')).toEqual({
      valid: true,
      family: 'ipv4',
      isCidr: true,
    })
    expect(validateSingleIpOrCidr('10.0.0.0/8')).toEqual({
      valid: true,
      family: 'ipv4',
      isCidr: true,
    })
    expect(validateSingleIpOrCidr('203.0.113.5/32')).toEqual({
      valid: true,
      family: 'ipv4',
      isCidr: true,
    })
  })

  it('接受合法 IPv6、压缩写法、嵌套 IPv4 与合法 IPv6/IPv4-mapped CIDR', () => {
    const validIpv6Single = [
      '::',
      '::1',
      '1::',
      '2001:db8::1',
      '2001:0db8:85a3:0000:0000:8a2e:0370:7334',
      '2001:DB8::ABCD',
      '1:2:3:4:5:6:7::',
      '::192.0.2.1',
      '::ffff:203.0.113.5',
      '0:0:0:0:0:ffff:192.0.2.1',
      '1:2:3:4:5::192.0.2.1',
    ]
    for (const addr of validIpv6Single) {
      expect(validateSingleIpOrCidr(addr)).toEqual({
        valid: true,
        family: 'ipv6',
        isCidr: false,
      })
    }

    const validIpv6Cidr = [
      '::/0',
      '::1/128',
      '2001:db8::/32',
      'fe80::/10',
      '::ffff:192.0.2.1/96',
      '::ffff:198.51.100.5/120',
      '::ffff:192.0.2.1/128',
      '0:0:0:0:0:ffff:c633:6405/96',
      // 非 IPv4-mapped（第 5 段非 0）不受 >=96 限制
      '::ffff:0:192.0.2.1/64',
    ]
    for (const cidr of validIpv6Cidr) {
      expect(validateSingleIpOrCidr(cidr)).toEqual({
        valid: true,
        family: 'ipv6',
        isCidr: true,
      })
    }
  })

  it('拒绝空行、首尾空白、%zone、非法 IPv4/IPv6、前导零、多余斜杠、非数字/越界前缀及 ::ffff: < 96', () => {
    const invalidCases: Array<[string, RegExp]> = [
      ['', /空行/],
      [' 10.0.0.1', /首尾空白/],
      ['10.0.0.1 ', /首尾空白/],
      ['\t::1', /首尾空白/],
      ['   ', /首尾空白/],
      ['fe80::1%eth0', /%zone/],
      ['fe80::1%eth0/64', /%zone/],
      ['fe80::1%', /%zone/],
      // 非法 IPv4
      ['256.0.0.1', /无效/],
      ['999.1.1.1', /无效/],
      ['192.168.1', /无效/],
      ['192.168.1.1.1', /无效/],
      ['192.168.01.1', /无效/],
      ['00.0.0.0', /无效/],
      ['192.168.1.00', /无效/],
      ['192.168.1.1:8080', /无效/],
      ['example.com', /无效/],
      ['10. 0.0.1', /无效/],
      // 非法 IPv6
      ['[::1]', /无效/],
      ['2001:db8:::1', /无效/],
      ['2001::db8::1', /无效/],
      [':1:2:3:4:5:6:7', /无效/],
      ['1:2:3:4:5:6:7:', /无效/],
      ['::1:', /无效/],
      [':1::', /无效/],
      ['1:2:3:4:5:6:7::8', /无效/],
      ['1:2:3:4:5:6::192.0.2.1', /无效/],
      ['192.0.2.1::', /无效/],
      ['1:192.0.2.1:2', /无效/],
      ['2001:db8::gggg', /无效/],
      ['2001:db8::12345', /无效/],
      ['1:2:3:4:5:6:7', /无效/],
      ['1:2:3:4:5:6:7:8:9', /无效/],
      // 非法 CIDR
      ['10.0.0.0/33', /0–32/],
      ['10.0.0.0/-1', /非负整数/],
      ['10.0.0.0/08', /前导零/],
      ['10.0.0.0/00', /前导零/],
      ['10.0.0.0/abc', /非负整数/],
      ['10.0.0.0/', /缺少前缀/],
      ['/24', /缺少 IP/],
      ['10.0.0.0/24/1', /多余的斜杠/],
      ['10.0.0.0 /24', /无效/],
      ['10.0.0.0/ 24', /非负整数/],
      ['2001:db8::/129', /0–128/],
      ['2001:db8::/00', /前导零/],
      ['2001:db8::/064', /前导零/],
      // IPv4-mapped IPv6 CIDR < 96
      ['::ffff:198.51.100.5/0', /96–128/],
      ['::ffff:198.51.100.5/64', /96–128/],
      ['::ffff:198.51.100.5/95', /96–128/],
      ['::ffff:0:0/95', /96–128/],
      ['0:0:0:0:0:ffff:c633:6405/80', /96–128/],
    ]

    for (const [sample, expectedReason] of invalidCases) {
      const result = validateSingleIpOrCidr(sample)
      expect(result.valid, `expected "${sample}" to be rejected`).toBe(false)
      if (!result.valid) {
        expect(result.reason).toMatch(expectedReason)
      }
    }
  })
})

describe('parseAndValidateIpListText', () => {
  it('空框、null/undefined 或仅含末尾换行统一解析为空数组 [] 且无错误', () => {
    for (const emptyInput of [null, undefined, '', '\n', '\r\n', '\r', '\n\n', '\r\n\r\n']) {
      const res = parseAndValidateIpListText(emptyInput, 'ip_allow')
      expect(res).toEqual({
        valid: true,
        entries: [],
        errors: [],
      })
    }
  })

  it('统一 CRLF/CR 为 LF、容许末尾换行并原样保留合法条目', () => {
    const text =
      [
        '192.168.1.1',
        '10.0.0.0/8',
        '0.0.0.0/0',
        '203.0.113.5/32',
        '::1',
        '::/0',
        '2001:db8::/32',
        '2001:0db8:85a3:0000:0000:8a2e:0370:7334',
        '::ffff:203.0.113.5',
        '::ffff:198.51.100.5/120',
        '::ffff:192.0.2.1/96',
        '::ffff:192.0.2.1/128',
        '1:2:3:4:5::192.0.2.1',
      ].join('\r\n') + '\r\n\n'

    const res = parseAndValidateIpListText(text, '允许名单')
    expect(res.valid).toBe(true)
    expect(res.errors).toEqual([])
    expect(res.entries).toHaveLength(13)
    expect(res.entries[0]).toBe('192.168.1.1')
    expect(res.entries[12]).toBe('1:2:3:4:5::192.0.2.1')

    // 单独验证旧 Mac CR 换行符
    const crRes = parseAndValidateIpListText('10.0.0.1\r10.0.0.2\r', 'ip_allow')
    expect(crRes).toEqual({
      valid: true,
      entries: ['10.0.0.1', '10.0.0.2'],
      errors: [],
    })
  })

  it('拒绝内部空行、开头空行与纯空白行，并报告精确字段名与 1-indexed 行号', () => {
    const middleBlank = parseAndValidateIpListText('10.0.0.1\n\n10.0.0.2', 'ip_allow')
    expect(middleBlank.valid).toBe(false)
    expect(middleBlank.entries).toEqual([])
    expect(middleBlank.errors).toHaveLength(1)
    expect(middleBlank.errors[0]).toMatchObject({
      field: 'ip_allow',
      line: 2,
      raw: '',
    })
    expect(middleBlank.errors[0]?.message).toContain('ip_allow 第 2 行')

    const leadingBlank = parseAndValidateIpListText('\n10.0.0.1', 'ip_deny')
    expect(leadingBlank.valid).toBe(false)
    expect(leadingBlank.entries).toEqual([])
    expect(leadingBlank.errors[0]?.line).toBe(1)

    const spacesOnly = parseAndValidateIpListText('   ', 'trusted_proxies')
    expect(spacesOnly.valid).toBe(false)
    expect(spacesOnly.entries).toEqual([])
    expect(spacesOnly.errors[0]?.line).toBe(1)

    const trailingSpacesLine = parseAndValidateIpListText('10.0.0.1\n   ', 'trusted_proxies')
    expect(trailingSpacesLine.valid).toBe(false)
    expect(trailingSpacesLine.entries).toEqual([])
    expect(trailingSpacesLine.errors[0]?.line).toBe(2)
  })

  it('整表任一行失败返回 valid=false 且 entries=[]，并汇总全部非法行号与原始文本', () => {
    const text = '10.0.0.1\n 10.0.0.2\n10.0.0.3 \nfe80::1%eth0\n::ffff:198.51.100.5/80'
    const res = parseAndValidateIpListText(text, '单钥允许名单')
    expect(res.valid).toBe(false)
    expect(res.entries).toEqual([])
    expect(res.errors.map((e) => e.line)).toEqual([2, 3, 4, 5])
    expect(res.errors[0]).toMatchObject({
      field: '单钥允许名单',
      line: 2,
      raw: ' 10.0.0.2',
    })
    expect(res.errors[2]?.message).toMatch(/单钥允许名单 第 4 行.*%zone/)
    expect(res.errors[3]?.message).toMatch(/单钥允许名单 第 5 行.*96–128/)
  })
})

describe('normalizeIpTextareaForCompare / formatIpListToText / areIpListsEqual', () => {
  it('规范化换行并仅剥离末尾纯换行，不修剪行首尾空格', () => {
    expect(normalizeIpTextareaForCompare(null)).toBe('')
    expect(normalizeIpTextareaForCompare(undefined)).toBe('')
    expect(normalizeIpTextareaForCompare('10.0.0.1\r\n10.0.0.2\r\n\n')).toBe(
      '10.0.0.1\n10.0.0.2',
    )
    expect(normalizeIpTextareaForCompare(' 10.0.0.1 ')).toBe(' 10.0.0.1 ')
    expect(normalizeIpTextareaForCompare('10.0.0.1\n\n10.0.0.2\n')).toBe(
      '10.0.0.1\n\n10.0.0.2',
    )
  })

  it('格式化数组为多行文本并正确处理空值', () => {
    expect(formatIpListToText(null)).toBe('')
    expect(formatIpListToText(undefined)).toBe('')
    expect(formatIpListToText([])).toBe('')
    expect(formatIpListToText(['10.0.0.1', '2001:db8::/32'])).toBe(
      '10.0.0.1\n2001:db8::/32',
    )
  })

  it('保序逐项比对 IP/CIDR 列表', () => {
    expect(areIpListsEqual([], null)).toBe(true)
    expect(areIpListsEqual(undefined, [])).toBe(true)
    expect(areIpListsEqual(['10.0.0.1', '::1'], ['10.0.0.1', '::1'])).toBe(true)
    expect(areIpListsEqual(['10.0.0.1', '::1'], ['::1', '10.0.0.1'])).toBe(false)
    expect(areIpListsEqual(['10.0.0.1'], ['10.0.0.2'])).toBe(false)
    expect(areIpListsEqual(['10.0.0.1'], [])).toBe(false)
  })
})
