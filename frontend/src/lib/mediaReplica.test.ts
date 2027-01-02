import { describe, expect, it } from 'vitest'
import {
  formatReplicaDateTime,
  formatReplicaDuration,
  resolveReplicaState,
  sanitizeSyncError,
} from './mediaReplica'

describe('mediaReplica 逐图副本状态语义与防御性脱敏', () => {
  it('sanitizeSyncError 清除 userinfo、远端直链 URL 与认证凭据片段', () => {
    expect(sanitizeSyncError(null)).toBe('')
    expect(sanitizeSyncError('   ')).toBe('')

    const raw =
      'PUT https://admin:s3cr3t@dav.example.com/pics/a.png failed: Authorization: Bearer sk-12345; password=mypwd; token=tok_abc; secret: topsecret; webdav://u:p@nas.local/dir'
    const clean = sanitizeSyncError(raw)

    expect(clean).not.toContain('s3cr3t')
    expect(clean).not.toContain('dav.example.com')
    expect(clean).not.toContain('sk-12345')
    expect(clean).not.toContain('mypwd')
    expect(clean).not.toContain('tok_abc')
    expect(clean).not.toContain('topsecret')
    expect(clean).not.toContain('u:p@')
    expect(clean).toContain('[已脱敏远端地址]')
    expect(clean).toContain('[已脱敏]')
  })

  it('formatReplicaDuration 与 formatReplicaDateTime 格式化边界值安全稳定', () => {
    expect(formatReplicaDuration(0)).toBe('已过期')
    expect(formatReplicaDuration(-10)).toBe('已过期')
    expect(formatReplicaDuration(Number.NaN)).toBe('已过期')
    expect(formatReplicaDuration(180)).toBe('3m')
    expect(formatReplicaDuration(3720)).toBe('1h 2m')
    expect(formatReplicaDuration(90_000)).toBe('1天 1小时')

    expect(formatReplicaDateTime(null)).toBe('-')
    expect(formatReplicaDateTime(undefined)).toBe('-')
    expect(formatReplicaDateTime('')).toBe('-')
    expect(formatReplicaDateTime(Number.NaN)).toBe('-')
    expect(formatReplicaDateTime('not-a-date')).toBe('not-a-date')
    expect(formatReplicaDateTime(1_700_000_000)).toMatch(/2023/)
    expect(formatReplicaDateTime(1_700_000_000_000)).toMatch(/2023/)
    expect(formatReplicaDateTime('2026-12-30T08:30:00Z')).toMatch(/2026/)
  })

  it('本地已过期但远端仍可读归类为 remote_only 而非 unavailable', () => {
    const res = resolveReplicaState({
      local: true,
      localExpired: true,
      webdav: true,
      remoteExpired: false,
      webdavNodeId: 'nas-01',
    })
    expect(res.state).toBe('remote_only')
    expect(res.tone).toBe('info')
    expect(res.isUnavailable).toBe(false)
    expect(res.isNodeDisabled).toBe(false)
    expect(res.canRetry).toBe(false)
    expect(res.hasReadableLocal).toBe(false)
    expect(res.hasReadableRemote).toBe(true)
    expect(res.tooltip).toContain('本地副本已过期')
    expect(res.tooltip).toContain('nas-01')
  })

  it('仅远端副本且节点停用归类为独立 node_disabled 且禁止重试', () => {
    const res = resolveReplicaState({
      local: false,
      stagingAvailable: false,
      webdav: true,
      remoteExpired: false,
      webdavNodeId: 'dav-backup',
      webdavNodeDisabled: true,
    })
    expect(res.state).toBe('node_disabled')
    expect(res.tone).toBe('warning')
    expect(res.isUnavailable).toBe(true)
    expect(res.isNodeDisabled).toBe(true)
    expect(res.canRetry).toBe(false)
    expect(res.hasReadableLocal).toBe(false)
    expect(res.hasReadableRemote).toBe(false)
    expect(res.hasReadableStaging).toBe(false)
    expect(res.tooltip).toContain('dav-backup')
    expect(res.tooltip).toContain('存储管理 → 节点配置')

    // 节点停用但本地仍可读时保持 local_only，不误判为不可用
    const localStillReadable = resolveReplicaState({
      local: true,
      webdav: true,
      webdavNodeId: 'dav-backup',
      webdavNodeDisabled: true,
    })
    expect(localStillReadable.state).toBe('local_only')
    expect(localStillReadable.isUnavailable).toBe(false)
    expect(localStillReadable.isNodeDisabled).toBe(false)
    expect(localStillReadable.hasReadableLocal).toBe(true)
    expect(localStillReadable.hasReadableRemote).toBe(false)
  })

  it('sync_failed 区分本地/暂存可读性，且仅在节点未停用时允许重试', () => {
    const retryableLocal = resolveReplicaState({
      local: true,
      webdav: false,
      replicaStatus: 'sync_failed',
      webdavNodeId: 'node-a',
      lastSyncError: 'PUT https://u:p@dav.test/a.png 502 token=secret123',
    })
    expect(retryableLocal.state).toBe('sync_failed')
    expect(retryableLocal.tone).toBe('danger')
    expect(retryableLocal.isUnavailable).toBe(false)
    expect(retryableLocal.canRetry).toBe(true)
    expect(retryableLocal.hasReadableLocal).toBe(true)
    expect(retryableLocal.sanitizedError).not.toContain('dav.test')
    expect(retryableLocal.sanitizedError).not.toContain('secret123')
    expect(retryableLocal.tooltip).toContain('本地正式原图仍可读')

    const retryableStaging = resolveReplicaState({
      local: false,
      staging_available: true,
      replica_status: 'sync_failed',
      webdav_node_id: 'node-b',
      last_sync_error: 'timeout',
    })
    expect(retryableStaging.state).toBe('sync_failed')
    expect(retryableStaging.isUnavailable).toBe(false)
    expect(retryableStaging.canRetry).toBe(true)
    expect(retryableStaging.hasReadableStaging).toBe(true)
    expect(retryableStaging.tooltip).toContain('本地私有暂存仍可读')

    const disabledNodeFailed = resolveReplicaState({
      local: true,
      webdav: false,
      replicaStatus: 'sync_failed',
      webdavNodeDisabled: true,
      lastSyncError: 'node disabled',
    })
    expect(disabledNodeFailed.state).toBe('sync_failed')
    expect(disabledNodeFailed.isUnavailable).toBe(false)
    expect(disabledNodeFailed.canRetry).toBe(false)

    const noReadableFailed = resolveReplicaState({
      local: false,
      stagingAvailable: false,
      webdav: false,
      replicaStatus: 'sync_failed',
    })
    expect(noReadableFailed.state).toBe('sync_failed')
    expect(noReadableFailed.isUnavailable).toBe(true)
    expect(noReadableFailed.canRetry).toBe(true)
  })

  it('覆盖 synced、pending_sync、local_only、暂存回落与 unavailable 全部状态分支', () => {
    const synced = resolveReplicaState({
      local: true,
      webdav: true,
      webdav_node_id: 'main-dav',
    })
    expect(synced.state).toBe('synced')
    expect(synced.tone).toBe('success')
    expect(synced.isUnavailable).toBe(false)
    expect(synced.hasReadableLocal).toBe(true)
    expect(synced.hasReadableRemote).toBe(true)

    const pending = resolveReplicaState({
      local: true,
      replicaStatus: 'pending_sync',
    })
    expect(pending.state).toBe('pending_sync')
    expect(pending.tone).toBe('warning')
    expect(pending.isUnavailable).toBe(false)
    expect(pending.canRetry).toBe(false)

    const stagingFallback = resolveReplicaState({
      local: false,
      webdav: false,
      stagingAvailable: true,
    })
    expect(stagingFallback.state).toBe('pending_sync')
    expect(stagingFallback.isUnavailable).toBe(false)
    expect(stagingFallback.hasReadableStaging).toBe(true)

    // 兼容精简响应：仅 local + expired 无 localExpired 字段时归类 unavailable
    const legacyExpiredLocal = resolveReplicaState({
      local: true,
      webdav: false,
      expired: true,
    })
    expect(legacyExpiredLocal.state).toBe('unavailable')
    expect(legacyExpiredLocal.isUnavailable).toBe(true)
    expect(legacyExpiredLocal.hasReadableLocal).toBe(false)

    // 远端倒计时归零 + expired -> unavailable
    const remoteZeroExpired = resolveReplicaState({
      local: false,
      webdav: true,
      expired: true,
      remoteExpiresInSeconds: 0,
    })
    expect(remoteZeroExpired.state).toBe('unavailable')
    expect(remoteZeroExpired.isUnavailable).toBe(true)

    // 本地缺失
    const missingLocal = resolveReplicaState({
      local: false,
      webdav: false,
      replicaStatus: 'missing_local',
    })
    expect(missingLocal.state).toBe('unavailable')
    expect(missingLocal.tooltip).toContain('存储管理 → 清理与核验')
  })
})
