import test from 'node:test'
import assert from 'node:assert/strict'
import {
  areIpListsEqual,
  formatIpListToText,
  isValidGeneration,
  normalizeIpTextareaForCompare,
  parseAndValidateIpListText,
  validateSingleIpOrCidr,
} from '../../src/lib/ipPolicyValidation.ts'

test('empty box and trailing-only newlines clear to empty array without error', () => {
  for (const emptyInput of ['', '\n', '\r\n', '\r', '\n\n', '\r\n\r\n']) {
    const res = parseAndValidateIpListText(emptyInput, 'ip_allow')
    assert.equal(res.valid, true)
    assert.deepEqual(res.entries, [])
    assert.deepEqual(res.errors, [])
  }
})

test('normalizes CRLF/CR and allows trailing newline while preserving valid IPv4/IPv6/CIDR entries', () => {
  const text = [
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
  ].join('\r\n') + '\r\n'

  const res = parseAndValidateIpListText(text, '全局允许名单')
  assert.equal(res.valid, true)
  assert.equal(res.errors.length, 0)
  assert.equal(res.entries.length, 13)
  assert.equal(res.entries[0], '192.168.1.1')
  assert.equal(res.entries[12], '1:2:3:4:5::192.0.2.1')
})

test('rejects middle blank lines, leading blank lines, and whitespace-only lines with exact 1-indexed line numbers', () => {
  const middleBlank = parseAndValidateIpListText('10.0.0.1\n\n10.0.0.2', 'ip_allow')
  assert.equal(middleBlank.valid, false)
  assert.deepEqual(middleBlank.entries, [])
  assert.equal(middleBlank.errors.length, 1)
  assert.equal(middleBlank.errors[0].field, 'ip_allow')
  assert.equal(middleBlank.errors[0].line, 2)
  assert.match(middleBlank.errors[0].message, /ip_allow 第 2 行/)

  const leadingBlank = parseAndValidateIpListText('\n10.0.0.1', 'ip_deny')
  assert.equal(leadingBlank.valid, false)
  assert.equal(leadingBlank.errors[0].line, 1)

  const spacesOnly = parseAndValidateIpListText('   ', 'trusted_proxies')
  assert.equal(spacesOnly.valid, false)
  assert.equal(spacesOnly.errors[0].line, 1)

  const trailingSpacesLine = parseAndValidateIpListText('10.0.0.1\n   ', 'trusted_proxies')
  assert.equal(trailingSpacesLine.valid, false)
  assert.equal(trailingSpacesLine.errors[0].line, 2)
})

test('never silently trims leading or trailing whitespace and reports exact line number', () => {
  const text = '10.0.0.1\n 10.0.0.2\n10.0.0.3 \n\t::1'
  const res = parseAndValidateIpListText(text, 'ip_access.allow')
  assert.equal(res.valid, false)
  assert.deepEqual(
    res.errors.map((e) => e.line),
    [2, 3, 4],
  )
  for (const err of res.errors) {
    assert.equal(err.field, 'ip_access.allow')
    assert.match(err.reason, /首尾空白/)
  }
})

test('rejects IPv6 zone IDs, invalid addresses, leading zeros, extra slashes, non-numeric or out-of-range CIDR prefixes', () => {
  const invalidCases = [
    // Zone ID
    'fe80::1%eth0',
    'fe80::1%eth0/64',
    // 无效 IPv4
    '256.0.0.1',
    '192.168.1',
    '192.168.1.1.1',
    '192.168.01.1',
    '00.0.0.0',
    '192.168.1.1:8080',
    'example.com',
    // 无效 IPv6
    '[::1]',
    '2001:db8:::1',
    '2001::db8::1',
    ':1:2:3:4:5:6:7',
    '1:2:3:4:5:6:7:',
    '1:2:3:4:5:6:7::8',
    '1:2:3:4:5:6::192.0.2.1',
    '192.0.2.1::',
    '2001:db8::gggg',
    '2001:db8::12345',
    // 无效 CIDR
    '10.0.0.0/33',
    '10.0.0.0/-1',
    '10.0.0.0/08',
    '10.0.0.0/abc',
    '10.0.0.0/',
    '/24',
    '10.0.0.0/24/1',
    '10.0.0.0 /24',
    '10.0.0.0/ 24',
    '2001:db8::/129',
    '2001:db8::/00',
    // IPv4-mapped IPv6 CIDR < 96（与 Go auth.parseIPOrCIDR 对齐）
    '::ffff:198.51.100.5/64',
    '::ffff:198.51.100.5/95',
    '0:0:0:0:0:ffff:c633:6405/80',
  ]

  for (const sample of invalidCases) {
    const check = validateSingleIpOrCidr(sample)
    assert.equal(check.valid, false, `expected "${sample}" to be rejected`)
  }
})

test('isValidGeneration accepts 0 and positive safe integers, rejects null/undefined/negative/float/string', () => {
  assert.equal(isValidGeneration(0), true)
  assert.equal(isValidGeneration(1), true)
  assert.equal(isValidGeneration(42), true)
  assert.equal(isValidGeneration(-1), false)
  assert.equal(isValidGeneration(1.5), false)
  assert.equal(isValidGeneration(Number.NaN), false)
  assert.equal(isValidGeneration(Number.POSITIVE_INFINITY), false)
  assert.equal(isValidGeneration(null), false)
  assert.equal(isValidGeneration(undefined), false)
  assert.equal(isValidGeneration('0'), false)
})

test('formatting and comparison helpers preserve exact semantics', () => {
  assert.equal(formatIpListToText([]), '')
  assert.equal(formatIpListToText(null), '')
  assert.equal(formatIpListToText(['10.0.0.1', '2001:db8::/32']), '10.0.0.1\n2001:db8::/32')

  assert.equal(normalizeIpTextareaForCompare('10.0.0.1\r\n10.0.0.2\r\n'), '10.0.0.1\n10.0.0.2')
  assert.equal(normalizeIpTextareaForCompare(' 10.0.0.1 '), ' 10.0.0.1 ')

  assert.equal(areIpListsEqual([], null), true)
  assert.equal(areIpListsEqual(['10.0.0.1'], ['10.0.0.1']), true)
  assert.equal(areIpListsEqual(['10.0.0.1'], ['10.0.0.2']), false)
  assert.equal(areIpListsEqual(['10.0.0.1'], []), false)
})
