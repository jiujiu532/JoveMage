import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  DEFAULT_PENDING_PATH,
  DEFAULT_SCHEMA_PATH,
  DEFAULT_SPEC_PATH,
  FRONTEND_DIR,
  generateTypesFromSpecObject,
  hasCarriageReturn,
  hasUtf8Bom,
  validateContractFiles,
} from './generate-api-types.mjs'

const __filename = fileURLToPath(import.meta.url)

/**
 * 纯只读离线契约与类型漂移检查：
 * - 校验 admin.json 与 pending.json 的 OpenAPI 3.1、本地 $ref、HEAD 无体与 74/128 基线互斥并集；
 * - 校验磁盘 schema.d.ts 无 UTF-8 BOM、无 CRLF，且与内存中重新生成的结果逐字节一致；
 * - 任何失败绝不修改工作树。
 */
export async function checkApiContract({
  specPath = DEFAULT_SPEC_PATH,
  pendingPath = DEFAULT_PENDING_PATH,
  schemaPath = DEFAULT_SCHEMA_PATH,
} = {}) {
  const { spec, summary } = validateContractFiles({ specPath, pendingPath })

  let diskBuffer
  try {
    diskBuffer = readFileSync(schemaPath)
  } catch (err) {
    throw new Error(
      `Generated schema file missing or unreadable at ${schemaPath}: ${err instanceof Error ? err.message : String(err)}`,
      { cause: err },
    )
  }

  if (hasUtf8Bom(diskBuffer)) {
    throw new Error(
      `Generated schema file (${schemaPath}) must be UTF-8 without BOM. Re-run api:generate.`,
    )
  }
  if (hasCarriageReturn(diskBuffer)) {
    throw new Error(
      `Generated schema file (${schemaPath}) contains CR/CRLF line endings; LF (\\n) only is required. Re-run api:generate.`,
    )
  }

  const expectedText = await generateTypesFromSpecObject(spec)
  const expectedBuffer = Buffer.from(expectedText, 'utf8')

  if (Buffer.compare(diskBuffer, expectedBuffer) !== 0) {
    throw new Error(
      `Generated schema file (${schemaPath}) is out of date with OpenAPI spec (${specPath}). ` +
        'Run `pnpm --dir frontend run api:generate` to update it.',
    )
  }

  return summary
}

function parseCliArgs(argv) {
  const args = {
    specPath: DEFAULT_SPEC_PATH,
    pendingPath: DEFAULT_PENDING_PATH,
    schemaPath: DEFAULT_SCHEMA_PATH,
  }
  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i]
    if (token === '--spec' && argv[i + 1]) {
      args.specPath = path.resolve(argv[++i])
    } else if (token === '--pending' && argv[i + 1]) {
      args.pendingPath = path.resolve(argv[++i])
    } else if (token === '--schema' && argv[i + 1]) {
      args.schemaPath = path.resolve(argv[++i])
    } else {
      throw new Error(`Unknown or incomplete CLI argument: ${token}`)
    }
  }
  return args
}

function isExecutedDirectly() {
  if (!process.argv[1]) return false
  const entry = path.resolve(process.argv[1])
  const self = path.resolve(__filename)
  if (process.platform === 'win32') {
    return entry.toLowerCase() === self.toLowerCase()
  }
  return entry === self
}

async function main() {
  const { specPath, pendingPath, schemaPath } = parseCliArgs(process.argv.slice(2))
  const summary = await checkApiContract({ specPath, pendingPath, schemaPath })
  console.log(
    `[api:check] OK: ${summary.coveredOperations} covered + ${summary.pendingOperations} pending = ` +
      `${summary.unionOperations} ops across ${summary.unionPaths} paths; ` +
      `${path.relative(FRONTEND_DIR, schemaPath) || schemaPath} is byte-identical (UTF-8 no BOM, LF).`,
  )
}

if (isExecutedDirectly()) {
  main().catch((err) => {
    console.error(`[api:check] FAILED:\n${err instanceof Error ? err.message : String(err)}`)
    process.exitCode = 1
  })
}
