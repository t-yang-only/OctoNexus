import { useId, useRef, useState, type DragEvent, type FormEvent } from 'react';
import { useTranslations } from 'use-intl';
import { FileJson, Loader2, TriangleAlert, Upload, X } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import {
    useImportAllAPIHub,
    useImportMetAPI,
    type AllAPIHubImportResult,
    type MetAPIImportResult,
} from '@/api/site';
import { Modal } from './Modal';
import { translateSiteMessage } from './site-message';
import { getErrorMessage } from './site-utils';

type ImportSource = 'all-api-hub' | 'metapi';
type ImportResult = AllAPIHubImportResult | MetAPIImportResult;

function isMetAPIResult(result: ImportResult): result is MetAPIImportResult {
    return 'imported_tokens' in result;
}

function ImportMetric({ label, value }: { label: string; value: number }) {
    return (
        <div className="rounded-2xl border border-border/60 bg-background/70 px-3 py-2">
            <div className="text-xs text-muted-foreground">{label}</div>
            <div className="mt-0.5 text-lg font-bold">{value}</div>
        </div>
    );
}

type ImportDialogProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
};

export function ImportDialog({ open, onOpenChange }: ImportDialogProps) {
    const t = useTranslations('site.import');
    const tSite = useTranslations('site');
    const importAllAPIHub = useImportAllAPIHub();
    const importMetAPI = useImportMetAPI();
    const formId = useId();
    const fileInputRef = useRef<HTMLInputElement>(null);

    const [source, setSource] = useState<ImportSource>('all-api-hub');
    const [file, setFile] = useState<File | null>(null);
    const [text, setText] = useState('');
    const [result, setResult] = useState<ImportResult | null>(null);
    const [isDragging, setIsDragging] = useState(false);
    const dragDepthRef = useRef(0);

    const isPending = importAllAPIHub.isPending || importMetAPI.isPending;

    const selectFile = (nextFile: File | null) => {
        setFile(nextFile);
        setResult(null);
        setIsDragging(false);
        dragDepthRef.current = 0;
        if (!nextFile && fileInputRef.current) {
            fileInputRef.current.value = '';
        }
    };

    const isFileDrag = (event: DragEvent<HTMLElement>) =>
        Array.from(event.dataTransfer.types).includes('Files');

    const handleDragEnter = (event: DragEvent<HTMLElement>) => {
        if (!isFileDrag(event)) return;
        event.preventDefault();
        dragDepthRef.current += 1;
        setIsDragging(true);
    };

    const handleDragLeave = (event: DragEvent<HTMLElement>) => {
        if (!isFileDrag(event)) return;
        event.preventDefault();
        dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
        if (dragDepthRef.current === 0) setIsDragging(false);
    };

    const handleDragOver = (event: DragEvent<HTMLElement>) => {
        if (!isFileDrag(event)) return;
        event.preventDefault();
    };

    const handleDrop = (event: DragEvent<HTMLElement>) => {
        if (!isFileDrag(event)) return;
        event.preventDefault();
        selectFile(event.dataTransfer.files?.[0] ?? null);
    };

    const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
        event.preventDefault();

        if (!file && !text.trim()) {
            toast.error(t('noPayload'));
            return;
        }

        try {
            const payload = { file, text };
            const nextResult =
                source === 'metapi'
                    ? await importMetAPI.mutateAsync(payload)
                    : await importAllAPIHub.mutateAsync(payload);
            setResult(nextResult);
            setFile(null);
            setText('');
            if (fileInputRef.current) fileInputRef.current.value = '';
            toast.success(
                t('resultSuccess', {
                    sites: nextResult.created_sites,
                    accounts: nextResult.created_accounts,
                    updated: nextResult.updated_accounts,
                }),
            );
        } catch (error) {
            const message = translateSiteMessage(
                tSite,
                getErrorMessage(error, tSite('errors.generic')),
            );
            toast.error(message || tSite('errors.generic'));
        }
    };

    return (
        <Modal
            open={open}
            onOpenChange={onOpenChange}
            title={t('title')}
            description={t('description')}
            closeLabel={tSite('actions.close')}
            className="max-w-2xl"
            footer={
                <>
                    <Button
                        type="button"
                        variant="outline"
                        className="rounded-xl sm:min-w-24"
                        onClick={() => onOpenChange(false)}
                    >
                        {tSite('actions.close')}
                    </Button>
                    <Button
                        type="submit"
                        form={formId}
                        className="rounded-xl sm:min-w-28"
                        disabled={isPending}
                    >
                        {isPending ? (
                            <Loader2 className="size-4 animate-spin" />
                        ) : (
                            <Upload className="size-4" />
                        )}
                        {isPending ? t('importing') : t('submit')}
                    </Button>
                </>
            }
        >
            <form
                id={formId}
                onSubmit={handleSubmit}
                className="space-y-5"
                onDragEnter={handleDragEnter}
                onDragLeave={handleDragLeave}
                onDragOver={handleDragOver}
                onDrop={handleDrop}
            >
                <div className="grid gap-2 text-sm">
                    <span className="font-medium">{t('source')}</span>
                    <Select
                        value={source}
                        onValueChange={(value) => {
                            setSource(value as ImportSource);
                            setResult(null);
                        }}
                        disabled={isPending}
                    >
                        <SelectTrigger className="w-full rounded-xl">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent className="rounded-xl">
                            <SelectItem value="all-api-hub" className="rounded-lg">
                                {t('sourceAllAPIHub')}
                            </SelectItem>
                            <SelectItem value="metapi" className="rounded-lg">
                                {t('sourceMetapi')}
                            </SelectItem>
                        </SelectContent>
                    </Select>
                </div>

                <div className="grid gap-2 text-sm">
                    <span className="font-medium">{t('fileLabel')}</span>
                    <div className="flex items-center gap-2">
                        <Input
                            ref={fileInputRef}
                            type="file"
                            accept=".json,application/json"
                            className="hidden"
                            onChange={(event) => selectFile(event.target.files?.[0] ?? null)}
                        />
                        <button
                            type="button"
                            onClick={() => fileInputRef.current?.click()}
                            disabled={isPending}
                            className={`flex min-h-24 min-w-0 flex-1 flex-col items-center justify-center gap-2 rounded-2xl border border-dashed px-4 text-center text-sm transition-colors disabled:cursor-not-allowed disabled:opacity-60 ${
                                isDragging
                                    ? 'border-primary bg-primary/10 text-primary'
                                    : 'border-border bg-muted/20 hover:bg-muted/40'
                            }`}
                        >
                            <FileJson className="size-5 text-muted-foreground" />
                            <span className={file ? 'max-w-full truncate font-medium text-foreground' : 'text-muted-foreground'}>
                                {isDragging
                                    ? t('dropActiveHint')
                                    : file
                                        ? t('selectedFile', { name: file.name })
                                        : t('dropHint')}
                            </span>
                            <span className="text-xs text-muted-foreground">
                                {source === 'metapi'
                                    ? t('fileSupportMetapi')
                                    : t('fileSupportAllAPIHub')}
                            </span>
                        </button>
                        {file ? (
                            <Button
                                type="button"
                                variant="ghost"
                                size="icon"
                                className="shrink-0 rounded-xl text-muted-foreground hover:text-destructive"
                                onClick={() => selectFile(null)}
                                disabled={isPending}
                                aria-label={t('clearFile')}
                                title={t('clearFile')}
                            >
                                <X className="size-4" />
                            </Button>
                        ) : null}
                    </div>
                </div>

                <label className="grid gap-2 text-sm">
                    <span className="font-medium">{t('orPaste')}</span>
                    <textarea
                        value={text}
                        onChange={(event) => {
                            setText(event.target.value);
                            setResult(null);
                        }}
                        disabled={isPending}
                        placeholder={
                            source === 'metapi'
                                ? t('pastePlaceholderMetapi')
                                : t('pastePlaceholderAllAPIHub')
                        }
                        className="min-h-36 w-full resize-y rounded-xl border border-input bg-transparent px-3 py-2 font-mono text-xs shadow-xs transition-[color,box-shadow] outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-50"
                    />
                    <span className="text-xs text-muted-foreground">
                        {source === 'metapi' ? t('pasteHintMetapi') : t('pasteHintAllAPIHub')}
                    </span>
                </label>

                {result ? (
                    <div className="space-y-4 rounded-2xl border border-border/60 bg-muted/10 p-4">
                        <div className="flex items-center gap-2 text-sm font-semibold">
                            <FileJson className="size-4 text-primary" />
                            {t('resultTitle')}
                        </div>
                        <div className="grid gap-2 sm:grid-cols-3">
                            <ImportMetric
                                label={t('metrics.createdSites')}
                                value={result.created_sites}
                            />
                            <ImportMetric
                                label={t('metrics.reusedSites')}
                                value={result.reused_sites}
                            />
                            <ImportMetric
                                label={t('metrics.createdAccounts')}
                                value={result.created_accounts}
                            />
                            <ImportMetric
                                label={t('metrics.updatedAccounts')}
                                value={result.updated_accounts}
                            />
                            <ImportMetric
                                label={t('metrics.skippedAccounts')}
                                value={result.skipped_accounts}
                            />
                            {isMetAPIResult(result) ? (
                                <>
                                    <ImportMetric
                                        label={t('metrics.importedTokens')}
                                        value={result.imported_tokens}
                                    />
                                    <ImportMetric
                                        label={t('metrics.importedGroups')}
                                        value={result.imported_groups}
                                    />
                                    <ImportMetric
                                        label={t('metrics.importedModels')}
                                        value={result.imported_models}
                                    />
                                    <ImportMetric
                                        label={t('metrics.disabledModels')}
                                        value={result.disabled_models}
                                    />
                                </>
                            ) : (
                                <ImportMetric
                                    label={t('metrics.scheduledSync')}
                                    value={result.scheduled_sync_accounts}
                                />
                            )}
                        </div>

                        {result.warnings.length > 0 ? (
                            <div className="space-y-2 rounded-2xl border border-border/60 bg-background/70 p-3">
                                <div className="flex items-center gap-2 text-sm font-medium">
                                    <TriangleAlert className="size-4 text-amber-500" />
                                    {t('warnings')}
                                </div>
                                <div className="max-h-40 space-y-1.5 overflow-y-auto">
                                    {result.warnings.map((warning, index) => (
                                        <div
                                            key={`${index}-${warning}`}
                                            className="break-all rounded-xl border border-border/60 bg-muted/20 px-3 py-2 text-xs text-muted-foreground"
                                        >
                                            {warning}
                                        </div>
                                    ))}
                                </div>
                            </div>
                        ) : null}
                    </div>
                ) : null}
            </form>
        </Modal>
    );
}
