import { useId, useMemo, useState, type FormEvent } from 'react';
import { useTranslations } from 'use-intl';
import { Plus, X } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { useSiteBatchEdit, type CustomHeader } from '@/api/site';
import { Modal } from './Modal';
import { TagInput } from './TagInput';
import { translateSiteMessage } from './site-message';
import { getErrorMessage } from './site-utils';

type HeaderRowMode = 'set' | 'delete';

type HeaderRow = {
    mode: HeaderRowMode;
    header_key: string;
    header_value: string;
};

function createEmptyRow(): HeaderRow {
    return { mode: 'set', header_key: '', header_value: '' };
}

type BatchEditDialogProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    selectedSiteIds: number[];
    allTagNames: string[];
    selectedSiteTags: string[];
};

export function BatchEditDialog({
    open,
    onOpenChange,
    selectedSiteIds,
    allTagNames,
    selectedSiteTags,
}: BatchEditDialogProps) {
    const t = useTranslations('site.batch');
    const tSite = useTranslations('site');
    const batchEdit = useSiteBatchEdit();
    const formId = useId();

    const [addTags, setAddTags] = useState<string[]>([]);
    const [removeTags, setRemoveTags] = useState<string[]>([]);
    const [rows, setRows] = useState<HeaderRow[]>(() => [createEmptyRow()]);

    const hasInput = useMemo(
        () =>
            addTags.length > 0 ||
            removeTags.length > 0 ||
            rows.some((row) => row.header_key.trim() !== ''),
        [addTags, removeTags, rows],
    );

    const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
        event.preventDefault();

        if (selectedSiteIds.length === 0) {
            toast.error(t('errorNoSelection'));
            return;
        }

        const upserts: CustomHeader[] = [];
        const deleteKeys: string[] = [];
        let hasInvalidRow = false;
        for (const row of rows) {
            const key = row.header_key.trim();
            if (row.mode === 'delete') {
                if (key) deleteKeys.push(key);
                continue;
            }
            const value = row.header_value.trim();
            if (!key && !value) continue;
            if (!key || !value) {
                hasInvalidRow = true;
                continue;
            }
            upserts.push({ header_key: key, header_value: value });
        }

        if (hasInvalidRow) {
            toast.error(t('errorHeaderIncomplete'));
            return;
        }
        if (
            addTags.length === 0 &&
            removeTags.length === 0 &&
            upserts.length === 0 &&
            deleteKeys.length === 0
        ) {
            toast.error(t('errorEmpty'));
            return;
        }

        try {
            const result = await batchEdit.mutateAsync({
                ids: selectedSiteIds,
                add_tags: addTags,
                remove_tags: removeTags,
                upserts,
                delete_keys: deleteKeys,
            });
            toast.success(
                tSite('toast.batchDone', {
                    success: result.success_ids.length,
                    failed: result.failed_items.length,
                }),
            );
            onOpenChange(false);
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
            description={t('description', { count: selectedSiteIds.length })}
            closeLabel={tSite('actions.close')}
            footer={
                <>
                    <Button
                        type="button"
                        variant="outline"
                        className="rounded-xl sm:min-w-24"
                        onClick={() => onOpenChange(false)}
                    >
                        {tSite('actions.cancel')}
                    </Button>
                    <Button
                        type="submit"
                        form={formId}
                        className="rounded-xl sm:min-w-36"
                        disabled={batchEdit.isPending || selectedSiteIds.length === 0 || !hasInput}
                    >
                        {batchEdit.isPending ? tSite('actions.applying') : t('apply')}
                    </Button>
                </>
            }
        >
            <form id={formId} onSubmit={handleSubmit} className="space-y-4">
                <div className="space-y-1.5">
                    <span className="text-sm font-medium">{t('addTags')}</span>
                    <TagInput
                        value={addTags}
                        onChange={setAddTags}
                        suggestions={allTagNames}
                        placeholder={t('addTags')}
                    />
                </div>
                <div className="space-y-1.5">
                    <span className="text-sm font-medium">{t('removeTags')}</span>
                    <TagInput
                        value={removeTags}
                        onChange={setRemoveTags}
                        suggestions={selectedSiteTags}
                        placeholder={t('removeTags')}
                    />
                </div>

                <div className="border-t border-border/60" />

                <div className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                        <span className="text-sm font-medium">
                            {t('headers')}
                            {rows.length > 0 ? ` (${rows.length})` : ''}
                        </span>
                        <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="h-7 rounded-lg px-2 text-xs text-muted-foreground"
                            onClick={() => setRows((current) => [...current, createEmptyRow()])}
                            disabled={batchEdit.isPending}
                        >
                            <Plus className="size-3.5" />
                            {t('headersAdd')}
                        </Button>
                    </div>
                    <div className="space-y-2">
                        {rows.map((row, index) => (
                            <div key={`batch-hdr-${index}`} className="flex items-center gap-2">
                                <Select
                                    value={row.mode}
                                    onValueChange={(value) =>
                                        setRows((current) =>
                                            current.map((item, itemIndex) =>
                                                itemIndex === index
                                                    ? { ...item, mode: value as HeaderRowMode }
                                                    : item,
                                            ),
                                        )
                                    }
                                    disabled={batchEdit.isPending}
                                >
                                    <SelectTrigger className="w-24 shrink-0 rounded-xl">
                                        <SelectValue />
                                    </SelectTrigger>
                                    <SelectContent className="rounded-xl">
                                        <SelectItem value="set" className="rounded-lg">
                                            {t('modeSet')}
                                        </SelectItem>
                                        <SelectItem value="delete" className="rounded-lg">
                                            {t('modeDelete')}
                                        </SelectItem>
                                    </SelectContent>
                                </Select>
                                <Input
                                    value={row.header_key}
                                    onChange={(event) =>
                                        setRows((current) =>
                                            current.map((item, itemIndex) =>
                                                itemIndex === index
                                                    ? { ...item, header_key: event.target.value }
                                                    : item,
                                            ),
                                        )
                                    }
                                    placeholder="Header Key"
                                    className="flex-1 rounded-xl"
                                    disabled={batchEdit.isPending}
                                />
                                <Input
                                    value={row.mode === 'delete' ? '' : row.header_value}
                                    onChange={(event) =>
                                        setRows((current) =>
                                            current.map((item, itemIndex) =>
                                                itemIndex === index
                                                    ? {
                                                          ...item,
                                                          header_value: event.target.value,
                                                      }
                                                    : item,
                                            ),
                                        )
                                    }
                                    placeholder={
                                        row.mode === 'delete' ? t('deletePlaceholder') : 'Header Value'
                                    }
                                    disabled={batchEdit.isPending || row.mode === 'delete'}
                                    className="flex-1 rounded-xl disabled:opacity-50"
                                />
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="icon-sm"
                                    className="shrink-0 rounded-lg text-muted-foreground hover:text-destructive"
                                    onClick={() =>
                                        setRows((current) =>
                                            current.filter((_, itemIndex) => itemIndex !== index),
                                        )
                                    }
                                    disabled={batchEdit.isPending || rows.length <= 1}
                                    aria-label={tSite('actions.delete')}
                                    title={tSite('actions.delete')}
                                >
                                    <X className="size-4" />
                                </Button>
                            </div>
                        ))}
                    </div>
                    <p className="text-xs text-muted-foreground">{t('headersHint')}</p>
                </div>
            </form>
        </Modal>
    );
}
