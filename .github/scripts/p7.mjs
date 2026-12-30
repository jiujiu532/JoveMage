// 只用于 CI：每次实库测试分配独立的空库，不接受外部 DSN。
import { randomBytes } from 'node:crypto'
import { spawnSync } from 'node:child_process'
import { appendFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'

const external = ['mysql', 'postgres']
const databases = ['sqlite', ...external]
const strictCases = [
  'ChannelRegistryThreeChannelsAndFourDeleted', 'ModelCatalogImageOnlyAndNoUnknownFallback',
  'ThreeV1BusinessRoutesAndOpenAIErrorEnvelope', 'RemovedRoutesReturnJSON404AndNeverSPA',
  'MinimalHealthAndStaticFallbackBoundaries', 'CredentialSeparationAdminSessionVsAPIKeys',
].map(name => `TestP1Contract_${name}`)

export const restoreCases = databases.flatMap(src => databases.map(dst => `${src}_to_${dst}`))
  .map((name, i) => `${name}_img${i % 2 === 0}_enc${(i + 1) % 4 >= 2}`)
  .concat(external.map(db => `inplace_overwrite_q5_${db}`))

function report(text) {
  console.log(text)
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, text + '\n\n')
}

// 不转发原始 Output（可能含连接信息）。仅报告用例、源码位置和受控指标。
export function verify(result, required, ordinary = false) {
  const passed = new Set(), completed = new Set(), failures = new Set(), metrics = []
  const started = new Set(), locations = new Set()
  let skipped = 0, count = 0
  for (const line of (result.stdout ?? '').split('\n')) {
    if (!line.trim()) continue
    let event
    try { event = JSON.parse(line) } catch { throw Error('Malformed go test event') }
    const { Action, Package, Test, Output } = event
    if (Action === 'start') started.add(Package)
    if (Action === 'output' || Action === 'build-output') {
      const location = Output.match(/\b[\w.-]+\.go:\d+/)?.[0]
      if (location) locations.add(location)
      const metric = Output.trim().match(/(?:^|\s)(?:P7|F2)_METRIC (backend=(?:sqlite|mysql|postgres) (?:query|phase)=[a-z0-9_-]+(?: [a-z0-9_]+=[\w.+%/-]+)*)$/)
      if (metric && !/password|token|secret|dsn/i.test(metric[1])) metrics.push(metric[1])
      continue
    }
    if (Action === 'fail' || Action === 'build-fail') failures.add(Test || Package || 'build')
    if (Action === 'skip') {
      // 无测试文件的包和已支持 POST 的反向 405 子项不是实库跳过。
      const known = Package?.endsWith('/internal/httpapi') && /^TestAdminRoutesHEADAndMethodNotAllowed\/\/api\/(settings|accounts|account-groups|keys)_post_405$/.test(Test)
      if (!ordinary || (Test && !known)) failures.add(Test || Package)
      if (!Test) started.delete(Package)
      skipped++
    }
    if (Action !== 'pass') continue
    if (!Test) { completed.add(Package); continue }
    passed.add(Test)
    count++
  }
  for (const pkg of started) if (!completed.has(pkg)) failures.add(pkg)
  const missing = required.filter(name => !passed.has(name))
  if (result.status !== 0 || !completed.size || !count || failures.size || missing.length) {
    const names = [...failures, ...missing].slice(0, 12).map(name => String(name).replace(/[^a-zA-Z0-9_./-]/g, '_').slice(0, 140))
    throw Error(`go test exit=${result.status}, failed/skipped/missing: ${names.join(', ') || 'incomplete output'}; locations: ${[...locations].slice(-6).join(', ')}`)
  }
  return { count, skipped, metrics }
}

function sql(command, args, input, env = {}) {
  const r = spawnSync(command, args, { input, env: { ...process.env, ...env }, timeout: 15000, encoding: 'utf8' })
  if (r.status !== 0) throw Error(`Temporary database setup failed (${command})`)
  return r.stdout.trim()
}

function provision(backend) {
  const { GITHUB_RUN_ID: id, GITHUB_RUN_ATTEMPT: attempt, RUNNER_ENVIRONMENT } = process.env
  if (RUNNER_ENVIRONMENT !== 'github-hosted' || !/^\d+$/.test(id) || !/^\d+$/.test(attempt)) {
    throw Error('Temporary database creation requires a GitHub-hosted runner')
  }
  const suffix = randomBytes(6).toString('hex')
  const db = `jm_p7_${id}_${attempt}_${suffix}`
  const user = `jm_p7_${suffix}`
  const pass = randomBytes(18).toString('hex')
  const host = '127.0.0.1'
  const mysql = backend === 'mysql'
  const port = mysql ? '3306' : '5432'
  const dsn = mysql ? `${user}:${pass}@tcp(${host}:${port})/${db}?parseTime=true&charset=utf8mb4`
                    : `postgres://${user}:${pass}@${host}:${port}/${db}?sslmode=disable`
  console.log(`::add-mask::${pass}\n::add-mask::${dsn}`)
  let probe
  if (mysql) {
    // GRANT 中的下划线是通配符，显式转义，仅授权这一个库。
    sql('mysql', ['--no-defaults', '-uroot'], `CREATE DATABASE ${db} CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
      CREATE USER '${user}'@'${host}' IDENTIFIED BY '${pass}';
      GRANT ALL ON \`${db.replaceAll('_', '\\_')}\`.* TO '${user}'@'${host}';`, { MYSQL_PWD: 'root' })
    probe = sql('mysql', ['--no-defaults', '-N', '-B', '-h', host, '-P', port, '-u', user, db],
      `SELECT DATABASE(),COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE();`, { MYSQL_PWD: pass })
  } else {
    const admin = ['-X', '-h', process.env.RUNNER_TEMP, '-v', 'ON_ERROR_STOP=1', '-d']
    sql('psql', [...admin, 'postgres'], `CREATE ROLE ${user} LOGIN PASSWORD '${pass}';
      CREATE DATABASE ${db};
      REVOKE ALL ON DATABASE ${db} FROM PUBLIC;
      GRANT CONNECT ON DATABASE ${db} TO ${user};`)
    sql('psql', [...admin, db], `GRANT USAGE, CREATE ON SCHEMA public TO ${user};`)
    probe = sql('psql', ['-XAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-h', host, '-p', port, '-U', user, '-d', db],
      `SELECT current_database(),COUNT(*) FROM information_schema.tables WHERE table_schema='public'
       HAVING NOT has_database_privilege(current_database(), 'CREATE') AND NOT EXISTS (
         SELECT 1 FROM pg_database WHERE datallowconn AND datname <> current_database() AND has_database_privilege(oid,'CONNECT'));`,
      { PGPASSWORD: pass })
  }
  if (probe !== `${db}\t0`) throw Error(`Expected a fresh ${backend} database`)
  const prefix = mysql ? 'MYSQL' : 'PG'
  const fields = { HOST: host, PORT: port, USER: user, PASS: pass, DB: db, TLS: mysql ? 'false' : 'disable' }
  return {
    ...Object.fromEntries(Object.entries(fields).map(([k, v]) => [`JOVEMAGE_TEST_${prefix}_${k}`, v])),
    [`JOVEMAGE_TEST_${backend.toUpperCase()}_DSN`]: dsn,
  }
}

export function checkEvidence(label, backend, metrics) {
  if (label === 'storage/TestP3ExternalV1ToV2UpgradeAndIndexPlansLive') {
    for (const db of external) {
      for (const query of ['recovery_due', 'created_seq', 'status_created', 'channel_created']) {
        if (!metrics.some(m => m.startsWith(`backend=${db} query=migration_${query} `))) {
          throw Error(`Missing migration plan: ${db}/${query}`)
        }
      }
    }
  }
  if (label.includes('/TestP7QueryPlans/')) {
    const queries = label.startsWith('logs/') ? ['logs_channel'] : ['gallery_channel', 'tasks_created', 'tasks_channel', 'tasks_status', 'recovery_due']
    for (const query of queries) {
      if (!metrics.some(m => m.startsWith(`backend=${backend} query=${query} `))) throw Error(`Missing query plan: ${query}`)
    }
  }
  if (label.includes('/TestP7ImageCapacity/')) {
    const summary = metrics.find(m => m.startsWith(`backend=${backend} phase=summary mode=full `))
    if (!summary || !/ capacity=(met|below|limited|log_degraded) /.test(summary)) throw Error('Missing full capacity report')
    if (!summary.includes(' capacity=met ')) console.log(`::warning::${backend}: 10,000 RPM not demonstrated`)
  }
  if (label.includes('/TestF2StatsAndMonitorConcurrentCapacity/')) {
    const summary = metrics.find(m => m.startsWith(`backend=${backend} phase=summary mode=full `))
    if (!summary || !/ capacity=(met|below|limited|log_degraded) /.test(summary)) throw Error('Missing full F2 capacity report')
    if (!summary.includes(' capacity=limited ') && !summary.includes(' bucket_parity=exact')) {
      throw Error(`Missing exact bucket parity in F2 capacity report: ${backend}`)
    }
    if (!summary.includes(' capacity=met ')) console.log(`::warning::${backend}: F2 10,000 RPM concurrent capacity not demonstrated`)
  }
}

function run(label, flags, required, vars = {}, ordinary = false) {
  const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('JOVEMAGE_')))
  const result = spawnSync('go', ['test', '-count=1', '-json', '-timeout=20m', ...flags], {
    encoding: 'utf8', env: { ...env, ...vars }, maxBuffer: 64 * 1024 * 1024,
  })
  try {
    const { count, skipped, metrics } = verify(result, required, ordinary)
    checkEvidence(label, vars.JOVEMAGE_TEST_BACKEND, metrics)
    report(`- PASS ${label}: ${count} tests/subtests, ${skipped} expected skips`)
    for (const metric of metrics) report(`  - \`${metric}\``)
  } catch (err) {
    report(`- FAIL ${label}: ${err.message}`)
    throw err
  }
}

function suite(pkg, name, children, backend, mode) {
  const vars = {}
  if (backend) vars.JOVEMAGE_TEST_BACKEND = backend
  if (mode) vars.JOVEMAGE_TEST_MODE = mode
  for (const db of external) {
    if (!backend || backend === db) Object.assign(vars, provision(db))
  }
  const tags = (name === 'TestP7ImageCapacity' || name === 'TestF2StatsAndMonitorConcurrentCapacity')
    ? 'dbintegration,p7capacity'
    : 'dbintegration'
  const label = [pkg, name, backend, mode].filter(Boolean).join('/')
  run(label, ['-p=1', `-tags=${tags}`, '-run', `^${name}$`, `./internal/${pkg}`],
    [name, ...children.map(child => `${name}/${child}`)], vars)
  if (name === 'TestP3CrossDBRestoreMatrix3x3Live') report(`  - ${children.join(', ')}`)
}

function main(group) {
  switch (group) {
    case 'unit': case 'race':
      return run(group, [...(group === 'race' ? ['-race'] : []), './cmd/...', './internal/...'], strictCases, {}, true)
    case 'strict':
      return run(group, ['-run', '^TestP1Contract_', './internal/channels', './internal/httpapi'], strictCases,
        { JOVEMAGE_CONTRACT_STRICT: '1' })
    case 'live':
      suite('storage', 'TestExternalSQLBackendsLiveIntegration', external)
      suite('storage', 'TestP3ExternalV1ToV2UpgradeAndIndexPlansLive', external)
      suite('app', 'TestP2App_ExternalMySQLAndPostgresWebSetupAndRestartLive', external)
      suite('backup', 'TestP3CrossDBRestoreMatrix3x3Live', restoreCases)
      break
    case 'smoke':
    case 'matrix':
      for (const db of group === 'smoke' ? ['sqlite'] : databases) {
        for (const mode of ['local', 'webdav', 'both']) suite('app', 'TestP7StorageMatrix', [`${db}/${mode}`], db, mode)
        for (const pkg of ['logs', 'media']) suite(pkg, 'TestP7QueryPlans', [db], db)
      }
      if (group === 'smoke') {
        const restore = 'TestP3CrossDBRestoreMatrix3x3Live'
        run('backup/sqlite', ['-tags=dbintegration', '-run', `^${restore}$/^${restoreCases[0]}$`, './internal/backup'],
          [restore, `${restore}/${restoreCases[0]}`])
        run('app/smoke', ['-tags=dbintegration,p7capacity', '-run', '^TestP7ImageCapacity$', './internal/app'],
          ['TestP7ImageCapacity'], { JOVEMAGE_TEST_BACKEND: 'sqlite', JOVEMAGE_P7_SMOKE: '1' })
        run('app/f2-smoke', ['-tags=dbintegration,p7capacity', '-run', '^TestF2StatsAndMonitorConcurrentCapacity$', './internal/app'],
          ['TestF2StatsAndMonitorConcurrentCapacity'], { JOVEMAGE_TEST_BACKEND: 'sqlite', JOVEMAGE_P7_SMOKE: '1' })
      }
      break
    case 'capacity':
      for (const db of databases) suite('app', 'TestP7ImageCapacity', [], db)
      for (const db of databases) suite('app', 'TestF2StatsAndMonitorConcurrentCapacity', [], db)
      break
    default: throw Error('Unknown test group')
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) main(process.argv[2])
