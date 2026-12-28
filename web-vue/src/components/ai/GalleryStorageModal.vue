<template>
  <ModalShell
    :open="open"
    max-width="48rem"
    :z-index="130"
    :close-on-backdrop="!isActionRunning"
    @close="handleClose"
  >
    <div class="gallery-storage-modal">
      <header class="gallery-storage-header">
        <div>
          <p class="ui-section-kicker">存储、同步与核验</p>
          <h3>图库存储管理</h3>
          <p>查看本地磁盘空间、WebDAV 同步状态与批次进度；存储模式、节点与保留策略可在「系统设置 → 图片存储」调整。</p>
        </div>
        <Button size="sm" variant="ghost" icon-only aria-label="关闭存储管理" :disabled="isActionRunning" @click="handleClose">
          <Icon icon="lucide:x" class="h-4 w-4" />
        </Button>
      </header>

      <ModalBody density="normal" class="space-y-5">
        <div v-if="actionError" class="gallery-storage-alert is-error">
          <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
          <span>{{ actionError }}</span>
        </div>

        <div v-if="actionWarning" class="gallery-storage-alert is-warning">
          <Icon icon="lucide:triangle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
          <span>{{ actionWarning }}</span>
        </div>

        <div v-if="actionSuccess" class="gallery-storage-alert is-success">
          <Icon icon="lucide:check-circle-2" class="mt-0.5 h-4 w-4 shrink-0" />
          <span>{{ actionSuccess }}</span>
        </div>

        <!-- 本地磁盘与图库空间 -->
        <section class="storage-section">
          <div class="storage-section__head">
            <div>
              <p class="storage-section__title">本地磁盘与图库占用</p>
              <p class="storage-section__desc">仅统计本地受控图库目录占用，不包含外部 WebDAV 远端空间。</p>
            </div>
          </div>

          <div class="gallery-storage-grid">
            <div class="gallery-storage-card">
              <span>磁盘总量</span>
              <strong>{{ storageStats ? formatMb(storageStats.disk_total_mb) : '-' }}</strong>
            </div>
            <div class="gallery-storage-card">
              <span>已用空间</span>
              <strong>{{ storageStats ? formatMb(storageStats.disk_used_mb) : '-' }}</strong>
            </div>
            <div class="gallery-storage-card">
              <span>剩余空间</span>
              <strong>{{ storageStats ? formatMb(storageStats.disk_free_mb) : '-' }}</strong>
            </div>
            <div class="gallery-storage-card">
              <span>图库占用</span>
              <strong>{{ storageStats ? formatSize(storageStats.image_size_bytes) : formatSize(totalSize) }}</strong>
            </div>
          </div>

          <div class="gallery-storage-meter" aria-label="磁盘使用率">
            <div class="gallery-storage-meter__bar">
              <span :style="{ width: storageUsageBarWidth }"></span>
            </div>
            <div class="gallery-storage-meter__meta">
              <span>磁盘使用率</span>
              <strong>{{ storageUsagePercent }}</strong>
            </div>
          </div>

          <div class="gallery-storage-summary">
            <div>
              <span>本地原图文件</span>
              <strong>{{ storageStats ? `${storageStats.image_count} 个` : '-' }}</strong>
            </div>
            <div v-if="typeof storageStats?.catalog_count === 'number'">
              <span>图库总记录</span>
              <strong>{{ `${storageStats.catalog_count} 个` }}</strong>
            </div>
            <div>
              <span>当前筛选结果</span>
              <strong>{{ totalItems }} 个 / {{ formatSize(totalSize) }}</strong>
            </div>
          </div>
        </section>

        <!-- WebDAV 同步状态与历史补传面板 -->
        <section class="storage-section">
          <div class="storage-section__head">
            <div>
              <div class="flex flex-wrap items-center gap-2">
                <p class="storage-section__title">WebDAV 同步状态与副本核验</p>
                <StateBadge v-if="syncStatus?.paused" tone="warning" size="xs">
                  队列已暂停
                </StateBadge>
                <StateBadge v-if="isPolling" tone="info" size="xs">
                  自动刷新中
                </StateBadge>
                <MetaChip
                  v-if="syncStatus && typeof syncStatus.total === 'number' && syncStatus.total > 0"
                  tone="muted"
                  size="xs"
                >
                  总任务 {{ syncStatus.total }}
                </MetaChip>
                <MetaChip v-if="syncStatus && syncStatus.cleanup_staging > 0" tone="warning" size="xs">
                  待清暂存 {{ syncStatus.cleanup_staging }}
                </MetaChip>
              </div>
              <p class="storage-section__desc">
                管理后台补传队列、手动发起历史图片同步与副本核验；错误详情均已脱敏，不展示远端直链或凭据。
              </p>
            </div>
            <Button
              size="xs"
              variant="outline"
              :disabled="syncLoading || isActionRunning"
              @click="refreshSyncStatus(false)"
            >
              {{ syncLoading ? '刷新中...' : '刷新状态' }}
            </Button>
          </div>

          <div v-if="syncStatus?.paused" class="gallery-storage-alert is-warning sync-paused-banner">
            <Icon icon="lucide:pause-circle" class="mt-0.5 h-4 w-4 shrink-0" />
            <div class="space-y-0.5">
              <p class="font-semibold">同步队列已暂停（维护/恢复中）</p>
              <p class="text-xs opacity-90">
                当前系统正在执行备份恢复或维护流程，后台补传派发已暂停，待恢复完成后将自动继续执行。
              </p>
            </div>
          </div>

          <div class="sync-counter-grid">
            <div class="sync-counter-card">
              <span>待补传</span>
              <strong>{{ syncStatus ? syncStatus.pending : '-' }}</strong>
            </div>
            <div class="sync-counter-card">
              <span>进行中</span>
              <strong class="text-[var(--bauhaus-blue)]">
                {{ syncStatus ? (syncStatus.running + syncStatus.cleanup_staging) : '-' }}
              </strong>
            </div>
            <div class="sync-counter-card">
              <span>已完成</span>
              <strong>{{ syncStatus ? syncStatus.succeeded : '-' }}</strong>
            </div>
            <div class="sync-counter-card" :class="{ 'is-danger': (syncStatus?.failed ?? 0) > 0 }">
              <span>失败</span>
              <strong>{{ syncStatus ? syncStatus.failed : '-' }}</strong>
            </div>
            <div class="sync-counter-card" :class="{ 'is-warning': (syncStatus?.paused_node_disabled ?? 0) > 0 }">
              <span>节点已停用</span>
              <strong>{{ syncStatus ? syncStatus.paused_node_disabled : '-' }}</strong>
            </div>
          </div>

          <!-- 当前历史同步批次进度条 -->
          <div v-if="showBatchProgress" class="sync-batch-box">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-2 text-xs">
                <span class="font-semibold text-foreground">历史同步批次进度</span>
                <code v-if="syncStatus?.active_batch_id" class="rounded-sm border border-border bg-muted/40 px-1.5 py-0.5 font-mono text-[11px] text-foreground">
                  {{ syncStatus.active_batch_id }}
                </code>
              </div>
              <span class="font-mono text-xs font-semibold text-foreground">{{ batchProgressPercent }}%</span>
            </div>
            <ProgressBar
              class="mt-2"
              :value="batchProgressPercent"
              aria-label="历史图片同步批次进度"
            />
            <div class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-[11px] text-muted-foreground">
              <span>总计 <strong class="text-foreground">{{ syncStatus?.batch_total ?? 0 }}</strong></span>
              <span>成功 <strong class="settings-tone-ok">{{ syncStatus?.batch_succeeded ?? 0 }}</strong></span>
              <span>失败 <strong class="settings-tone-bad">{{ syncStatus?.batch_failed ?? 0 }}</strong></span>
              <span>待处理 <strong class="text-foreground">{{ syncStatus?.batch_pending ?? 0 }}</strong></span>
            </div>
          </div>

          <!-- 手动历史同步（Q1） -->
          <div class="sync-action-box">
            <div class="sync-action-row">
              <div class="min-w-0 flex-1 space-y-1">
                <p class="text-xs font-semibold text-foreground">同步历史图片至 WebDAV（手动触发）</p>
                <p class="text-[11px] leading-4 text-muted-foreground">
                  按授权索引分批同步尚未上传的本地原图，绝不删除历史正式本地图；重复触发自动跳过已核验与排队中图片。
                </p>
              </div>
            </div>

            <div class="mt-2.5 flex flex-col gap-2 sm:flex-row sm:items-center">
              <div class="min-w-0 flex-1">
                <GroupedSelectMenu
                  :model-value="selectedTargetNodeId"
                  :options="syncTargetNodeOptions"
                  placeholder="选择目标 WebDAV 节点"
                  selected-indicator="none"
                  aria-label="历史同步目标节点"
                  block
                  :disabled="isActionRunning || nodesLoading"
                  @update:model-value="onTargetNodeChange"
                />
              </div>
              <Button
                size="sm"
                variant="primary"
                root-class="shrink-0"
                :disabled="isActionRunning || !hasSelectableNode"
                @click="triggerHistorySync"
              >
                {{ activeAction === 'history' ? '提交中...' : '同步历史图片' }}
              </Button>
            </div>

            <p v-if="!nodesLoading && enabledNodes.length === 0" class="mt-2 text-[11px] text-muted-foreground">
              当前暂无已启用的 WebDAV 节点，请先前往「系统设置 → 图片存储」添加并启用节点。
            </p>

            <div v-if="lastHistorySyncResult" class="settings-result-box !mt-2.5 text-xs">
              <p class="settings-tone-ok font-medium">
                历史同步已提交
                <template v-if="lastHistorySyncResult.batch_id"> · 批次 {{ lastHistorySyncResult.batch_id }}</template>
              </p>
              <p class="mt-1 text-muted-foreground">
                <template v-if="typeof lastHistorySyncResult.scanned === 'number'">
                  扫描 <strong class="text-foreground">{{ lastHistorySyncResult.scanned }}</strong> ·
                </template>
                新入队 <strong class="text-foreground">{{ lastHistorySyncResult.enqueued }}</strong>
              </p>
              <div class="mt-1.5 flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-muted-foreground">
                <span>已同步跳过 <strong class="text-foreground">{{ lastHistorySyncResult.skipped_already_synced }}</strong></span>
                <span>排队中跳过 <strong class="text-foreground">{{ lastHistorySyncResult.skipped_already_queued }}</strong></span>
                <span>无本地原图跳过 <strong class="text-foreground">{{ lastHistorySyncResult.skipped_no_local ?? 0 }}</strong></span>
                <span>已过期跳过 <strong class="text-foreground">{{ lastHistorySyncResult.skipped_expired ?? 0 }}</strong></span>
                <span>其他节点跳过 <strong class="text-foreground">{{ lastHistorySyncResult.skipped_other_node ?? 0 }}</strong></span>
                <span v-if="(lastHistorySyncResult.skipped_unowned ?? 0) > 0">
                  无归属跳过 <strong class="text-foreground">{{ lastHistorySyncResult.skipped_unowned }}</strong>
                </span>
              </div>
            </div>
          </div>

          <!-- 失败重试与副本核验（Reconcile） -->
          <div class="sync-action-box">
            <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div class="space-y-1">
                <p class="text-xs font-semibold text-foreground">失败任务重试与副本核验</p>
                <p class="text-[11px] leading-4 text-muted-foreground">
                  核验磁盘本地原图与（可选）WebDAV 远端副本状态；读取/核验均不会重置远端首次核验起算时间。
                </p>
              </div>
              <Button
                size="xs"
                variant="outline"
                root-class="shrink-0"
                :disabled="isActionRunning || !syncStatus || syncStatus.failed <= 0"
                @click="retryAllFailed"
              >
                {{ activeAction === 'retry-all' ? '重试中...' : `重试失败任务 (${syncStatus?.failed ?? 0})` }}
              </Button>
            </div>

            <div class="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-border/70 pt-2.5">
              <Checkbox v-model="verifyRemoteOnReconcile" :disabled="isActionRunning">
                核验时同时校验远端 WebDAV 副本可读性
              </Checkbox>
              <Button
                size="xs"
                variant="outline"
                :disabled="isActionRunning"
                @click="runReconcile"
              >
                {{ activeAction === 'reconcile' ? '核验中...' : '核验本地/远端副本' }}
              </Button>
            </div>

            <div v-if="lastReconcileResult" class="settings-result-box !mt-2.5 space-y-1.5 text-xs">
              <p :class="reconcileHasRemoteAnomalies ? 'text-amber-600 dark:text-amber-300 font-medium' : 'settings-tone-ok font-medium'">
                {{ reconcileHasRemoteAnomalies ? '副本核验完成（检测到远端异常或跳过项）' : '副本核验完成' }}
              </p>
              <p class="text-muted-foreground">
                本地可用 <strong class="text-foreground">{{ lastReconcileResult.available }}</strong>
                · 本地缺失 <strong class="text-foreground">{{ lastReconcileResult.missing }}</strong>
                <template v-if="typeof lastReconcileResult.staging_available === 'number'">
                  · 暂存可用 <strong class="text-foreground">{{ lastReconcileResult.staging_available }}</strong>
                </template>
                <template v-if="typeof lastReconcileResult.staging_missing === 'number'">
                  · 暂存缺失 <strong class="text-foreground">{{ lastReconcileResult.staging_missing }}</strong>
                </template>
              </p>
              <p
                v-if="hasReconcileRemoteStats"
                class="text-muted-foreground"
              >
                <template v-if="typeof lastReconcileResult.remote_scanned === 'number'">
                  远端扫描 <strong class="text-foreground">{{ lastReconcileResult.remote_scanned }}</strong> ·
                </template>
                <template v-if="typeof lastReconcileResult.remote_verified === 'number'">
                  远端已核验 <strong class="text-foreground">{{ lastReconcileResult.remote_verified }}</strong>
                </template>
                <template v-if="typeof lastReconcileResult.remote_missing === 'number'">
                  · 远端缺失 <strong class="text-foreground">{{ lastReconcileResult.remote_missing }}</strong>
                </template>
              </p>
              <div v-if="reconcileHasRemoteAnomalies" class="reconcile-anomaly-alert">
                <Icon icon="lucide:triangle-alert" class="mt-0.5 h-3.5 w-3.5 shrink-0" />
                <div class="flex flex-wrap gap-x-3 gap-y-0.5">
                  <span v-if="(lastReconcileResult.remote_mismatch ?? 0) > 0">
                    远端内容不符（校验失败）<strong>{{ lastReconcileResult.remote_mismatch }}</strong>
                  </span>
                  <span v-if="(lastReconcileResult.remote_skipped_disabled ?? 0) > 0">
                    已停用节点跳过 <strong>{{ lastReconcileResult.remote_skipped_disabled }}</strong>
                  </span>
                  <span v-if="(lastReconcileResult.remote_errors ?? 0) > 0">
                    远端核验错误 <strong>{{ lastReconcileResult.remote_errors }}</strong>
                  </span>
                </div>
              </div>
            </div>
          </div>

          <!-- 独立保留期巡检（手动谨慎触发） -->
          <div class="sync-action-box">
            <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div class="space-y-1">
                <p class="text-xs font-semibold text-foreground">独立保留期巡检（手动执行）</p>
                <p class="text-[11px] leading-4 text-muted-foreground">
                  按已保存的三通道保留天数立即执行一次清理巡检（本地原图 / WebDAV 远端 / 缩略图缓存）；未同步唯一副本与待补传暂存件均受保护。
                </p>
              </div>
              <Button
                size="xs"
                variant="outline"
                root-class="shrink-0"
                :disabled="isActionRunning"
                @click="triggerRetentionRun"
              >
                {{ activeAction === 'retention' ? '巡检中...' : '立即执行保留期巡检' }}
              </Button>
            </div>

            <div v-if="lastRetentionReport" class="settings-result-box !mt-2.5 space-y-2 text-xs">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <p :class="retentionReportErrorCount > 0 ? 'text-amber-600 dark:text-amber-300 font-medium' : 'settings-tone-ok font-medium'">
                  {{ retentionReportErrorCount > 0 ? `保留期巡检完成（存在 ${retentionReportErrorCount} 项通道错误）` : '保留期巡检完成' }}
                </p>
                <span class="text-[11px] text-muted-foreground">
                  {{ formatReplicaDateTime(lastRetentionReport.run_at) }}
                </span>
              </div>

              <div class="retention-report-grid">
                <div class="retention-report-card">
                  <div class="flex items-center justify-between gap-1">
                    <span class="font-semibold text-foreground">本地正式原图</span>
                    <MetaChip v-if="lastRetentionReport.local.errors > 0" tone="danger" size="xs">
                      错误 {{ lastRetentionReport.local.errors }}
                    </MetaChip>
                  </div>
                  <p class="mt-1 text-[11px] text-muted-foreground">
                    扫描 <strong class="text-foreground">{{ lastRetentionReport.local.scanned }}</strong>
                    · 移除 <strong class="text-foreground">{{ lastRetentionReport.local.removed }}</strong>
                    · 释放 <strong class="text-foreground">{{ formatSize(lastRetentionReport.local.freed_bytes) }}</strong>
                  </p>
                  <p class="mt-0.5 text-[11px] text-muted-foreground">
                    保护未同步 <strong class="text-foreground">{{ lastRetentionReport.local.protected_unsynced }}</strong>
                  </p>
                </div>

                <div class="retention-report-card">
                  <div class="flex flex-wrap items-center justify-between gap-1">
                    <span class="font-semibold text-foreground">WebDAV 远端原图</span>
                    <MetaChip :tone="lastRetentionReport.remote.enabled ? 'info' : 'muted'" size="xs">
                      {{ lastRetentionReport.remote.enabled ? '自动清理开启' : '自动清理关闭' }}
                    </MetaChip>
                  </div>
                  <p class="mt-1 text-[11px] text-muted-foreground">
                    扫描 <strong class="text-foreground">{{ lastRetentionReport.remote.scanned }}</strong>
                    · 候选 <strong class="text-foreground">{{ lastRetentionReport.remote.candidates }}</strong>
                    · 移除 <strong class="text-foreground">{{ lastRetentionReport.remote.removed }}</strong>
                    · 释放 <strong class="text-foreground">{{ formatSize(lastRetentionReport.remote.freed_bytes) }}</strong>
                  </p>
                  <p class="mt-0.5 text-[11px] text-muted-foreground">
                    保护：无归属 <strong class="text-foreground">{{ lastRetentionReport.remote.protected_unowned }}</strong>
                    / 不符 <strong class="text-foreground">{{ lastRetentionReport.remote.protected_mismatch }}</strong>
                    / 在途 <strong class="text-foreground">{{ lastRetentionReport.remote.protected_in_flight }}</strong>
                    <template v-if="lastRetentionReport.remote.skipped_disabled > 0">
                      · 停用跳过 <strong class="text-foreground">{{ lastRetentionReport.remote.skipped_disabled }}</strong>
                    </template>
                    <template v-if="lastRetentionReport.remote.errors > 0">
                      · <span class="text-rose-600 dark:text-rose-300 font-semibold">错误 {{ lastRetentionReport.remote.errors }}</span>
                    </template>
                  </p>
                </div>

                <div class="retention-report-card">
                  <div class="flex items-center justify-between gap-1">
                    <span class="font-semibold text-foreground">本地缩略图缓存</span>
                    <MetaChip v-if="lastRetentionReport.thumbnails.errors > 0" tone="danger" size="xs">
                      错误 {{ lastRetentionReport.thumbnails.errors }}
                    </MetaChip>
                  </div>
                  <p class="mt-1 text-[11px] text-muted-foreground">
                    扫描 <strong class="text-foreground">{{ lastRetentionReport.thumbnails.scanned }}</strong>
                    · 移除 <strong class="text-foreground">{{ lastRetentionReport.thumbnails.removed }}</strong>
                    · 释放 <strong class="text-foreground">{{ formatSize(lastRetentionReport.thumbnails.freed_bytes) }}</strong>
                  </p>
                </div>
              </div>
            </div>
          </div>

          <!-- 最近脱敏错误与节点停用暂停记录 -->
          <div v-if="recentErrors.length > 0" class="sync-errors-box space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <p class="text-xs font-semibold text-foreground">最近同步异常与暂停记录（已脱敏，最多展示最新条目）</p>
              <div class="flex flex-wrap items-center gap-1.5">
                <MetaChip v-if="failedErrorItems.length > 0" tone="danger" size="xs">
                  {{ failedErrorItems.length }} 条失败
                </MetaChip>
                <MetaChip v-if="pausedNodeDisabledItems.length > 0" tone="warning" size="xs">
                  {{ pausedNodeDisabledItems.length }} 条节点已停用
                </MetaChip>
              </div>
            </div>

            <div v-if="failedErrorItems.length > 0" class="space-y-2">
              <p class="text-[11px] font-semibold text-rose-600 dark:text-rose-300">失败任务（可重试）</p>
              <div
                v-for="errItem in failedErrorItems"
                :key="errorItemKey(errItem)"
                class="sync-error-row"
              >
                <div class="min-w-0 flex-1 space-y-1">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <StateBadge tone="danger" size="xs">同步失败</StateBadge>
                    <code class="max-w-full truncate font-mono text-[11px] font-semibold text-foreground" :title="errItem.rel">
                      {{ errItem.rel }}
                    </code>
                    <MetaChip v-if="errItem.node_id" tone="muted" size="xs">节点 {{ errItem.node_id }}</MetaChip>
                    <MetaChip v-if="formatSourceKind(errItem.source_kind)" tone="muted" size="xs">
                      {{ formatSourceKind(errItem.source_kind) }}
                    </MetaChip>
                    <MetaChip tone="warning" size="xs">尝试 {{ errItem.attempts }}/{{ errItem.max_attempts }}</MetaChip>
                    <span class="text-[11px] text-muted-foreground">{{ formatReplicaDateTime(errItem.updated_at) }}</span>
                  </div>
                  <p class="break-words text-xs text-rose-600 dark:text-rose-300">
                    {{ sanitizeSyncError(errItem.last_error) || '同步失败，请检查目标节点连通性后重试' }}
                  </p>
                </div>
                <Button
                  size="xs"
                  variant="outline"
                  root-class="shrink-0"
                  :disabled="isActionRunning"
                  @click="retrySingleErrorItem(errItem)"
                >
                  {{ retryingSingleKey === errorItemKey(errItem) ? '重试中...' : '重试' }}
                </Button>
              </div>
            </div>

            <div v-if="pausedNodeDisabledItems.length > 0" class="space-y-2">
              <p class="text-[11px] font-semibold text-amber-600 dark:text-amber-300">
                节点已停用暂停任务（请先前往「系统设置 → 图片存储」启用对应节点）
              </p>
              <div
                v-for="errItem in pausedNodeDisabledItems"
                :key="errorItemKey(errItem)"
                class="sync-error-row sync-error-row--disabled"
              >
                <div class="min-w-0 flex-1 space-y-1">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <StateBadge tone="warning" size="xs">节点已停用</StateBadge>
                    <code class="max-w-full truncate font-mono text-[11px] font-semibold text-foreground" :title="errItem.rel">
                      {{ errItem.rel }}
                    </code>
                    <MetaChip v-if="errItem.node_id" tone="muted" size="xs">节点 {{ errItem.node_id }}</MetaChip>
                    <MetaChip v-if="formatSourceKind(errItem.source_kind)" tone="muted" size="xs">
                      {{ formatSourceKind(errItem.source_kind) }}
                    </MetaChip>
                    <span class="text-[11px] text-muted-foreground">{{ formatReplicaDateTime(errItem.updated_at) }}</span>
                  </div>
                  <p class="break-words text-xs text-amber-700 dark:text-amber-300">
                    {{ sanitizeSyncError(errItem.last_error) || '目标 WebDAV 节点已停用，请先前往「系统设置 → 图片存储」启用该节点后再恢复同步' }}
                  </p>
                </div>
                <Button
                  size="xs"
                  variant="outline"
                  root-class="shrink-0"
                  disabled
                  title="请先前往「系统设置 → 图片存储」启用该节点"
                >
                  需先启用节点
                </Button>
              </div>
            </div>
          </div>
        </section>
      </ModalBody>

      <ModalFooter align="between" compact>
        <Button size="sm" variant="outline" :disabled="isBusy || isActionRunning" @click="refreshAll">
          {{ isBusy ? '刷新中...' : '刷新全部统计' }}
        </Button>
        <Button size="sm" variant="primary" :disabled="isActionRunning" @click="handleClose">
          关闭
        </Button>
      </ModalFooter>
    </div>
  </ModalShell>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Icon } from '@iconify/vue'
import { Button, Checkbox } from 'nanocat-ui'
import {
  galleryApi,
  runMediaRetention,
  type ImageStorageStats,
  type MediaReconcileResponse,
  type MediaRetentionRunReport,
  type MediaSyncErrorItem,
  type MediaSyncHistoryResponse,
  type MediaSyncStatus,
} from '@/api/gallery'
import { settingsApi } from '@/api/settings'
import MetaChip from '@/components/ai/MetaChip.vue'
import ModalBody from '@/components/ai/ModalBody.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import ProgressBar from '@/components/ai/ProgressBar.vue'
import StateBadge from '@/components/ai/StateBadge.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'
import { formatReplicaDateTime, sanitizeSyncError } from '@/lib/mediaReplica'
import type { WebDAVStorageNode } from '@/types/api'

const props = defineProps<{
  open: boolean
  storageStats: ImageStorageStats | null
  totalItems: number
  totalSize: number
  totalCountAll: number
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'storage-updated', stats: ImageStorageStats | null): void
  (e: 'sync-status-updated', status: MediaSyncStatus | null): void
  (e: 'gallery-changed'): void
}>()

const toast = useToast()
const confirmDialog = useConfirmDialog()

const isBusy = ref(false)
const syncLoading = ref(false)
const nodesLoading = ref(false)
const activeAction = ref<'' | 'history' | 'retry-all' | 'reconcile' | 'retention'>('')
const retryingSingleKey = ref('')
const isActionRunning = computed(() => Boolean(activeAction.value) || Boolean(retryingSingleKey.value))
const actionError = ref('')
const actionWarning = ref('')
const actionSuccess = ref('')

const syncStatus = ref<MediaSyncStatus | null>(null)
const trackedBatchId = ref('')
const verifyRemoteOnReconcile = ref(false)
const lastHistorySyncResult = ref<MediaSyncHistoryResponse | null>(null)
const lastReconcileResult = ref<MediaReconcileResponse | null>(null)
const lastRetentionReport = ref<MediaRetentionRunReport | null>(null)

const storageNodes = ref<WebDAVStorageNode[]>([])
const defaultNodeId = ref('')
const selectedTargetNodeId = ref('')

let pollTimer: number | null = null
let modalSessionToken = 0
let latestSyncReqId = 0
let statusReqInFlight = false
let wasInFlight = false
const isPolling = ref(false)
let removeForcedCleanupListener: (() => void) | null = null

// 强制登出或 401 失效时立即停止同步状态轮询并作废在途响应，防止退场期间继续发请求
removeForcedCleanupListener = onForcedSessionCleanup(() => {
  modalSessionToken += 1
  latestSyncReqId += 1
  statusReqInFlight = false
  wasInFlight = false
  stopPolling()
})

const enabledNodes = computed(() => storageNodes.value.filter((node) => node.enabled))

const defaultEnabledNode = computed(() => (
  enabledNodes.value.find((node) => node.id === defaultNodeId.value) || null
))

const syncTargetNodeOptions = computed(() => {
  const options: Array<{ label: string; value: string; disabled?: boolean }> = []
  if (defaultEnabledNode.value) {
    options.push({
      label: `使用默认节点：${defaultEnabledNode.value.name || defaultEnabledNode.value.id}（${defaultEnabledNode.value.id}）`,
      value: '',
    })
  } else {
    options.push({
      label: '使用默认写入节点（当前未指定或已停用）',
      value: '',
      disabled: true,
    })
  }
  for (const node of enabledNodes.value) {
    options.push({
      label: `${node.name || node.id}（${node.id}）`,
      value: node.id,
    })
  }
  return options
})

const hasSelectableNode = computed(() => {
  if (selectedTargetNodeId.value) {
    return enabledNodes.value.some((node) => node.id === selectedTargetNodeId.value)
  }
  return Boolean(defaultEnabledNode.value)
})

const recentErrors = computed(() => syncStatus.value?.recent_errors || [])

function isPausedNodeDisabledItem(item: MediaSyncErrorItem): boolean {
  return String(item.status || '').trim().toLowerCase() === 'paused_node_disabled'
}

function errorItemKey(item: MediaSyncErrorItem): string {
  return item.job_id || `${item.rel}-${item.node_id}-${item.updated_at}`
}

function formatSourceKind(kind?: string): string {
  const raw = String(kind || '').trim().toLowerCase()
  if (raw === 'staging') return '暂存补传'
  if (raw === 'history') return '历史同步'
  if (raw === 'local') return '双存储同步'
  return ''
}

const failedErrorItems = computed(() => recentErrors.value.filter((item) => !isPausedNodeDisabledItem(item)))
const pausedNodeDisabledItems = computed(() => recentErrors.value.filter((item) => isPausedNodeDisabledItem(item)))

const hasReconcileRemoteStats = computed(() => {
  const res = lastReconcileResult.value
  if (!res) return false
  return typeof res.remote_scanned === 'number'
    || typeof res.remote_verified === 'number'
    || typeof res.remote_missing === 'number'
})

const reconcileHasRemoteAnomalies = computed(() => {
  const res = lastReconcileResult.value
  if (!res) return false
  return (res.remote_mismatch ?? 0) > 0
    || (res.remote_skipped_disabled ?? 0) > 0
    || (res.remote_errors ?? 0) > 0
})

const retentionReportErrorCount = computed(() => {
  const report = lastRetentionReport.value
  if (!report) return 0
  return (report.local?.errors ?? 0) + (report.remote?.errors ?? 0) + (report.thumbnails?.errors ?? 0)
})

const showBatchProgress = computed(() => {
  const status = syncStatus.value
  if (!status) return false
  return Boolean(status.active_batch_id || status.batch_total > 0)
})

const batchProgressPercent = computed(() => {
  const status = syncStatus.value
  if (!status || status.batch_total <= 0) return 0
  const finished = status.batch_succeeded + status.batch_failed
  return Math.min(100, Math.max(0, Math.round((finished / status.batch_total) * 100)))
})

const storageUsagePercent = computed(() => {
  const stats = props.storageStats
  if (!stats || stats.disk_total_mb <= 0) return '-'
  const percent = Math.min(100, Math.max(0, (stats.disk_used_mb / stats.disk_total_mb) * 100))
  return `${percent.toFixed(1)}%`
})

const storageUsageBarWidth = computed(() => (storageUsagePercent.value === '-' ? '0%' : storageUsagePercent.value))

function hasInFlightTasks(status: MediaSyncStatus | null): boolean {
  if (!status || status.paused) return false
  return status.pending > 0 || status.running > 0 || status.cleanup_staging > 0
}

function stopPolling() {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
  isPolling.value = false
}

function syncPollingState(status: MediaSyncStatus | null) {
  const inFlight = props.open && hasInFlightTasks(status)
  if (wasInFlight && !inFlight && props.open) {
    // 进行中的同步批次收尾后自动刷新图库与磁盘统计
    emit('gallery-changed')
    void refreshStorageStats(true)
  }
  wasInFlight = inFlight

  if (inFlight) {
    if (pollTimer === null) {
      isPolling.value = true
      pollTimer = window.setInterval(() => {
        if (!props.open) {
          stopPolling()
          return
        }
        if (statusReqInFlight) return
        void refreshSyncStatus(true)
      }, 3000)
    }
  } else {
    stopPolling()
  }
}

function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

function formatMb(value: number): string {
  return formatSize(Number(value || 0) * 1024 * 1024)
}

function onTargetNodeChange(value: string | string[]) {
  selectedTargetNodeId.value = String(Array.isArray(value) ? (value[0] ?? '') : value).trim()
}

async function loadStorageNodes(sessionToken: number) {
  nodesLoading.value = true
  try {
    const settings = await settingsApi.get()
    if (sessionToken !== modalSessionToken) return
    const storage = settings.image_storage
    storageNodes.value = Array.isArray(storage?.nodes) ? storage.nodes : []
    defaultNodeId.value = String(storage?.default_node_id || '').trim()
    // 若无可用默认节点但存在其他已启用节点，自动预选首个启用节点
    if (!defaultEnabledNode.value && enabledNodes.value.length > 0 && !selectedTargetNodeId.value) {
      selectedTargetNodeId.value = enabledNodes.value[0].id
    } else if (selectedTargetNodeId.value && !enabledNodes.value.some((n) => n.id === selectedTargetNodeId.value)) {
      selectedTargetNodeId.value = defaultEnabledNode.value ? '' : (enabledNodes.value[0]?.id || '')
    }
  } catch {
    // 读取节点列表失败不阻塞磁盘与同步状态展示
  } finally {
    if (sessionToken === modalSessionToken) {
      nodesLoading.value = false
    }
  }
}

async function refreshStorageStats(silent = false) {
  const token = modalSessionToken
  try {
    const stats = await galleryApi.getStorage()
    if (token !== modalSessionToken) return
    emit('storage-updated', stats || null)
  } catch (error: any) {
    if (token !== modalSessionToken) return
    if (!silent) {
      actionError.value = sanitizeSyncError(error?.message) || '刷新存储统计失败'
      toast.error(actionError.value, '刷新失败')
    }
  }
}

async function refreshSyncStatus(silent = false) {
  const token = modalSessionToken
  const reqId = ++latestSyncReqId
  statusReqInFlight = true
  if (!silent) syncLoading.value = true
  try {
    const status = await galleryApi.getSyncStatus(trackedBatchId.value || undefined)
    if (token !== modalSessionToken || reqId !== latestSyncReqId) return
    syncStatus.value = status
    if (status.active_batch_id) {
      trackedBatchId.value = status.active_batch_id
    }
    emit('sync-status-updated', status)
    syncPollingState(status)
  } catch (error: any) {
    if (token !== modalSessionToken || reqId !== latestSyncReqId) return
    stopPolling()
    if (!silent) {
      actionError.value = sanitizeSyncError(error?.message) || '读取同步状态失败'
    }
  } finally {
    if (token === modalSessionToken && reqId === latestSyncReqId) {
      statusReqInFlight = false
      syncLoading.value = false
    }
  }
}

async function refreshAll() {
  isBusy.value = true
  actionError.value = ''
  const token = modalSessionToken
  try {
    await Promise.all([
      refreshStorageStats(false),
      refreshSyncStatus(false),
      loadStorageNodes(token),
    ])
  } finally {
    if (token === modalSessionToken) {
      isBusy.value = false
    }
  }
}

function clearActionFeedback() {
  actionError.value = ''
  actionWarning.value = ''
  actionSuccess.value = ''
}

async function triggerHistorySync() {
  if (isActionRunning.value) return
  if (!hasSelectableNode.value) {
    toast.warning('请先选择已启用的目标 WebDAV 节点。')
    return
  }
  const token = modalSessionToken
  activeAction.value = 'history'
  clearActionFeedback()
  try {
    const payload = selectedTargetNodeId.value ? { node_id: selectedTargetNodeId.value } : {}
    const res = await galleryApi.syncHistory(payload)
    emit('gallery-changed')
    if (token !== modalSessionToken) return
    lastHistorySyncResult.value = res
    if (res.batch_id) {
      trackedBatchId.value = res.batch_id
    }
    const skippedParts = [
      `已同步 ${res.skipped_already_synced}`,
      `排队中 ${res.skipped_already_queued}`,
      `无本地 ${res.skipped_no_local ?? 0}`,
      `已过期 ${res.skipped_expired ?? 0}`,
      `其他节点 ${res.skipped_other_node ?? 0}`,
    ]
    actionSuccess.value = `历史同步任务已提交（批次 ${res.batch_id || '-'}）：新入队 ${res.enqueued} 张；跳过（${skippedParts.join(' / ')}）。`
    toast.success(`已入队 ${res.enqueued} 张历史图片`)
    await refreshSyncStatus(false)
  } catch (error: any) {
    if (token !== modalSessionToken) return
    actionError.value = sanitizeSyncError(error?.message) || '发起历史图片同步失败'
    toast.error(actionError.value)
  } finally {
    if (token === modalSessionToken) {
      activeAction.value = ''
    }
  }
}

async function retryAllFailed() {
  if (isActionRunning.value) return
  const token = modalSessionToken
  activeAction.value = 'retry-all'
  clearActionFeedback()
  try {
    const res = await galleryApi.retrySync({})
    emit('gallery-changed')
    if (token !== modalSessionToken) return
    if (res.retried === 0) {
      const warningMsg = '当前没有可重试的失败任务，请检查对应节点是否已启用'
      actionWarning.value = warningMsg
      toast.warning(warningMsg)
    } else {
      actionSuccess.value = `已重新提交 ${res.retried} 个失败同步任务。`
      toast.success(`已重试 ${res.retried} 个失败任务`)
    }
    await refreshSyncStatus(false)
  } catch (error: any) {
    if (token !== modalSessionToken) return
    actionError.value = sanitizeSyncError(error?.message) || '重试失败任务时出错'
    toast.error(actionError.value)
  } finally {
    if (token === modalSessionToken) {
      activeAction.value = ''
    }
  }
}

async function retrySingleErrorItem(errItem: MediaSyncErrorItem) {
  if (isActionRunning.value) return
  if (!errItem?.rel || isPausedNodeDisabledItem(errItem)) {
    toast.warning('该任务绑定的节点已停用，请先前往「系统设置 → 图片存储」启用该节点')
    return
  }
  const token = modalSessionToken
  const key = errorItemKey(errItem)
  retryingSingleKey.value = key
  clearActionFeedback()
  try {
    const payload = errItem.job_id ? { job_ids: [errItem.job_id] } : { rels: [errItem.rel] }
    const res = await galleryApi.retrySync(payload)
    emit('gallery-changed')
    if (token !== modalSessionToken) return
    if (res.retried === 0) {
      const warningMsg = '当前没有可重试的失败任务，请检查对应节点是否已启用'
      actionWarning.value = warningMsg
      toast.warning(warningMsg)
    } else {
      actionSuccess.value = `已为 ${errItem.rel} 重新提交补传任务（共 ${res.retried} 项）。`
      toast.success('已重新提交单张补传任务')
    }
    await refreshSyncStatus(false)
  } catch (error: any) {
    if (token !== modalSessionToken) return
    actionError.value = sanitizeSyncError(error?.message) || '单张重试补传失败'
    toast.error(actionError.value)
  } finally {
    if (token === modalSessionToken && retryingSingleKey.value === key) {
      retryingSingleKey.value = ''
    }
  }
}

async function runReconcile() {
  if (isActionRunning.value) return
  const token = modalSessionToken
  activeAction.value = 'reconcile'
  clearActionFeedback()
  try {
    const res = await galleryApi.reconcile({ verify_remote: verifyRemoteOnReconcile.value })
    emit('gallery-changed')
    if (token !== modalSessionToken) return
    lastReconcileResult.value = res
    const hasAnomalies = (res.remote_mismatch ?? 0) > 0
      || (res.remote_skipped_disabled ?? 0) > 0
      || (res.remote_errors ?? 0) > 0
    if (hasAnomalies) {
      toast.warning('副本核验完成，检测到远端异常或已停用节点跳过项，请查看下方明细')
    } else {
      toast.success('副本核验完成')
    }
    await Promise.all([
      refreshStorageStats(true),
      refreshSyncStatus(false),
    ])
  } catch (error: any) {
    if (token !== modalSessionToken) return
    actionError.value = sanitizeSyncError(error?.message) || '执行副本核验失败'
    toast.error(actionError.value)
  } finally {
    if (token === modalSessionToken) {
      activeAction.value = ''
    }
  }
}

async function triggerRetentionRun() {
  if (isActionRunning.value) return
  const token = modalSessionToken
  const confirmed = await confirmDialog.ask({
    title: '确认立即执行保留期巡检',
    message: '即将按当前已保存的独立保留策略（本地正式原图、WebDAV 远端原图与本地缩略图缓存）立即执行一次清理巡检。\n\n仅删除确认归属且已到期的副本；未同步唯一本地原图、待补传暂存件及未启用自动清理/永久保留的远端副本均受保护。是否继续？',
    confirmText: '执行巡检',
    cancelText: '取消',
  })
  if (!confirmed || token !== modalSessionToken) return

  activeAction.value = 'retention'
  clearActionFeedback()
  try {
    const res = await runMediaRetention()
    emit('gallery-changed')
    if (token !== modalSessionToken) return
    lastRetentionReport.value = res.report
    const report = res.report
    const errCount = (report.local?.errors ?? 0) + (report.remote?.errors ?? 0) + (report.thumbnails?.errors ?? 0)
    const summary = `保留期巡检完成：本地移除 ${report.local.removed}（保护未同步 ${report.local.protected_unsynced}）、远端移除 ${report.remote.removed}、缩略图移除 ${report.thumbnails.removed}。`
    if (errCount > 0) {
      actionWarning.value = `${summary} 另有 ${errCount} 项通道错误，请查看明细。`
      toast.warning('保留期巡检完成，但存在部分通道错误')
    } else {
      actionSuccess.value = summary
      toast.success('保留期巡检完成')
    }
    await Promise.all([
      refreshStorageStats(true),
      refreshSyncStatus(false),
    ])
  } catch (error: any) {
    if (token !== modalSessionToken) return
    actionError.value = sanitizeSyncError(error?.message) || '执行保留期巡检失败'
    toast.error(actionError.value)
  } finally {
    if (token === modalSessionToken) {
      activeAction.value = ''
    }
  }
}

function handleClose() {
  if (isActionRunning.value) return
  stopPolling()
  emit('close')
}

watch(() => props.open, (isOpen) => {
  modalSessionToken += 1
  latestSyncReqId += 1
  statusReqInFlight = false
  syncLoading.value = false
  isBusy.value = false
  activeAction.value = ''
  retryingSingleKey.value = ''
  if (!isOpen) {
    stopPolling()
    wasInFlight = false
    return
  }
  clearActionFeedback()
  trackedBatchId.value = ''
  lastHistorySyncResult.value = null
  lastReconcileResult.value = null
  lastRetentionReport.value = null
  void refreshAll()
}, { immediate: true })

onBeforeUnmount(() => {
  removeForcedCleanupListener?.()
  removeForcedCleanupListener = null
  modalSessionToken += 1
  latestSyncReqId += 1
  statusReqInFlight = false
  stopPolling()
})
</script>

<style scoped>
.gallery-storage-modal {
  background: hsl(var(--card));
}

.gallery-storage-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  border-bottom: 1px solid hsl(var(--border));
  padding: 16px 20px 14px;
}

.gallery-storage-header h3 {
  margin-top: 4px;
  color: hsl(var(--foreground));
  font-size: 1.05rem;
  font-weight: 700;
}

.gallery-storage-header p:last-child {
  margin-top: 4px;
  color: hsl(var(--muted-foreground));
  font-size: 0.8125rem;
}

.gallery-storage-alert {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  border-radius: var(--radius);
  padding: 10px 12px;
  font-size: 0.8125rem;
  line-height: 1.5;
}

.gallery-storage-alert.is-error {
  border: 1px solid hsl(var(--tone-error-border) / 0.45);
  background: hsl(var(--tone-error-bg));
  color: hsl(var(--tone-error-foreground));
}

.gallery-storage-alert.is-warning {
  border: 1px solid hsl(var(--tone-warning-border, 38 92% 50%) / 0.55);
  background: hsl(var(--tone-warning-bg, 48 96% 89%) / 0.65);
  color: hsl(var(--tone-warning-foreground, var(--foreground)));
}

.gallery-storage-alert.is-success {
  border: 1px solid hsl(var(--tone-success-border) / 0.45);
  background: hsl(var(--tone-success-bg));
  color: hsl(var(--tone-success-foreground));
}

.storage-section {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.storage-section + .storage-section {
  border-top: 1px solid hsl(var(--border));
  padding-top: 16px;
}

.storage-section__head {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
}

.storage-section__title {
  font-size: 0.875rem;
  font-weight: 700;
  color: hsl(var(--foreground));
}

.storage-section__desc {
  margin-top: 2px;
  font-size: 0.75rem;
  color: hsl(var(--muted-foreground));
  line-height: 1.45;
}

.gallery-storage-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

@media (min-width: 640px) {
  .gallery-storage-grid {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }
}

.gallery-storage-card {
  min-width: 0;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.24);
  padding: 10px 12px;
}

.gallery-storage-card span,
.gallery-storage-summary span {
  display: block;
  color: hsl(var(--muted-foreground));
  font-size: 0.75rem;
}

.gallery-storage-card strong,
.gallery-storage-summary strong {
  display: block;
  margin-top: 4px;
  color: hsl(var(--foreground));
  font-size: 0.95rem;
  font-weight: 700;
}

.gallery-storage-meter {
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  padding: 10px 12px;
}

.gallery-storage-meter__bar {
  height: 8px;
  overflow: hidden;
  border-radius: 999px;
  background: hsl(var(--muted));
}

.gallery-storage-meter__bar span {
  display: block;
  height: 100%;
  border-radius: inherit;
  background: hsl(var(--primary));
  transition: width 0.2s ease;
}

.gallery-storage-meter__meta,
.gallery-storage-summary {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.gallery-storage-meter__meta {
  margin-top: 8px;
  color: hsl(var(--muted-foreground));
  font-size: 0.75rem;
}

.gallery-storage-meter__meta strong {
  color: hsl(var(--foreground));
}

.gallery-storage-summary {
  flex-wrap: wrap;
  border-radius: var(--radius);
  background: hsl(var(--secondary) / 0.42);
  padding: 10px 12px;
}

.sync-counter-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

@media (min-width: 640px) {
  .sync-counter-grid {
    grid-template-columns: repeat(5, minmax(0, 1fr));
  }
}

.sync-counter-card {
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--background) / 0.5);
  padding: 8px 10px;
}

.sync-counter-card span {
  display: block;
  font-size: 0.7rem;
  color: hsl(var(--muted-foreground));
}

.sync-counter-card strong {
  display: block;
  margin-top: 4px;
  font-family: var(--font-mono, monospace);
  font-size: 1rem;
  font-weight: 700;
  color: hsl(var(--foreground));
}

.sync-counter-card.is-danger {
  border-color: hsl(var(--tone-error-border, 0 84% 60%) / 0.5);
  background: hsl(var(--tone-error-bg, 0 93% 94%) / 0.45);
}

.sync-counter-card.is-danger strong {
  color: hsl(var(--tone-error-strong, var(--destructive)));
}

.sync-counter-card.is-warning {
  border-color: hsl(var(--tone-warning-border, 38 92% 50%) / 0.5);
  background: hsl(var(--tone-warning-bg, 48 96% 89%) / 0.4);
}

.sync-batch-box,
.sync-action-box,
.sync-errors-box {
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.16);
  padding: 12px;
}

.sync-error-row {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  border: 1px solid hsl(var(--border) / 0.85);
  border-radius: var(--radius);
  background: hsl(var(--card));
  padding: 8px 10px;
}

.sync-error-row--disabled {
  border-color: hsl(var(--tone-warning-border, 38 92% 50%) / 0.45);
  background: hsl(var(--tone-warning-bg, 48 96% 89%) / 0.2);
}

.reconcile-anomaly-alert {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  border: 1px solid hsl(var(--tone-warning-border, 38 92% 50%) / 0.55);
  border-radius: var(--radius);
  background: hsl(var(--tone-warning-bg, 48 96% 89%) / 0.45);
  padding: 6px 8px;
  font-size: 0.75rem;
  color: hsl(var(--tone-warning-foreground, var(--foreground)));
}

.retention-report-grid {
  display: grid;
  grid-template-columns: 1fr;
  gap: 8px;
}

@media (min-width: 640px) {
  .retention-report-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}

.retention-report-card {
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--card));
  padding: 8px 10px;
}

@media (max-width: 640px) {
  .gallery-storage-summary {
    flex-direction: column;
    align-items: stretch;
  }
}
</style>
