<template>
  <div class="diag-workbench space-y-6">
    <!-- 顶部主检测台 -->
    <PagePanel class="space-y-5">
      <PanelHeader title="单图检测工作台" align="start">
        <template #copy>
          <p class="mt-1 text-xs text-muted-foreground">
            直接复用当前管理员会话发起单张生图或参考图编辑检测（无需填写外部 API Key，单次固定 N = 1）；检测消耗计入后台独立诊断统计（<code class="font-mono text-foreground">admin_diagnostic</code>）。
          </p>
        </template>
        <template #actions>
          <Button size="sm" variant="outline" :disabled="catalogLoading || running" @click="refreshCatalogAndChannels">
            {{ catalogLoading ? '刷新目录中...' : '刷新渠道与线路' }}
          </Button>
        </template>
      </PanelHeader>

      <!-- 四线路实时状态条（来自 /api/model-catalog lines） -->
      <div v-if="visibleLines.length" class="grid grid-cols-1 gap-2.5 sm:grid-cols-2 xl:grid-cols-4">
        <button
          v-for="line in visibleLines"
          :key="`${line.channel_id}:${line.line_id}`"
          type="button"
          class="diag-line-card text-left"
          :class="{ 'diag-line-card--active': selectedChannel === line.channel_id && isModelInLine(selectedModel, line) }"
          :disabled="running"
          @click="selectLineQuick(line)"
        >
          <div class="flex items-center justify-between gap-2">
            <div class="flex min-w-0 items-center gap-1.5">
              <ChannelBadge :channel="line.channel_id" size="xs" force />
              <span class="truncate font-mono text-xs font-semibold text-foreground">{{ formatLineBadgeId(line) }}</span>
            </div>
            <StateBadge :tone="lineStatusTone(line.status)" size="xs" shape="rounded" :bordered="false">
              {{ lineStatusLabel(line.status) }}
            </StateBadge>
          </div>
          <div class="mt-2 flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
            <span class="tabular-nums">
              可用账号 <strong class="text-foreground">{{ line.available_accounts }}</strong> / {{ line.configured_accounts }}
            </span>
            <span>{{ line.supports_edit ? '文生图 + 编辑' : '仅文生图' }}</span>
          </div>
        </button>
      </div>

      <div class="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,1.05fr)]">
        <!-- 左栏：检测参数表单 -->
        <form class="space-y-4" @submit.prevent="submitDiagnosticCheck">
          <FormSection title="1. 渠道、模型与操作模式" surface="plain">
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <FormField label="目标渠道">
                <GroupedSelectMenu
                  :model-value="selectedChannel"
                  :options="channelOptions"
                  selected-indicator="none"
                  aria-label="检测渠道"
                  block
                  :disabled="running || channelOptions.length === 0"
                  @update:model-value="handleChannelChange"
                />
              </FormField>

              <FormField label="图片模型">
                <GroupedSelectMenu
                  :model-value="selectedModel"
                  :options="modelOptionsForChannel"
                  selected-indicator="none"
                  aria-label="检测模型"
                  block
                  :disabled="running || modelOptionsForChannel.length === 0"
                  @update:model-value="handleModelChange"
                />
              </FormField>
            </div>

            <div v-if="channelOptions.length === 0" class="mt-2 rounded-sm border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
              当前没有已启用的图片渠道，请先前往「系统设置」开启至少一个渠道并录入可用账号。
            </div>

            <div class="mt-3 space-y-1.5">
              <span class="ui-field-label">操作模式</span>
              <div class="grid grid-cols-2 gap-2">
                <button
                  type="button"
                  class="diag-mode-btn"
                  :class="{ 'diag-mode-btn--active': operation === 'generate' }"
                  :disabled="running"
                  @click="setOperation('generate')"
                >
                  <span class="font-semibold">文生图 (generate)</span>
                  <span class="text-[11px] text-muted-foreground">根据提示词生成单张图片</span>
                </button>
                <button
                  type="button"
                  class="diag-mode-btn"
                  :class="{
                    'diag-mode-btn--active': operation === 'edit',
                    'diag-mode-btn--disabled': !supportsEditOnCurrentSelection,
                  }"
                  :disabled="running || !supportsEditOnCurrentSelection"
                  @click="setOperation('edit')"
                >
                  <span class="font-semibold">参考图编辑 (edit)</span>
                  <span class="text-[11px] text-muted-foreground">
                    {{ supportsEditOnCurrentSelection ? '上传参考图与可选蒙版重绘' : '当前渠道不支持参考图编辑' }}
                  </span>
                </button>
              </div>
              <p v-if="!supportsEditOnCurrentSelection" class="text-xs text-muted-foreground">
                提示：当前渠道（{{ selectedChannelLabel }}）仅具备文生图能力，参考图编辑已自动禁用。
              </p>
            </div>
          </FormSection>

          <!-- 参考图与蒙版上传（仅 edit 模式） -->
          <FormSection v-if="operation === 'edit'" title="2. 参考图与蒙版文件" surface="plain">
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div class="space-y-2">
                <span class="ui-field-label">参考图 image（必填）</span>
                <div class="diag-upload-box">
                  <div v-if="referenceImageFile" class="flex items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2.5">
                      <img
                        v-if="referencePreviewUrl"
                        :src="referencePreviewUrl"
                        alt="参考图预览"
                        class="h-11 w-11 shrink-0 rounded-sm border border-border object-cover"
                      />
                      <div class="min-w-0">
                        <p class="truncate text-xs font-medium text-foreground">{{ referenceImageFile.name }}</p>
                        <p class="text-[11px] text-muted-foreground">{{ formatFileBytes(referenceImageFile.size) }}</p>
                      </div>
                    </div>
                    <Button type="button" size="xs" variant="ghost" :disabled="running" @click="clearReferenceImage">
                      移除
                    </Button>
                  </div>
                  <div v-else class="flex items-center justify-between gap-2">
                    <span class="text-xs text-muted-foreground">支持 PNG / JPG / WEBP</span>
                    <Button type="button" size="xs" variant="outline" :disabled="running" @click="openReferencePicker">
                      选择参考图
                    </Button>
                  </div>
                </div>
              </div>

              <div class="space-y-2">
                <span class="ui-field-label">蒙版图 mask（可选）</span>
                <div class="diag-upload-box">
                  <div v-if="maskImageFile" class="flex items-center justify-between gap-2">
                    <div class="min-w-0">
                      <p class="truncate text-xs font-medium text-foreground">{{ maskImageFile.name }}</p>
                      <p class="text-[11px] text-muted-foreground">{{ formatFileBytes(maskImageFile.size) }}</p>
                    </div>
                    <Button type="button" size="xs" variant="ghost" :disabled="running" @click="clearMaskImage">
                      移除
                    </Button>
                  </div>
                  <div v-else class="flex items-center justify-between gap-2">
                    <span class="text-xs text-muted-foreground">可选透明通道 PNG</span>
                    <Button type="button" size="xs" variant="outline" :disabled="running" @click="openMaskPicker">
                      选择蒙版
                    </Button>
                  </div>
                </div>
              </div>
            </div>
            <input ref="referenceInputRef" type="file" accept="image/png,image/jpeg,image/webp" class="hidden" @change="onReferenceFileChange" />
            <input ref="maskInputRef" type="file" accept="image/png,image/webp" class="hidden" @change="onMaskFileChange" />
          </FormSection>

          <FormSection :title="operation === 'edit' ? '3. 提示词与输出规格' : '2. 提示词与输出规格'" surface="plain">
            <div class="space-y-3">
              <FormField label="提示词 Prompt（必填）">
                <textarea
                  v-model.trim="prompt"
                  rows="4"
                  class="ui-textarea-sm"
                  placeholder="输入生图或编辑指令，例如：极简包豪斯几何建筑海报，暖白纸面纹理，深蓝与朱红构成"
                  :disabled="running"
                ></textarea>
              </FormField>

              <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <FormField label="尺寸 Size（可选）">
                  <GroupedSelectMenu
                    v-model="size"
                    :options="sizeOptions"
                    selected-indicator="none"
                    aria-label="图片尺寸"
                    block
                    :disabled="running"
                  />
                </FormField>

                <FormField label="质量 Quality（可选）">
                  <GroupedSelectMenu
                    v-model="quality"
                    :options="qualityOptions"
                    selected-indicator="none"
                    aria-label="图片质量"
                    block
                    :disabled="running"
                  />
                </FormField>

                <FormField label="出图张数">
                  <Input model-value="固定 1 张 (N = 1)" disabled block />
                </FormField>
              </div>
            </div>
          </FormSection>

          <!-- 显式额度消耗确认框 -->
          <div class="diag-confirm-box">
            <Checkbox
              :model-value="confirmQuotaConsumption"
              :disabled="running"
              @update:model-value="confirmQuotaConsumption = Boolean($event)"
            >
              <span class="text-xs font-medium text-foreground">
                我已确认本次检测将真实调用上游账号并可能扣减渠道额度（单次固定 1 张，按后台诊断独立统计）
              </span>
            </Checkbox>
          </div>

          <div class="flex flex-wrap items-center justify-end gap-2">
            <Button
              type="button"
              size="sm"
              variant="outline"
              :disabled="running || (!lastResult && !lastError)"
              @click="clearResult"
            >
              清空结果
            </Button>
            <Button
              type="submit"
              size="sm"
              variant="primary"
              :disabled="!canSubmit"
            >
              {{ running ? '正在执行单图检测...' : '开始单图检测' }}
            </Button>
          </div>
        </form>

        <!-- 右栏：检测结果、执行链路元数据与错误诊断 -->
        <div class="diag-result-pane flex flex-col">
          <div class="flex items-center justify-between gap-2 border-b border-border pb-3">
            <p class="text-sm font-semibold text-foreground">检测结果与链路回执</p>
            <MetaChip v-if="lastResult" size="xs" tone="info">
              耗时 {{ formatElapsed(lastResult.elapsed_ms) }}
            </MetaChip>
          </div>

          <PageLoadingState
            v-if="running"
            class="my-auto py-12"
            title="正在请求上游生成单张图片"
            description="管理员诊断请求不自动重放，正在等待所选渠道与代理链路返回结果..."
            compact
            dashed
          />

          <!-- 失败脱敏诊断面板 -->
          <div v-else-if="lastError" class="mt-4 space-y-3">
            <div class="rounded-sm border-2 border-[var(--bauhaus-red)] bg-[hsl(var(--tone-error-bg))] p-4">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-sm font-bold text-[hsl(var(--tone-error-foreground))]">单图检测未通过</span>
                <div class="flex flex-wrap items-center gap-1.5">
                  <MetaChip v-if="lastError.code" size="xs">{{ lastError.code }}</MetaChip>
                  <MetaChip v-if="lastError.status" size="xs" tone="muted">HTTP {{ lastError.status }}</MetaChip>
                </div>
              </div>
              <p class="mt-2 text-xs leading-5 text-foreground">{{ lastError.message }}</p>

              <div
                v-if="lastError.retryAfterSecs && lastError.retryAfterSecs > 0"
                class="mt-3 rounded-sm border border-amber-500/50 bg-amber-500/15 px-3 py-2 text-xs font-medium text-foreground"
              >
                上游冷却提示：建议至少等待 <strong class="font-mono">{{ lastError.retryAfterSecs }}</strong> 秒后再发起下一次检测。
              </div>
            </div>

            <SurfaceBox tone="muted" density="compact" class="text-xs leading-5 text-muted-foreground">
              失败或中断的请求不会自动盲目重放。若请求在发往上游后发生断连，可在下方「待人工核验任务」面板查看并人工裁决。
            </SurfaceBox>
          </div>

          <!-- 成功结果展示面板 -->
          <div v-else-if="lastResult" class="mt-4 space-y-4">
            <div class="diag-preview-frame">
              <img
                v-if="resultImageUrl"
                :src="resultImageUrl"
                alt="单图检测生成结果"
                class="diag-preview-img"
              />
              <div v-else class="py-12 text-center text-xs text-muted-foreground">
                响应已成功返回，但未包含可预览的图像地址或 Base64 数据。
              </div>
            </div>

            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="text-[11px] text-muted-foreground">
                统计口径：后台诊断独立统计（<code class="font-mono text-foreground">{{ lastResult.caller_kind || 'admin_diagnostic' }}</code>）
              </span>
              <div v-if="resultImageUrl" class="flex items-center gap-2">
                <Button
                  v-if="!resultImageUrl.startsWith('data:')"
                  size="xs"
                  variant="outline"
                  @click="openResultInNewTab"
                >
                  新标签打开原图
                </Button>
                <Button size="xs" variant="outline" @click="downloadResultImage">
                  下载图片
                </Button>
              </div>
            </div>

            <div class="grid grid-cols-2 gap-2 sm:grid-cols-3">
              <div class="diag-meta-card">
                <span class="diag-meta-card__label">实际执行渠道</span>
                <div class="mt-1">
                  <ChannelBadge :channel="lastResult.channel_id || selectedChannel" size="xs" force />
                </div>
              </div>
              <div class="diag-meta-card">
                <span class="diag-meta-card__label">实际线路</span>
                <strong class="diag-meta-card__value font-mono">{{ lastResult.line_id || '-' }}</strong>
              </div>
              <div class="diag-meta-card">
                <span class="diag-meta-card__label">耗时 (elapsed_ms)</span>
                <strong class="diag-meta-card__value font-mono text-[var(--bauhaus-blue)]">
                  {{ lastResult.elapsed_ms ?? 0 }} ms
                </strong>
              </div>
              <div class="diag-meta-card">
                <span class="diag-meta-card__label">执行模型</span>
                <strong class="diag-meta-card__value font-mono">{{ lastResult.model || selectedModel }}</strong>
              </div>
              <div class="diag-meta-card">
                <span class="diag-meta-card__label">代理来源</span>
                <strong class="diag-meta-card__value font-mono">{{ proxySourceText(lastResult.proxy_source) }}</strong>
              </div>
              <div class="diag-meta-card">
                <span class="diag-meta-card__label">诊断任务 ID</span>
                <strong class="diag-meta-card__value font-mono" :title="lastResult.task_id">
                  {{ lastResult.task_id || '-' }}
                </strong>
              </div>
            </div>

            <div v-if="firstResultItem?.revised_prompt" class="rounded-sm border border-border bg-muted/20 p-3 text-xs">
              <p class="font-medium text-muted-foreground">上游改写提示词（revised_prompt）</p>
              <p class="mt-1 leading-5 text-foreground">{{ firstResultItem.revised_prompt }}</p>
            </div>
          </div>

          <!-- 初始空态 -->
          <StateBlock
            v-else
            class="my-auto py-12"
            compact
            dashed
            title="等待发起单图检测"
            description="在左侧选择渠道与模型、输入提示词并勾选额度消耗确认后，即可在此查看出图预览、实际线路、代理出口与端到端耗时。"
          />
        </div>
      </div>
    </PagePanel>

    <!-- 底部折叠/展开面板：待人工核验任务（GET/POST /api/diagnostics/pending-verifications） -->
    <div ref="pendingSectionRef">
      <PagePanel class="space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div class="flex flex-wrap items-center gap-2.5">
            <p class="ui-section-title">待人工核验任务</p>
            <StateBadge v-if="pendingError" tone="danger" size="xs" shape="rounded">
              查询失败
            </StateBadge>
            <StateBadge v-else :tone="pendingTotal > 0 ? 'warning' : 'muted'" size="xs" shape="rounded">
              {{ pendingTotal }} 条挂起
            </StateBadge>
            <span v-if="pendingAsOf" class="text-[11px] text-muted-foreground">
              快照 {{ formatPendingTimestamp(pendingAsOf) }}
            </span>
          </div>
          <div class="flex items-center gap-2">
            <Button size="xs" variant="outline" :disabled="pendingLoading" @click="loadPendingVerifications()">
              {{ pendingLoading ? '刷新中...' : '刷新挂起列表' }}
            </Button>
            <Button size="xs" variant="ghost" @click="pendingPanelExpanded = !pendingPanelExpanded">
              {{ pendingPanelExpanded ? '收起' : '展开' }}
            </Button>
          </div>
        </div>

        <p class="text-xs leading-5 text-muted-foreground">
          当请求已发往上游但因网络断连或超时未能确认最终结果时，系统先尝试自动核实真实结果；自动恢复无法闭环时，在此保留「待核验（<code class="font-mono text-foreground">pending_verification</code>）」并阻止同幂等键盲目重放。管理员核实后仅可明确执行「确认失败」或「允许重试」。
        </p>

        <template v-if="pendingPanelExpanded">
          <!-- 纯内存精确查询与渠道筛选（不写入 URL） -->
          <FilterToolbar class="pending-filter-bar">
            <div class="flex min-w-[16rem] flex-1 items-center gap-1.5">
              <Input
                :model-value="pendingTaskIdDraft"
                type="text"
                placeholder="精确任务号筛选（不入 URL）"
                block
                :disabled="pendingLoading"
                @update:model-value="handlePendingTaskIdDraftChange"
                @keydown.enter.prevent="applyPendingTaskIdFilter"
              />
              <Button size="sm" variant="outline" :disabled="pendingLoading" @click="applyPendingTaskIdFilter">
                查任务
              </Button>
              <Button
                v-if="pendingTaskIdApplied || pendingTaskIdDraft || focusedPendingTaskId"
                size="sm"
                variant="ghost"
                :disabled="pendingLoading"
                @click="clearPendingTaskIdFilter"
              >
                查看全部
              </Button>
            </div>
            <div class="w-36 shrink-0">
              <GroupedSelectMenu
                :model-value="pendingChannelFilter"
                :options="pendingChannelOptions"
                selected-indicator="none"
                aria-label="待核验渠道筛选"
                :disabled="pendingLoading"
                @update:model-value="handlePendingChannelChange"
              />
            </div>
          </FilterToolbar>

          <p v-if="pendingTaskIdError" class="text-xs text-rose-600">
            {{ pendingTaskIdError }}
          </p>

          <div
            v-if="pendingConflictNotice"
            class="flex flex-wrap items-center justify-between gap-2 rounded-sm border-2 border-amber-500/70 bg-amber-500/12 px-3 py-2 text-xs text-foreground"
            role="alert"
            data-testid="pending-verifications-conflict"
          >
            <span>{{ pendingConflictNotice }}</span>
            <Button size="xs" variant="ghost" @click="pendingConflictNotice = ''">知道了</Button>
          </div>

          <PageLoadingState
            v-if="pendingLoading && pendingTasks.length === 0 && !pendingError"
            compact
            dashed
            title="正在读取待核验任务"
            description="检查是否存在断连挂起的图片执行记录或孤立防重事实..."
          />
          <div
            v-else-if="pendingError && pendingTasks.length === 0"
            class="rounded-sm border-2 border-[var(--bauhaus-red)] bg-[hsl(var(--tone-error-bg))] p-4"
            role="alert"
            data-testid="pending-verifications-error"
          >
            <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div class="space-y-1">
                <p class="text-sm font-bold text-[hsl(var(--tone-error-foreground))]">
                  待核验任务查询失败
                </p>
                <p class="text-xs leading-5 text-foreground">
                  {{ pendingError }}
                </p>
                <p class="text-[11px] leading-5 text-muted-foreground">
                  当前无法确认是否存在未落定请求，请先重新加载核对状态，避免盲目重复发起消耗额度的检测。
                </p>
              </div>
              <Button
                size="xs"
                variant="outline"
                root-class="shrink-0"
                :disabled="pendingLoading"
                data-testid="pending-verifications-retry"
                @click="loadPendingVerifications()"
              >
                {{ pendingLoading ? '加载中...' : '重新加载' }}
              </Button>
            </div>
          </div>
          <StateBlock
            v-else-if="pendingLoaded && pendingTasks.length === 0"
            compact
            dashed
            :title="focusedPendingTaskId || pendingTaskIdApplied ? '未找到对应的待核验记录' : '当前没有待人工核验任务'"
            :description="focusedPendingTaskId || pendingTaskIdApplied
              ? `任务 ${focusedPendingTaskId || pendingTaskIdApplied} 当前不在待核验列表中，可能已完成自动恢复、已在其他窗口处理或不存在。`
              : '所有已发出的图片生成与编辑请求均已明确落定状态。'"
          >
            <template v-if="focusedPendingTaskId || pendingTaskIdApplied" #actions>
              <Button size="xs" variant="outline" @click="clearPendingTaskIdFilter">
                查看全部待核验任务
              </Button>
            </template>
          </StateBlock>
          <div v-else class="space-y-2.5">
            <div
              v-if="pendingError"
              class="flex flex-wrap items-center justify-between gap-2 rounded-sm border border-[var(--bauhaus-red)] bg-[hsl(var(--tone-error-bg))] px-3 py-2 text-xs text-foreground"
              role="alert"
              data-testid="pending-verifications-error"
            >
              <span>刷新待核验列表失败（{{ pendingError }}），下方仍为上次读取结果。</span>
              <Button
                size="xs"
                variant="outline"
                :disabled="pendingLoading"
                data-testid="pending-verifications-retry"
                @click="loadPendingVerifications()"
              >
                {{ pendingLoading ? '加载中...' : '重新加载' }}
              </Button>
            </div>
            <article
              v-for="task in pendingTasks"
              :key="task.task_id"
              class="rounded-sm border-2 bg-card p-3.5 transition-colors"
              :class="isFocusedPendingTask(task.task_id)
                ? 'border-[var(--bauhaus-blue)] bg-[color-mix(in_srgb,var(--bauhaus-blue)_6%,hsl(var(--card)))]'
                : 'border-[var(--bauhaus-ink)]'"
            >
              <div class="flex flex-col gap-3 lg:flex-row lg:items-start lg:justify-between">
                <div class="min-w-0 space-y-1.5">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="font-mono text-xs font-bold text-foreground">{{ task.task_id }}</span>
                    <StateBadge
                      v-if="isFocusedPendingTask(task.task_id)"
                      tone="info"
                      size="xs"
                      shape="rounded"
                      :bordered="false"
                    >
                      当前定位任务
                    </StateBadge>
                    <StateBadge
                      v-if="task.source === 'dedup_fact'"
                      tone="warning"
                      size="xs"
                      shape="rounded"
                    >
                      仅保留核验依据
                    </StateBadge>
                    <MetaChip v-else size="xs" tone="muted">可见任务</MetaChip>
                    <ChannelBadge v-if="task.channel_id" :channel="task.channel_id" size="xs" force />
                    <MetaChip v-if="task.line_id" size="xs" tone="muted">{{ task.line_id }}</MetaChip>
                    <MetaChip size="xs">{{ task.operation === 'edit' ? '参考图编辑' : '文生图' }}</MetaChip>
                    <MetaChip v-if="task.model" size="xs" tone="muted">{{ task.model }}</MetaChip>
                    <StateBadge
                      v-if="task.recovery_state && task.recovery_state !== 'none'"
                      :tone="recoveryStateMeta(task.recovery_state).tone"
                      size="xs"
                      shape="rounded"
                      :bordered="false"
                    >
                      {{ recoveryStateMeta(task.recovery_state).label }}
                    </StateBadge>
                  </div>

                  <p class="text-xs text-muted-foreground">
                    来源：{{ callerKindLabel(task.caller_kind) }}<template v-if="task.caller_label">（{{ task.caller_label }}）</template>
                    <template v-if="task.account_alias"> · 账号：{{ task.account_alias }}</template>
                    · 张数：{{ task.succeeded_count }}/{{ task.requested_count }}
                    · 创建时间：{{ formatPendingTimestamp(task.created_at) }}
                    <span v-if="task.error_code"> · 错误码：<code class="font-mono text-foreground">{{ task.error_code }}</code></span>
                  </p>

                  <p v-if="task.recovery_reason_code" class="text-xs text-muted-foreground">
                    待核验原因：{{ recoveryReasonLabel(task.recovery_reason_code) }}
                    <code
                      v-if="recoveryReasonLabel(task.recovery_reason_code) !== task.recovery_reason_code"
                      class="ml-1 font-mono text-[11px] text-foreground"
                    >({{ task.recovery_reason_code }})</code>
                  </p>

                  <p
                    v-if="task.source === 'dedup_fact'"
                    class="rounded-sm border border-amber-500/40 bg-amber-500/10 px-2.5 py-1.5 text-[11px] leading-5 text-foreground"
                  >
                    仅保留核验依据（独立防重账本）：原可见任务历史可能已被覆盖恢复或清理；只读查看、确认失败或允许重试均不会创建可见成功记录或计入用量。
                  </p>

                  <p v-if="task.error_message" class="text-xs text-rose-600">
                    {{ task.error_message }}
                  </p>
                </div>

                <div class="flex flex-wrap items-center gap-2 shrink-0">
                  <Button
                    v-if="task.source !== 'dedup_fact'"
                    size="xs"
                    variant="ghost"
                    @click="openPendingTaskDetail(task.task_id)"
                  >
                    任务详情
                  </Button>
                  <Input
                    :model-value="resolveReasons[task.task_id] || ''"
                    placeholder="可选备注原因"
                    root-class="w-44 text-xs"
                    :disabled="isTaskResolveBusy(task.task_id)"
                    @update:model-value="(val) => { resolveReasons[task.task_id] = String(val) }"
                  />
                  <Button
                    size="xs"
                    variant="outline"
                    :disabled="isTaskResolveBusy(task.task_id) || !task.resolution_token"
                    :title="!task.resolution_token ? '缺少裁决令牌，请先刷新列表' : '明确闭合原任务为失败，不计入成功用量'"
                    @click="handleResolvePending(task, 'confirm_failed')"
                  >
                    {{ resolvingTaskId === task.task_id && resolvingAction === 'confirm_failed' ? '提交中...' : '确认失败' }}
                  </Button>
                  <Button
                    size="xs"
                    variant="primary"
                    :disabled="isTaskResolveBusy(task.task_id) || !task.resolution_token"
                    :title="!task.resolution_token ? '缺少裁决令牌，请先刷新列表' : '仅释放原幂等限制，不代替调用方重新提交'"
                    @click="handleResolvePending(task, 'allow_retry')"
                  >
                    {{ resolvingTaskId === task.task_id && resolvingAction === 'allow_retry' ? '提交中...' : '允许重试' }}
                  </Button>
                </div>
              </div>
            </article>
          </div>

          <ListPagination
            v-if="pendingTotal > 0"
            :page="pendingPage"
            :page-size="pendingPageSize"
            :total-count="pendingTotal"
            :page-size-options="pendingPageSizeOptions"
            unit="条待核验"
            :disabled="pendingLoading"
            @update:page="handlePendingPageChange"
            @update:page-size="handlePendingPageSizeChange"
          />
        </template>
      </PagePanel>
    </div>

    <ImageTaskDetailModal
      :open="Boolean(activeTaskDetailId)"
      :task-id="activeTaskDetailId"
      :hide-pending-action="true"
      @close="activeTaskDetailId = ''"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { Button, Checkbox, FormField, Input } from 'nanocat-ui'
import { getSessionEpoch, type ApiClientError } from '@/api/client'
import {
  diagnosticsApi,
  type DiagnosticImageResponse,
  type DiagnosticOperation,
  type DiagnosticPendingRecord,
  type PendingVerificationAction,
} from '@/api/diagnostics'
import {
  callerKindLabel,
  recoveryReasonLabel,
  recoveryStateMeta,
} from '@/api/imageTasks'
import type { ModelCatalogLine } from '@/api/models'
import { resolveGalleryFileUrl } from '@/api/gallery'
import ChannelBadge from '@/components/ai/ChannelBadge.vue'
import FilterToolbar from '@/components/ai/FilterToolbar.vue'
import FormSection from '@/components/ai/FormSection.vue'
import ListPagination from '@/components/ai/ListPagination.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import PagePanel from '@/components/ai/PagePanel.vue'
import PanelHeader from '@/components/ai/PanelHeader.vue'
import StateBadge from '@/components/ai/StateBadge.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import SurfaceBox from '@/components/ai/SurfaceBox.vue'
import ImageTaskDetailModal from '@/components/logs/ImageTaskDetailModal.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import { useChannels } from '@/composables/useChannels'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { createLatestRequestGuard, isRequestCanceledError } from '@/composables/useListRouteState'
import { useModelCatalog } from '@/composables/useModelCatalog'
import { useToast } from '@/composables/useToast'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'
import {
  buildChannelFilterOptions,
  channelOfModel,
  channelShortName,
  channelSupportsEdit,
  getChannel,
  lineOfModel,
  UNKNOWN_CHANNEL_ID,
} from '@/config/channels'
import {
  FALLBACK_CHATGPT_IMAGE_MODELS,
  FALLBACK_IGLY_IMAGE_MODELS,
  FALLBACK_VIVIFY_IMAGE_MODELS,
  groupImageModelsByChannel,
} from '@/config/modelCatalog'
import { downloadUrlAsFile } from '@/lib/downloads'
import { consumeOpsHandoff, isValidOpsTaskId } from '@/lib/opsHandoff'
import { useSettingsStore } from '@/stores/settings'

const route = useRoute()
const toast = useToast()
const confirmDialog = useConfirmDialog()
const settingsStore = useSettingsStore()
const { channels, enabledChannels, loadChannels } = useChannels()
const {
  catalog,
  catalogLines,
  imageModels,
  isLoading: catalogLoading,
  loadModelCatalog,
} = useModelCatalog(() => settingsStore.settings)

const selectedChannel = ref('chatgpt')
const selectedModel = ref('gpt-image-2.6')
const hasUserSelectedModel = ref(false)
const operation = ref<DiagnosticOperation>('generate')
const prompt = ref('')
const size = ref('')
const quality = ref('')
const confirmQuotaConsumption = ref(false)

const referenceInputRef = ref<HTMLInputElement | null>(null)
const maskInputRef = ref<HTMLInputElement | null>(null)
const referenceImageFile = ref<File | null>(null)
const referencePreviewUrl = ref('')
const maskImageFile = ref<File | null>(null)

const running = ref(false)
const lastResult = ref<DiagnosticImageResponse | null>(null)
const lastError = ref<{
  message: string
  code?: string
  errorType?: string
  status?: number
  retryAfterSecs?: number
} | null>(null)

const pendingSectionRef = ref<HTMLElement | null>(null)
const pendingRequestGuard = createLatestRequestGuard()
let isUnmounted = false
const pendingTasks = ref<DiagnosticPendingRecord[]>([])
const pendingTotal = ref(0)
const pendingPage = ref(1)
const pendingPageSize = ref(50)
const pendingAsOf = ref('')
const pendingPageSizeOptions = [20, 50, 100]
const pendingChannelFilter = ref<'all' | 'chatgpt' | 'vivify' | 'igly'>('all')
const pendingTaskIdDraft = ref('')
const pendingTaskIdApplied = ref('')
const pendingTaskIdError = ref('')
const focusedPendingTaskId = ref('')
const pendingConflictNotice = ref('')
const pendingLoading = ref(false)
const pendingLoaded = ref(false)
const pendingError = ref('')
const pendingPanelExpanded = ref(true)
const confirmingTaskId = ref('')
const resolvingTaskId = ref('')
const resolvingAction = ref<PendingVerificationAction | ''>('')
const activeTaskDetailId = ref('')
const resolveReasons = reactive<Record<string, string>>({})

const pendingChannelOptions = computed(() => {
  void channels.value
  return buildChannelFilterOptions({ allLabel: '全部渠道' })
})

const sizeOptions = [
  { label: '默认尺寸（自动）', value: '' },
  { label: '1024x1024（方图）', value: '1024x1024' },
  { label: '1536x1024（横构图）', value: '1536x1024' },
  { label: '1024x1536（竖构图）', value: '1024x1536' },
] as const

const qualityOptions = [
  { label: '默认质量（自动）', value: '' },
  { label: '高 (high)', value: 'high' },
  { label: '中 (medium)', value: 'medium' },
  { label: '低 (low)', value: 'low' },
] as const

const visibleLines = computed(() => catalogLines.value)

/** 渠道选项：从已启用渠道读取；若未拉取完则按注册表启用状态展示 */
const channelOptions = computed(() => {
  const active = enabledChannels.value.length ? enabledChannels.value : channels.value.filter((ch) => ch.enabled)
  return active.map((ch) => ({
    label: `${channelShortName(ch)} (${ch.capabilities.includes('edit') ? '文生图 + 编辑' : '仅文生图'})`,
    value: ch.id,
  }))
})

const selectedChannelLabel = computed(() => {
  const ch = getChannel(selectedChannel.value)
  return ch ? channelShortName(ch) : selectedChannel.value
})

const modelsByChannelMap = computed(() => {
  const configuredChatGptModel = String(settingsStore.settings?.image_model_name || '').trim()
  const grouped = groupImageModelsByChannel(imageModels.value, configuredChatGptModel)
  const chatgptFallback = configuredChatGptModel
    ? [configuredChatGptModel]
    : [...FALLBACK_CHATGPT_IMAGE_MODELS]
  return {
    chatgpt: grouped.chatgpt?.length ? grouped.chatgpt : chatgptFallback,
    vivify: grouped.vivify?.length ? grouped.vivify : [...FALLBACK_VIVIFY_IMAGE_MODELS],
    igly: grouped.igly?.length ? grouped.igly : [...FALLBACK_IGLY_IMAGE_MODELS],
  } as Record<string, string[]>
})

function findLinesForModel(channelId: string, modelId: string): ModelCatalogLine[] {
  const byMembership = catalogLines.value.filter(
    (item) => item.channel_id === channelId && (item.models || []).includes(modelId),
  )
  if (byMembership.length > 0) return byMembership
  const configuredChatGptModel = String(settingsStore.settings?.image_model_name || '').trim()
  const lid = lineOfModel(modelId, configuredChatGptModel)
  if (!lid) return []
  return catalogLines.value.filter(
    (item) => item.channel_id === channelId && item.line_id === lid,
  )
}

const modelOptionsForChannel = computed(() => {
  const cid = selectedChannel.value
  const fromLines = Array.from(
    new Set(
      catalogLines.value
        .filter((line) => line.channel_id === cid)
        .flatMap((line) => line.models || [])
        .filter(Boolean),
    ),
  )
  const merged = fromLines.length > 0
    ? fromLines
    : Array.from(new Set((modelsByChannelMap.value[cid] || []).filter(Boolean)))
  return merged.map((modelId) => {
    const matchingLines = findLinesForModel(cid, modelId)
    let statusSuffix = ''
    if (matchingLines.length === 1) {
      const lineMeta = matchingLines[0]
      statusSuffix = ` · ${formatLineBadgeId(lineMeta)} (${lineStatusLabel(lineMeta.status)})`
    } else if (matchingLines.length > 1) {
      statusSuffix = ` · ${matchingLines.map((lineMeta) => `${lineMeta.line_id}:${lineStatusLabel(lineMeta.status)}`).join(' / ')}`
    }
    return {
      label: `${modelId}${statusSuffix}`,
      value: modelId,
    }
  })
})

const supportsEditOnCurrentSelection = computed(() => {
  if (!channelSupportsEdit(selectedChannel.value)) return false
  const matchingLines = findLinesForModel(selectedChannel.value, selectedModel.value)
  if (matchingLines.length > 0) {
    return matchingLines.some((lineMeta) => lineMeta.supports_edit !== false)
  }
  return true
})

function syncDefaultFromRuntimeCatalog() {
  if (hasUserSelectedModel.value) return
  const runtimeFirstModel = catalog.value?.image_models?.[0]
    || catalogLines.value.find((line) => line.enabled && line.models.length > 0)?.models[0]
    || ''
  if (!runtimeFirstModel) return

  const lineOwner = catalogLines.value.find((line) => line.models.includes(runtimeFirstModel))?.channel_id
  const configuredChatGptModel = String(settingsStore.settings?.image_model_name || '').trim()
  const resolvedChannel = lineOwner || channelOfModel(runtimeFirstModel, configuredChatGptModel)
  if (
    resolvedChannel
    && resolvedChannel !== UNKNOWN_CHANNEL_ID
    && channelOptions.value.some((opt) => opt.value === resolvedChannel)
  ) {
    selectedChannel.value = resolvedChannel
  }
  selectedModel.value = runtimeFirstModel
}

watch([catalog, catalogLines, channelOptions], () => {
  syncDefaultFromRuntimeCatalog()
}, { immediate: true })

watch(supportsEditOnCurrentSelection, (allowed) => {
  if (!allowed && operation.value === 'edit') {
    operation.value = 'generate'
  }
})

watch(channelOptions, (opts) => {
  if (opts.length > 0 && !opts.some((opt) => opt.value === selectedChannel.value)) {
    selectedChannel.value = opts[0].value
    if (!channelSupportsEdit(opts[0].value) && operation.value === 'edit') {
      operation.value = 'generate'
    }
  }
}, { immediate: true })

watch(modelOptionsForChannel, (opts) => {
  if (opts.length > 0 && !opts.some((opt) => opt.value === selectedModel.value)) {
    selectedModel.value = opts[0].value
  }
}, { immediate: true })

const canSubmit = computed(() => {
  if (running.value) return false
  if (!selectedChannel.value || !selectedModel.value) return false
  if (!prompt.value.trim()) return false
  if (!confirmQuotaConsumption.value) return false
  if (operation.value === 'edit') {
    if (!supportsEditOnCurrentSelection.value || !referenceImageFile.value) return false
  }
  return true
})

const firstResultItem = computed(() => lastResult.value?.data?.[0] || null)

const resultImageUrl = computed(() => {
  const item = firstResultItem.value
  if (!item) return ''
  if (item.b64_json) {
    return item.b64_json.startsWith('data:') ? item.b64_json : `data:image/png;base64,${item.b64_json}`
  }
  const savedRel = String(lastResult.value?.saved_rels?.[0] || '').trim().replace(/^\/+/, '')
  const encodedRel = savedRel ? savedRel.split('/').map((seg) => encodeURIComponent(seg)).join('/') : ''
  const fallbackLogicalPath = encodedRel ? `/images/${encodedRel}` : undefined
  if (item.url || fallbackLogicalPath) {
    return resolveGalleryFileUrl(item.url || '', { fallbackLogicalPath })
  }
  return ''
})

function formatLineBadgeId(line: Pick<ModelCatalogLine, 'channel_id' | 'line_id'>): string {
  const cid = String(line.channel_id || '').trim()
  const lid = String(line.line_id || '').trim()
  if (!cid) return lid
  if (!lid || cid === lid) return cid
  return `${cid}:${lid}`
}

function formatPendingTimestamp(value: number | string | undefined): string {
  if (value === undefined || value === null || value === '') return '-'
  const num = Number(value)
  if (Number.isFinite(num) && num > 0) {
    const ms = num < 1e12 ? num * 1000 : num
    const parsed = new Date(ms)
    if (!Number.isNaN(parsed.getTime())) {
      return new Intl.DateTimeFormat('zh-CN', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
      }).format(parsed)
    }
  }
  const raw = String(value).trim()
  return raw || '-'
}

function isModelInLine(modelId: string, line: ModelCatalogLine): boolean {
  if (Array.isArray(line.models) && line.models.includes(modelId)) return true
  return lineOfModel(modelId) === line.line_id
}

function lineStatusLabel(status: string): string {
  switch (status) {
    case 'ready': return '就绪'
    case 'unconfigured': return '未录账号'
    case 'unavailable': return '无可用号'
    case 'disabled': return '渠道已停用'
    default: return status || '未知'
  }
}

function lineStatusTone(status: string): 'success' | 'warning' | 'danger' | 'muted' {
  switch (status) {
    case 'ready': return 'success'
    case 'unconfigured': return 'warning'
    case 'unavailable': return 'danger'
    default: return 'muted'
  }
}

function selectLineQuick(line: ModelCatalogLine) {
  if (channelOptions.value.some((opt) => opt.value === line.channel_id)) {
    hasUserSelectedModel.value = true
    selectedChannel.value = line.channel_id
    if (line.models?.length) {
      selectedModel.value = line.models[0]
    }
    if (!line.supports_edit && operation.value === 'edit') {
      operation.value = 'generate'
    }
  } else {
    toast.warning(`渠道 ${line.channel_id} 当前未启用，请先在系统设置中开启。`)
  }
}

function handleChannelChange(nextValue: string | number) {
  const cid = String(nextValue || '').trim()
  if (!cid) return
  hasUserSelectedModel.value = true
  selectedChannel.value = cid
  if (!channelSupportsEdit(cid) && operation.value === 'edit') {
    operation.value = 'generate'
  }
}

function handleModelChange(nextValue: string | number) {
  const model = String(nextValue || '').trim()
  if (!model) return
  hasUserSelectedModel.value = true
  selectedModel.value = model
}

function setOperation(mode: DiagnosticOperation) {
  if (mode === 'edit' && !supportsEditOnCurrentSelection.value) return
  operation.value = mode
}

function revokeReferencePreview() {
  if (referencePreviewUrl.value) {
    URL.revokeObjectURL(referencePreviewUrl.value)
    referencePreviewUrl.value = ''
  }
}

function openReferencePicker() {
  if (!referenceInputRef.value || running.value) return
  referenceInputRef.value.value = ''
  referenceInputRef.value.click()
}

function onReferenceFileChange(event: Event) {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0] || null
  revokeReferencePreview()
  referenceImageFile.value = file
  if (file) {
    referencePreviewUrl.value = URL.createObjectURL(file)
  }
}

function clearReferenceImage() {
  revokeReferencePreview()
  referenceImageFile.value = null
}

function openMaskPicker() {
  if (!maskInputRef.value || running.value) return
  maskInputRef.value.value = ''
  maskInputRef.value.click()
}

function onMaskFileChange(event: Event) {
  const input = event.target as HTMLInputElement | null
  maskImageFile.value = input?.files?.[0] || null
}

function clearMaskImage() {
  maskImageFile.value = null
}

function formatFileBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

function formatElapsed(ms: number | undefined): string {
  const value = Number(ms || 0)
  if (!Number.isFinite(value) || value <= 0) return '0 ms'
  if (value < 1000) return `${Math.round(value)} ms`
  return `${(value / 1000).toFixed(2)} s (${Math.round(value)} ms)`
}

function proxySourceText(source: string | undefined): string {
  const raw = String(source || '').trim()
  if (!raw || raw === 'direct') return 'direct（直连）'
  return raw
}

function clearResult() {
  lastResult.value = null
  lastError.value = null
}

async function submitDiagnosticCheck() {
  if (!canSubmit.value || isUnmounted) return

  running.value = true
  lastError.value = null
  lastResult.value = null

  try {
    const res = await diagnosticsApi.runImageCheck({
      channel_id: selectedChannel.value,
      model: selectedModel.value,
      operation: operation.value,
      prompt: prompt.value.trim(),
      size: size.value || undefined,
      quality: quality.value || undefined,
      confirm_quota_consumption: true,
      images: operation.value === 'edit' && referenceImageFile.value ? [referenceImageFile.value] : undefined,
      mask: operation.value === 'edit' ? maskImageFile.value : null,
    })
    if (isUnmounted) return
    lastResult.value = res
    toast.success(`单图检测完成（${res.line_id || res.channel_id} · ${res.elapsed_ms ?? 0} ms）`)
  } catch (err: unknown) {
    if (isUnmounted) return
    const diagErr = err as ApiClientError
    lastError.value = {
      message: diagErr?.message || '单图检测执行失败',
      code: diagErr?.code,
      errorType: diagErr?.errorType,
      status: diagErr?.status,
      retryAfterSecs: diagErr?.retryAfterSecs,
    }
    toast.error(lastError.value.message)
    void loadPendingVerifications()
  } finally {
    if (!isUnmounted) {
      running.value = false
    }
  }
}

function openResultInNewTab() {
  if (!resultImageUrl.value || resultImageUrl.value.startsWith('data:')) return
  window.open(resultImageUrl.value, '_blank', 'noopener,noreferrer')
}

async function downloadResultImage() {
  const url = resultImageUrl.value
  if (!url) return
  const filename = `diag-${lastResult.value?.channel_id || 'image'}-${Date.now()}.png`
  if (url.startsWith('data:')) {
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = filename
    document.body.appendChild(anchor)
    anchor.click()
    document.body.removeChild(anchor)
    return
  }
  try {
    await downloadUrlAsFile(url, filename)
  } catch (error: any) {
    toast.error(error?.message || '下载检测结果图片失败')
  }
}

function isFocusedPendingTask(taskId: string): boolean {
  return Boolean(focusedPendingTaskId.value && focusedPendingTaskId.value === taskId)
}

function isTaskResolveBusy(taskId: string): boolean {
  return resolvingTaskId.value === taskId || confirmingTaskId.value === taskId
}

function openPendingTaskDetail(taskId: string) {
  if (!isValidOpsTaskId(taskId)) return
  activeTaskDetailId.value = taskId
}

function handlePendingTaskIdDraftChange(value: string | number) {
  pendingTaskIdDraft.value = String(value ?? '')
  pendingTaskIdError.value = ''
}

async function applyPendingTaskIdFilter() {
  const trimmed = pendingTaskIdDraft.value.trim()
  if (!trimmed) {
    await clearPendingTaskIdFilter()
    return
  }
  if (!isValidOpsTaskId(trimmed)) {
    pendingTaskIdError.value = '任务号仅允许 1–128 位字母、数字与 _ . : -，不允许斜杠、空格或转义符。'
    return
  }
  pendingTaskIdError.value = ''
  pendingTaskIdApplied.value = trimmed
  focusedPendingTaskId.value = trimmed
  pendingPage.value = 1
  await loadPendingVerifications({ page: 1 })
}

async function clearPendingTaskIdFilter() {
  pendingTaskIdDraft.value = ''
  pendingTaskIdApplied.value = ''
  pendingTaskIdError.value = ''
  focusedPendingTaskId.value = ''
  pendingConflictNotice.value = ''
  pendingPage.value = 1
  await loadPendingVerifications({ page: 1 })
}

function handlePendingChannelChange(value: string | string[]) {
  const raw = Array.isArray(value) ? String(value[0] ?? '') : String(value ?? '')
  const lower = raw.trim().toLowerCase()
  const next = lower === 'chatgpt' || lower === 'vivify' || lower === 'igly' ? lower : 'all'
  if (pendingChannelFilter.value === next) return
  pendingChannelFilter.value = next
  pendingPage.value = 1
  void loadPendingVerifications({ page: 1 })
}

function handlePendingPageChange(nextPage: number) {
  const safe = Math.max(1, Math.trunc(Number(nextPage) || 1))
  if (safe === pendingPage.value) return
  pendingPage.value = safe
  void loadPendingVerifications({ page: safe })
}

function handlePendingPageSizeChange(nextSize: number) {
  const safe = Math.trunc(Number(nextSize))
  if (!pendingPageSizeOptions.includes(safe)) return
  pendingPageSize.value = safe
  pendingPage.value = 1
  void loadPendingVerifications({ page: 1, pageSize: safe })
}

async function loadPendingVerifications(options?: {
  page?: number
  pageSize?: number
  _isPageFallback?: boolean
}) {
  if (isUnmounted) return
  const targetPage = options?.page ?? pendingPage.value
  const targetPageSize = options?.pageSize ?? pendingPageSize.value
  const handle = pendingRequestGuard.begin()
  pendingLoading.value = true
  pendingError.value = ''
  try {
    const res = await diagnosticsApi.listPendingVerifications(
      {
        task_id: pendingTaskIdApplied.value || undefined,
        channel: pendingChannelFilter.value !== 'all' ? pendingChannelFilter.value : undefined,
        page: targetPage,
        page_size: targetPageSize,
      },
      { signal: handle.signal },
    )
    if (isUnmounted || !handle.isCurrent()) return
    const items = Array.isArray(res.items) ? res.items : []
    const effectivePageSize = Math.max(1, Number(res.page_size) || targetPageSize)
    const maxPage = Math.max(1, Math.ceil(res.total / effectivePageSize))
    // 第 >1 页裁决末条或并发删除导致当前页为空且总条数 > 0 时，自动回退末页并最多补查一次
    if (
      res.total > 0
      && items.length === 0
      && res.page > maxPage
      && !options?._isPageFallback
    ) {
      pendingPage.value = maxPage
      pendingPageSize.value = effectivePageSize
      pendingTotal.value = res.total
      await loadPendingVerifications({
        page: maxPage,
        pageSize: effectivePageSize,
        _isPageFallback: true,
      })
      return
    }
    pendingTasks.value = items
    pendingTotal.value = res.total
    pendingPage.value = res.page
    pendingPageSize.value = effectivePageSize
    pendingAsOf.value = res.as_of
    pendingLoaded.value = true
  } catch (err: unknown) {
    if (isUnmounted || !handle.isCurrent() || handle.signal.aborted || isRequestCanceledError(err)) return
    const apiErr = err as ApiClientError | Error | undefined
    pendingError.value = String(apiErr?.message || '').trim() || '读取待人工核验任务列表失败，请稍后重试。'
  } finally {
    if (!isUnmounted && handle.isCurrent()) {
      pendingLoading.value = false
    }
  }
}

async function handleResolvePending(
  task: DiagnosticPendingRecord,
  action: PendingVerificationAction,
) {
  // 提交中与弹窗确认期间加防连点锁，严禁并发重放
  if (isUnmounted || isTaskResolveBusy(task.task_id) || resolvingTaskId.value) return
  const resolutionToken = String(task.resolution_token || '').trim()
  if (!resolutionToken) {
    toast.warning('当前记录缺少有效裁决令牌，正在为您刷新最新状态。')
    await loadPendingVerifications()
    return
  }

  const actionTitle = action === 'confirm_failed' ? '确认任务失败' : '允许重试'
  const orphanHint = task.source === 'dedup_fact'
    ? '\n注意：该记录仅保留防重核验依据，裁决后不会创建可见成功记录或计入用量。'
    : ''
  const actionDesc = action === 'confirm_failed'
    ? `确认将挂起任务 ${task.task_id} 裁决为最终失败吗？裁决后原任务将闭合为 failed，不计入成功用量。${orphanHint}`
    : `确认已核实上游未出图，仅释放挂起任务 ${task.task_id} 的原幂等限制以允许调用方重新提交吗？（系统不会代替调用方重新发起生图请求）${orphanHint}`

  confirmingTaskId.value = task.task_id
  let ok = false
  try {
    ok = await confirmDialog.ask({
      title: actionTitle,
      message: actionDesc,
      confirmText: actionTitle,
      cancelText: '取消',
    })
  } finally {
    if (!isUnmounted && confirmingTaskId.value === task.task_id) {
      confirmingTaskId.value = ''
    }
  }
  if (isUnmounted || !ok) return

  resolvingTaskId.value = task.task_id
  resolvingAction.value = action
  pendingConflictNotice.value = ''
  try {
    const reason = (resolveReasons[task.task_id] || '').trim()
    await diagnosticsApi.resolvePendingVerification(task.task_id, {
      action,
      resolution_token: resolutionToken,
      ...(reason ? { reason } : {}),
    })
    if (isUnmounted) return
    delete resolveReasons[task.task_id]
    toast.success(`任务 ${task.task_id} 已处理（${actionTitle}）`)
    await loadPendingVerifications()
  } catch (err: unknown) {
    if (isUnmounted) return
    const apiErr = err as ApiClientError | undefined
    if (
      apiErr?.status === 409
      || apiErr?.code === 'stale_resolution_token'
      || apiErr?.code === 'task_state_conflict'
    ) {
      // 409 冲突绝不自动重放：刷新最新状态并明确反馈
      pendingConflictNotice.value = `任务 ${task.task_id} 的状态已变化或裁决条件已过期（409 冲突），未执行覆盖写入；已自动刷新最新待核验记录，请核实后再操作。`
      toast.warning(pendingConflictNotice.value, '状态冲突')
      await loadPendingVerifications()
      return
    }
    if (apiErr?.status === 404) {
      pendingConflictNotice.value = `任务 ${task.task_id} 已不存在或已被处理，已为您刷新最新列表。`
      toast.info(pendingConflictNotice.value)
      await loadPendingVerifications()
      return
    }
    toast.error(apiErr?.message || '处理待核验任务失败')
  } finally {
    if (!isUnmounted) {
      resolvingTaskId.value = ''
      resolvingAction.value = ''
    }
  }
}

function consumePendingHandoffIfAny(): boolean {
  if (route.name !== 'debug') return false
  const handoff = consumeOpsHandoff('pending_task', getSessionEpoch())
  if (!handoff) return false
  pendingPanelExpanded.value = true
  pendingTaskIdDraft.value = handoff.taskId
  pendingTaskIdApplied.value = handoff.taskId
  pendingTaskIdError.value = ''
  focusedPendingTaskId.value = handoff.taskId
  pendingChannelFilter.value = 'all'
  pendingPage.value = 1
  pendingConflictNotice.value = ''
  void nextTick(() => {
    pendingSectionRef.value?.scrollIntoView?.({ behavior: 'smooth', block: 'start' })
  })
  return true
}

async function refreshCatalogAndChannels() {
  await Promise.all([
    loadChannels(true),
    loadModelCatalog(true),
    loadPendingVerifications(),
  ])
}

watch(
  () => route.fullPath,
  () => {
    if (consumePendingHandoffIfAny()) {
      void loadPendingVerifications({ page: 1 })
    }
  },
)

const removeForcedCleanup = onForcedSessionCleanup(() => {
  pendingRequestGuard.cancel()
  pendingLoading.value = false
  activeTaskDetailId.value = ''
  focusedPendingTaskId.value = ''
  pendingConflictNotice.value = ''
  confirmingTaskId.value = ''
  resolvingTaskId.value = ''
  resolvingAction.value = ''
})

onMounted(async () => {
  if (!settingsStore.settings && !settingsStore.isLoading) {
    void settingsStore.loadSettings()
  }
  consumePendingHandoffIfAny()
  await refreshCatalogAndChannels()
})

onBeforeUnmount(() => {
  isUnmounted = true
  removeForcedCleanup()
  pendingRequestGuard.cancel()
  revokeReferencePreview()
})
</script>

<style scoped>
.diag-line-card {
  padding: 10px 12px;
  border: 2px solid var(--bauhaus-line-soft, hsl(var(--border)));
  border-radius: var(--radius);
  background: hsl(var(--card));
  transition: border-color 0.14s ease, box-shadow 0.14s ease, transform 0.12s ease;
}

.diag-line-card:hover:not(:disabled) {
  border-color: var(--bauhaus-ink, #2d2d2d);
  transform: translate(-1px, -1px);
  box-shadow: var(--shadow-hard-sm, 2px 2px 0 0 var(--bauhaus-ink, #2d2d2d));
}

.diag-line-card--active {
  border-color: var(--bauhaus-blue, #2d5da1);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 7%, hsl(var(--card)));
  box-shadow: 2px 2px 0 0 var(--bauhaus-blue, #2d5da1);
}

.diag-mode-btn {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 2px;
  padding: 10px 12px;
  border: 2px solid var(--bauhaus-line-soft, hsl(var(--border)));
  border-radius: var(--radius);
  background: hsl(var(--card));
  text-align: left;
  font-size: 13px;
  color: hsl(var(--foreground));
  transition: border-color 0.14s ease, background 0.14s ease;
}

.diag-mode-btn--active {
  border-color: var(--bauhaus-ink, #2d2d2d);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 10%, hsl(var(--card)));
  box-shadow: var(--shadow-hard-sm, 2px 2px 0 0 var(--bauhaus-ink, #2d2d2d));
}

.diag-mode-btn--disabled {
  opacity: 0.55;
  cursor: not-allowed;
}

.diag-upload-box {
  padding: 10px 12px;
  border: 1.5px dashed var(--bauhaus-line-soft, hsl(var(--border)));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.22);
}

.diag-confirm-box {
  padding: 12px 14px;
  border: 2px solid var(--bauhaus-ink, #2d2d2d);
  border-radius: var(--radius);
  background: color-mix(in srgb, var(--bauhaus-postit, #fff9c4) 38%, hsl(var(--card)));
}

html[data-theme='dark'] .diag-confirm-box {
  border-color: hsl(var(--border));
  background: hsl(var(--muted) / 0.35);
}

.diag-result-pane {
  padding: 16px;
  border: 2px solid var(--bauhaus-ink, #2d2d2d);
  border-radius: var(--radius);
  background: hsl(var(--card));
  box-shadow: var(--shadow-hard-sm, 2px 2px 0 0 var(--bauhaus-ink, #2d2d2d));
}

html[data-theme='dark'] .diag-result-pane {
  border-color: hsl(var(--border));
  box-shadow: var(--shadow-hard-soft);
}

.diag-preview-frame {
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
  min-height: 16rem;
  max-height: 26rem;
  border: 1.5px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.25);
}

.diag-preview-img {
  max-height: 25.5rem;
  width: auto;
  max-width: 100%;
  object-fit: contain;
}

.diag-meta-card {
  min-width: 0;
  padding: 8px 10px;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.24);
}

.diag-meta-card__label {
  display: block;
  font-size: 10px;
  font-weight: 600;
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: hsl(var(--muted-foreground));
}

.diag-meta-card__value {
  display: block;
  margin-top: 3px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
  color: hsl(var(--foreground));
}
</style>
