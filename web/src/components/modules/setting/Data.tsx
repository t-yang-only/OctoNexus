import { useMemo, useRef, useState } from 'react';
import { useTranslations } from 'use-intl';
import { AlertTriangle, Database, Download, FileArchive, Upload } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { useExportDB, useImportDB } from '@/api/setting';

// isZipFile 判断用户是否误选了 ZIP 归档；ZIP 仅供留存，不能导入恢复。
function isZipFile(file: File): boolean {
    const name = file.name.toLowerCase();
    return name.endsWith('.zip') || file.type === 'application/zip' || file.type === 'application/x-zip-compressed';
}

// isJsonBackup 校验选的确实是 JSON 备份；部分系统不提供 MIME，故同时接受 .json 扩展名。
function isJsonBackup(file: File): boolean {
    const name = file.name.toLowerCase();
    return name.endsWith('.json') || file.type === 'application/json' || file.type === 'text/json';
}

// SettingData 提供备份导出（JSON 配置 / 含日志 ZIP 归档）与 JSON 配置导入。
export function SettingData() {
    const t = useTranslations('setting');

    // 两个导出按钮各用独立 mutation，待导出状态互不干扰。
    const exportJson = useExportDB();
    const exportArchive = useExportDB();
    const importDB = useImportDB();

    const [includeStats, setIncludeStats] = useState(true);
    const [file, setFile] = useState<File | null>(null);
    const fileInputRef = useRef<HTMLInputElement | null>(null);

    const rowsAffected = importDB.data?.rows_affected ?? null;
    const rowsAffectedList = useMemo(() => {
        if (!rowsAffected) return [];
        return Object.entries(rowsAffected)
            .sort(([a], [b]) => a.localeCompare(b))
            .map(([table, count]) => ({ table, count }));
    }, [rowsAffected]);

    const resetFileInput = () => {
        if (fileInputRef.current) fileInputRef.current.value = '';
        setFile(null);
    };

    const onPickFile = (next: File | null) => {
        setFile(next);
        if (next) importDB.reset();
    };

    const onExportJson = async () => {
        try {
            await exportJson.mutateAsync({
                format: 'json',
                include_logs: false,
                include_stats: includeStats,
            });
            toast.success(t('backup.export.success'));
        } catch (e) {
            toast.error(e instanceof Error && e.message ? e.message : t('backup.export.failed'));
        }
    };

    const onExportArchive = async () => {
        try {
            await exportArchive.mutateAsync({
                format: 'zip',
                include_logs: true,
                include_stats: includeStats,
            });
            toast.success(t('backup.export.success'));
        } catch (e) {
            toast.error(e instanceof Error && e.message ? e.message : t('backup.export.failed'));
        }
    };

    const onImport = async () => {
        if (!file) {
            toast.error(t('backup.import.noFile'));
            return;
        }
        // accept 属性只约束选择器默认过滤，仍可手动选任意文件，导入前再校验一次。
        if (isZipFile(file)) {
            toast.error(t('backup.import.zipUnsupported'));
            resetFileInput();
            return;
        }
        if (!isJsonBackup(file)) {
            toast.error(t('backup.import.invalidFileType'));
            resetFileInput();
            return;
        }
        try {
            await importDB.mutateAsync(file);
            toast.success(t('backup.import.success'));
            resetFileInput();
        } catch (e) {
            toast.error(e instanceof Error && e.message ? e.message : t('backup.import.failed'));
        }
    };

    return (
        <div className="rounded-3xl border border-border bg-card p-6 space-y-5">
            <h2 className="flex items-center gap-2.5 text-lg font-bold tracking-tight text-card-foreground">
                <span className="flex size-8 items-center justify-center rounded-xl bg-cyan-500/12 text-cyan-500 ring-1 ring-cyan-500/20 dark:text-cyan-400">
                    <Database className="size-4" />
                </span>
                {t('data.title')}
            </h2>

            {/* 导出 */}
            <div className="space-y-3">
                <div className="text-sm font-semibold text-card-foreground">{t('backup.export.title')}</div>

                <div className="flex items-center justify-between gap-4 rounded-xl border border-border/60 bg-muted/30 px-3 py-2.5">
                    <div className="min-w-0">
                        <div className="text-sm font-medium">{t('backup.export.includeStats')}</div>
                        <div className="text-xs text-muted-foreground">{t('backup.export.includeStatsHint')}</div>
                    </div>
                    <Switch
                        checked={includeStats}
                        onCheckedChange={setIncludeStats}
                        aria-label={t('backup.export.includeStats')}
                    />
                </div>

                {/* JSON 配置备份：可重新导入恢复 */}
                <Button
                    type="button"
                    variant="outline"
                    className="w-full rounded-xl"
                    onClick={onExportJson}
                    disabled={exportJson.isPending}
                >
                    <Download className="size-4" />
                    {exportJson.isPending ? t('backup.export.exporting') : t('backup.export.button')}
                </Button>
                <p className="text-xs text-muted-foreground">{t('backup.export.jsonHint')}</p>

                {/* 含日志归档：数据量大，ZIP 流式写入，仅供留存，无法导入恢复 */}
                <Button
                    type="button"
                    variant="outline"
                    className="w-full rounded-xl"
                    onClick={onExportArchive}
                    disabled={exportArchive.isPending}
                >
                    <FileArchive className="size-4" />
                    {exportArchive.isPending ? t('backup.export.exporting') : t('backup.export.withLogsButton')}
                </Button>
                <p className="flex items-start gap-1.5 text-xs text-muted-foreground">
                    <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-destructive" />
                    {t('backup.export.withLogsWarning')}
                </p>
            </div>

            <div className="h-px bg-border" />

            {/* 导入 */}
            <div className="space-y-3">
                <div className="text-sm font-semibold text-card-foreground">{t('backup.import.title')}</div>
                <p className="text-xs text-muted-foreground">{t('backup.import.hint')}</p>

                <Input
                    ref={fileInputRef}
                    type="file"
                    accept="application/json,.json"
                    onChange={(e) => onPickFile(e.target.files?.[0] ?? null)}
                    className="rounded-xl"
                />

                <Button
                    type="button"
                    variant="destructive"
                    className="w-full rounded-xl"
                    onClick={onImport}
                    disabled={importDB.isPending}
                >
                    <Upload className="size-4" />
                    {importDB.isPending ? t('backup.import.importing') : t('backup.import.button')}
                </Button>

                {rowsAffectedList.length > 0 && (
                    <div className="space-y-2 rounded-xl border border-border/60 p-3">
                        <div className="text-xs font-semibold text-card-foreground">{t('backup.import.result')}</div>
                        <div className="max-h-48 overflow-y-auto">
                            <table className="w-full text-xs">
                                <thead>
                                    <tr className="text-muted-foreground">
                                        <th className="pb-1 text-left font-medium">{t('backup.import.table')}</th>
                                        <th className="pb-1 text-right font-medium">{t('backup.import.rows')}</th>
                                    </tr>
                                </thead>
                                <tbody>
                                    {rowsAffectedList.map((item) => (
                                        <tr key={item.table} className="text-muted-foreground">
                                            <td className="truncate py-0.5 pr-2">{item.table}</td>
                                            <td className="py-0.5 text-right tabular-nums">{item.count}</td>
                                        </tr>
                                    ))}
                                </tbody>
                            </table>
                        </div>
                    </div>
                )}
            </div>
        </div>
    );
}
