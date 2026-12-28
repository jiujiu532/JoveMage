export type ReleaseInfo = {
  version: string
  date: string
  items: { type: string; content: string }[]
}

type GithubRelease = {
  tag_name?: string
  name?: string
  published_at?: string
  body?: string | null
  draft?: boolean
  prerelease?: boolean
}

/** 本地兜底（无网络 / 尚未发版时展示） */
export const FALLBACK_RELEASES: ReleaseInfo[] = [
  {
    version: '1.0.0',
    date: '2026-12-28',
    items: [
      { type: '重构', content: '升级为纯 Go（Gin + GORM）单进程多渠道图片生成网关与 Vue 3 History 控制台，支持 SQLite / MySQL / PostgreSQL 全新安装与可视化安装向导' },
      { type: '新增', content: '支持 local / webdav / both 多副本图片存储、多 WebDAV 节点管理、本地缩略图缓存、自动补传与独立保留期清理' },
      { type: '新增', content: '支持 jovemage-v3 跨数据库逻辑备份恢复（3×3 引擎互通、可选 age 加密、空白导入与带安全快照的原地覆盖）及全局/单密钥双层 IP/CIDR 访问控制' },
      { type: '新增', content: '图片任务追踪、异常概览跨页精准定位、断连有界自动恢复工作器与带条件令牌（resolution_token）的人工核验裁决' },
      { type: '变更', content: '版本号升级为 1.0.0' },
    ],
  },
  {
    version: '0.9.1',
    date: '2026-08-18',
    items: [
      { type: '重构', content: '纯 Go 单进程多渠道图片生成网关（ChatGPT / Vivify / igly），零 Python 运行时依赖' },
      { type: '新增', content: 'ChatGPT 统一可热配置生图模型（默认 gpt-image-2.6）、JWT 自动识别 Codex 账号与 API 密钥线路授权（allowed_routes）' },
      { type: '新增', content: '上传/生图双轨动态冷却、人机风控待验证暂停与一键解除冷却，以及 jovemage-v2 快照备份与隔离恢复' },
      { type: '优化', content: '收紧 Docker 构建上下文与版本一致性检查，当前版本对齐 0.9.1' },
    ],
  },
]

/** Keepachangelog 风格本地文件（可选，仓库默认不上传） */
export function parseChangelog(content: string): ReleaseInfo[] {
  return content
    .split(/^## /m)
    .slice(1)
    .map((block) => {
      const [title = '', ...lines] = block.trim().split('\n')
      const [, version = title.trim(), date = ''] = title.match(/^(.+?)(?:\s+-\s+(.+))?$/) || []
      return {
        version: version.trim(),
        date: date.trim(),
        items: lines
          .map((line) => line.trim().match(/^\+\s+\[(.+?)]\s+(.+)$/))
          .filter((match): match is RegExpMatchArray => Boolean(match))
          .map((match) => ({ type: match[1], content: match[2] })),
      }
    })
    .filter((release) => release.items.length)
}

/** 将 GitHub Releases 正文解析为条目列表 */
export function parseReleaseBody(body: string): { type: string; content: string }[] {
  const items: { type: string; content: string }[] = []
  for (const raw of body.split(/\r?\n/)) {
    const line = raw.trim()
    if (!line) continue
    const typed = line.match(/^[-*+]\s*\[(.+?)]\s+(.+)$/)
    if (typed) {
      items.push({ type: typed[1].trim(), content: typed[2].trim() })
      continue
    }
    const bullet = line.match(/^[-*+]\s+(.+)$/)
    if (bullet) {
      items.push({ type: '更新', content: bullet[1].trim() })
      continue
    }
  }
  if (!items.length && body.trim()) {
    const summary = body.trim().split(/\r?\n/).find((l) => l.trim()) || body.trim()
    items.push({ type: '更新', content: summary.slice(0, 200) })
  }
  return items
}

export function parseGithubReleases(payload: unknown): ReleaseInfo[] {
  if (!Array.isArray(payload)) return []
  return (payload as GithubRelease[])
    .filter((release) => release && !release.draft)
    .map((release) => {
      const version = String(release.tag_name || release.name || '').trim()
      const date = String(release.published_at || '').slice(0, 10)
      const items = parseReleaseBody(String(release.body || ''))
      return { version, date, items }
    })
    .filter((release) => release.version && release.items.length)
}

export function normalizeVersionTag(value: string): string {
  const clean = value.trim()
  if (!clean) return ''
  return clean.startsWith('v') ? clean : `v${clean}`
}

function versionParts(value: string) {
  const match = value.trim().match(/^v?(\d+)\.(\d+)\.(\d+)/)
  return match ? match.slice(1).map(Number) : null
}

export function isNewerVersion(latestVersion: string, currentVersion: string): boolean {
  const latest = versionParts(latestVersion)
  const current = versionParts(currentVersion)
  if (!latest || !current) return false
  for (let index = 0; index < latest.length; index += 1) {
    if (latest[index] > current[index]) return true
    if (latest[index] < current[index]) return false
  }
  return false
}
