import { test } from 'node:test'
import assert from 'node:assert/strict'
import { verify, restoreCases, checkEvidence } from './p7.mjs'

test('两个外库迁移后都要提交各自的四种执行计划', () => {
  const label = 'storage/TestP3ExternalV1ToV2UpgradeAndIndexPlansLive'
  const plans = ['mysql', 'postgres'].flatMap(db => ['created_seq', 'recovery_due', 'status_created', 'channel_created']
    .map(key => `backend=${db} query=migration_${key} rows=2048 scan=range index=none sort=false`))
  checkEvidence(label, undefined, plans)
  assert.throws(() => checkEvidence(label, undefined, plans.slice(1)), /mysql\/created_seq/)
  assert.throws(() => checkEvidence(label, undefined, plans.slice(0, 4)), /postgres/)
})

test('冒烟、缺摘要或跨库指标不能作为完整容量证据', () => {
  const check = metrics => checkEvidence('app/TestP7ImageCapacity/mysql', 'mysql', metrics)
  assert.throws(() => check([]))
  assert.throws(() => check(['backend=mysql phase=summary mode=smoke capacity=sample verified=1']))
  assert.throws(() => check(['backend=postgres phase=summary mode=full capacity=met verified=20001']))
})

const pkg = 'example/internal/httpapi'
const result = (...events) => ({ status: 0, stdout: events.map(event => JSON.stringify({ Package: pkg, ...event })).join('\n') })
const pass = Test => ({ Action: 'pass', Test })
const skip = Test => ({ Action: 'skip', Test })
const required = ['TestLive', 'TestLive/mysql', 'TestLive/postgres']
const complete = [...required.map(pass), pass()]

test('实库测试必须完整，不能用同一方向凑数', () => {
  assert.equal(verify(result(...complete), required).count, 3)
  for (const missing of [skip(required[2]), pass(required[1]), { Action: 'fail', Test: required[2] }]) {
    assert.throws(() => verify(result(pass(required[0]), pass(required[1]), missing, pass()), required), /postgres/)
  }
  assert.throws(() => verify(result(pass()), required))
  assert.throws(() => verify({ ...result(...complete), status: 1 }, required))
  assert.throws(() => verify(result(...complete.slice(0, -1)), required))
  assert.throws(() => verify({ status: 0, stdout: '{' }, required))
})

test('仅普通检查可跳过指定的反向 POST 用例', () => {
  const expected = skip('TestAdminRoutesHEADAndMethodNotAllowed//api/accounts_post_405')
  assert.equal(verify(result(...complete, expected), required, true).skipped, 1)
  assert.throws(() => verify(result(...complete, expected), required))
  assert.throws(() => verify(result(...complete, skip('TestOther')), required, true))
})

test('恢复矩阵必须包含各方向及两种原地覆盖', () => {
  assert.equal(new Set(restoreCases).size, 11)
  assert.ok(restoreCases.includes('sqlite_to_sqlite_imgtrue_encfalse'))
  assert.ok(restoreCases.includes('sqlite_to_mysql_imgfalse_enctrue'))
  assert.ok(restoreCases.includes('postgres_to_postgres_imgtrue_encfalse'))
  assert.ok(restoreCases.includes('inplace_overwrite_q5_postgres'))
})

test('不输出原始日志，仅传递结构化指标', () => {
  const output = Output => ({ Action: 'output', Output })
  const events = result(output('not for the summary'), output('P7_METRIC backend=sqlite phase=summary password=redacted'),
    output('x.go:12: P7_METRIC backend=sqlite query=logs_channel rows=4099\n'),
    output('y.go:178: F2_METRIC backend=postgres phase=summary mode=full capacity=below baseline_rpm=8100 steady_rpm=7900 bucket_parity=exact\n'), ...complete)
  assert.deepEqual(verify(events, required).metrics, [
    'backend=sqlite query=logs_channel rows=4099',
    'backend=postgres phase=summary mode=full capacity=below baseline_rpm=8100 steady_rpm=7900 bucket_parity=exact',
  ])
  assert.throws(() => verify(result(...complete, { Action: 'start', Package: 'other' }), required), /other/)
})

test('F2 并发容量报告须包含完整模式与逐桶精确对账', () => {
  const check = metrics => checkEvidence('app/TestF2StatsAndMonitorConcurrentCapacity/postgres', 'postgres', metrics)
  assert.throws(() => check([]))
  assert.throws(() => check(['backend=postgres phase=summary mode=smoke capacity=sample bucket_parity=exact']))
  assert.throws(() => check(['backend=postgres phase=summary mode=full capacity=below bucket_parity=mismatch']))
  assert.doesNotThrow(() => check(['backend=postgres phase=summary mode=full capacity=below bucket_parity=exact']))
  assert.doesNotThrow(() => check(['backend=postgres phase=summary mode=full capacity=limited reason=disk bucket_parity=skipped']))
})
