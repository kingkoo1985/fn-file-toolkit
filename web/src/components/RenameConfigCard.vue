<script setup lang="ts">
import { useRename } from "@/composables/useRename";

const { renameTemplate, dirExts, selectedExts, previewLoading, previewRename, clearPreview } = useRename();
</script>

<template>
    <el-card class="config-card" style="margin-bottom: 12px;">
        <el-tabs v-model="renameTemplate.mode" type="card" @tab-change="clearPreview()">
            <el-tab-pane label="批量命名" name="series">
                <div style="display: flex; flex-wrap: wrap; gap: 15px; align-items: flex-start; padding: 10px 0;">
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>名称</span>
                        <el-input v-model="renameTemplate.series_name" placeholder="如：归队" style="width: 150px;"></el-input>
                    </div>
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>季</span>
                        <el-input-number v-model="renameTemplate.season" :min="1" :max="99" controls-position="right" style="width: 90px;"></el-input-number>
                    </div>
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>格式</span>
                        <el-select v-model="renameTemplate.pattern" style="width: 190px;">
                            <el-option label="名称.S01E001.mp4" value="{series_name}.S{season:02d}E{episode:03d}.{ext}"></el-option>
                            <el-option label="名称 第001集.mp4" value="{series_name} 第{episode:03d}集.{ext}"></el-option>
                            <el-option label="名称.E001.mp4" value="{series_name}.E{episode:03d}.{ext}"></el-option>
                            <el-option label="名称[001].mp4" value="{series_name}[{episode:03d}].{ext}"></el-option>
                            <el-option label="自定义..." value="custom"></el-option>
                        </el-select>
                    </div>
                    <div v-if="renameTemplate.pattern === 'custom'" style="flex-basis: 100%; display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
                        <span>模板</span>
                        <el-input v-model="renameTemplate.customPattern" placeholder="如 {series_name}.S{season:02d}E{episode:03d}.{ext}" style="flex: 1; min-width: 180px; max-width: 560px;"></el-input>
                    </div>
                    <el-alert v-if="renameTemplate.pattern === 'custom'" type="info" show-icon :closable="false" style="flex-basis: 100%; margin-top: 4px;">
                        <template #title>模板里可以使用这些变量</template>
                        <div style="line-height: 2;">
                            {series_name}：剧集名称<br />
                            {season:02d}：季数，不足两位在前面补零（如 01）<br />
                            {episode:03d}：集数或序号，不足三位在前面补零（如 001）<br />
                            {ext}：扩展名（如 mp4）
                        </div>
                    </el-alert>
                    <el-checkbox v-model="renameTemplate.auto_detect">智能识别序号</el-checkbox>
                    <div v-if="!renameTemplate.auto_detect" style="display: flex; align-items: center; gap: 8px;">
                        <span>起始序号</span>
                        <el-input-number v-model="renameTemplate.start_episode" :min="1" :max="9999" controls-position="right" style="width: 100px;"></el-input-number>
                    </div>
                    <div style="flex-basis: 100%; display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
                        <el-tooltip content="这里会列出目录里实际有的文件类型（点过一次「预览效果」后才会显示）；勾选后只处理勾选的类型，不选就处理全部文件" placement="top">
                            <span>扩展名</span>
                        </el-tooltip>
                        <el-select v-model="selectedExts" multiple collapse-tags collapse-tags-tooltip clearable placeholder="不选就是全部文件" style="min-width: 200px; max-width: 560px;" @change="clearPreview()">
                            <el-option v-for="e in dirExts" :key="e" :label="'.' + e" :value="e"></el-option>
                        </el-select>
                        <span v-if="dirExts.length === 0" style="color: #909399; font-size: 13px;">点「预览效果」后可按扩展名筛选</span>
                    </div>
                </div>
            </el-tab-pane>

            <el-tab-pane label="文字替换" name="replace">
                <div style="display: flex; flex-wrap: wrap; gap: 15px; align-items: center; padding: 10px 0;">
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>查找</span>
                        <el-input v-model="renameTemplate.replace_from" placeholder="要删除的内容" style="width: 160px;"></el-input>
                    </div>
                    <span>→</span>
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>替换</span>
                        <el-input v-model="renameTemplate.replace_to" placeholder="留空则删除" style="width: 160px;"></el-input>
                    </div>
                </div>
            </el-tab-pane>

            <el-tab-pane label="添加前后缀" name="custom">
                <div style="display: flex; flex-wrap: wrap; gap: 15px; align-items: center; padding: 10px 0;">
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>前缀</span>
                        <el-input v-model="renameTemplate.prefix" placeholder="文件名前添加" style="width: 130px;"></el-input>
                    </div>
                    <div style="display: flex; align-items: center; gap: 8px;">
                        <span>后缀</span>
                        <el-input v-model="renameTemplate.suffix" placeholder="扩展名前添加" style="width: 130px;"></el-input>
                    </div>
                    <el-checkbox v-model="renameTemplate.numbering">添加序号</el-checkbox>
                    <template v-if="renameTemplate.numbering">
                        <div style="display: flex; align-items: center; gap: 8px;">
                            <span>位置</span>
                            <el-select v-model="renameTemplate.numbering_position" style="width: 90px;">
                                <el-option label="前" value="prefix"></el-option>
                                <el-option label="后" value="suffix"></el-option>
                            </el-select>
                        </div>
                        <div style="display: flex; align-items: center; gap: 8px;">
                            <span>起始</span>
                            <el-input-number v-model="renameTemplate.numbering_start" :min="0" :max="9999" controls-position="right" style="width: 95px;"></el-input-number>
                        </div>
                        <div style="display: flex; align-items: center; gap: 8px;">
                            <span>位数</span>
                            <el-input-number v-model="renameTemplate.numbering_digits" :min="1" :max="5" controls-position="right" style="width: 85px;"></el-input-number>
                        </div>
                    </template>
                </div>
            </el-tab-pane>
        </el-tabs>

        <div style="margin-top: 10px; padding-top: 10px; border-top: 1px solid #eee;">
            <el-button type="primary" :loading="previewLoading" @click="previewRename()">预览效果</el-button>
        </div>
    </el-card>
</template>
