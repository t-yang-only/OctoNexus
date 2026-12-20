import { useTranslations } from 'use-intl';
import { AlertTriangle, Loader2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Modal } from './Modal';

type ConfirmDialogProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    title: string;
    message: string;
    confirmLabel: string;
    pendingLabel: string;
    isPending: boolean;
    onConfirm: () => void;
};

export function ConfirmDialog({
    open,
    onOpenChange,
    title,
    message,
    confirmLabel,
    pendingLabel,
    isPending,
    onConfirm,
}: ConfirmDialogProps) {
    const t = useTranslations('site.actions');

    const handleOpenChange = (next: boolean) => {
        if (!next && isPending) return;
        onOpenChange(next);
    };

    return (
        <Modal
            open={open}
            onOpenChange={handleOpenChange}
            title={title}
            closeLabel={t('close')}
            className="max-w-md"
            footer={
                <>
                    <Button
                        type="button"
                        variant="outline"
                        className="rounded-xl sm:min-w-24"
                        onClick={() => handleOpenChange(false)}
                        disabled={isPending}
                    >
                        {t('cancel')}
                    </Button>
                    <Button
                        type="button"
                        variant="destructive"
                        className="rounded-xl sm:min-w-32"
                        onClick={onConfirm}
                        disabled={isPending}
                    >
                        {isPending ? <Loader2 className="size-4 animate-spin" /> : null}
                        {isPending ? pendingLabel : confirmLabel}
                    </Button>
                </>
            }
        >
            <div className="flex items-start gap-3 py-1">
                <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-destructive/10 text-destructive">
                    <AlertTriangle className="size-4" />
                </span>
                <p className="text-sm leading-6 text-muted-foreground">{message}</p>
            </div>
        </Modal>
    );
}
